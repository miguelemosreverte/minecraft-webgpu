// Voxel Engine Rendering Shader
// Ported from WebGPU JavaScript to native WGPU

struct Uniforms {
    camera_pos: vec4<f32>,
    camera_mat_col0: vec4<f32>,
    camera_mat_col1: vec4<f32>,
    camera_mat_col2: vec4<f32>,
    resolution: vec2<f32>,
    time: f32,
    render_mode: f32,  // 0=SDF, 1=Direct Voxel
    aa_mode: f32,
    chunk_grid_size: f32,
    lod_level: f32,    // 0=far, 0.5=medium, 1=near, 2=detail
    sdf_resolution: f32,  // Actual resolution of the current SDF texture
}

struct PerformanceStats {
    total_iterations: atomic<u32>,
    total_sdf_samples: atomic<u32>,
    total_normal_calcs: atomic<u32>,
    total_rays: atomic<u32>,
    frame_time_us: atomic<u32>,
    raymarch_time_us: atomic<u32>,
    texture_time_us: atomic<u32>,
    shading_time_us: atomic<u32>,
}

@group(0) @binding(0) var<uniform> uniforms: Uniforms;
@group(0) @binding(1) var sdf_data: texture_3d<f32>;
@group(0) @binding(2) var sdf_sampler: sampler;
@group(0) @binding(3) var voxel_data: texture_3d<u32>;

const WORLD_SIZE: i32 = 256;
const VOXEL_SIZE: f32 = 1.0;

// Box SDF sampling with nearest neighbor (sharp corners for Minecraft-like appearance)
fn sample_sdf_box(pos: vec3<f32>) -> f32 {
    // Normalize position to texture coordinates [0, 1]
    let world_size = vec3<f32>(f32(WORLD_SIZE)) * VOXEL_SIZE;
    let normalized_pos = pos / world_size;
    
    // Check bounds
    if (any(normalized_pos < vec3<f32>(0.0)) || any(normalized_pos > vec3<f32>(1.0))) {
        return 100.0;
    }
    
    // Use dynamic SDF resolution from uniforms
    let sdf_res = uniforms.sdf_resolution;
    
    // Convert to texture coordinates and use nearest neighbor
    let tex_coords = normalized_pos * vec3<f32>(sdf_res - 1.0);
    let coord = vec3<i32>(round(tex_coords));
    
    // Clamp to valid texture bounds
    let clamped_coord = clamp(coord, vec3<i32>(0), vec3<i32>(i32(sdf_res) - 1));
    
    // Sample with nearest neighbor (no interpolation for sharp corners)
    return textureLoad(sdf_data, clamped_coord, 0).r;
}

// Smooth SDF sampling with trilinear interpolation
fn sample_sdf_smooth(pos: vec3<f32>) -> f32 {
    // Normalize position to texture coordinates [0, 1]
    let world_size = vec3<f32>(f32(WORLD_SIZE)) * VOXEL_SIZE;
    let normalized_pos = pos / world_size;
    
    // Check bounds
    if (any(normalized_pos < vec3<f32>(0.0)) || any(normalized_pos > vec3<f32>(1.0))) {
        return 100.0;
    }
    
    // Use dynamic SDF resolution from uniforms
    let sdf_res = uniforms.sdf_resolution;
    
    // Convert to texture coordinates
    let tex_coords = normalized_pos * vec3<f32>(sdf_res - 1.0);
    let coord0 = vec3<i32>(floor(tex_coords));
    let coord1 = min(coord0 + vec3<i32>(1), vec3<i32>(i32(sdf_res) - 1));
    let frac = fract(tex_coords);
    
    // Sample 8 corners for trilinear interpolation
    let v000 = textureLoad(sdf_data, vec3<i32>(coord0.x, coord0.y, coord0.z), 0).r;
    let v001 = textureLoad(sdf_data, vec3<i32>(coord0.x, coord0.y, coord1.z), 0).r;
    let v010 = textureLoad(sdf_data, vec3<i32>(coord0.x, coord1.y, coord0.z), 0).r;
    let v011 = textureLoad(sdf_data, vec3<i32>(coord0.x, coord1.y, coord1.z), 0).r;
    let v100 = textureLoad(sdf_data, vec3<i32>(coord1.x, coord0.y, coord0.z), 0).r;
    let v101 = textureLoad(sdf_data, vec3<i32>(coord1.x, coord0.y, coord1.z), 0).r;
    let v110 = textureLoad(sdf_data, vec3<i32>(coord1.x, coord1.y, coord0.z), 0).r;
    let v111 = textureLoad(sdf_data, vec3<i32>(coord1.x, coord1.y, coord1.z), 0).r;
    
    // Trilinear interpolation
    let v00 = mix(v000, v100, frac.x);
    let v01 = mix(v001, v101, frac.x);
    let v10 = mix(v010, v110, frac.x);
    let v11 = mix(v011, v111, frac.x);
    let v0 = mix(v00, v10, frac.y);
    let v1 = mix(v01, v11, frac.y);
    
    return mix(v0, v1, frac.z);
}

