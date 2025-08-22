use anyhow::Result;
use bytemuck::{Pod, Zeroable};
use cgmath::{Point3, Vector3, InnerSpace};
use std::sync::Arc;
use std::time::Instant;
use std::fs::File;
use std::io::Write;
use wgpu::util::DeviceExt;
use winit::{
    event::*,
    event_loop::EventLoop,
    keyboard::{KeyCode, PhysicalKey},
    window::{Window, WindowBuilder},
};
use image::{ImageBuffer, Rgba};

// Uniform buffer structure matching WGSL
#[repr(C)]
#[derive(Debug, Copy, Clone, Pod, Zeroable)]
struct Uniforms {
    camera_pos: [f32; 4],
    camera_mat_col0: [f32; 4],
    camera_mat_col1: [f32; 4],
    camera_mat_col2: [f32; 4],
    resolution: [f32; 2],
    time: f32,
    render_mode: f32,
    aa_mode: f32,
    chunk_grid_size: f32,
    padding: [f32; 2],
}

// Performance statistics structure
#[repr(C)]
#[derive(Debug, Copy, Clone, Pod, Zeroable)]
struct PerformanceStats {
    total_iterations: u32,
    total_sdf_samples: u32,
    total_normal_calcs: u32,
    total_rays: u32,
    frame_time_us: u32,
    raymarch_time_us: u32,
    texture_time_us: u32,
    shading_time_us: u32,
}

struct State {
    surface: wgpu::Surface<'static>,
    device: wgpu::Device,
    queue: wgpu::Queue,
    config: wgpu::SurfaceConfiguration,
    size: winit::dpi::PhysicalSize<u32>,
    render_pipeline: wgpu::RenderPipeline,
    
    // Buffers and textures
    uniform_buffer: wgpu::Buffer,
    uniform_bind_group: wgpu::BindGroup,
    sdf_texture: wgpu::Texture,
    voxel_texture: wgpu::Texture,
    sdf_sampler: wgpu::Sampler,
    
    // Camera state
    camera_pos: Point3<f32>,
    camera_yaw: f32,
    camera_pitch: f32,
    camera_velocity: Vector3<f32>,
    mouse_captured: bool,
    mouse_delta: (f32, f32),  // Accumulated mouse movement
    
    // Performance tracking
    frame_start: Instant,
    frame_count: u64,
    fps_timer: Instant,
    last_fps: f32,
    screenshot_pending: bool,
}

