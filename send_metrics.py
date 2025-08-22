#!/usr/bin/env python3
import json
import time
import random
import urllib.request
import urllib.error

def send_metrics(duration=10):
    """Send simulated voxel engine metrics for specified duration"""
    
    start_time = time.time()
    batch_count = 0
    
    print(f"Sending metrics for {duration} seconds...")
    
    while time.time() - start_time < duration:
        # Generate batch of metrics
        metrics = []
        for _ in range(30):  # 30 frames per batch
            fps = 15 + random.random() * 5  # 15-20 FPS
            frame_time = 1000 / fps
            
            metric = {
                "commit": "bf2ed7b",
                "timestamp": int(time.time() * 1000),
                "fps": fps,
                "frameTime": frame_time,
                "breakdown": {
                    "raymarch": frame_time * 0.7,
                    "texture": frame_time * 0.15,
                    "normal": frame_time * 0.05,
                    "shading": frame_time * 0.10
                },
                "iterations": 200 + random.randint(0, 100),
                "chunkCount": 25
            }
            metrics.append(metric)
        
        # Send batch
        try:
            data = json.dumps(metrics).encode('utf-8')
            req = urllib.request.Request(
                'http://localhost:8080/metrics',
                data=data,
                headers={'Content-Type': 'application/json'}
            )
            
            with urllib.request.urlopen(req) as response:
                if response.status == 200:
                    batch_count += 1
                    print(f"Batch {batch_count}: Sent {len(metrics)} metrics (avg FPS: {sum(m['fps'] for m in metrics)/len(metrics):.1f})")
                else:
                    print(f"Error: {response.status}")
        except Exception as e:
            print(f"Failed to send: {e}")
        
        time.sleep(1)
    
    print(f"\nDone! Sent {batch_count} batches")

if __name__ == "__main__":
    send_metrics(10)