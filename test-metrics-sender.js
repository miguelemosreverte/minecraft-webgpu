// Node.js script to simulate voxel engine metrics
const http = require('http');

const gitCommit = 'bf2ed7b';
let metricsBuffer = [];
let frameCount = 0;

function simulateFrame() {
    // Simulate realistic 15-20 FPS performance
    const fps = 15 + Math.random() * 5;
    const frameTime = 1000 / fps;
    
    const metrics = {
        commit: gitCommit,
        timestamp: Date.now(),
        fps: fps,
        frameTime: frameTime,
        breakdown: {
            raymarch: frameTime * 0.7,
            texture: frameTime * 0.15,
            normal: frameTime * 0.05,
            shading: frameTime * 0.10
        },
        iterations: 200 + Math.floor(Math.random() * 100),
        chunkCount: 25
    };
    
    metricsBuffer.push(metrics);
    frameCount++;
    
    // Send batch every second (60 frames)
    if (frameCount % 60 === 0) {
        sendMetrics();
    }
}

function sendMetrics() {
    if (metricsBuffer.length === 0) return;
    
    const data = JSON.stringify(metricsBuffer);
    
    const options = {
        hostname: 'localhost',
        port: 8080,
        path: '/metrics',
        method: 'POST',
        headers: {
            'Content-Type': 'application/json',
            'Content-Length': data.length
        }
    };
    
    const req = http.request(options, (res) => {
        console.log(`Sent ${metricsBuffer.length} metrics - Status: ${res.statusCode}`);
    });
    
    req.on('error', (e) => {
        console.error(`Problem with request: ${e.message}`);
    });
    
    req.write(data);
    req.end();
    
    metricsBuffer = [];
}

// Simulate at 60 FPS (even though we report 15-20)
setInterval(simulateFrame, 16.67);

// Send final batch on exit
process.on('SIGINT', () => {
    sendMetrics();
    console.log(`\nTotal frames simulated: ${frameCount}`);
    process.exit();
});

console.log('Simulating voxel engine metrics...');
console.log('Press Ctrl+C to stop');