impl State {
    async fn new(window: Arc<Window>) -> Result<Self> {
        let size = window.inner_size();
        
        // Create instance
        let instance = wgpu::Instance::new(wgpu::InstanceDescriptor {
            backends: wgpu::Backends::all(),
            ..Default::default()
        });
        
        // Create surface
        let surface = instance.create_surface(window.clone())?;
        
        // Request adapter
        let adapter = instance
            .request_adapter(&wgpu::RequestAdapterOptions {
                power_preference: wgpu::PowerPreference::HighPerformance,
                compatible_surface: Some(&surface),
                force_fallback_adapter: false,
            })
            .await
            .ok_or_else(|| anyhow::anyhow!("Failed to find adapter"))?;
        
        // Log adapter info
        let info = adapter.get_info();
        log::info!("Using adapter: {:?} ({:?})", info.name, info.backend);
        
        // Create device and queue
        let (device, queue) = adapter
            .request_device(
                &wgpu::DeviceDescriptor {
                    required_features: wgpu::Features::TEXTURE_ADAPTER_SPECIFIC_FORMAT_FEATURES,
                    required_limits: wgpu::Limits::default(),
                    label: Some("Main Device"),
                },
                None,
            )
            .await?;
        
        // Configure surface
        let surface_caps = surface.get_capabilities(&adapter);
        let surface_format = surface_caps
            .formats
            .iter()
            .copied()
            .find(|f| f.is_srgb())
            .unwrap_or(surface_caps.formats[0]);
        
        let config = wgpu::SurfaceConfiguration {
            usage: wgpu::TextureUsages::RENDER_ATTACHMENT,
            format: surface_format,
            width: size.width,
            height: size.height,
            present_mode: wgpu::PresentMode::Fifo,
            alpha_mode: surface_caps.alpha_modes[0],
            view_formats: vec![],
            desired_maximum_frame_latency: 2,
        };
        surface.configure(&device, &config);
        
        // Create uniform buffer
        let uniforms = Uniforms {
            camera_pos: [128.0, 128.0, 128.0, 0.0],
            camera_mat_col0: [1.0, 0.0, 0.0, 0.0],
            camera_mat_col1: [0.0, 1.0, 0.0, 0.0],
            camera_mat_col2: [0.0, 0.0, 1.0, 0.0],
            resolution: [size.width as f32, size.height as f32],
            time: 0.0,
            render_mode: 0.0, // SDF mode
            aa_mode: 0.0,
            chunk_grid_size: 5.0,
            padding: [0.0, 0.0],
        };
        
        let uniform_buffer = device.create_buffer_init(&wgpu::util::BufferInitDescriptor {
            label: Some("Uniform Buffer"),
            contents: bytemuck::cast_slice(&[uniforms]),
            usage: wgpu::BufferUsages::UNIFORM | wgpu::BufferUsages::COPY_DST,
        });
        
        // Create SDF texture (256x256x256)
        let sdf_texture = device.create_texture(&wgpu::TextureDescriptor {
            label: Some("SDF Texture"),
            size: wgpu::Extent3d {
                width: 256,
                height: 256,
                depth_or_array_layers: 256,
            },
            mip_level_count: 1,
            sample_count: 1,
            dimension: wgpu::TextureDimension::D3,
            format: wgpu::TextureFormat::R32Float,
            usage: wgpu::TextureUsages::TEXTURE_BINDING | wgpu::TextureUsages::COPY_DST,
            view_formats: &[],
        });
        
        // Create voxel texture (256x256x256)
        let voxel_texture = device.create_texture(&wgpu::TextureDescriptor {
            label: Some("Voxel Texture"),
            size: wgpu::Extent3d {
                width: 256,
                height: 256,
                depth_or_array_layers: 256,
            },
            mip_level_count: 1,
            sample_count: 1,
            dimension: wgpu::TextureDimension::D3,
            format: wgpu::TextureFormat::R32Uint,
            usage: wgpu::TextureUsages::TEXTURE_BINDING | wgpu::TextureUsages::COPY_DST,
            view_formats: &[],
        });
        
        // Create sampler (non-filtering for integer textures)
        let sdf_sampler = device.create_sampler(&wgpu::SamplerDescriptor {
            label: Some("SDF Sampler"),
            address_mode_u: wgpu::AddressMode::ClampToEdge,
            address_mode_v: wgpu::AddressMode::ClampToEdge,
            address_mode_w: wgpu::AddressMode::ClampToEdge,
            mag_filter: wgpu::FilterMode::Nearest,
            min_filter: wgpu::FilterMode::Nearest,
            mipmap_filter: wgpu::FilterMode::Nearest,
            ..Default::default()
        });
        
        // Load shader
        let shader = device.create_shader_module(wgpu::ShaderModuleDescriptor {
            label: Some("Render Shader"),
            source: wgpu::ShaderSource::Wgsl(include_str!("shaders/render.wgsl").into()),
        });
        
        // Create bind group layout
        let bind_group_layout = device.create_bind_group_layout(&wgpu::BindGroupLayoutDescriptor {
            label: Some("Bind Group Layout"),
            entries: &[
                wgpu::BindGroupLayoutEntry {
                    binding: 0,
                    visibility: wgpu::ShaderStages::VERTEX | wgpu::ShaderStages::FRAGMENT,
                    ty: wgpu::BindingType::Buffer {
                        ty: wgpu::BufferBindingType::Uniform,
                        has_dynamic_offset: false,
                        min_binding_size: None,
                    },
                    count: None,
                },
                wgpu::BindGroupLayoutEntry {
                    binding: 1,
                    visibility: wgpu::ShaderStages::FRAGMENT,
                    ty: wgpu::BindingType::Texture {
                        sample_type: wgpu::TextureSampleType::Float { filterable: false },
                        view_dimension: wgpu::TextureViewDimension::D3,
                        multisampled: false,
                    },
                    count: None,
                },
                wgpu::BindGroupLayoutEntry {
                    binding: 2,
                    visibility: wgpu::ShaderStages::FRAGMENT,
                    ty: wgpu::BindingType::Sampler(wgpu::SamplerBindingType::NonFiltering),
                    count: None,
                },
                wgpu::BindGroupLayoutEntry {
                    binding: 3,
                    visibility: wgpu::ShaderStages::FRAGMENT,
                    ty: wgpu::BindingType::Texture {
                        sample_type: wgpu::TextureSampleType::Uint,
                        view_dimension: wgpu::TextureViewDimension::D3,
                        multisampled: false,
                    },
                    count: None,
                },
            ],
        });
        
        // Create bind group
        let uniform_bind_group = device.create_bind_group(&wgpu::BindGroupDescriptor {
            label: Some("Uniform Bind Group"),
            layout: &bind_group_layout,
            entries: &[
                wgpu::BindGroupEntry {
                    binding: 0,
                    resource: uniform_buffer.as_entire_binding(),
                },
                wgpu::BindGroupEntry {
                    binding: 1,
                    resource: wgpu::BindingResource::TextureView(
                        &sdf_texture.create_view(&wgpu::TextureViewDescriptor::default())
                    ),
                },
                wgpu::BindGroupEntry {
                    binding: 2,
                    resource: wgpu::BindingResource::Sampler(&sdf_sampler),
                },
                wgpu::BindGroupEntry {
                    binding: 3,
                    resource: wgpu::BindingResource::TextureView(
                        &voxel_texture.create_view(&wgpu::TextureViewDescriptor::default())
                    ),
                },
            ],
        });
        
        // Create pipeline layout
        let pipeline_layout = device.create_pipeline_layout(&wgpu::PipelineLayoutDescriptor {
            label: Some("Render Pipeline Layout"),
            bind_group_layouts: &[&bind_group_layout],
            push_constant_ranges: &[],
        });
        
        // Create render pipeline
        let render_pipeline = device.create_render_pipeline(&wgpu::RenderPipelineDescriptor {
            label: Some("Render Pipeline"),
            layout: Some(&pipeline_layout),
            vertex: wgpu::VertexState {
                module: &shader,
                entry_point: "vs_main",
                buffers: &[],
            },
            fragment: Some(wgpu::FragmentState {
                module: &shader,
                entry_point: "fs_main",
                targets: &[Some(wgpu::ColorTargetState {
                    format: config.format,
                    blend: Some(wgpu::BlendState::REPLACE),
                    write_mask: wgpu::ColorWrites::ALL,
                })],
            }),
            primitive: wgpu::PrimitiveState {
                topology: wgpu::PrimitiveTopology::TriangleStrip,
                strip_index_format: None,
                front_face: wgpu::FrontFace::Ccw,
                cull_mode: None,
                unclipped_depth: false,
                polygon_mode: wgpu::PolygonMode::Fill,
                conservative: false,
            },
            depth_stencil: None,
            multisample: wgpu::MultisampleState {
                count: 1,
                mask: !0,
                alpha_to_coverage_enabled: false,
            },
            multiview: None,
        });
        
        // Initialize SDF data with test sphere
        Self::initialize_sdf_data(&device, &queue, &sdf_texture);
        
        // Calculate camera position - 20 units above terrain at chosen x,z
        // Start near a floating island for more interesting view
        // Start at your preferred position (above ground)
        let camera_x = 31.1;
        let camera_z = 99.1;
        let camera_y = 114.0; // Already above ground at this height
        
        log::info!("Camera starting at ({:.1}, {:.1}, {:.1})", 
                  camera_x, camera_y, camera_z);
        
        
        Ok(Self {
            surface,
            device,
            queue,
            config,
            size,
            render_pipeline,
            uniform_buffer,
            uniform_bind_group,
            sdf_texture,
            voxel_texture,
            sdf_sampler,
            camera_pos: Point3::new(camera_x, camera_y, camera_z),
            camera_yaw: 2.607, // Look southwest (149.4 degrees in radians)
            camera_pitch: -0.391, // Look down slightly (-22.4 degrees in radians)
            camera_velocity: Vector3::new(0.0, 0.0, 0.0),
            mouse_captured: false,
            mouse_delta: (0.0, 0.0),
            frame_start: Instant::now(),
            frame_count: 0,
            fps_timer: Instant::now(),
            last_fps: 0.0,
            screenshot_pending: false,
        })
    }
    