// Main SDF sampling function that switches based on LOD level
fn sample_sdf(pos: vec3<f32>) -> f32 {
    // lod_level: 0=far (smooth), 1=near (sharp), 0.5=medium (blend)
    if (uniforms.lod_level >= 0.75) {
        // Near LOD: Use box SDF for sharp 90-degree corners
        return sample_sdf_box(pos);
    } else if (uniforms.lod_level <= 0.25) {
        // Far LOD: Use smooth interpolation for performance
        return sample_sdf_smooth(pos);
    } else {
        // Medium LOD: Blend between box and smooth
        let box_value = sample_sdf_box(pos);
        let smooth_value = sample_sdf_smooth(pos);
        let blend_factor = (uniforms.lod_level - 0.25) / 0.5; // Normalize to 0-1
        return mix(smooth_value, box_value, blend_factor);
    }
}

fn get_normal(p: vec3<f32>) -> vec3<f32> {
    // Use smaller epsilon for box SDF to get sharper normals
    let eps = select(0.01, 0.005, uniforms.lod_level >= 0.75);
    let h = vec2<f32>(eps, 0.0);
    
    return normalize(vec3<f32>(
        sample_sdf(p + h.xyy) - sample_sdf(p - h.xyy),
        sample_sdf(p + h.yxy) - sample_sdf(p - h.yxy),
        sample_sdf(p + h.yyx) - sample_sdf(p - h.yyx)
    ));
}

struct RayResult {
    t: f32,
    iterations: u32,
    sdf_samples: u32,
    normal_calcs: u32,
}

fn raymarch_sdf(ro: vec3<f32>, rd: vec3<f32>) -> RayResult {
    var result: RayResult;
    result.t = -1.0;
    result.iterations = 0u;
    result.sdf_samples = 0u;
    result.normal_calcs = 0u;
    
    var t = 0.01; // Start closer
    let max_dist = f32(WORLD_SIZE) * VOXEL_SIZE * 2.0;
    let max_iterations = 512u; // Balanced iteration count
    var last_sign = 1.0;
    
    for (var i = 0u; i < max_iterations; i++) {
        result.iterations++;
        
        let p = ro + rd * t;
        let d = sample_sdf(p);
        result.sdf_samples++;
        
        // Check for sign change (we crossed a surface)
        let current_sign = sign(d);
        if (i > 0u && current_sign != last_sign && abs(d) < 1.0) {
            // We crossed a surface, back up and refine with binary search
            var t_start = t - abs(d) * 2.0; // Back up by last distance
            var t_end = t;
            for (var j = 0u; j < 10u; j++) { // More iterations for precision
                let t_mid = (t_start + t_end) * 0.5;
                let p_mid = ro + rd * t_mid;
                let d_mid = sample_sdf(p_mid);
                result.sdf_samples++;
                if (sign(d_mid) == last_sign) {
                    t_start = t_mid;
                } else {
                    t_end = t_mid;
                }
            }
            result.t = (t_start + t_end) * 0.5;
            return result;
        }
        last_sign = current_sign;
        
        // Hit detection with adaptive threshold
        // For box SDF (near LOD), use tighter threshold for sharp edges
        let base_threshold = select(0.0005, 0.0001, uniforms.lod_level >= 0.75);
        let threshold = base_threshold + t * 0.000001;
        if (abs(d) < threshold) {
            result.t = t;
            return result;
        }
        
        // For box SDF (near LOD), use fixed small steps only when VERY close to surface
        // This prevents overshooting on sharp edges while maintaining performance
        var step_size: f32;
        if (uniforms.lod_level >= 0.75 && abs(d) < 0.05) {
            // Fixed small step for box SDF very near surfaces (tighter threshold)
            step_size = 0.025;  // Slightly larger step
        } else if (uniforms.lod_level >= 0.75 && abs(d) < 0.2) {
            // Gradual transition zone
            step_size = mix(0.025, abs(d) * 0.7, (abs(d) - 0.05) / 0.15);
        } else {
            // Adaptive step size for smooth SDF or when far from surface
            var step_mult = 0.9;  // More aggressive
            if (abs(d) < 0.5) {
                step_mult = 0.7;
            } else if (t > max_dist * 0.3) {
                step_mult = 1.8;  // Much more aggressive when far
            }
            step_size = max(abs(d) * step_mult, 0.002);
        }
        
        t = t + step_size;
        
        if (t > max_dist) {
            break;
        }
    }
    
    return result;
}

