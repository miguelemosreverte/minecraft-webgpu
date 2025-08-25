use anyhow::Result;
use bytemuck::{Pod, Zeroable};
use cgmath::{Point3, Vector3, InnerSpace};
use clap::{Parser, ValueEnum};
use std::sync::Arc;
use std::time::{Instant, Duration};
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
use rusqlite::{Connection, params};
use std::process::Command;

/// Command line arguments for the voxel engine
#[derive(Parser, Debug)]
#[command(author, version, about, long_about = None)]
struct Args {
    /// Run in benchmark mode with specific scenario
    #[arg(short, long)]
    benchmark: bool,
    
    /// Scenario to run (if in benchmark mode)
    #[arg(short, long, value_enum)]
    scenario: Option<Scenario>,
    
    /// Duration to run each scenario in seconds
    #[arg(short, long, default_value = "10")]
    duration: u64,
    
    /// Override render mode (0=normal, 1=debug, etc)
    #[arg(short, long)]
    render_mode: Option<f32>,
    
    /// Force specific LOD level
    #[arg(short, long, value_enum)]
    lod: Option<LODLevel>,
    
    /// Camera position override (x,y,z)
    #[arg(short, long, num_args = 3, value_delimiter = ',')]
    camera_pos: Option<Vec<f32>>,
    
    /// Camera rotation override (yaw,pitch) in degrees
    #[arg(short = 'r', long, num_args = 2, value_delimiter = ',')]
    camera_rot: Option<Vec<f32>>,
    
    /// Take screenshot after N frames
    #[arg(long)]
    screenshot_frame: Option<u64>,
    
    /// Output path for benchmark results
    #[arg(short, long, default_value = "perfmon.db")]
    output: String,
    
    /// Save screenshots as PNG files (in addition to database)
    #[arg(long)]
    save_screenshots: bool,
    
    /// Lock camera position and rotation during benchmark (for automated runs)
    #[arg(long)]
    lock_camera: bool,
    
    /// Feature flags (comma-separated, e.g., "ambient-occlusion,soft-shadows")
    #[arg(long, value_delimiter = ',')]
    features: Vec<String>,
    
    /// Render distance in chunks (must be odd: 3 for 3x3, 5 for 5x5, etc.)
    #[arg(long, default_value = "3")]
    render_distance: u32,
}

#[derive(Debug, Clone, Copy, ValueEnum)]
enum Scenario {
    /// Single chunk with near LOD
    ChunkNear,
    /// Single chunk with far LOD  
    ChunkFar,
    /// Sign distance field rendering
    SDF,
    /// Multiple chunks with mixed LODs
    MultiChunk,
    /// Stress test with maximum chunks
    StressTest,
}

#[derive(Debug, Clone, Copy, ValueEnum)]
enum LODLevel {
    /// High detail (near)
    Near,
    /// Medium detail
    Medium,
    /// Low detail (far)
    Far,
    /// Automatic based on distance
    Auto,
}

/// Benchmark results for a scenario
#[derive(Debug)]
struct BenchmarkResult {
    scenario: String,
    commit_hash: String,
    source_hash: String,
    timestamp: i64,
    avg_fps: f32,
    min_fps: f32,
    max_fps: f32,
    frame_time_ms: f32,
    total_frames: u64,
    camera_pos: [f32; 3],
    camera_rot: [f32; 2],
    screenshot_path: Option<String>,
    render_mode: f32,
    lod_level: String,
}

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
    lod_level: f32,  // 0=far, 1=near, 2=detail
    sdf_resolution: f32,  // Actual resolution of the current SDF texture
    feature_flags: f32,  // Bit flags: 1=AO, 2=soft shadows
    chunk_offset_x: f32,  // Current chunk X offset
    chunk_offset_z: f32,  // Current chunk Z offset
    _padding: f32,  // Padding to match shader alignment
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

// LOD system structures
struct LODTextures {
    near_sdf: wgpu::Texture,       // 256x256x256 - High detail for close-up
    far_sdf: wgpu::Texture,         // 64x64x64 - Low detail for distance
    detail_sdf: wgpu::Texture,      // 512x512x512 - Ultra-high for 90-degree corners
}

// Per-chunk texture cache
use std::collections::HashMap;
struct ChunkTextureCache {
    textures: HashMap<(i32, i32), wgpu::Texture>,
    texture_views: HashMap<(i32, i32), wgpu::TextureView>,
    bind_groups: HashMap<(i32, i32), wgpu::BindGroup>,
}

impl ChunkTextureCache {
    fn new() -> Self {
        Self {
            textures: HashMap::new(),
            texture_views: HashMap::new(),
            bind_groups: HashMap::new(),
        }
    }
    
    fn create_chunk_texture(&mut self, chunk_x: i32, chunk_z: i32, device: &wgpu::Device, queue: &wgpu::Queue) {
        let key = (chunk_x, chunk_z);
        
        if !self.textures.contains_key(&key) {
            // Create texture for this chunk
            let texture = device.create_texture(&wgpu::TextureDescriptor {
                label: Some(&format!("Chunk ({}, {}) SDF", chunk_x, chunk_z)),
                size: wgpu::Extent3d {
                    width: 256,
                    height: 256,
                    depth_or_array_layers: 256,
                },
                mip_level_count: 1,
                sample_count: 1,
                dimension: wgpu::TextureDimension::D3,
                format: wgpu::TextureFormat::R32Float,
                usage: wgpu::TextureUsages::TEXTURE_BINDING | wgpu::TextureUsages::COPY_DST | wgpu::TextureUsages::COPY_SRC,
                view_formats: &[],
            });
            
            // Generate SDF data for this chunk with world offset
            let world_offset_x = chunk_x as f32 * 256.0;
            let world_offset_z = chunk_z as f32 * 256.0;
            let sdf_data = Self::generate_chunk_sdf_data(world_offset_x, world_offset_z);
            
            // Upload to texture
            queue.write_texture(
                wgpu::ImageCopyTexture {
                    texture: &texture,
                    mip_level: 0,
                    origin: wgpu::Origin3d::ZERO,
                    aspect: wgpu::TextureAspect::All,
                },
                bytemuck::cast_slice(&sdf_data),
                wgpu::ImageDataLayout {
                    offset: 0,
                    bytes_per_row: Some(256 * std::mem::size_of::<f32>() as u32),
                    rows_per_image: Some(256),
                },
                wgpu::Extent3d {
                    width: 256,
                    height: 256,
                    depth_or_array_layers: 256,
                },
            );
            
            let view = texture.create_view(&wgpu::TextureViewDescriptor::default());
            
            self.textures.insert(key, texture);
            self.texture_views.insert(key, view);
        }
    }
    