    // Helper function to calculate terrain height at a given x,z position
    fn get_terrain_height(x: f32, z: f32) -> f32 {
        32.0 + // Base height
            8.0 * (x * 0.05).sin() * (z * 0.05).sin() +
            4.0 * (x * 0.1).sin() * (z * 0.1).cos() +
            2.0 * (x * 0.2 + z * 0.15).sin()
    }
    
    fn initialize_sdf_data(_device: &wgpu::Device, queue: &wgpu::Queue, texture: &wgpu::Texture) {
        const SIZE: usize = 256;
        let mut data = vec![100.0f32; SIZE * SIZE * SIZE]; // Start with empty space
        
        // Generate terrain with hills like the web version
        for z in 0..SIZE {
            for x in 0..SIZE {
                // Create hills using sine waves
                let world_x = x as f32;
                let world_z = z as f32;
                
                let height = Self::get_terrain_height(world_x, world_z);
                
                for y in 0..SIZE {
                    let idx = x + y * SIZE + z * SIZE * SIZE;
                    let y_pos = y as f32;
                    
                    // Calculate SDF value - negative inside terrain, positive above
                    let dist_to_surface = y_pos - height;
                    
                    // Store the distance
                    data[idx] = dist_to_surface;
                    
                    // Add some smoothing for better SDF
                    if dist_to_surface.abs() < 2.0 {
                        data[idx] = dist_to_surface * 0.5; // Smooth near surface
                    }
                }
            }
        }
        
        // Add some interesting features - floating islands
        for i in 0..3 {
            let cx = 50.0 + (i as f32) * 70.0;
            let cy = 80.0 + (i as f32) * 10.0;
            let cz = 128.0 + (i as f32) * 30.0;
            let radius = 15.0 + (i as f32) * 5.0;
            
            for z in 0..SIZE {
                for y in 0..SIZE {
                    for x in 0..SIZE {
                        let idx = x + y * SIZE + z * SIZE * SIZE;
                        let pos = Vector3::new(x as f32, y as f32, z as f32);
                        let center = Vector3::new(cx, cy, cz);
                        
                        // Sphere SDF for floating island
                        let sphere_dist = (pos - center).magnitude() - radius;
                        
                        // Combine with existing terrain using smooth min
                        let k = 4.0; // Smoothness factor
                        let h = (0.5 + 0.5 * (sphere_dist - data[idx]) / k).max(0.0).min(1.0);
                        data[idx] = h.mul_add(-(sphere_dist - data[idx]), data[idx]) - k * h * (1.0 - h);
                    }
                }
            }
        }
        
        log::info!("Generated terrain with hills and floating islands");
        
        // Upload to texture
        queue.write_texture(
            wgpu::ImageCopyTexture {
                texture,
                mip_level: 0,
                origin: wgpu::Origin3d::ZERO,
                aspect: wgpu::TextureAspect::All,
            },
            bytemuck::cast_slice(&data),
            wgpu::ImageDataLayout {
                offset: 0,
                bytes_per_row: Some((SIZE * std::mem::size_of::<f32>()) as u32),
                rows_per_image: Some(SIZE as u32),
            },
            wgpu::Extent3d {
                width: SIZE as u32,
                height: SIZE as u32,
                depth_or_array_layers: SIZE as u32,
            },
        );
    }
    
