#!/bin/bash

# Run comprehensive benchmarks for the voxel engine

echo "🚀 Running Voxel Engine Benchmarks..."
echo "════════════════════════════════════════════"

# Build in release mode first
echo "Building in release mode..."
cargo build --release

# Array of scenarios to test
scenarios=("chunk-near" "chunk-far" "sdf")
lod_levels=("near" "far")

# Run each scenario
for scenario in "${scenarios[@]}"; do
    echo ""
    echo "📊 Testing scenario: $scenario"
    echo "────────────────────────────────────────────"
    cargo run --release -- --benchmark --scenario "$scenario" --duration 2 2>&1 | grep "Benchmark Results" -A 6
    sleep 1
done

# Test LOD forcing
echo ""
echo "📊 Testing LOD level forcing..."
echo "────────────────────────────────────────────"

for lod in "${lod_levels[@]}"; do
    echo ""
    echo "Testing LOD: $lod"
    cargo run --release -- --benchmark --lod "$lod" --duration 2 2>&1 | grep -E "Average FPS:"
    sleep 1
done

# Display database results
echo ""
echo "📊 Database Summary (Last 10 Results):"
echo "════════════════════════════════════════════"
sqlite3 perfmon.db <<SQL
.mode column
.headers on
SELECT 
    scenario,
    lod_level,
    ROUND(avg_fps, 1) as avg_fps,
    ROUND(min_fps, 1) as min_fps,
    ROUND(max_fps, 1) as max_fps,
    datetime(timestamp, 'unixepoch', 'localtime') as time
FROM benchmark_results 
ORDER BY timestamp DESC 
LIMIT 10;
SQL

echo ""
echo "✅ Benchmarks complete! Results saved to perfmon.db"

# Generate static site
echo ""
echo "🌐 Generating static HTML dashboard..."
python3 generate_static_site.py

echo ""
echo "📊 Dashboard available at: benchmark-static/index.html"
echo "   Open with: open benchmark-static/index.html"
