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
    feature_flags: f32,  // Bit-packed: 1=ambient occlusion, 2=soft shadows
    _padding0: f32,
    _padding1: f32,
    _padding2: f32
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

// Sample SDF for a single chunk at given offset
fn sample_sdf_chunk(pos: vec3<f32>, chunk_x: f32, chunk_z: f32, use_smooth: bool) -> f32 {
    // This chunk's position in world space
    let chunk_size = f32(WORLD_SIZE) * VOXEL_SIZE;
    let chunk_offset = vec3<f32>(chunk_x * chunk_size, 0.0, chunk_z * chunk_size);
    
    // Convert from world position to local chunk position
    let local_pos = pos - chunk_offset;
    
    // Check if this chunk is within our texture array bounds
    let grid_size = 5; // Must match ChunkTextureCache::grid_size
    let half_grid = grid_size / 2;
    let chunk_ix = i32(chunk_x);
    let chunk_iz = i32(chunk_z);
    
    // If chunk is outside our grid, return large distance
    if (chunk_ix < -half_grid || chunk_ix > half_grid || 
        chunk_iz < -half_grid || chunk_iz > half_grid) {
        return 100.0;
    }
    
    // Calculate chunk index in the texture array
    let chunk_index = (chunk_iz + half_grid) * grid_size + (chunk_ix + half_grid);
    
    // For positions outside chunk bounds, we need to handle them carefully
    // to avoid discontinuities at chunk boundaries
    let clamped_pos = clamp(local_pos, vec3<f32>(0.001), vec3<f32>(chunk_size - 0.001));
    
    // Calculate distance penalty for positions outside the chunk
    var boundary_penalty = 0.0;
    if (any(local_pos != clamped_pos)) {
        // Add a smooth penalty based on distance from chunk boundary
        let dist_outside = length(local_pos - clamped_pos);
        boundary_penalty = dist_outside * 0.1; // Gentle slope instead of hard cutoff
    }
    
    // Use clamped position for texture sampling
    let sampling_pos = clamped_pos;
    
    // Normalize to texture coordinates [0, 1]
    let normalized_pos = sampling_pos / chunk_size;
    
    // Use dynamic SDF resolution from uniforms
    let sdf_res = uniforms.sdf_resolution;
    
    // Convert to texture coordinates with chunk offset in Z
    let base_tex_coords = normalized_pos * vec3<f32>(sdf_res - 1.0);
    // Add chunk offset in the Z dimension (where chunks are stacked)
    let tex_coords = base_tex_coords + vec3<f32>(0.0, 0.0, f32(chunk_index) * sdf_res);
    
    if (use_smooth) {
        // Trilinear interpolation for smooth surfaces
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
        return mix(v0, v1, frac.z) + boundary_penalty;
    } else {
        // Nearest neighbor for sharp corners
        let coord = vec3<i32>(round(tex_coords));
        let clamped_coord = clamp(coord, vec3<i32>(0), vec3<i32>(i32(sdf_res) - 1));
        return textureLoad(sdf_data, clamped_coord, 0).r + boundary_penalty;
    }
}

// Box SDF sampling with nearest neighbor (sharp corners for Minecraft-like appearance)
fn sample_sdf_box(pos: vec3<f32>) -> f32 {
    let chunk_size = f32(WORLD_SIZE) * VOXEL_SIZE;
    let chunk_coord = floor(pos / chunk_size);
    let half_grid = i32(uniforms.chunk_grid_size) / 2;
    
    // Fast path for single chunk in center
    let local_in_chunk = pos - chunk_coord * chunk_size;
    if (all(local_in_chunk > vec3<f32>(8.0)) && all(local_in_chunk < vec3<f32>(chunk_size - 8.0))) {
        let cx = i32(chunk_coord.x);
        let cz = i32(chunk_coord.z);
        if (cx >= -half_grid && cx <= half_grid && cz >= -half_grid && cz <= half_grid) {
            return sample_sdf_chunk(pos, chunk_coord.x, chunk_coord.z, false);
        }
    }
    
    // Near boundaries - sample neighbors  
    var min_dist = 100.0;
    for (var dx = -1; dx <= 1; dx++) {
        for (var dz = -1; dz <= 1; dz++) {
            let cx = i32(chunk_coord.x) + dx;
            let cz = i32(chunk_coord.z) + dz;
            if (cx >= -half_grid && cx <= half_grid && cz >= -half_grid && cz <= half_grid) {
                let dist = sample_sdf_chunk(pos, f32(cx), f32(cz), false);
                min_dist = min(min_dist, dist);
            }
        }
    }
    return min_dist;
}