    fn resize(&mut self, new_size: winit::dpi::PhysicalSize<u32>) {
        if new_size.width > 0 && new_size.height > 0 {
            self.size = new_size;
            self.config.width = new_size.width;
            self.config.height = new_size.height;
            self.surface.configure(&self.device, &self.config);
        }
    }
    
    fn update(&mut self, dt: f32) {
        // Apply mouse look (same as index.html)
        const LOOK_SPEED: f32 = 0.003;
        self.camera_yaw += self.mouse_delta.0 * LOOK_SPEED;
        self.camera_pitch += self.mouse_delta.1 * LOOK_SPEED;
        
        // Reset mouse delta after applying (crucial!)
        self.mouse_delta = (0.0, 0.0);
        
        // Clamp pitch to prevent camera flipping
        self.camera_pitch = self.camera_pitch.clamp(-1.57 + 0.01, 1.57 - 0.01);
        // Take screenshot on frame 5
        if self.frame_count == 5 && !self.screenshot_pending {
            self.screenshot_pending = true;
            log::info!("Attempting to take screenshot...");
        }
        
        // Apply camera velocity
        if self.camera_velocity.magnitude() > 0.001 {
            let forward = Vector3::new(
                self.camera_yaw.cos() * self.camera_pitch.cos(),
                self.camera_pitch.sin(),
                self.camera_yaw.sin() * self.camera_pitch.cos(),
            ).normalize();
            let right = Vector3::new(
                (self.camera_yaw - std::f32::consts::FRAC_PI_2).cos(),
                0.0,
                (self.camera_yaw - std::f32::consts::FRAC_PI_2).sin(),
            ).normalize();
            let up = Vector3::unit_y();
            
            let movement = right * self.camera_velocity.x + 
                          up * self.camera_velocity.y + 
                          forward * self.camera_velocity.z;
            
            self.camera_pos += movement * dt * 50.0; // Speed multiplier
        }
        
        // Build camera matrix EXACTLY like index.html (not a view matrix!)
        // This is the camera's orientation, not the inverse view matrix
        let forward = Vector3::new(
            self.camera_yaw.cos() * self.camera_pitch.cos(),
            self.camera_pitch.sin(),
            self.camera_yaw.sin() * self.camera_pitch.cos(),
        );
        let right = Vector3::new(
            self.camera_yaw.sin(),
            0.0,
            -self.camera_yaw.cos(),
        );
        let up = Vector3::new(
            -self.camera_yaw.cos() * self.camera_pitch.sin(),
            self.camera_pitch.cos(),
            -self.camera_yaw.sin() * self.camera_pitch.sin(),
        );
        
        let uniforms = Uniforms {
            camera_pos: [self.camera_pos.x, self.camera_pos.y, self.camera_pos.z, 0.0],
            camera_mat_col0: [right.x, right.y, right.z, 0.0],
            camera_mat_col1: [up.x, up.y, up.z, 0.0],
            camera_mat_col2: [forward.x, forward.y, forward.z, 0.0],
            resolution: [self.size.width as f32, self.size.height as f32],
            time: self.frame_start.elapsed().as_secs_f32(),
            render_mode: 0.0,
            aa_mode: 0.0,
            chunk_grid_size: 5.0,
            padding: [0.0, 0.0],
        };
        
        self.queue.write_buffer(
            &self.uniform_buffer,
            0,
            bytemuck::cast_slice(&[uniforms]),
        );
        
        // Update FPS and display camera info
        self.frame_count += 1;
        if self.fps_timer.elapsed().as_secs() >= 1 {
            self.last_fps = self.frame_count as f32 / self.fps_timer.elapsed().as_secs_f32();
            
            // Calculate look target
            let look_dir = Vector3::new(
                self.camera_yaw.cos() * self.camera_pitch.cos(),
                self.camera_pitch.sin(),
                self.camera_yaw.sin() * self.camera_pitch.cos(),
            );
            let target = self.camera_pos + look_dir * 10.0;
            
            // Print camera info prominently with clear formatting
            println!("\n═══════════════════════════════════════════════════════════════");
            println!("📷 CAMERA TRANSFORM:");
            println!("   Position: X={:.1} Y={:.1} Z={:.1}", self.camera_pos.x, self.camera_pos.y, self.camera_pos.z);
            println!("   Rotation: Yaw={:.1}° Pitch={:.1}°", self.camera_yaw.to_degrees(), self.camera_pitch.to_degrees());
            println!("   Target: X={:.1} Y={:.1} Z={:.1}", target.x, target.y, target.z);
            println!("   FPS: {:.1}", self.last_fps);
            println!("   [Press ENTER to save to camera_transform.md]");
            println!("═══════════════════════════════════════════════════════════════\n");
            
            log::info!("Camera | Pos({:.1},{:.1},{:.1}) Yaw:{:.1}° Pitch:{:.1}° | FPS: {:.1}",
                      self.camera_pos.x, self.camera_pos.y, self.camera_pos.z,
                      self.camera_yaw.to_degrees(), self.camera_pitch.to_degrees(),
                      self.last_fps);
            
            self.frame_count = 0;
            self.fps_timer = Instant::now();
        }
    }
    
