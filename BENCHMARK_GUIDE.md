# Voxel Engine Benchmark System

## Overview
A comprehensive performance testing framework for the Minecraft-like voxel renderer with different LOD (Level of Detail) scenarios.

## Features

### 1. **Scenario-Based Testing**
Three main scenarios are currently implemented:
- **chunk-near**: Single chunk rendering with high detail LOD
- **chunk-far**: Single chunk rendering with low detail LOD  
- **sdf**: Sign Distance Field rendering mode

Each scenario sets specific:
- Camera position and rotation
- LOD level (near/far/auto)
- Render mode settings
- Chunk grid size for detail control

### 2. **Performance Metrics Captured**
- Average FPS
- Minimum FPS
- Maximum FPS
- Frame time in milliseconds
- Total frames rendered
- Camera position and rotation
- Screenshot with metadata
- Git commit hash for versioning

### 3. **SQLite Database Storage**
All benchmark results are stored in `perfmon.db` with:
- Complete performance metrics
- Camera reproduction data
- Screenshot as BLOB data
- Commit tracking for regression testing

## Usage

### Running Individual Benchmarks

```bash
# Test SDF rendering for 10 seconds with screenshot at frame 60
cargo run --release -- \
    --benchmark \
    --scenario sdf \
    --duration 10 \
    --screenshot-frame 60

# Test near LOD with custom camera position
cargo run --release -- \
    --benchmark \
    --scenario chunk-near \
    --camera-pos 50,75,50 \
    --camera-rot 45,-30
```

### Running All Benchmarks

```bash
# Execute the benchmark suite
./run_benchmarks.sh

# Compare with previous results
./run_benchmarks.sh --compare
```

### Viewing Results

#### 1. Web Dashboard (Go + Tailwind)
```bash
cd benchmark-viewer
go run main.go
# Open http://localhost:8080 in browser
```

Features:
- Performance over time charts
- Scenario comparison cards
- Detailed results table
- Screenshot viewer
- Improvement tracking

#### 2. Direct SQLite Query
```bash
sqlite3 perfmon.db "
SELECT scenario, commit_hash, 
       ROUND(avg_fps, 1) as fps,
       ROUND(frame_time_ms, 2) as frame_ms
FROM benchmark_results 
ORDER BY timestamp DESC LIMIT 10;"
```

## LOD System

The Level of Detail system controls rendering quality based on distance:

| LOD Level | Chunk Grid Size | Use Case |
|-----------|----------------|----------|
| Near | 4.0 | High detail, close objects |
| Medium | 8.0 | Balanced quality/performance |
| Far | 16.0 | Low detail, distant objects |
| Auto | Variable | Distance-based selection |

## Camera Positions for Scenarios

| Scenario | Position | Rotation | Description |
|----------|----------|----------|-------------|
| chunk-near | (32, 48, 32) | (45°, -17°) | Close view of single chunk |
| chunk-far | (128, 96, 128) | (135°, -29°) | Distant view |
| sdf | (31.1, 114, 99.1) | (209°, 67°) | SDF test position |

## Database Schema

```sql
CREATE TABLE benchmark_results (
    id INTEGER PRIMARY KEY,
    scenario TEXT,
    commit_hash TEXT,
    timestamp INTEGER,
    avg_fps REAL,
    min_fps REAL,
    max_fps REAL,
    frame_time_ms REAL,
    total_frames INTEGER,
    camera_pos_x REAL,
    camera_pos_y REAL,
    camera_pos_z REAL,
    camera_yaw REAL,
    camera_pitch REAL,
    screenshot_path TEXT,
    screenshot_data BLOB,
    render_mode REAL,
    lod_level TEXT
);
```

## Reproducing Results

To reproduce exact benchmark conditions:

1. Check out the specific commit:
   ```bash
   git checkout <commit_hash>
   ```

2. Run with exact camera settings:
   ```bash
   cargo run --release -- \
       --camera-pos <x>,<y>,<z> \
       --camera-rot <yaw>,<pitch> \
       --lod <lod_level>
   ```

## Performance Optimization Tips

1. **Profile First**: Use benchmarks to identify bottlenecks
2. **Test Incrementally**: Run benchmarks after each optimization
3. **Track Regressions**: Compare commit-to-commit performance
4. **Use Screenshots**: Verify visual quality isn't degraded

## Future Enhancements

- [ ] Add more complex scenarios (multi-chunk, stress test)
- [ ] Implement automated regression detection
- [ ] Add GPU memory usage tracking
- [ ] Create performance budget alerts
- [ ] Export results to CSV/JSON