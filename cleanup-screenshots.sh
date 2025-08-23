#!/bin/bash

echo "🧹 Screenshot Cleanup Script"
echo "============================="
echo ""

# Count current screenshot files
file_count=$(ls -la screenshot_*.png 2>/dev/null | wc -l | tr -d ' ')
echo "Found $file_count screenshot PNG files in the directory"

if [ "$file_count" -gt 0 ]; then
    echo "Removing temporary screenshot files..."
    rm -f screenshot_*.png
    echo "✅ Removed $file_count screenshot files"
else
    echo "✅ No screenshot files to clean up"
fi

echo ""
echo "📊 Database screenshot analysis:"
echo "--------------------------------"

# Check how many screenshots are in the database
total_screenshots=$(sqlite3 perfmon.db "SELECT COUNT(*) FROM benchmark_results WHERE screenshot IS NOT NULL;" 2>/dev/null || echo "0")
echo "Total screenshots in database: $total_screenshots"

# Show screenshot distribution by scenario
echo ""
echo "Screenshots per scenario:"
sqlite3 perfmon.db "SELECT scenario, lod_level, COUNT(*) as count 
FROM benchmark_results 
WHERE screenshot IS NOT NULL 
GROUP BY scenario, lod_level 
ORDER BY count DESC;" 2>/dev/null | column -t -s '|' || echo "No data available"

echo ""
echo "💡 Note: The UI only displays one screenshot per scenario"
echo "   The database keeps all screenshots for historical purposes"
echo ""
echo "✅ Cleanup complete!"