    fn render(&mut self) -> Result<(), wgpu::SurfaceError> {
        let output = self.surface.get_current_texture()?;
        let view = output.texture.create_view(&wgpu::TextureViewDescriptor::default());
        
        let mut encoder = self.device.create_command_encoder(&wgpu::CommandEncoderDescriptor {
            label: Some("Render Encoder"),
        });
        
        {
            let mut render_pass = encoder.begin_render_pass(&wgpu::RenderPassDescriptor {
                label: Some("Render Pass"),
                color_attachments: &[Some(wgpu::RenderPassColorAttachment {
                    view: &view,
                    resolve_target: None,
                    ops: wgpu::Operations {
                        load: wgpu::LoadOp::Clear(wgpu::Color {
                            r: 0.1,
                            g: 0.2,
                            b: 0.3,
                            a: 1.0,
                        }),
                        store: wgpu::StoreOp::Store,
                    },
                })],
                depth_stencil_attachment: None,
                occlusion_query_set: None,
                timestamp_writes: None,
            });
            
            render_pass.set_pipeline(&self.render_pipeline);
            render_pass.set_bind_group(0, &self.uniform_bind_group, &[]);
            render_pass.draw(0..4, 0..1);
        }
        
        self.queue.submit(std::iter::once(encoder.finish()));
        
        // Take screenshot if pending (after rendering)
        if self.screenshot_pending {
            self.screenshot_pending = false;
            self.simple_screenshot();
        }
        
        output.present();
        
        Ok(())
    }
    
