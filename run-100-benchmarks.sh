#!/bin/bash

# Script to run 100 benchmark iterations for each scenario
# Each benchmark runs for 6 seconds

echo "🚀 Starting 100 benchmark runs per scenario (6 seconds each)"
echo "Total scenarios: 3 (chunk-near, chunk-far, sdf)"
echo "Total runs: 300 (100 per scenario)"
echo "Estimated time: ~30 minutes (300 runs × 6 seconds = 1800 seconds)"
echo ""

# Check if benchmark tool is built
if [ ! -f "benchmark" ]; then
    echo "Building benchmark tool..."
    go build benchmark.go
fi

# Counter for progress tracking
total_runs=0
target_runs=100

# Backup the database first
if [ -f "perfmon.db" ]; then
    cp perfmon.db perfmon.db.backup-$(date +%Y%m%d-%H%M%S)
    echo "✅ Database backed up"
fi

echo "Starting benchmark runs at $(date)"
echo "================================"

# Run 100 iterations
for i in $(seq 1 $target_runs); do
    echo ""
    echo "🔄 Iteration $i of $target_runs"
    echo "----------------------------"
    
    # Run chunk-near scenario
    echo "  Running chunk-near (6s)..."
    cargo run --release -- --benchmark --scenario chunk-near --lod near --duration 6
    
    # Run chunk-far scenario  
    echo "  Running chunk-far (6s)..."
    cargo run --release -- --benchmark --scenario chunk-far --lod far --duration 6
    
    # Run sdf scenario
    echo "  Running sdf (6s)..."
    cargo run --release -- --benchmark --scenario sdf --lod near --duration 6
    
    # Commit after each iteration to preserve data
    git add perfmon.db
    git commit -m "benchmark: iteration $i/100 (6s per scenario)" --allow-empty
    
    # Update progress
    total_runs=$((total_runs + 3))
    echo "  ✅ Completed $total_runs/$((target_runs * 3)) total runs"
    
    # Show estimated time remaining
    remaining_runs=$((target_runs - i))
    remaining_seconds=$((remaining_runs * 18))  # 3 scenarios × 6 seconds
    remaining_minutes=$((remaining_seconds / 60))
    echo "  ⏱️  Estimated time remaining: ~$remaining_minutes minutes"
done

echo ""
echo "================================"
echo "✅ All benchmarks complete!"
echo "Total runs completed: $total_runs"
echo "Finished at $(date)"
echo ""

# Generate the dashboard
echo "📊 Generating dashboard..."
./benchmark -generate

echo ""
echo "🎉 Done! View results at index.html"
echo ""
echo "Summary:"
echo "  - Each scenario was run 100 times"
echo "  - Each run lasted 6 seconds"  
echo "  - Total benchmark time: ~30 minutes"
echo "  - All data saved to perfmon.db"
echo ""
echo "The aggregated view will now show '100+ runs' for each scenario!"