// Smooth SDF sampling with trilinear interpolation
fn sample_sdf_smooth(pos: vec3<f32>) -> f32 {
    let chunk_size = f32(WORLD_SIZE) * VOXEL_SIZE;
    let chunk_coord = floor(pos / chunk_size);
    let half_grid = i32(uniforms.chunk_grid_size) / 2;
    
    // Fast path for single chunk in center
    let local_in_chunk = pos - chunk_coord * chunk_size;
    if (all(local_in_chunk > vec3<f32>(8.0)) && all(local_in_chunk < vec3<f32>(chunk_size - 8.0))) {
        let cx = i32(chunk_coord.x);
        let cz = i32(chunk_coord.z);
        if (cx >= -half_grid && cx <= half_grid && cz >= -half_grid && cz <= half_grid) {
            return sample_sdf_chunk(pos, chunk_coord.x, chunk_coord.z, true);
        }
    }
    
    // Near boundaries - sample neighbors  
    var min_dist = 100.0;
    for (var dx = -1; dx <= 1; dx++) {
        for (var dz = -1; dz <= 1; dz++) {
            let cx = i32(chunk_coord.x) + dx;
            let cz = i32(chunk_coord.z) + dz;
            if (cx >= -half_grid && cx <= half_grid && cz >= -half_grid && cz <= half_grid) {
                let dist = sample_sdf_chunk(pos, f32(cx), f32(cz), true);
                min_dist = min(min_dist, dist);
            }
        }
    }
    return min_dist;
}

// Main SDF sampling function with continuous LOD blending
fn sample_sdf(pos: vec3<f32>) -> f32 {
    // Continuous LOD blending:
    // lod_level: 0.0 = pure smooth (far), 1.0 = pure box (near)
    // Smooth transition across entire range for seamless LOD changes
    
    let smooth_value = sample_sdf_smooth(pos);
    let box_value = sample_sdf_box(pos);
    
    // Use smoothstep for even smoother transitions
    let blend_factor = smoothstep(0.0, 1.0, uniforms.lod_level);
    
    return mix(smooth_value, box_value, blend_factor);
}

fn get_normal(p: vec3<f32>) -> vec3<f32> {
    // For box SDF (near LOD), use smooth sampling for normal calculation
    // to avoid discontinuities that break lighting
    let eps = 0.01;
    let h = vec2<f32>(eps, 0.0);
    
    // Always use smooth sampling for normals regardless of LOD
    // This ensures proper shading even with box SDF rendering
    return normalize(vec3<f32>(
        sample_sdf_smooth(p + h.xyy) - sample_sdf_smooth(p - h.xyy),
        sample_sdf_smooth(p + h.yxy) - sample_sdf_smooth(p - h.yxy),
        sample_sdf_smooth(p + h.yyx) - sample_sdf_smooth(p - h.yyx)
    ));
}

// Ambient occlusion using multiple SDF samples
fn calculate_ao(pos: vec3<f32>, normal: vec3<f32>) -> f32 {
    var ao = 0.0;
    let steps = 5;
    let step_size = 0.5;  // Larger step size for less aggressive AO
    
    for (var i = 1; i <= steps; i++) {
        let sample_dist = f32(i) * step_size;
        let sample_pos = pos + normal * sample_dist;
        let sdf_dist = sample_sdf(sample_pos);
        ao += saturate((sample_dist - sdf_dist) / sample_dist);
    }
    
    return 1.0 - saturate(ao * 0.05);  // Very subtle AO effect
}

// Soft shadows using ray marching toward light
fn calculate_soft_shadow(ro: vec3<f32>, rd: vec3<f32>, min_t: f32, max_t: f32) -> f32 {
    var shadow = 1.0;
    var t = min_t;
    let k = 16.0; // Higher = softer shadows (was 8.0)
    
    for (var i = 0u; i < 24u; i++) {  // Fewer iterations for performance
        let p = ro + rd * t;
        let d = sample_sdf(p);
        
        if (d < 0.001) {
            return 0.5; // In shadow but still quite bright
        }
        
        shadow = min(shadow, k * d / t);
        t += clamp(d, 0.05, 0.5);  // Larger steps for performance
        
        if (t > max_t) {
            break;
        }
    }
    
    return saturate(shadow);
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
        // Increase threshold with distance to handle precision issues
        let threshold = base_threshold + t * 0.00001;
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
                // Be more conservative at far distances to avoid precision issues
                step_mult = 1.4;  // Reduced from 1.8 to avoid overshooting
            }
            // Increase minimum step size at far distances to avoid precision issues
            let min_step = 0.002 + t * 0.00001;  // Gradually increase min step with distance
            step_size = max(abs(d) * step_mult, min_step);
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
        
        // Check feature flags
        let enable_ao = (i32(uniforms.feature_flags) & 1) != 0;
        let enable_shadows = (i32(uniforms.feature_flags) & 2) != 0;
        
        // Lighting setup
        let light_dir = normalize(vec3<f32>(1.0, 2.0, 3.0));
        let ndl = max(dot(normal, light_dir), 0.0);
        var ambient = 0.3;  // Original baseline value
        var diffuse = 0.7;  // Original baseline value
        
        // Calculate basic lighting (same as original)
        var light = ambient + diffuse * ndl;
        
        // Only modify lighting if features are enabled
        if (enable_ao) {
            let ao = calculate_ao(hit_pos, normal);
            // Very subtle AO effect
            light *= (0.9 + 0.1 * ao); // 90-100% of original light
        }
        
        if (enable_shadows && ndl > 0.0) {
            // Cast shadow ray from slightly above surface to avoid self-intersection
            let shadow_origin = hit_pos + normal * 0.01;
            let max_shadow_dist = f32(WORLD_SIZE) * VOXEL_SIZE;
            let shadow = calculate_soft_shadow(shadow_origin, light_dir, 0.1, max_shadow_dist);
            // Shadows only affect the diffuse component
            light = ambient + diffuse * ndl * shadow;
        }
        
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