    fn simple_screenshot(&mut self) {
        // Create offscreen texture with COPY_SRC using same format as surface
        let texture = self.device.create_texture(&wgpu::TextureDescriptor {
            label: Some("Screenshot Texture"),
            size: wgpu::Extent3d {
                width: self.size.width,
                height: self.size.height,
                depth_or_array_layers: 1,
            },
            mip_level_count: 1,
            sample_count: 1,
            dimension: wgpu::TextureDimension::D2,
            format: self.config.format, // Use same format as surface
            usage: wgpu::TextureUsages::RENDER_ATTACHMENT | wgpu::TextureUsages::COPY_SRC,
            view_formats: &[],
        });
        
        let view = texture.create_view(&wgpu::TextureViewDescriptor::default());
        let mut encoder = self.device.create_command_encoder(&wgpu::CommandEncoderDescriptor {
            label: Some("Screenshot Encoder"),
        });
        
        // Render to texture
        {
            let mut render_pass = encoder.begin_render_pass(&wgpu::RenderPassDescriptor {
                label: Some("Screenshot Render Pass"),
                color_attachments: &[Some(wgpu::RenderPassColorAttachment {
                    view: &view,
                    resolve_target: None,
                    ops: wgpu::Operations {
                        load: wgpu::LoadOp::Clear(wgpu::Color {
                            r: 0.1,
                            g: 0.2,
                            b: 0.3,
                            a: 1.0,
                        }),
                        store: wgpu::StoreOp::Store,
                    },
                })],
                depth_stencil_attachment: None,
                occlusion_query_set: None,
                timestamp_writes: None,
            });
            
            render_pass.set_pipeline(&self.render_pipeline);
            render_pass.set_bind_group(0, &self.uniform_bind_group, &[]);
            render_pass.draw(0..4, 0..1);
        }
        
        // Create buffer for reading
        let bytes_per_pixel = 4;
        let unpadded_bytes_per_row = self.size.width * bytes_per_pixel;
        let align = wgpu::COPY_BYTES_PER_ROW_ALIGNMENT;
        let padded_bytes_per_row = (unpadded_bytes_per_row + align - 1) / align * align;
        let buffer_size = padded_bytes_per_row * self.size.height;
        
        let buffer = self.device.create_buffer(&wgpu::BufferDescriptor {
            label: Some("Screenshot Buffer"),
            size: buffer_size as u64,
            usage: wgpu::BufferUsages::COPY_DST | wgpu::BufferUsages::MAP_READ,
            mapped_at_creation: false,
        });
        
        encoder.copy_texture_to_buffer(
            wgpu::ImageCopyTexture {
                texture: &texture,
                mip_level: 0,
                origin: wgpu::Origin3d::ZERO,
                aspect: wgpu::TextureAspect::All,
            },
            wgpu::ImageCopyBuffer {
                buffer: &buffer,
                layout: wgpu::ImageDataLayout {
                    offset: 0,
                    bytes_per_row: Some(padded_bytes_per_row),
                    rows_per_image: Some(self.size.height),
                },
            },
            wgpu::Extent3d {
                width: self.size.width,
                height: self.size.height,
                depth_or_array_layers: 1,
            },
        );
        
        self.queue.submit(std::iter::once(encoder.finish()));
        
        // Map and save
        let buffer_slice = buffer.slice(..);
        buffer_slice.map_async(wgpu::MapMode::Read, move |_| {});
        self.device.poll(wgpu::Maintain::Wait);
        
        let data = buffer_slice.get_mapped_range();
        let mut img = ImageBuffer::<Rgba<u8>, Vec<u8>>::new(self.size.width, self.size.height);
        
        for y in 0..self.size.height {
            for x in 0..self.size.width {
                let offset = (y * padded_bytes_per_row + x * bytes_per_pixel) as usize;
                if offset + 3 < data.len() {
                    let pixel = Rgba([data[offset], data[offset + 1], data[offset + 2], data[offset + 3]]);
                    img.put_pixel(x, y, pixel);
                }
            }
        }
        
        drop(data);
        buffer.unmap();
        
        let filename = "screenshot.png";
        if let Err(e) = img.save(filename) {
            log::error!("Failed to save screenshot: {}", e);
        } else {
            log::info!("Screenshot saved: {} ({}x{})", filename, self.size.width, self.size.height);
        }
    }
    
    fn save_camera_transform(&self) {
        let timestamp = chrono::Local::now().format("%Y-%m-%d %H:%M:%S");
        
        // Calculate look target
        let look_dir = Vector3::new(
            self.camera_yaw.cos() * self.camera_pitch.cos(),
            self.camera_pitch.sin(),
            self.camera_yaw.sin() * self.camera_pitch.cos(),
        );
        let target = self.camera_pos + look_dir * 10.0;
        
        let content = format!(
            "# Camera Transform\n\
            **Timestamp:** {}\n\n\
            ## Position\n\
            - **X:** {:.2}\n\
            - **Y:** {:.2}\n\
            - **Z:** {:.2}\n\n\
            ## Rotation\n\
            - **Yaw:** {:.2}°\n\
            - **Pitch:** {:.2}°\n\n\
            ## Look Target (10 units forward)\n\
            - **X:** {:.2}\n\
            - **Y:** {:.2}\n\
            - **Z:** {:.2}\n\n\
            ## Additional Info\n\
            - **FPS:** {:.1}\n\
            - **Forward Vector:** ({:.3}, {:.3}, {:.3})\n\n\
            ---\n",
            timestamp,
            self.camera_pos.x, self.camera_pos.y, self.camera_pos.z,
            self.camera_yaw.to_degrees(), self.camera_pitch.to_degrees(),
            target.x, target.y, target.z,
            self.last_fps,
            look_dir.x, look_dir.y, look_dir.z
        );
        
        match File::create("camera_transform.md") {
            Ok(mut file) => {
                if let Err(e) = file.write_all(content.as_bytes()) {
                    log::error!("Failed to write camera transform: {}", e);
                } else {
                    println!("\n✅ Camera transform saved to camera_transform.md");
                    log::info!("Camera transform saved to camera_transform.md");
                }
            }
            Err(e) => {
                log::error!("Failed to create camera_transform.md: {}", e);
            }
        }
    }
    
