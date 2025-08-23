#!/bin/bash
for commit in $(sqlite3 perfmon.db "SELECT DISTINCT commit_hash FROM benchmark_results"); do
    hash=$(git ls-tree -r $commit -- src/ Cargo.toml 2>/dev/null | sort | git hash-object --stdin)
    if [ -n "$hash" ]; then
        sqlite3 perfmon.db "UPDATE benchmark_results SET source_hash = '$hash' WHERE commit_hash = '$commit';"
        echo "Updated $commit with hash $hash"
    fi
done