@vertex
fn vs_main(@builtin(vertex_index) vertex_index: u32) -> @builtin(position) vec4<f32> {
    var x: f32;
    var y: f32;
    
    // Generate fullscreen triangle
    if (vertex_index == 0u) {
        x = -1.0;
        y = 1.0;
    } else if (vertex_index == 1u || vertex_index == 3u) {
        x = 3.0;
        y = 1.0;
    } else {
        x = -1.0;
        y = -3.0;
    }
    
    return vec4<f32>(x, y, 0.0, 1.0);
}

@fragment
fn fs_main(@builtin(position) frag_coord: vec4<f32>) -> @location(0) vec4<f32> {
    let uv = frag_coord.xy / uniforms.resolution;
    let ro = uniforms.camera_pos.xyz;
    
    let camera_mat = mat3x3<f32>(
        uniforms.camera_mat_col0.xyz,
        uniforms.camera_mat_col1.xyz,
        uniforms.camera_mat_col2.xyz
    );
    
    let aspect = uniforms.resolution.x / uniforms.resolution.y;
    let screen_pos = vec2<f32>((uv.x - 0.5) * aspect, 0.5 - uv.y);
    let rd = camera_mat * normalize(vec3<f32>(screen_pos, -1.0));
    
    // Perform raymarch
    let result = raymarch_sdf(ro, rd);
    
    // Render with proper lighting
    if (result.t > 0.0) {
        let hit_pos = ro + rd * result.t;
        let normal = get_normal(hit_pos);
        
        // Simple lighting
        let light_dir = normalize(vec3<f32>(1.0, 2.0, 3.0));
        let ndl = max(dot(normal, light_dir), 0.0);
        let ambient = 0.3;
        let diffuse = 0.7;
        let light = ambient + diffuse * ndl;
        
        // Height-based coloring
        let height = hit_pos.y / (f32(WORLD_SIZE) * VOXEL_SIZE);
        let base_color = mix(
            vec3<f32>(0.2, 0.5, 0.1), // Green grass
            vec3<f32>(0.5, 0.4, 0.3), // Brown dirt
            saturate(height)
        );
        
        return vec4<f32>(base_color * light, 1.0);
    }
    
    // DEBUG: Visualize ground plane (from index.html)
    let debug_plane = false; // Disable debug plane for now
    let debug_y = 0.25; // Just above Y=0
    if (debug_plane && rd.y < 0.0) {
        // Ray intersects debug plane
        let t_plane = (debug_y - ro.y) / rd.y;
        let max_world_dist = f32(WORLD_SIZE) * VOXEL_SIZE * 2.0;
        if (t_plane > 0.0 && t_plane < max_world_dist) {
            let hit_point = ro + rd * t_plane;
            let world_size = f32(WORLD_SIZE) * VOXEL_SIZE;
            
            // Check if we're within world bounds
            if (hit_point.x >= 0.0 && hit_point.x < world_size && 
                hit_point.z >= 0.0 && hit_point.z < world_size) {
                // Show checkerboard pattern
                let checker = (i32(hit_point.x / VOXEL_SIZE) + i32(hit_point.z / VOXEL_SIZE)) % 2;
                var color: vec3<f32>;
                if (checker == 0) {
                    color = vec3<f32>(0.3, 0.3, 0.3); // Dark gray
                } else {
                    color = vec3<f32>(0.7, 0.7, 0.7); // Light gray
                }
                
                // Test SDF at this point
                let sdf_value = sample_sdf(vec3<f32>(hit_point.x, 0.25, hit_point.z));
                
                // Color based on SDF value
                if (sdf_value < -0.1) {
                    color = vec3<f32>(1.0, 0.0, 0.0); // Red = inside solid
                } else if (sdf_value < 0.01) {
                    color = vec3<f32>(0.0, 1.0, 0.0); // Green = very close to surface
                } else if (sdf_value < 0.5) {
                    color = vec3<f32>(0.0, 0.0, 1.0); // Blue = near surface
                }
                
                // Apply fog
                let fog_dist = length(hit_point - ro);
                let fog_factor = exp(-fog_dist * 0.01);
                color = mix(vec3<f32>(0.7, 0.8, 0.9), color, fog_factor);
                
                return vec4<f32>(color, 1.0);
            }
        }
    }
    
    // Sky color with better gradient
    let sky_t = saturate(rd.y);
    let sky_color = mix(
        vec3<f32>(0.7, 0.8, 0.9), // Horizon color
        vec3<f32>(0.3, 0.5, 0.8), // Sky blue
        sky_t
    );
    
    // Add sun
    let sun_dir = normalize(vec3<f32>(0.5, 0.6, 0.7));
    let sun_dot = max(dot(rd, sun_dir), 0.0);
    let sun = pow(sun_dot, 256.0) * vec3<f32>(1.0, 0.9, 0.7);
    
    return vec4<f32>(sky_color + sun, 1.0);
}