    fn take_screenshot(&mut self) {
        // Create a texture to copy the framebuffer to
        let texture_desc = wgpu::TextureDescriptor {
            label: Some("Screenshot Texture"),
            size: wgpu::Extent3d {
                width: self.size.width,
                height: self.size.height,
                depth_or_array_layers: 1,
            },
            mip_level_count: 1,
            sample_count: 1,
            dimension: wgpu::TextureDimension::D2,
            format: self.config.format,
            usage: wgpu::TextureUsages::COPY_DST | wgpu::TextureUsages::COPY_SRC,
            view_formats: &[],
        };
        let screenshot_texture = self.device.create_texture(&texture_desc);
        
        // Create a buffer to read the texture data
        let bytes_per_pixel = 4;
        let unpadded_bytes_per_row = self.size.width * bytes_per_pixel;
        let align = wgpu::COPY_BYTES_PER_ROW_ALIGNMENT;
        let padded_bytes_per_row = (unpadded_bytes_per_row + align - 1) / align * align;
        let buffer_size = padded_bytes_per_row * self.size.height;
        
        let buffer = self.device.create_buffer(&wgpu::BufferDescriptor {
            label: Some("Screenshot Buffer"),
            size: buffer_size as u64,
            usage: wgpu::BufferUsages::COPY_DST | wgpu::BufferUsages::MAP_READ,
            mapped_at_creation: false,
        });
        
        // Get current frame
        if let Ok(output) = self.surface.get_current_texture() {
            let mut encoder = self.device.create_command_encoder(&wgpu::CommandEncoderDescriptor {
                label: Some("Screenshot Encoder"),
            });
            
            // Copy texture to buffer
            encoder.copy_texture_to_buffer(
                wgpu::ImageCopyTexture {
                    texture: &output.texture,
                    mip_level: 0,
                    origin: wgpu::Origin3d::ZERO,
                    aspect: wgpu::TextureAspect::All,
                },
                wgpu::ImageCopyBuffer {
                    buffer: &buffer,
                    layout: wgpu::ImageDataLayout {
                        offset: 0,
                        bytes_per_row: Some(padded_bytes_per_row),
                        rows_per_image: Some(self.size.height),
                    },
                },
                wgpu::Extent3d {
                    width: self.size.width,
                    height: self.size.height,
                    depth_or_array_layers: 1,
                },
            );
            
            self.queue.submit(std::iter::once(encoder.finish()));
            
            // Read buffer and save image
            let buffer_slice = buffer.slice(..);
            buffer_slice.map_async(wgpu::MapMode::Read, |_| {});
            self.device.poll(wgpu::Maintain::Wait);
            
            let data = buffer_slice.get_mapped_range();
            let mut img = ImageBuffer::<Rgba<u8>, Vec<u8>>::new(self.size.width, self.size.height);
            
            for y in 0..self.size.height {
                for x in 0..self.size.width {
                    let offset = (y * padded_bytes_per_row + x * bytes_per_pixel) as usize;
                    if offset + 3 < data.len() {
                        let pixel = Rgba([data[offset], data[offset + 1], data[offset + 2], data[offset + 3]]);
                        img.put_pixel(x, y, pixel);
                    }
                }
            }
            
            drop(data);
            buffer.unmap();
            
            // Save the image
            let timestamp = chrono::Local::now().format("%Y%m%d_%H%M%S");
            let filename = format!("screenshot_{}.png", timestamp);
            if let Err(e) = img.save(&filename) {
                log::error!("Failed to save screenshot: {}", e);
            } else {
                log::info!("Screenshot saved: {}", filename);
                log::info!("Screenshot dimensions: {}x{}", self.size.width, self.size.height);
            }
            
            output.present();
        }
    }
    