    fn generate_chunk_sdf_data(world_offset_x: f32, world_offset_z: f32) -> Vec<f32> {
        // Use the EXACT same generation as the original, but with world offset
        let size = 256;
        let scale = 1.0; // 256/256 = 1.0
        let mut data = vec![100.0f32; size * size * size];
        
        for z in 0..size {
            for y in 0..size {
                for x in 0..size {
                    let idx = x + y * size + z * size * size;
                    
                    // Scale coordinates to world space WITH CHUNK OFFSET
                    let world_x = world_offset_x + (x as f32) * scale;
                    let world_y = (y as f32) * scale;
                    let world_z = world_offset_z + (z as f32) * scale;
                    
                    // Get terrain height at this position
                    let height = State::get_terrain_height(world_x, world_z);
                    let voxel_height = height.floor();
                    
                    // For Near LOD (256x256x256), use the standard SDF (not detail mode)
                    if world_y < voxel_height - 0.5 {
                        data[idx] = -0.5;
                    } else if world_y < voxel_height {
                        let dist = world_y - voxel_height;
                        data[idx] = dist;
                    } else if world_y < voxel_height + 0.01 {
                        data[idx] = 0.001;
                    } else {
                        let dist = world_y - voxel_height;
                        data[idx] = dist.min(5.0);
                    }
                }
            }
        }
        
        data
    }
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
    lod_textures: LODTextures,
    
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
    
    // Benchmark mode
    benchmark_mode: bool,
    benchmark_start: Option<Instant>,
    benchmark_frames: Vec<f32>,  // Frame times in ms
    benchmark_scenario: Option<Scenario>,
    benchmark_duration: Duration,
    screenshot_frame: Option<u64>,
    benchmark_screenshot: Option<Vec<u8>>,  // Store screenshot data for benchmark
    benchmark_screenshots: Vec<Vec<u8>>,  // Multiple screenshots for scenarios
    benchmark_camera_index: usize,  // Current camera position index
    
    // LOD control
    forced_lod: Option<LODLevel>,
    current_render_mode: f32,
    
    // CLI flags
    save_screenshots: bool,
    lock_camera: bool,
    
    // Feature flags
    enable_ambient_occlusion: bool,
    enable_soft_shadows: bool,
    
    // Chunk system
    chunk_cache: ChunkTextureCache,
    render_distance: u32,
    bind_group_layout: wgpu::BindGroupLayout,
}

impl State {
    fn get_scenario_camera_positions(&self) -> Vec<(Point3<f32>, f32, f32)> {
        // Return camera positions for multi-screenshot scenarios
        match self.benchmark_scenario {
            Some(Scenario::MultiChunk) | Some(Scenario::ChunkNear) | Some(Scenario::ChunkFar) => {
                vec![
                    // First position: original view
                    (Point3::new(31.1, 114.0, 99.1), 3.654, 1.166),
                    // Second position: lower angle showing more chunks
                    (Point3::new(78.6, 53.3, 91.6), 3.536, 0.398),
                ]
            },
            _ => {
                // Single camera position for other scenarios
                vec![(self.camera_pos, self.camera_yaw, self.camera_pitch)]
            }
        }
    }
    
    async fn new(window: Arc<Window>, args: &Args) -> Result<Self> {
        // Validate render distance is odd
        if args.render_distance % 2 == 0 {
            log::warn!("Render distance must be odd for proper centering. Using {} instead of {}", 
                      args.render_distance + 1, args.render_distance);
        }
        let render_distance = if args.render_distance % 2 == 0 { 
            args.render_distance + 1 
        } else { 
            args.render_distance 
        };
        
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
            chunk_grid_size: render_distance as f32,
            lod_level: 1.0, // Default to near LOD
            sdf_resolution: 256.0, // Default to main texture resolution
            feature_flags: 0.0, // No features enabled by default
            chunk_offset_x: 0.0,
            chunk_offset_z: 0.0,
            _padding: 0.0
        };
        
        let uniform_buffer = device.create_buffer_init(&wgpu::util::BufferInitDescriptor {
            label: Some("Uniform Buffer"),
            contents: bytemuck::cast_slice(&[uniforms]),
            usage: wgpu::BufferUsages::UNIFORM | wgpu::BufferUsages::COPY_DST,
        });
        
        // Helper to create SDF textures
        let create_sdf_texture = |device: &wgpu::Device, size: u32, label: &str| {
            device.create_texture(&wgpu::TextureDescriptor {
                label: Some(label),
                size: wgpu::Extent3d {
                    width: size,
                    height: size,
                    depth_or_array_layers: size,
                },
                mip_level_count: 1,
                sample_count: 1,
                dimension: wgpu::TextureDimension::D3,
                format: wgpu::TextureFormat::R32Float,
                usage: wgpu::TextureUsages::TEXTURE_BINDING | wgpu::TextureUsages::COPY_DST,
                view_formats: &[],
            })
        };
        
        // Create main SDF texture
        let sdf_texture = create_sdf_texture(&device, 256, "Main SDF Texture");
        
