# Optimization Proposal: Texture Sampling Performance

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

## Success Criteria

- **Target**: Achieve 35-50 FPS in SDF mode (2-3× improvement)
- **Quality**: No visible degradation in rendered output
- **Compatibility**: Maintain support for both SDF and Direct Voxel modes

## Risk Assessment

**Risks**:
1. Mipmap generation overhead might offset gains
2. Quality degradation at level transitions
3. Increased memory usage (1.33× for mipmaps)

**Mitigations**:
1. Generate mipmaps only once per chunk
2. Use smooth interpolation between levels
3. Memory increase is acceptable (SDF texture is small)

## Alternative Approaches (if this doesn't work)

1. **Temporal caching**: Reuse SDF samples from previous frames
2. **Sparse voxel octree**: Replace dense texture with hierarchical structure
3. **Compute shader acceleration**: Pre-compute ray-surface intersections
4. **Resolution scaling**: Render at lower resolution, upscale with FSR/DLSS-like technique

---

*This optimization targets the primary bottleneck identified in PERFORMANCE_ANALYSIS.md*