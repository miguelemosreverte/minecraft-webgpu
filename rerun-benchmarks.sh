#!/bin/bash

# Re-run benchmarks for recent commits to improve statistical confidence
# This script checks out previous commits, runs benchmarks, and restores the original state

set -e  # Exit on error

# Configuration
NUM_COMMITS=${1:-5}  # Default to 5 commits if not specified
DURATION=${2:-2}     # Default to 2 second benchmarks

echo "🔄 Re-running benchmarks for recent commits"
echo "════════════════════════════════════════════"
echo "Commits to test: $NUM_COMMITS"
echo "Duration per test: ${DURATION}s"
echo ""

# Save current commit hash to restore later
ORIGINAL_COMMIT=$(git rev-parse HEAD)
ORIGINAL_COMMIT_SHORT=$(git rev-parse --short HEAD)

echo "📌 Current commit: $ORIGINAL_COMMIT_SHORT"

# Commit any uncommitted changes
if ! git diff --quiet || ! git diff --cached --quiet; then
    echo "📝 Committing current changes..."
    git add -A
    TIMESTAMP=$(date +"%Y%m%d-%H%M%S")
    git commit -m "wip: benchmark data $TIMESTAMP"
    echo "✅ Changes committed"
fi

echo ""

# Get list of recent commits
COMMITS=$(git log -${NUM_COMMITS} --format=%H)

# Define benchmark scenarios
SCENARIOS=(
    "chunk-near:near"
    "chunk-far:far"
    "sdf:"
)

# Counter for progress
COUNTER=0
TOTAL=$NUM_COMMITS

# Process each commit
for COMMIT in $COMMITS; do
    COUNTER=$((COUNTER + 1))
    COMMIT_SHORT=$(echo $COMMIT | cut -c1-7)
    
    echo "════════════════════════════════════════════"
    echo "📌 [$COUNTER/$TOTAL] Testing commit: $COMMIT_SHORT"
    echo "════════════════════════════════════════════"
    
    # Checkout the commit
    echo "Checking out $COMMIT_SHORT..."
    git checkout $COMMIT --quiet
    
    # Build at this commit
    echo "🔨 Building at $COMMIT_SHORT..."
    cargo build --release
    
    # Run each scenario
    for SCENARIO_SPEC in "${SCENARIOS[@]}"; do
        IFS=':' read -r SCENARIO LOD <<< "$SCENARIO_SPEC"
        
        echo ""
        echo "📊 Running: scenario=$SCENARIO, lod=$LOD"
        
        if [ -z "$LOD" ]; then
            cargo run --release -- --benchmark --scenario "$SCENARIO" --duration "$DURATION"
        else
            cargo run --release -- --benchmark --scenario "$SCENARIO" --lod "$LOD" --duration "$DURATION"
        fi
        
        sleep 1  # Brief pause between scenarios
    done
    
    echo ""
    echo "✅ Completed benchmarks for $COMMIT_SHORT"
    
    # Commit the benchmark results after each run
    if ! git diff --quiet || ! git diff --cached --quiet || [ -n "$(git ls-files --others --exclude-standard)" ]; then
        echo "📝 Saving benchmark results..."
        git add -A
        git commit -m "wip: benchmark results for $COMMIT_SHORT"
    fi
    
    echo ""
done

# Restore original commit
echo "════════════════════════════════════════════"
echo "🔙 Restoring original commit: $ORIGINAL_COMMIT_SHORT"
echo "════════════════════════════════════════════"

git checkout $ORIGINAL_COMMIT --quiet

echo "🔨 Rebuilding at original commit..."
cargo build --release

echo ""
echo "✅ Re-run complete! Now generating dashboard..."
echo ""

# Generate the dashboard with all the new data
go run benchmark.go -generate

echo ""
echo "📊 Summary:"
echo "  - Tested $NUM_COMMITS commits"
echo "  - Each with ${#SCENARIOS[@]} scenarios"
echo "  - Total runs: $((NUM_COMMITS * ${#SCENARIOS[@]}))"
echo "  - Dashboard updated at: index.html"
echo ""
echo "View results: open index.html"