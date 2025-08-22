#!/bin/bash
# Start the voxel engine in background
RUST_LOG=info cargo run --release &
PID=$!

# Wait for it to start rendering
sleep 3

# Send F12 key to take screenshot using osascript
osascript -e 'tell application "System Events" to key code 111'

# Wait a moment for screenshot to save
sleep 2

# Kill the process
kill $PID

# Find and display the latest screenshot
ls -la screenshot_*.png 2>/dev/null | tail -1
