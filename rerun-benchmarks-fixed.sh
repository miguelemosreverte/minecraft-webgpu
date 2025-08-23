#!/bin/bash

# Re-run benchmarks for recent commits to improve statistical confidence
# This version properly preserves the database across all runs

set -e  # Exit on error

# Configuration
NUM_COMMITS=${1:-5}  # Default to 5 commits if not specified
DURATION=${2:-2}     # Default to 2 second benchmarks

echo "🔄 Re-running benchmarks for recent commits"
echo "════════════════════════════════════════════"
echo "Commits to test: $NUM_COMMITS"
echo "Duration per test: ${DURATION}s"
echo ""

# Save current branch/commit
ORIGINAL_BRANCH=$(git rev-parse --abbrev-ref HEAD)
ORIGINAL_COMMIT=$(git rev-parse HEAD)
ORIGINAL_COMMIT_SHORT=$(git rev-parse --short HEAD)

echo "📌 Current branch: $ORIGINAL_BRANCH"
echo "📌 Current commit: $ORIGINAL_COMMIT_SHORT"

# CRITICAL: Save the current database before we start switching commits
echo "💾 Backing up current database..."
cp perfmon.db perfmon.db.backup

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
    
    # CRITICAL: Restore the accumulated database
    echo "💾 Restoring accumulated database..."
    cp perfmon.db.backup perfmon.db
    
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
    
    # Save the updated database back to backup
    echo ""
    echo "💾 Saving updated database..."
    cp perfmon.db perfmon.db.backup
    
    echo "✅ Completed benchmarks for $COMMIT_SHORT"
    echo ""
done

# Return to original branch
echo "════════════════════════════════════════════"
echo "🔙 Restoring original branch: $ORIGINAL_BRANCH"
echo "════════════════════════════════════════════"

if [ "$ORIGINAL_BRANCH" = "HEAD" ]; then
    git checkout $ORIGINAL_COMMIT --quiet
else
    git checkout $ORIGINAL_BRANCH --quiet
fi

# Restore the final accumulated database
echo "💾 Restoring final accumulated database..."
cp perfmon.db.backup perfmon.db

echo "🔨 Rebuilding at original location..."
cargo build --release

# Clean up backup
rm perfmon.db.backup

# Commit the accumulated data
echo ""
echo "📝 Committing accumulated benchmark data..."
git add perfmon.db
git add *.png 2>/dev/null || true
TIMESTAMP=$(date +"%Y%m%d-%H%M%S")
git commit -m "feat: Accumulated benchmark data from $NUM_COMMITS commits - $TIMESTAMP"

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