    fn input(&mut self, event: &WindowEvent, window: &Window) -> bool {
        match event {
            WindowEvent::KeyboardInput {
                event: keyboard_event,
                ..
            } => {
                let is_pressed = keyboard_event.state == ElementState::Pressed;
                let speed = if is_pressed { 1.0 } else { 0.0 };
                
                match keyboard_event.physical_key {
                    PhysicalKey::Code(KeyCode::KeyW) => {
                        self.camera_velocity.z = -speed;  // Move forward (negative z)
                        true
                    }
                    PhysicalKey::Code(KeyCode::KeyS) => {
                        self.camera_velocity.z = speed;   // Move backward (positive z)
                        true
                    }
                    PhysicalKey::Code(KeyCode::KeyA) => {
                        self.camera_velocity.x = -speed;
                        true
                    }
                    PhysicalKey::Code(KeyCode::KeyD) => {
                        self.camera_velocity.x = speed;
                        true
                    }
                    PhysicalKey::Code(KeyCode::Space) => {
                        self.camera_velocity.y = speed;
                        true
                    }
                    PhysicalKey::Code(KeyCode::ShiftLeft) => {
                        self.camera_velocity.y = -speed;
                        true
                    }
                    PhysicalKey::Code(KeyCode::F12) | PhysicalKey::Code(KeyCode::F2) if is_pressed => {
                        self.take_screenshot();
                        log::info!("Taking screenshot...");
                        println!("📸 Screenshot saved as screenshot.png");
                        true
                    }
                    PhysicalKey::Code(KeyCode::KeyP) if is_pressed => {
                        // Print camera info
                        let target = self.camera_pos + Vector3::new(
                            self.camera_yaw.cos() * self.camera_pitch.cos(),
                            self.camera_pitch.sin(),
                            self.camera_yaw.sin() * self.camera_pitch.cos(),
                        ) * 10.0;
                        log::info!("Camera: pos({:.1},{:.1},{:.1}) target({:.1},{:.1},{:.1}) yaw:{:.2} pitch:{:.2}",
                                  self.camera_pos.x, self.camera_pos.y, self.camera_pos.z,
                                  target.x, target.y, target.z,
                                  self.camera_yaw, self.camera_pitch);
                        true
                    }
                    PhysicalKey::Code(KeyCode::Enter) if is_pressed => {
                        self.save_camera_transform();
                        true
                    }
                    _ => false,
                }
            }
            // Toggle mouse capture with click
            WindowEvent::MouseInput { state: ElementState::Pressed, button: MouseButton::Left, .. } => {
                if !self.mouse_captured {
                    // Capture mouse for FPS controls
                    let _ = window.set_cursor_grab(winit::window::CursorGrabMode::Confined)
                        .or_else(|_| window.set_cursor_grab(winit::window::CursorGrabMode::Locked));
                    window.set_cursor_visible(false);
                    self.mouse_captured = true;
                    println!("🎮 Mouse captured - Press ESC to release");
                }
                true
            }
            // We'll use DeviceEvent::MouseMotion instead for proper FPS controls
            WindowEvent::CursorMoved { .. } => false,
            _ => false,
        }
    }
}

fn main() -> Result<()> {
    env_logger::init();
    
    let event_loop = EventLoop::new()?;
    let window = Arc::new(WindowBuilder::new()
        .with_title("Voxel Engine - Rust/WGPU")
        .build(&event_loop)?);
    
    let mut state = pollster::block_on(State::new(window.clone()))?;
    
    event_loop.run(move |event, control_flow| {
        match event {
            // Handle mouse motion events (for FPS camera control)
            Event::DeviceEvent { event: DeviceEvent::MouseMotion { delta }, .. } => {
                if state.mouse_captured {
                    // Accumulate mouse movement (just like index.html)
                    state.mouse_delta.0 += delta.0 as f32;
                    state.mouse_delta.1 += delta.1 as f32;
                }
            }
            Event::WindowEvent { ref event, window_id } if window_id == window.id() => {
                if !state.input(event, &window) {
                    match event {
                        WindowEvent::CloseRequested => {
                            control_flow.exit();
                        }
                        WindowEvent::KeyboardInput {
                            event: keyboard_event,
                            ..
                        } if keyboard_event.state == ElementState::Pressed && 
                             keyboard_event.physical_key == PhysicalKey::Code(KeyCode::Escape) => {
                            // Release mouse if captured, otherwise exit
                            if state.mouse_captured {
                                let _ = window.set_cursor_grab(winit::window::CursorGrabMode::None);
                                window.set_cursor_visible(true);
                                state.mouse_captured = false;
                                println!("🖱️ Mouse released - Click to capture again, or press ESC again to exit");
                            } else {
                                control_flow.exit();
                            }
                        }
                        WindowEvent::Resized(physical_size) => {
                            state.resize(*physical_size);
                        }
                        WindowEvent::ScaleFactorChanged { .. } => {
                            let new_size = window.inner_size();
                            state.resize(new_size);
                        }
                        WindowEvent::RedrawRequested => {
                            match state.render() {
                                Ok(_) => {}
                                Err(wgpu::SurfaceError::Lost) => state.resize(state.size),
                                Err(wgpu::SurfaceError::OutOfMemory) => control_flow.exit(),
                                Err(e) => eprintln!("Render error: {:?}", e),
                            }
                        }
                        _ => {}
                    }
                }
            }
            Event::AboutToWait => {
                // Update with delta time
                let now = Instant::now();
                let dt = (now - state.frame_start).as_secs_f32();
                state.frame_start = now;
                state.update(dt.min(0.1)); // Cap delta time to avoid huge jumps
                
                window.request_redraw();
            }
            _ => {}
        }
    })?;
    
    Ok(())
}
