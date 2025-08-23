#!/usr/bin/env python3
import http.server
import socketserver
import json
import sqlite3
from datetime import datetime

class DashboardHandler(http.server.SimpleHTTPRequestHandler):
    def do_GET(self):
        if self.path == '/':
            self.path = '/perfmon-server/dashboard.html'
            return super().do_GET()
        elif self.path == '/api/benchmarks':
            self.send_response(200)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Access-Control-Allow-Origin', '*')
            self.end_headers()
            
            # Query SQLite database
            conn = sqlite3.connect('perfmon.db')
            cursor = conn.cursor()
            cursor.execute('''
                SELECT 
                    scenario,
                    commit_hash,
                    timestamp,
                    avg_fps,
                    min_fps,
                    max_fps,
                    frame_time_ms,
                    lod_level
                FROM benchmark_results 
                ORDER BY timestamp DESC 
                LIMIT 100
            ''')
            
            results = []
            for row in cursor.fetchall():
                results.append({
                    'scenario': row[0],
                    'commit': row[1],
                    'timestamp': row[2] * 1000,  # Convert to milliseconds
                    'avgFPS': row[3],
                    'minFPS': row[4],
                    'maxFPS': row[5],
                    'frameTime': row[6],
                    'lod': row[7]
                })
            
            conn.close()
            self.wfile.write(json.dumps(results).encode())
        else:
            return super().do_GET()

if __name__ == '__main__':
    PORT = 8082
    with socketserver.TCPServer(("", PORT), DashboardHandler) as httpd:
        print(f"🚀 Dashboard server running at http://localhost:{PORT}")
        print(f"📊 View dashboard at http://localhost:{PORT}/")
        httpd.serve_forever()