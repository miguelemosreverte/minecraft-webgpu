# Performance Analysis - WebGPU Voxel Engine

## Executive Summary
The perceived performance regression from 120 FPS to 15-20 FPS was actually the cost of implementing a working SDF renderer. The initial 120 FPS version was not rendering SDF correctly (just scattered dots). The real working SDF implementation started at 60 FPS and gradually decreased as quality improvements were added.

## Detailed Performance Timeline

### Single Chunk Implementation

| Commit | Date | Description | SDF FPS | Direct Voxel FPS | Key Changes | Impact |
|--------|------|-------------|---------|------------------|-------------|--------|
| cfe0e39 | Initial | Initial voxel engine | 15 | N/A | Basic WebGPU raymarching | Baseline |
| f07cc46 | | Added render mode toggle | 15 | 120 | Toggle between SDF/Direct Voxel | Added Direct Voxel |
| 523d214 | | Replace index.html | **120** | 120 | No interpolation - broken SDF (dots) | Not real SDF |
| 4f1de9a | | Add crosshair & coordinates | 120 | 120 | UI additions | No impact |
| 79f5c16 | | Fix camera pitch | 120 | 120 | Camera improvements | No impact |
| a0dd502 | | Fix voxel gaps | 120 | 120 | Fixed Direct Voxel rendering | No impact |
| feb5366 | | **Added trilinear interpolation** | **60** | 120 | First WORKING SDF with 8 texture samples | -50% (but made it work) |
| c1bc2e7 | | Increased search radius to 10 | **50** | 120 | More accurate SDF calculation | -10 FPS |
| 452fdef | | Fix black patches | **45** | 120 | SDF value clamping | -5 FPS |
| d303353 | | SDF bias near zero | **40-45** | 120 | Prevent corner oscillation | Minimal |
| d927f7e | | Fix green artifacts | **40-45** | 120 | Adaptive epsilon for normals | Stable |
| 44c8074 | | Fix grazing angles | **40-45** | 120 | Improved edge handling | Stable |
| a45f121 | | Noise filtering system | **25** | 120 | Post-processing (optional) | -20 FPS when enabled |
| 267fe5d | | Fix viewing from outside | **25-30** | 120 | Boundary fixes | Stable |

### Multi-Chunk Implementation

| Commit | Description | SDF FPS | Notes |
|--------|-------------|---------|-------|
| 35fa69b | Added chunk expansion UI | 25-30 | First multi-chunk support |
| cee217b - f027df7 | Multiple chunk rendering attempts | Variable | Various approaches tried |
| 526f386 | Multi-chunk with shared texture | Black screen | All chunks used same texture (broken) |
| bf2ed7b | **Atlas textures - unique terrain per chunk** | **15-20** | Working but -10 FPS from atlas overhead |
| 6161a45 | Debug terrain modes | 15-20 | Added stairs/checkerboard patterns |
| dc60940 | LOD optimizations | 15-20 | Attempted optimizations (mixed results) |

## Key Findings

### 1. The 120 FPS Myth
- The initial 120 FPS SDF was **not actually rendering SDF correctly**
- It was just showing scattered dots without interpolation
- This is like having path tracing without enough samples - unusable

### 2. Real SDF Performance Baseline
- **First working SDF: 60 FPS** (with trilinear interpolation)
- **Stable single-chunk SDF: 40-45 FPS** (after quality improvements)
- **With noise filtering: 25-30 FPS** (optional post-processing)

### 3. Performance Cost Breakdown

#### Essential Features (Required for SDF to work)
- Trilinear interpolation: **-50% FPS** (120→60)
  - Without this: just dots, not surfaces
  - Requires 8 texture reads per SDF sample

#### Quality Improvements
- Search radius 10 voxels: **-10 FPS** (60→50)
- Value clamping & fixes: **-5 to -10 FPS** (50→40)
- Noise filtering: **-20 FPS** (45→25) *optional*

#### Multi-Chunk Overhead
- Atlas texture (5x5 chunks): **-10 FPS** (25→15)
  - Larger texture sizes (1280x256x1280 vs 256x256x256)
  - More complex coordinate calculations
  - Multiple chunk boundary checks

## Performance Bottlenecks

### Primary Bottleneck: Texture Sampling
- Each SDF sample requires 8 texture reads (trilinear interpolation)
- With 200+ raymarch steps per pixel
- At 1920x1080 resolution
- = Billions of texture reads per frame

### Secondary Bottlenecks
1. Large search radius (10 voxels) for SDF calculation
2. Atlas texture overhead for multi-chunk support
3. Optional post-processing (noise filtering)

## Optimization Attempts

### Successful Optimizations
- 2D DDA for chunk traversal (Direct Voxel mode)
- Early exit on first hit
- Reduced raymarch iterations (512→200)

### Mixed Results
- LOD system (trilinear near, bilinear far)
  - Reduced quality too much for distant chunks
- Nearest neighbor sampling
  - Completely broke SDF rendering (back to dots)

## Conclusion

The performance "regression" from 120 FPS to 15-20 FPS was actually the cost of:
1. Making SDF actually work (60 FPS cost)
2. Making it look good (15 FPS cost)  
3. Supporting multiple chunks (10 FPS cost)

The current 15-20 FPS for multi-chunk SDF with proper quality is actually reasonable given the computational requirements. Direct Voxel mode maintains 100+ FPS as a faster alternative.

## Recommendations

1. **Keep both rendering modes**: SDF for quality, Direct Voxel for performance
2. **Trilinear interpolation is non-negotiable**: Without it, SDF doesn't work
3. **Consider reducing search radius** from 10 to 5-7 for performance vs quality tradeoff
4. **Noise filtering should remain optional**: -20 FPS is significant
5. **Future optimization paths**:
   - Hierarchical/adaptive raymarching
   - Compute shader acceleration structures
   - Lower resolution with upscaling
   - Temporal caching techniques