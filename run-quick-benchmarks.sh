#!/bin/bash

# Quick benchmark script - runs 10 iterations for testing
# Each benchmark runs for 6 seconds

ITERATIONS=${1:-10}  # Default to 10, or use first argument

echo "🚀 Quick benchmark run: $ITERATIONS iterations per scenario (6 seconds each)"
echo "Total scenarios: 3 (chunk-near, chunk-far, sdf)"
echo "Total runs: $((ITERATIONS * 3))"
echo "Estimated time: ~$((ITERATIONS * 18 / 60)) minutes"
echo ""

# Check if benchmark tool is built
if [ ! -f "benchmark" ]; then
    echo "Building benchmark tool..."
    go build benchmark.go
fi

# Backup the database
if [ -f "perfmon.db" ]; then
    cp perfmon.db perfmon.db.backup-$(date +%Y%m%d-%H%M%S)
    echo "✅ Database backed up"
fi

echo "Starting at $(date)"
echo "================================"

for i in $(seq 1 $ITERATIONS); do
    echo ""
    echo "🔄 Iteration $i of $ITERATIONS"
    
    # Run all three scenarios with camera locked for consistency
    cargo run --release -- --benchmark --scenario chunk-near --lod near --duration 6 --lock-camera
    cargo run --release -- --benchmark --scenario chunk-far --lod far --duration 6 --lock-camera
    cargo run --release -- --benchmark --scenario sdf --lod near --duration 6 --lock-camera
    
    # Commit to preserve data
    git add perfmon.db
    git commit -m "benchmark: quick run $i/$ITERATIONS" --allow-empty
    
    echo "  ✅ Iteration $i complete"
done

echo ""
echo "================================"
echo "✅ Benchmarks complete!"
echo ""

# Generate dashboard
echo "📊 Generating dashboard..."
./benchmark -generate

echo "🎉 Done! View results at index.html"