# Optimization Attempt: Hierarchical SDF with Adaptive LOD

## Current Status (Master Branch)

**Starting Commit**: `bf2ed7b` - Fix GPU terrain generation with unique terrain per chunk  
**Date**: December 21, 2024  
**Current Performance**: 
- SDF Mode: 15-20 FPS (single chunk), 11-15 FPS (5x5 chunks)
- Direct Voxel Mode: 100+ FPS

## Identified Bottleneck

### Primary Issue: Excessive Texture Sampling in SDF Mode

**Current Implementation**:
- Each SDF sample performs trilinear interpolation with 8 texture reads
- Raymarching performs 200+ steps per pixel
- At 1920x1080 resolution: ~2 million pixels
- **Total**: ~3.2 billion texture reads per frame (8 × 200 × 2M)

### Evidence:
1. Performance dropped 50% (120→60 FPS) when trilinear interpolation was added
2. Each quality improvement that added texture reads further reduced FPS
3. Direct Voxel mode (fewer texture reads) maintains 100+ FPS

## Proposed Solution

### Hierarchical Distance Field Optimization

Instead of sampling the full-resolution SDF at every step, we'll implement a multi-resolution approach:

1. **Create mipmap levels for SDF texture**
   - Level 0: Full resolution (256x256x256)
   - Level 1: Half resolution (128x128x128)
   - Level 2: Quarter resolution (64x64x64)

2. **Adaptive sampling based on distance**
   - Far from surface: Use lower resolution (fewer texture reads)
   - Near surface: Use full resolution for accuracy
   - The SDF value itself tells us how far we are from surface

3. **Implementation strategy**:
   ```wgsl
   fn sampleSDFAdaptive(pos: vec3<f32>) -> f32 {
       // First, sample low-res to get approximate distance
       let coarseDistance = sampleSDFMipmap(pos, 2); // 64x64x64
       
       if (abs(coarseDistance) > 5.0) {
           // Far from surface - coarse sample is sufficient
           return coarseDistance;
       } else if (abs(coarseDistance) > 2.0) {
           // Medium distance - use medium resolution
           return sampleSDFMipmap(pos, 1); // 128x128x128
       } else {
           // Close to surface - need full resolution
           return sampleSDFMipmap(pos, 0); // 256x256x256
       }
   }
   ```

### Expected Benefits

1. **Texture read reduction**:
   - Far from surface: 8× fewer reads (sampling 64³ instead of 256³)
   - Most raymarch steps are far from surface
   - Estimated 60-70% reduction in texture reads overall

2. **Cache efficiency**:
   - Smaller textures fit better in GPU cache
   - Better memory access patterns

3. **Maintained quality**:
   - Full resolution where it matters (near surfaces)
   - Imperceptible quality loss in empty space

## Implementation Plan

### Phase 1: Mipmap Generation
1. Generate SDF mipmaps in compute shader after main SDF calculation
2. Store in separate texture views or array layers

### Phase 2: Adaptive Sampling
1. Modify `sampleSDFChunk` to support mip level parameter
2. Implement `sampleSDFAdaptive` with distance-based level selection
3. Update raymarching to use adaptive sampling

### Phase 3: Fine-tuning
1. Adjust distance thresholds for level transitions
2. Optimize mipmap generation (could use max instead of average for SDF)
3. Test quality vs performance tradeoffs

## Implementation Results

### Performance Outcome
- **Baseline (master branch)**: 15-20 FPS (single chunk), 11-15 FPS (5x5 chunks)
- **After optimization**: **15-20 FPS (single chunk), 11 FPS (multiple chunks)**
- **Improvement**: **None - 0% performance gain**

### What Was Actually Implemented

1. **Adaptive LOD System in Shader**:
   - LOD 0 (< 5 units from surface): Full trilinear interpolation (8 texture reads)
   - LOD 1 (5-10 units): Bilinear interpolation (4 texture reads)
   - LOD 2 (> 10 units): Nearest neighbor (1 texture read)

2. **Technical Challenges Encountered**:
   - WebGPU doesn't support filtering on `r32float` textures
   - Had to implement manual LOD simulation instead of hardware mipmaps
   - Format compatibility issues between compute and sampling

### Why It Didn't Work

1. **Incorrect Assumption**: We assumed most raymarch steps are far from surfaces, but in practice most steps appear to be within the 5-unit threshold where we still use full quality.

2. **Wrong Bottleneck**: Texture bandwidth doesn't appear to be the limiting factor. The GPU can handle the texture reads fine.

3. **Conservative Thresholds**: The LOD transitions at 5 and 10 units might be too conservative for meaningful performance gains.

## Lessons Learned

- **Profiling is essential**: We optimized based on assumptions rather than measured bottlenecks
- **Texture sampling is not the primary bottleneck** for this engine at current resolutions
- **The real bottleneck** is likely elsewhere:
  - Total number of raymarch iterations (200-500 per pixel)
  - Shader complexity and branching
  - Raw compute throughput

## Future Work (Not Implemented)

### Make LOD More Aggressive
- Add UI slider for LOD aggressiveness (0.1 to 10.0 multiplier)
- Allow runtime tuning of distance thresholds
- Could potentially use LOD 1 at >2 units, LOD 2 at >4 units

### Alternative Optimization Strategies
1. **Reduce raymarch iterations**: Adaptive step sizing, larger initial steps
2. **Hierarchical acceleration structure**: Octree or BVH for empty space skipping
3. **Lower resolution rendering**: Render at 50% resolution, use smart upscaling
4. **Temporal reprojection**: Reuse previous frame's SDF samples
5. **Compute shader pre-pass**: Mark empty regions to skip

## Conclusion

This optimization attempt failed to improve performance, demonstrating that texture bandwidth was not the bottleneck. The implementation is functional and correct, but provides no measurable benefit. The branch is preserved for educational purposes and potential future experimentation with more aggressive LOD settings.

**Verdict**: Failed optimization - no performance improvement achieved.

---

*Branch: `optimization/texture-sampling`*  
*Date: December 21, 2024*