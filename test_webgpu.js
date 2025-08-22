// Node.js script to test if WebGPU metrics are being collected
const puppeteer = require('puppeteer');

(async () => {
    const browser = await puppeteer.launch({ 
        headless: false,
        args: ['--enable-unsafe-webgpu']
    });
    const page = await browser.newPage();
    
    // Listen for console messages
    page.on('console', msg => {
        console.log('Browser console:', msg.text());
    });
    
    page.on('error', err => {
        console.error('Browser error:', err);
    });
    
    console.log('Opening WebGPU voxel engine with performance monitoring...');
    await page.goto('http://localhost:8000/index.html?perfmon=true');
    
    // Wait 10 seconds for metrics to be collected
    console.log('Waiting 10 seconds for metrics collection...');
    await page.waitForTimeout(10000);
    
    // Check if metrics were sent
    const metrics = await page.evaluate(() => {
        return window.performanceStats || {};
    });
    
    console.log('Performance stats:', metrics);
    
    await browser.close();
})();