        // Create LOD textures
        let lod_textures = LODTextures {
            near_sdf: create_sdf_texture(&device, 256, "Near SDF Texture"),
            far_sdf: create_sdf_texture(&device, 64, "Far SDF Texture"),
            detail_sdf: create_sdf_texture(&device, 512, "Detail SDF Texture"),
        };
        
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
        // Initialize all SDF textures
        Self::initialize_sdf_data(&device, &queue, &sdf_texture);
        Self::initialize_lod_textures(&device, &queue, &lod_textures);
        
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
            lod_textures,
            camera_pos: if let Some(pos) = &args.camera_pos {
                Point3::new(pos[0], pos[1], pos[2])
            } else {
                Point3::new(31.1, 114.0, 99.1)
            },
            camera_yaw: if let Some(rot) = &args.camera_rot {
                rot[0].to_radians()
            } else {
                3.654 // 209.19 degrees in radians
            },
            camera_pitch: if let Some(rot) = &args.camera_rot {
                rot[1].to_radians()
            } else {
                1.166 // 66.81 degrees in radians (looking up steeply)
            },
            camera_velocity: Vector3::new(0.0, 0.0, 0.0),
            mouse_captured: false,
            mouse_delta: (0.0, 0.0),
            frame_start: Instant::now(),
            frame_count: 0,
            fps_timer: Instant::now(),
            last_fps: 0.0,
            screenshot_pending: false,
            benchmark_mode: args.benchmark,
            benchmark_start: None,
            benchmark_frames: Vec::new(),
            benchmark_scenario: args.scenario,
            benchmark_duration: Duration::from_secs(args.duration),
            screenshot_frame: args.screenshot_frame,
            benchmark_screenshot: None,
            benchmark_screenshots: Vec::new(),
            benchmark_camera_index: 0,
            forced_lod: args.lod,
            current_render_mode: args.render_mode.unwrap_or(0.0),
            save_screenshots: args.save_screenshots,
            lock_camera: args.lock_camera || args.camera_pos.is_some() || args.camera_rot.is_some(),
            enable_ambient_occlusion: args.features.iter().any(|f| f == "ambient-occlusion"),
            enable_soft_shadows: args.features.iter().any(|f| f == "soft-shadows"),
            chunk_cache: ChunkTextureCache::new(),
            render_distance,
            bind_group_layout,
        })
    }
    
    fn get_current_uniforms(&self) -> Uniforms {
        // Build camera matrix EXACTLY like in update()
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
        
        // Apply LOD-based settings
        let (render_mode, chunk_grid_size, lod_level) = match self.forced_lod {
            Some(LODLevel::Near) => (self.current_render_mode, 10.0, 1.0),
            Some(LODLevel::Medium) => (self.current_render_mode, 8.0, 0.5),
            Some(LODLevel::Far) => (self.current_render_mode, 16.0, 0.0),
            Some(LODLevel::Auto) | None => {
                let world_center = Point3::new(128.0, 64.0, 128.0);
                let to_center = world_center - self.camera_pos;
                let distance = (to_center.x * to_center.x + to_center.y * to_center.y + to_center.z * to_center.z).sqrt();
                
                const NEAR_THRESHOLD: f32 = 100.0;
                const FAR_THRESHOLD: f32 = 1000.0;
                
                let lod = if distance <= NEAR_THRESHOLD {
                    1.0
                } else if distance >= FAR_THRESHOLD {
                    0.0
                } else {
                    let t = (distance - NEAR_THRESHOLD) / (FAR_THRESHOLD - NEAR_THRESHOLD);
                    let t = t * t * (3.0 - 2.0 * t);
                    1.0 - t
                };
                
                let chunk_size = 12.0 - lod * 8.0;
                (self.current_render_mode, chunk_size, lod)
            }
        };
        
        let sdf_resolution = 256.0;
        
        let mut feature_flags = 0.0;
        if self.enable_ambient_occlusion {
            feature_flags += 1.0;
        }
        if self.enable_soft_shadows {
            feature_flags += 2.0;
        }
        
        Uniforms {
            camera_pos: [self.camera_pos.x, self.camera_pos.y, self.camera_pos.z, 0.0],
            camera_mat_col0: [right.x, right.y, right.z, 0.0],
            camera_mat_col1: [up.x, up.y, up.z, 0.0],
            camera_mat_col2: [forward.x, forward.y, forward.z, 0.0],
            resolution: [self.size.width as f32, self.size.height as f32],
            time: self.frame_start.elapsed().as_secs_f32(),
            render_mode,
            aa_mode: 0.0,
            chunk_grid_size,
            lod_level,
            sdf_resolution,
            feature_flags,
            chunk_offset_x: 0.0,
            chunk_offset_z: 0.0,
            _padding: 0.0,
        }
    }
    
    // Helper function to calculate terrain height at a given x,z position
    fn get_terrain_height(x: f32, z: f32) -> f32 {
        32.0 + // Base height
            8.0 * (x * 0.05).sin() * (z * 0.05).sin() +
            4.0 * (x * 0.1).sin() * (z * 0.1).cos() +
            2.0 * (x * 0.2 + z * 0.15).sin()
    }
    
    fn generate_sdf_at_resolution(size: usize, detail_level: &str) -> Vec<f32> {
        const VOXEL_SIZE: f32 = 1.0;
        let scale = 256.0 / size as f32; // Scale factor relative to world size
        
        let mut data = vec![100.0f32; size * size * size];
        
        log::info!("Generating {} SDF at {}x{}x{}...", detail_level, size, size, size);
        
        // Add padding to sample beyond chunk boundaries for continuity
        const PADDING: f32 = 16.0; // Sample 16 units beyond boundaries
        
        for z in 0..size {
            for y in 0..size {
                for x in 0..size {
                    let idx = x + y * size + z * size * size;
                    
                    // Scale coordinates to world space
                    let world_x = (x as f32) * scale;
                    let world_y = (y as f32) * scale;
                    let world_z = (z as f32) * scale;
                    
                    // Get terrain height at this position
                    // Use the actual world position for consistent terrain across chunks
                    let height = Self::get_terrain_height(world_x, world_z);
                    let voxel_height = height.floor();
                    
                    // For positions near chunk edges, blend with neighboring terrain
                    // This ensures continuity across chunk boundaries
                    let edge_distance = f32::min(
                        f32::min(world_x, 256.0 - world_x),
                        f32::min(world_z, 256.0 - world_z)
                    );
                    
                    // For detail LOD, use precise box SDF for sharp 90-degree corners
                    if detail_level == "detail" {
                        // Box SDF: distance to axis-aligned box
                        // Each voxel is a 1x1x1 box centered at (x.5, height.5, z.5)
                        let voxel_x = world_x.floor();
                        let voxel_z = world_z.floor();
                        
                        // Distance to the voxel column's box
                        let box_center_x = voxel_x + 0.5;
                        let box_center_y = voxel_height + 0.5;
                        let box_center_z = voxel_z + 0.5;
                        
                        // Compute box SDF
                        let dx = (world_x - box_center_x).abs() - 0.5;
                        let dy = (world_y - box_center_y).abs() - 0.5;
                        let dz = (world_z - box_center_z).abs() - 0.5;
                        
                        // Outside distance
                        let outside = (dx.max(0.0).powi(2) + dy.max(0.0).powi(2) + dz.max(0.0).powi(2)).sqrt();
                        // Inside distance
                        let inside = dx.max(dy).max(dz).min(0.0);
                        
                        // If we're at or below the terrain height, we have a solid voxel
                        if world_y <= voxel_height + 1.0 {
                            data[idx] = outside + inside;
                        } else {
                            // Above terrain
                            data[idx] = (world_y - voxel_height - 1.0).min(5.0);
                        }
                    } else {
                        // Standard SDF for near/far LODs
                        if world_y < voxel_height - 0.5 {
                            data[idx] = -0.5;
                        } else if world_y < voxel_height {
                            let dist = world_y - voxel_height;
                            data[idx] = dist;
                        } else if world_y < voxel_height + 0.01 {
                            data[idx] = 0.001;
                        } else {
                            let dist = world_y - voxel_height;
                            data[idx] = dist.min(5.0);
                        }
                    }
                }
            }
        }
        
        data
    }
    
    fn initialize_sdf_data(_device: &wgpu::Device, queue: &wgpu::Queue, texture: &wgpu::Texture) {
        // Generate main SDF at standard resolution
        let data = Self::generate_sdf_at_resolution(256, "main");
        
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
                bytes_per_row: Some((256 * std::mem::size_of::<f32>()) as u32),
                rows_per_image: Some(256),
            },
            wgpu::Extent3d {
                width: 256,
                height: 256,
                depth_or_array_layers: 256,
            },
        );
        
        log::info!("Initialized main SDF texture");
    }
    
    fn initialize_lod_textures(_device: &wgpu::Device, queue: &wgpu::Queue, lod_textures: &LODTextures) {
        // Generate SDF data at different resolutions
        let detail_data = Self::generate_sdf_at_resolution(512, "detail");
        let near_data = Self::generate_sdf_at_resolution(256, "near");
        let far_data = Self::generate_sdf_at_resolution(64, "far");
        
        // Helper closure to upload data to texture
        let mut upload_to_texture = |texture: &wgpu::Texture, data: &[f32], size: u32| {
            queue.write_texture(
                wgpu::ImageCopyTexture {
                    texture,
                    mip_level: 0,
                    origin: wgpu::Origin3d::ZERO,
                    aspect: wgpu::TextureAspect::All,
                },
                bytemuck::cast_slice(data),
                wgpu::ImageDataLayout {
                    offset: 0,
                    bytes_per_row: Some((size as usize * std::mem::size_of::<f32>()) as u32),
                    rows_per_image: Some(size),
                },
                wgpu::Extent3d {
                    width: size,
                    height: size,
                    depth_or_array_layers: size,
                },
            );
        };
        
        // Upload all LOD levels
        upload_to_texture(&lod_textures.detail_sdf, &detail_data, 512);
        upload_to_texture(&lod_textures.near_sdf, &near_data, 256);
        upload_to_texture(&lod_textures.far_sdf, &far_data, 64);
        
        log::info!("Initialized all LOD levels");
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
        // Apply mouse look (disabled when camera is locked)
        if !self.lock_camera {
            const LOOK_SPEED: f32 = 0.003;
            self.camera_yaw += self.mouse_delta.0 * LOOK_SPEED;
            self.camera_pitch += self.mouse_delta.1 * LOOK_SPEED;
            
            // Clamp pitch to prevent camera flipping
            self.camera_pitch = self.camera_pitch.clamp(-1.57 + 0.01, 1.57 - 0.01);
        }
        
        // Reset mouse delta after applying (crucial!)
        self.mouse_delta = (0.0, 0.0);
        // Take screenshot on frame 5
        if self.frame_count == 5 && !self.screenshot_pending {
            self.screenshot_pending = true;
            log::info!("Attempting to take screenshot...");
        }
        
        // Apply camera velocity (disabled when camera is locked)
        if !self.lock_camera && self.camera_velocity.magnitude() > 0.001 {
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
        
        // Apply LOD-based settings
        let (render_mode, chunk_grid_size, lod_level) = match self.forced_lod {
            Some(LODLevel::Near) => (self.current_render_mode, 10.0, 1.0),  // High detail chunks - increased from 4.0
            Some(LODLevel::Medium) => (self.current_render_mode, 8.0, 0.5), // Medium detail
            Some(LODLevel::Far) => (self.current_render_mode, 16.0, 0.0),  // Low detail chunks
            Some(LODLevel::Auto) | None => {
                // Auto LOD with smooth distance-based blending
                // Calculate distance to world center (where terrain is focused)
                let world_center = Point3::new(128.0, 64.0, 128.0);
                let to_center = world_center - self.camera_pos;
                let distance = (to_center.x * to_center.x + to_center.y * to_center.y + to_center.z * to_center.z).sqrt();
                
                // Smart LOD system: Fixed near camera, continuous far away
                // This prevents flickering when close to terrain
                const NEAR_THRESHOLD: f32 = 100.0;  // Within 100m: always near LOD
                const FAR_THRESHOLD: f32 = 1000.0;  // Beyond 1000m: always far LOD
                
                let lod = if distance <= NEAR_THRESHOLD {
                    // Close to camera: always use near LOD (no flickering)
                    1.0
                } else if distance >= FAR_THRESHOLD {
                    // Very far: always use far LOD
                    0.0
                } else {
                    // Middle distance (100m-1000m): smooth transition
                    // This only affects distant terrain where flickering isn't noticeable
                    let t = (distance - NEAR_THRESHOLD) / (FAR_THRESHOLD - NEAR_THRESHOLD);
                    // Apply smoothstep for nicer transition
                    let t = t * t * (3.0 - 2.0 * t);
                    1.0 - t
                };
                
                // Continuous chunk size adjustment based on LOD
                // Near (LOD=1.0): chunk_size = 4.0
                // Far (LOD=0.0): chunk_size = 12.0
                // Use inverse of LOD for chunk size (smaller chunks when closer)
                let chunk_size = 12.0 - lod * 8.0;
                
                (self.current_render_mode, chunk_size, lod)
            }
        };
        
        // Always use 256 since we're always using the main texture
        // TODO: Implement proper texture switching for different LODs
        let sdf_resolution = 256.0;
        
        // Pack feature flags into a single float
        let mut feature_flags = 0.0;
        if self.enable_ambient_occlusion {
            feature_flags += 1.0;
        }
        if self.enable_soft_shadows {
            feature_flags += 2.0;
        }
        
        let uniforms = Uniforms {
            camera_pos: [self.camera_pos.x, self.camera_pos.y, self.camera_pos.z, 0.0],
            camera_mat_col0: [right.x, right.y, right.z, 0.0],
            camera_mat_col1: [up.x, up.y, up.z, 0.0],
            camera_mat_col2: [forward.x, forward.y, forward.z, 0.0],
            resolution: [self.size.width as f32, self.size.height as f32],
            time: self.frame_start.elapsed().as_secs_f32(),
            render_mode,
            aa_mode: 0.0,
            chunk_grid_size,
            lod_level,
            sdf_resolution,
            feature_flags,
            chunk_offset_x: 0.0,  // Will be set per chunk during rendering
            chunk_offset_z: 0.0,  // Will be set per chunk during rendering
            _padding: 0.0,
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
        
        // Determine which chunks to render (NxN grid around camera)
        let chunk_size = 256.0;
        let camera_chunk_x = (self.camera_pos.x / chunk_size).floor() as i32;
        let camera_chunk_z = (self.camera_pos.z / chunk_size).floor() as i32;
        
        // Create textures for all visible chunks
        let mut chunks_to_render = Vec::new();
        let half_distance = (self.render_distance as i32) / 2;
        for dx in -half_distance..=half_distance {
            for dz in -half_distance..=half_distance {
                let chunk_x = camera_chunk_x + dx;
                let chunk_z = camera_chunk_z + dz;
                
                // Create chunk texture if it doesn't exist
                self.chunk_cache.create_chunk_texture(chunk_x, chunk_z, &self.device, &self.queue);
                chunks_to_render.push((chunk_x, chunk_z));
            }
        }
        
        // Debug output (only print occasionally to avoid spam)
        if self.frame_count % 60 == 0 {
            println!("Rendering {} chunks around camera chunk ({}, {})", 
                     chunks_to_render.len(), camera_chunk_x, camera_chunk_z);
        }
        
        // Create a combined 3D texture for all chunks
        let texture_size = self.render_distance * 256;
        let combined_texture = self.device.create_texture(&wgpu::TextureDescriptor {
            label: Some("Combined Chunks SDF"),
            size: wgpu::Extent3d {
                width: texture_size,
                height: 256,
                depth_or_array_layers: texture_size
            },
            mip_level_count: 1,
            sample_count: 1,
            dimension: wgpu::TextureDimension::D3,
            format: wgpu::TextureFormat::R32Float,
            usage: wgpu::TextureUsages::TEXTURE_BINDING | wgpu::TextureUsages::COPY_DST,
            view_formats: &[],
        });
        
        let mut encoder = self.device.create_command_encoder(&wgpu::CommandEncoderDescriptor {
            label: Some("Texture Copy Encoder"),
        });
        
        // Copy each chunk's texture into the combined texture at the correct offset
        for (chunk_x, chunk_z) in &chunks_to_render {
            let chunk_key = (*chunk_x, *chunk_z);
            if let Some(chunk_texture) = self.chunk_cache.textures.get(&chunk_key) {
                // Calculate position in the combined texture
                // Map chunk coordinates to texture space
                let half_distance = (self.render_distance as i32) / 2;
                let rel_x = (*chunk_x - camera_chunk_x + half_distance) as u32;
                let rel_z = (*chunk_z - camera_chunk_z + half_distance) as u32;
                
                encoder.copy_texture_to_texture(
                    wgpu::ImageCopyTexture {
                        texture: chunk_texture,
                        mip_level: 0,
                        origin: wgpu::Origin3d::ZERO,
                        aspect: wgpu::TextureAspect::All,
                    },
                    wgpu::ImageCopyTexture {
                        texture: &combined_texture,
                        mip_level: 0,
                        origin: wgpu::Origin3d {
                            x: rel_x * 256,
                            y: 0,
                            z: rel_z * 256,
                        },
                        aspect: wgpu::TextureAspect::All,
                    },
                    wgpu::Extent3d {
                        width: 256,
                        height: 256,
                        depth_or_array_layers: 256,
                    },
                );
            }
        }
        
        self.queue.submit(std::iter::once(encoder.finish()));
        
        // Create bind group with the combined texture
        let combined_texture_view = combined_texture.create_view(&wgpu::TextureViewDescriptor::default());
        let combined_bind_group = self.device.create_bind_group(&wgpu::BindGroupDescriptor {
            label: Some("Combined Chunks Bind Group"),
            layout: &self.bind_group_layout,
            entries: &[
                wgpu::BindGroupEntry {
                    binding: 0,
                    resource: self.uniform_buffer.as_entire_binding(),
                },
                wgpu::BindGroupEntry {
                    binding: 1,
                    resource: wgpu::BindingResource::TextureView(&combined_texture_view),
                },
                wgpu::BindGroupEntry {
                    binding: 2,
                    resource: wgpu::BindingResource::Sampler(&self.sdf_sampler),
                },
                wgpu::BindGroupEntry {
                    binding: 3,
                    resource: wgpu::BindingResource::TextureView(
                        &self.voxel_texture.create_view(&wgpu::TextureViewDescriptor::default())
                    ),
                },
            ],
        });
        
        // Update uniforms with the center chunk offset for the combined texture
        let uniforms = self.get_current_uniforms();
        let mut chunk_uniforms = uniforms;
        // The combined texture represents an NxN grid centered at camera chunk
        // So the "origin" of the combined texture is at (camera_chunk - half_distance) * 256
        let half_distance = (self.render_distance as i32) / 2;
        chunk_uniforms.chunk_offset_x = (camera_chunk_x - half_distance) as f32 * 256.0;
        chunk_uniforms.chunk_offset_z = (camera_chunk_z - half_distance) as f32 * 256.0;
        
        self.queue.write_buffer(
            &self.uniform_buffer,
            0,
            bytemuck::cast_slice(&[chunk_uniforms]),
        );
        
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
            render_pass.set_bind_group(0, &combined_bind_group, &[]);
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
        
        // Generate filename based on scenario
        let timestamp = chrono::Local::now().format("%Y%m%d_%H%M%S");
        let scenario_name = if self.benchmark_mode {
            match self.benchmark_scenario {
                Some(Scenario::ChunkNear) => "chunk_near",
                Some(Scenario::ChunkFar) => "chunk_far",
                Some(Scenario::SDF) => "sdf",
                Some(Scenario::MultiChunk) => "multi_chunk",
                Some(Scenario::StressTest) => "stress_test",
                None => "benchmark",
            }
        } else {
            "screenshot"
        };
        let filename = format!("{}_{}.png", scenario_name, timestamp);
        
        // Convert to PNG bytes for database storage
        if self.benchmark_mode {
            let mut png_bytes = Vec::new();
            if let Ok(_) = image::DynamicImage::ImageRgba8(img.clone()).write_to(
                &mut std::io::Cursor::new(&mut png_bytes), 
                image::ImageFormat::Png
            ) {
                self.benchmark_screenshot = Some(png_bytes);
                log::info!("Screenshot captured for benchmark (stored in database)");
            }
        }
        
        // Only save PNG file if explicitly requested
        if self.save_screenshots {
            if let Err(e) = img.save(&filename) {
                log::error!("Failed to save screenshot: {}", e);
            } else {
                log::info!("Screenshot saved to file: {} ({}x{})", filename, self.size.width, self.size.height);
            }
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
    
    fn take_screenshot(&mut self) -> Option<Vec<u8>> {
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
            format: self.config.format,
            usage: wgpu::TextureUsages::RENDER_ATTACHMENT | wgpu::TextureUsages::COPY_SRC,
            view_formats: &[],
        });
        
        let view = texture.create_view(&wgpu::TextureViewDescriptor::default());
        
        // Render to the offscreen texture
        let mut encoder = self.device.create_command_encoder(&wgpu::CommandEncoderDescriptor {
            label: Some("Screenshot Encoder"),
        });
        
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
        
        // Copy the rendered texture to buffer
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
        let scenario_name = match self.benchmark_scenario {
            Some(Scenario::ChunkNear) => "chunk_near",
            Some(Scenario::ChunkFar) => "chunk_far",
            Some(Scenario::SDF) => "sdf",
            Some(Scenario::MultiChunk) => "multi_chunk",
            Some(Scenario::StressTest) => "stress_test",
            None => "manual",
        };
        let filename = format!("screenshot_{}_{}.png", scenario_name, timestamp);
        
        // Convert to PNG bytes for database storage
        let mut png_bytes = Vec::new();
        if let Ok(_) = image::DynamicImage::ImageRgba8(img.clone()).write_to(
            &mut std::io::Cursor::new(&mut png_bytes), 
            image::ImageFormat::Png
        ) {
            // Only save to file if explicitly requested
            if self.save_screenshots {
                if let Err(e) = img.save(&filename) {
                    log::error!("Failed to save screenshot: {}", e);
                } else {
                    log::info!("Screenshot saved to file: {}", filename);
                    log::info!("Screenshot dimensions: {}x{}", self.size.width, self.size.height);
                    log::info!("Camera position: ({:.1}, {:.1}, {:.1})", 
                              self.camera_pos.x, self.camera_pos.y, self.camera_pos.z);
                    log::info!("Camera rotation: (yaw: {:.2}°, pitch: {:.2}°)",
                              self.camera_yaw.to_degrees(), self.camera_pitch.to_degrees());
                }
            }
            
            // Store screenshot data for benchmark (always stored in database)
            if self.benchmark_mode {
                self.benchmark_screenshot = Some(png_bytes.clone());
                log::info!("Screenshot captured for benchmark (stored in database)");
            }
            
            return Some(png_bytes);
        }
        
        None
    }
    
    fn save_screenshot_to_db(&self, filename: &str, png_data: &[u8]) {
        if let Ok(conn) = Connection::open("perfmon.db") {
            let _ = conn.execute(
                "UPDATE benchmark_results SET screenshot_path = ?1, screenshot_data = ?2 
                 WHERE id = (SELECT MAX(id) FROM benchmark_results)",
                params![filename, png_data],
            );
            log::info!("Screenshot metadata saved to database");
        }
    }
    
    fn input(&mut self, event: &WindowEvent, window: &Window) -> bool {
        match event {
            WindowEvent::KeyboardInput {
                event: keyboard_event,
                ..
            } => {
                let is_pressed = keyboard_event.state == ElementState::Pressed;
                
                // Handle movement keys (disabled when camera is locked)
                if !self.lock_camera {
                    let speed = if is_pressed { 1.0 } else { 0.0 };
                    
                    match keyboard_event.physical_key {
                        PhysicalKey::Code(KeyCode::KeyW) => {
                            self.camera_velocity.z = -speed;  // Move forward (negative z)
                            return true;
                        }
                        PhysicalKey::Code(KeyCode::KeyS) => {
                            self.camera_velocity.z = speed;   // Move backward (positive z)
                            return true;
                        }
                        PhysicalKey::Code(KeyCode::KeyA) => {
                            self.camera_velocity.x = -speed;
                            return true;
                        }
                        PhysicalKey::Code(KeyCode::KeyD) => {
                            self.camera_velocity.x = speed;
                            return true;
                        }
                        PhysicalKey::Code(KeyCode::Space) => {
                            self.camera_velocity.y = speed;
                            return true;
                        }
                        PhysicalKey::Code(KeyCode::ShiftLeft) => {
                            self.camera_velocity.y = -speed;
                            return true;
                        }
                        _ => {}
                    }
                }
                
                // Handle other keys (always enabled)
                match keyboard_event.physical_key {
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
                    PhysicalKey::Code(KeyCode::KeyL) if is_pressed => {
                        // Cycle through LOD modes: Auto -> Near -> Far -> Auto
                        self.forced_lod = match self.forced_lod {
                            Some(LODLevel::Near) => Some(LODLevel::Far),
                            Some(LODLevel::Far) => None,  // Back to auto
                            None => Some(LODLevel::Near),
                            _ => None,  // Medium not used in cycle
                        };
                        
                        let mode_str = match self.forced_lod {
                            Some(LODLevel::Near) => "Near (sharp corners)",
                            Some(LODLevel::Far) => "Far (smooth corners)",
                            None => "Auto (distance-based)",
                            _ => "Unknown",
                        };
                        log::info!("LOD Mode: {}", mode_str);
                        println!("═══════════════════════════════════════════════════════════════");
                        println!("🎮 LOD Mode: {}", mode_str);
                        println!("   Press L to cycle through modes");
                        println!("═══════════════════════════════════════════════════════════════");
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
    
    fn start_benchmark(&mut self) {
        if self.benchmark_mode {
            self.benchmark_start = Some(Instant::now());
            self.benchmark_frames.clear();
            log::info!("Starting benchmark for scenario: {:?}", self.benchmark_scenario);
        }
    }
    
    fn update_benchmark(&mut self) -> bool {
        if !self.benchmark_mode {
            return true; // Continue running
        }
        
        let frame_time = self.frame_start.elapsed().as_secs_f32() * 1000.0; // ms
        self.benchmark_frames.push(frame_time);
        
        if let Some(start) = self.benchmark_start {
            let elapsed = start.elapsed();
            let camera_positions = self.get_scenario_camera_positions();
            
            // Check if we need to switch camera position for multi-screenshot scenarios
            if camera_positions.len() > 1 && self.benchmark_duration.as_secs() > 0 {
                // Divide benchmark duration equally among camera positions
                let duration_per_camera = self.benchmark_duration / camera_positions.len() as u32;
                let current_camera_index = if duration_per_camera.as_secs() > 0 {
                    (elapsed.as_secs() / duration_per_camera.as_secs()) as usize
                } else {
                    // For very short durations, use milliseconds
                    (elapsed.as_millis() as usize * camera_positions.len()) / self.benchmark_duration.as_millis() as usize
                };
                
                // Switch camera if needed
                if current_camera_index != self.benchmark_camera_index && current_camera_index < camera_positions.len() {
                    // Take screenshot before switching
                    if let Some(screenshot_data) = self.take_screenshot() {
                        self.benchmark_screenshots.push(screenshot_data);
                        log::info!("Captured screenshot {} for benchmark", self.benchmark_camera_index + 1);
                    }
                    
                    // Switch to new camera position
                    self.benchmark_camera_index = current_camera_index;
                    let (pos, yaw, pitch) = camera_positions[current_camera_index];
                    self.camera_pos = pos;
                    self.camera_yaw = yaw;
                    self.camera_pitch = pitch;
                    log::info!("Switched to camera position {} for benchmark", current_camera_index + 1);
                }
            }
            
            if elapsed >= self.benchmark_duration {
                // Take final screenshot before ending
                if let Some(screenshot_data) = self.take_screenshot() {
                    self.benchmark_screenshots.push(screenshot_data);
                    log::info!("Captured final screenshot for benchmark");
                }
                
                // Benchmark complete
                self.save_benchmark_results();
                return false; // Stop running
            }
        }
        
        // Take screenshot if requested (legacy single screenshot mode)
        if let Some(frame) = self.screenshot_frame {
            if self.frame_count == frame && self.benchmark_screenshots.is_empty() {
                self.screenshot_pending = true;
            }
        }
        
        true // Continue running
    }
    
    fn save_benchmark_results(&self) {
        if self.benchmark_frames.is_empty() {
            log::warn!("No benchmark data to save");
            return;
        }
        
        let avg_frame_time = self.benchmark_frames.iter().sum::<f32>() / self.benchmark_frames.len() as f32;
        let avg_fps = 1000.0 / avg_frame_time;
        let max_frame_time = self.benchmark_frames.iter().fold(0.0f32, |a, &b| a.max(b));
        let min_frame_time = self.benchmark_frames.iter().fold(f32::INFINITY, |a, &b| a.min(b));
        let min_fps = 1000.0 / max_frame_time;  // Min FPS comes from max frame time
        let max_fps = 1000.0 / min_frame_time;  // Max FPS comes from min frame time
        
        let scenario_name = match self.benchmark_scenario {
            Some(Scenario::ChunkNear) => "chunk-near",
            Some(Scenario::ChunkFar) => "chunk-far",
            Some(Scenario::SDF) => "sdf",
            Some(Scenario::MultiChunk) => "multi-chunk",
            Some(Scenario::StressTest) => "stress-test",
            None => "unknown",
        };
        
        let lod_name = match self.forced_lod {
            Some(LODLevel::Near) => "near",
            Some(LODLevel::Medium) => "medium",
            Some(LODLevel::Far) => "far",
            Some(LODLevel::Auto) => "auto",
            None => "default",
        };
        
        // Get git commit hash
        let commit_hash = Command::new("git")
            .args(&["rev-parse", "HEAD"])
            .output()
            .ok()
            .and_then(|output| String::from_utf8(output.stdout).ok())
            .unwrap_or_else(|| "unknown".to_string())
            .trim()
            .to_string();
        
        // Get source code hash (hash of src/ and Cargo.toml)
        let source_hash = Command::new("sh")
            .args(&["-c", "git ls-tree -r HEAD -- src/ Cargo.toml | sort | git hash-object --stdin"])
            .output()
            .ok()
            .and_then(|output| String::from_utf8(output.stdout).ok())
            .unwrap_or_else(|| "unknown".to_string())
            .trim()
            .to_string();
        
        let result = BenchmarkResult {
            scenario: scenario_name.to_string(),
            commit_hash,
            source_hash,
            timestamp: chrono::Utc::now().timestamp(),
            avg_fps,
            min_fps,
            max_fps,
            frame_time_ms: avg_frame_time,
            total_frames: self.benchmark_frames.len() as u64,
            camera_pos: [self.camera_pos.x, self.camera_pos.y, self.camera_pos.z],
            camera_rot: [self.camera_yaw.to_degrees(), self.camera_pitch.to_degrees()],
            screenshot_path: None, // Will be updated if screenshot taken
            render_mode: self.current_render_mode,
            lod_level: lod_name.to_string(),
        };
        
        self.save_to_database(&result);
        
        println!("\n📊 Benchmark Results for {}:", scenario_name);
        println!("  Average FPS: {:.1}", avg_fps);
        println!("  Min FPS: {:.1}", min_fps);
        println!("  Max FPS: {:.1}", max_fps);
        println!("  Average Frame Time: {:.2}ms", avg_frame_time);
        println!("  Total Frames: {}", self.benchmark_frames.len());
    }
    
    fn save_to_database(&self, result: &BenchmarkResult) {
        let conn = match Connection::open("perfmon.db") {
            Ok(c) => c,
            Err(e) => {
                log::error!("Failed to open database: {}", e);
                return;
            }
        };
        
        // Create table if it doesn't exist
        let create_table = r#"
            CREATE TABLE IF NOT EXISTS benchmark_results (
                id INTEGER PRIMARY KEY AUTOINCREMENT,
                scenario TEXT NOT NULL,
                commit_hash TEXT NOT NULL,
                timestamp INTEGER NOT NULL,
                avg_fps REAL NOT NULL,
                min_fps REAL NOT NULL,
                max_fps REAL NOT NULL,
                frame_time_ms REAL NOT NULL,
                total_frames INTEGER NOT NULL,
                camera_pos_x REAL NOT NULL,
                camera_pos_y REAL NOT NULL,
                camera_pos_z REAL NOT NULL,
                camera_yaw REAL NOT NULL,
                camera_pitch REAL NOT NULL,
                screenshot_path TEXT,
                screenshot_data BLOB,
                render_mode REAL NOT NULL,
                lod_level TEXT NOT NULL
            )
        "#;
        
        if let Err(e) = conn.execute(create_table, []) {
            log::error!("Failed to create table: {}", e);
            return;
        }
        
        // Convert frame times to FPS values for time series (sample every 10 frames for reasonable size)
        let sample_rate = 10; // Sample every 10th frame
        let fps_time_series: Vec<f32> = self.benchmark_frames.iter()
            .step_by(sample_rate)
            .map(|frame_time| if *frame_time > 0.0 { 1000.0 / frame_time } else { 0.0 })
            .collect();
        let fps_json = serde_json::to_string(&fps_time_series).unwrap_or_else(|_| "[]".to_string());
        
        // Insert benchmark result
        let insert = r#"
            INSERT INTO benchmark_results (
                scenario, commit_hash, source_hash, timestamp, avg_fps, min_fps, max_fps,
                frame_time_ms, total_frames, camera_pos_x, camera_pos_y, camera_pos_z,
                camera_yaw, camera_pitch, screenshot_path, screenshot_data, render_mode, lod_level, fps_time_series
            ) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10, ?11, ?12, ?13, ?14, ?15, ?16, ?17, ?18, ?19)
        "#;
        
        if let Err(e) = conn.execute(
            insert,
            params![
                result.scenario,
                result.commit_hash,
                result.source_hash,
                result.timestamp,
                result.avg_fps,
                result.min_fps,
                result.max_fps,
                result.frame_time_ms,
                result.total_frames,
                result.camera_pos[0],
                result.camera_pos[1],
                result.camera_pos[2],
                result.camera_rot[0],
                result.camera_rot[1],
                result.screenshot_path,
                // For multi-screenshot scenarios, save the first screenshot in the main field
                if !self.benchmark_screenshots.is_empty() {
                    Some(self.benchmark_screenshots[0].as_slice())
                } else {
                    self.benchmark_screenshot.as_ref().map(|v| v.as_slice())
                },
                result.render_mode,
                result.lod_level,
                fps_json
            ],
        ) {
            log::error!("Failed to insert benchmark result: {}", e);
        } else {
            log::info!("Benchmark results saved to database");
            
            // Save additional screenshots if we have multiple
            if self.benchmark_screenshots.len() > 1 {
                // Create additional screenshots table if needed
                let create_screenshots_table = r#"
                    CREATE TABLE IF NOT EXISTS benchmark_screenshots (
                        id INTEGER PRIMARY KEY AUTOINCREMENT,
                        benchmark_id INTEGER NOT NULL,
                        screenshot_index INTEGER NOT NULL,
                        screenshot_data BLOB NOT NULL,
                        camera_pos_x REAL NOT NULL,
                        camera_pos_y REAL NOT NULL,
                        camera_pos_z REAL NOT NULL,
                        camera_yaw REAL NOT NULL,
                        camera_pitch REAL NOT NULL,
                        FOREIGN KEY(benchmark_id) REFERENCES benchmark_results(id)
                    )
                "#;
                
                if let Err(e) = conn.execute(create_screenshots_table, []) {
                    log::error!("Failed to create screenshots table: {}", e);
                }
                
                // Get the ID of the benchmark we just inserted
                let benchmark_id = conn.last_insert_rowid();
                
                // Save all screenshots
                let camera_positions = self.get_scenario_camera_positions();
                for (i, screenshot_data) in self.benchmark_screenshots.iter().enumerate() {
                    let (pos, yaw, pitch) = if i < camera_positions.len() {
                        camera_positions[i]
                    } else {
                        (self.camera_pos, self.camera_yaw, self.camera_pitch)
                    };
                    
                    let insert_screenshot = r#"
                        INSERT INTO benchmark_screenshots (
                            benchmark_id, screenshot_index, screenshot_data,
                            camera_pos_x, camera_pos_y, camera_pos_z,
                            camera_yaw, camera_pitch
                        ) VALUES (?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8)
                    "#;
                    
                    if let Err(e) = conn.execute(
                        insert_screenshot,
                        params![
                            benchmark_id,
                            i as i32,
                            screenshot_data.as_slice(),
                            pos.x,
                            pos.y,
                            pos.z,
                            yaw.to_degrees(),
                            pitch.to_degrees()
                        ],
                    ) {
                        log::error!("Failed to save screenshot {}: {}", i + 1, e);
                    } else {
                        log::info!("Saved screenshot {} of {}", i + 1, self.benchmark_screenshots.len());
                    }
                }
            }
            
            // Automatically generate dashboard after saving results
            log::info!("Generating dashboard...");
            match std::process::Command::new("./benchmark")
                .arg("-generate")
                .output() 
            {
                Ok(output) => {
                    if output.status.success() {
                        log::info!("Dashboard generated successfully at index.html");
                    } else {
                        log::error!("Dashboard generation failed: {}", 
                                  String::from_utf8_lossy(&output.stderr));
                    }
                }
                Err(e) => {
                    log::error!("Failed to run dashboard generator: {}", e);
                }
            }
        }
    }
    
    fn apply_scenario_settings(&mut self, scenario: Scenario) {
        match scenario {
            Scenario::ChunkNear => {
                self.forced_lod = Some(LODLevel::Near);
                self.current_render_mode = 0.0;
                if !self.lock_camera {
                    self.camera_pos = Point3::new(31.1, 114.0, 99.1);
                    self.camera_yaw = 3.355; // ~192.2 degrees in radians
                    self.camera_pitch = 0.991; // ~56.8 degrees in radians
                }
            }
            Scenario::ChunkFar => {
                self.forced_lod = Some(LODLevel::Far);
                self.current_render_mode = 0.0;
                if !self.lock_camera {
                    self.camera_pos = Point3::new(31.1, 114.0, 99.1); // Same position as near
                    self.camera_yaw = 3.355; // ~192.2 degrees in radians
                    self.camera_pitch = 0.991; // ~56.8 degrees in radians
                }
            }
            Scenario::SDF => {
                self.forced_lod = None;
                self.current_render_mode = 1.0; // SDF mode
                if !self.lock_camera {
                    self.camera_pos = Point3::new(31.1, 114.0, 99.1);
                    self.camera_yaw = 3.355; // Same as chunk scenarios
                    self.camera_pitch = 0.991; // Same as chunk scenarios
                }
            }
            Scenario::MultiChunk => {
                self.forced_lod = Some(LODLevel::Auto);
                self.current_render_mode = 0.0;
                // Only set default camera if not overridden by command line
                if !self.lock_camera {
                    self.camera_pos = Point3::new(64.0, 80.0, 64.0);
                    self.camera_yaw = 0.0;
                    self.camera_pitch = -0.4;
                }
            }
            Scenario::StressTest => {
                self.forced_lod = Some(LODLevel::Auto);
                self.current_render_mode = 0.0;
                if !self.lock_camera {
                    self.camera_pos = Point3::new(256.0, 192.0, 256.0);
                    self.camera_yaw = 0.785;
                    self.camera_pitch = -0.785;
                }
            }
        }
    }
}

fn main() -> Result<()> {
    env_logger::init();
    
    // Parse command line arguments
    let args = Args::parse();
    
    let event_loop = EventLoop::new()?;
    let window = Arc::new(WindowBuilder::new()
        .with_title("Voxel Engine - Rust/WGPU")
        .build(&event_loop)?);
    
    let mut state = pollster::block_on(State::new(window.clone(), &args))?;
    
    // Apply scenario settings if in benchmark mode
    if args.benchmark {
        if let Some(scenario) = args.scenario {
            state.apply_scenario_settings(scenario);
            state.start_benchmark();
        } else {
            eprintln!("Error: --benchmark requires --scenario to be specified");
            return Err(anyhow::anyhow!("Missing scenario for benchmark mode"));
        }
    }
    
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
                                Ok(_) => {
                                    // Check benchmark status
                                    if !state.update_benchmark() {
                                        control_flow.exit(); // Exit when benchmark completes
                                    }
                                }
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
