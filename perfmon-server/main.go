package main

import (
	"database/sql"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

type Config struct {
	Stats      bool
	Commit     string
	Output     string
	Duration   int
	Port       int
	AutoOpen   bool
}

type ConsoleError struct {
	Type      string `json:"type"`
	Message   string `json:"message"`
	Timestamp int64  `json:"timestamp"`
}

type MetricsPayload struct {
	Commit            string             `json:"commit"`
	Timestamp         int64              `json:"timestamp"`
	FPS               float32            `json:"fps"`
	FrameTime         float32            `json:"frameTime"`
	Breakdown         map[string]float32 `json:"breakdown"`
	RaymarchBreakdown map[string]float32 `json:"raymarchBreakdown"`
	Iterations        int                `json:"iterations"`
	SdfSamples        int                `json:"sdfSamples"`
	NormalCalcs       int                `json:"normalCalculations"`
	ChunkCount        int                `json:"chunkCount"`
	Errors            []ConsoleError     `json:"errors"`
}

type Server struct {
	db     *sql.DB
	config *Config
	runID  int64
}

func main() {
	config := parseFlags()
	
	// Get current git commit if not specified
	if config.Commit == "" {
		config.Commit = getCurrentCommit()
	}
	
	server := &Server{config: config}
	if err := server.initDB(); err != nil {
		log.Fatal("Failed to init database:", err)
	}
	defer server.db.Close()
	
	if config.Stats {
		// Show stats for commit
		if !server.hasStatsForCommit(config.Commit) {
			fmt.Printf("No stats for commit %s\n", config.Commit)
			fmt.Printf("Starting server to collect stats for %d seconds...\n", config.Duration)
			go server.startHTTPServer()
			
			if config.AutoOpen {
				openBrowser(fmt.Sprintf("http://localhost:%d/?perfmon=true&commit=%s", config.Port, config.Commit))
			}
			
			time.Sleep(time.Duration(config.Duration) * time.Second)
		}
		
		server.generateReport()
	} else {
		// Just run the server
		fmt.Printf("Starting performance monitor on port %d\n", config.Port)
		fmt.Printf("Add ?perfmon=true to your index.html URL to enable metrics collection\n")
		server.startHTTPServer()
		select {} // Run forever
	}
}

func parseFlags() *Config {
	config := &Config{}
	flag.BoolVar(&config.Stats, "stats", false, "Generate stats report")
	flag.StringVar(&config.Commit, "commit", "", "Git commit hash (default: current)")
	flag.StringVar(&config.Output, "output", "", "Output file (default: <commit>-stats.md)")
	flag.IntVar(&config.Duration, "duration", 30, "Collection duration in seconds")
	flag.IntVar(&config.Port, "port", 8080, "Server port")
	flag.BoolVar(&config.AutoOpen, "open", true, "Auto-open browser")
	flag.Parse()
	return config
}

func getCurrentCommit() string {
	cmd := exec.Command("git", "rev-parse", "--short", "HEAD")
	output, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(output))
}

func (s *Server) initDB() error {
	var err error
	s.db, err = sql.Open("sqlite3", "./perfmon.db")
	if err != nil {
		return err
	}
	
	schema := `
	CREATE TABLE IF NOT EXISTS runs (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		commit_hash TEXT,
		branch TEXT,
		started_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
	);
	
	CREATE TABLE IF NOT EXISTS frame_metrics (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		run_id INTEGER,
		timestamp INTEGER,
		fps REAL,
		frame_time REAL,
		raymarch_ms REAL,
		texture_ms REAL,
		normal_ms REAL,
		shading_ms REAL,
		iterations INTEGER,
		sdf_samples INTEGER,
		normal_calcs INTEGER,
		chunk_count INTEGER,
		-- Raymarch breakdown
		rm_sdf_sampling REAL,
		rm_hit_detection REAL,
		rm_normal_calc REAL,
		rm_step_size_calc REAL,
		rm_ray_advancement REAL,
		FOREIGN KEY(run_id) REFERENCES runs(id)
	);
	
	CREATE TABLE IF NOT EXISTS console_errors (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		run_id INTEGER,
		error_type TEXT,
		message TEXT,
		timestamp INTEGER,
		FOREIGN KEY(run_id) REFERENCES runs(id)
	);
	
	CREATE INDEX IF NOT EXISTS idx_commit ON runs(commit_hash);
	CREATE INDEX IF NOT EXISTS idx_run_timestamp ON frame_metrics(run_id, timestamp);
	CREATE INDEX IF NOT EXISTS idx_errors ON console_errors(run_id, timestamp);
	`
	
	_, err = s.db.Exec(schema)
	return err
}

func (s *Server) startHTTPServer() {
	// CORS middleware
	corsMiddleware := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Access-Control-Allow-Origin", "*")
			w.Header().Set("Access-Control-Allow-Methods", "POST, GET, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			
			if r.Method == "OPTIONS" {
				w.WriteHeader(http.StatusOK)
				return
			}
			
			next(w, r)
		}
	}
	
	http.HandleFunc("/metrics", corsMiddleware(s.handleMetrics))
	http.HandleFunc("/dashboard", s.handleDashboard)
	
	log.Fatal(http.ListenAndServe(fmt.Sprintf(":%d", s.config.Port), nil))
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	if r.Method != "POST" {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	
	var metrics []MetricsPayload
	if err := json.NewDecoder(r.Body).Decode(&metrics); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	
	// Check for empty metrics
	if len(metrics) == 0 {
		w.WriteHeader(http.StatusOK)
		fmt.Fprintf(w, "OK (no metrics)")
		return
	}
	
	// Create run if needed
	if s.runID == 0 {
		branch := getCurrentBranch()
		result, err := s.db.Exec("INSERT INTO runs (commit_hash, branch) VALUES (?, ?)", 
			metrics[0].Commit, branch)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		s.runID, _ = result.LastInsertId()
		log.Printf("Started run %d for commit %s", s.runID, metrics[0].Commit)
	}
	
	// Insert metrics
	tx, err := s.db.Begin()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer tx.Rollback()
	
	stmt, err := tx.Prepare(`
		INSERT INTO frame_metrics 
		(run_id, timestamp, fps, frame_time, raymarch_ms, texture_ms, normal_ms, shading_ms, 
		 iterations, sdf_samples, normal_calcs, chunk_count,
		 rm_sdf_sampling, rm_hit_detection, rm_normal_calc, rm_step_size_calc, rm_ray_advancement)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	defer stmt.Close()
	
	for _, m := range metrics {
		// Get raymarch breakdown values with defaults
		var rmSdf, rmHit, rmNormal, rmStep, rmRay float32
		if m.RaymarchBreakdown != nil {
			rmSdf = m.RaymarchBreakdown["sdfSampling"]
			rmHit = m.RaymarchBreakdown["hitDetection"]
			rmNormal = m.RaymarchBreakdown["normalCalc"]
			rmStep = m.RaymarchBreakdown["stepSizeCalc"]
			rmRay = m.RaymarchBreakdown["rayAdvancement"]
		}
		
		_, err = stmt.Exec(
			s.runID, m.Timestamp, m.FPS, m.FrameTime,
			m.Breakdown["raymarch"], m.Breakdown["texture"], 
			m.Breakdown["normal"], m.Breakdown["shading"],
			m.Iterations, m.SdfSamples, m.NormalCalcs, m.ChunkCount,
			rmSdf, rmHit, rmNormal, rmStep, rmRay,
		)
		if err != nil {
			log.Printf("Error inserting metric: %v", err)
		}
		
		// Insert any console errors
		if len(m.Errors) > 0 {
			for _, e := range m.Errors {
				_, err = tx.Exec(
					"INSERT INTO console_errors (run_id, error_type, message, timestamp) VALUES (?, ?, ?, ?)",
					s.runID, e.Type, e.Message, e.Timestamp,
				)
				if err != nil {
					log.Printf("Error inserting console error: %v", err)
				} else {
					log.Printf("Console %s logged: %s", e.Type, e.Message)
				}
			}
		}
	}
	
	tx.Commit()
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, "OK")
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	// TODO: Implement dashboard with Tailwind + Chart.js
	w.Header().Set("Content-Type", "text/html")
	fmt.Fprintf(w, `<!DOCTYPE html>
<html>
<head>
    <title>Performance Dashboard</title>
    <script src="https://cdn.tailwindcss.com"></script>
    <script src="https://cdn.jsdelivr.net/npm/chart.js"></script>
</head>
<body class="bg-gray-100">
    <div class="container mx-auto p-4">
        <h1 class="text-3xl font-bold mb-4">Performance Monitor</h1>
        <div id="charts"></div>
    </div>
</body>
</html>`)
}

func (s *Server) hasStatsForCommit(commit string) bool {
	var count int
	err := s.db.QueryRow("SELECT COUNT(*) FROM runs WHERE commit_hash = ?", commit).Scan(&count)
	return err == nil && count > 0
}

func (s *Server) generateReport() {
	outputFile := s.config.Output
	if outputFile == "" {
		outputFile = fmt.Sprintf("%s-stats.md", s.config.Commit)
	}
	
	report := fmt.Sprintf("# Performance Report - Commit %s\n\n", s.config.Commit)
	report += fmt.Sprintf("Generated: %s\n\n", time.Now().Format("2006-01-02 15:04:05"))
	
	// Get average metrics
	query := `
		SELECT 
			AVG(fps) as avg_fps,
			MIN(fps) as min_fps,
			MAX(fps) as max_fps,
			AVG(frame_time) as avg_frame,
			AVG(raymarch_ms) as avg_raymarch,
			AVG(texture_ms) as avg_texture,
			AVG(normal_ms) as avg_normal,
			AVG(shading_ms) as avg_shading,
			AVG(iterations) as avg_iterations,
			AVG(sdf_samples) as avg_sdf_samples,
			AVG(normal_calcs) as avg_normal_calcs,
			AVG(chunk_count) as avg_chunks,
			AVG(rm_sdf_sampling) as avg_rm_sdf,
			AVG(rm_hit_detection) as avg_rm_hit,
			AVG(rm_normal_calc) as avg_rm_normal,
			AVG(rm_step_size_calc) as avg_rm_step,
			AVG(rm_ray_advancement) as avg_rm_ray
		FROM frame_metrics
		WHERE run_id IN (SELECT id FROM runs WHERE commit_hash = ?)
	`
	
	var avgFPS, minFPS, maxFPS, avgFrame, avgRaymarch, avgTexture, avgNormal, avgShading float64
	var avgIterations, avgSdfSamples, avgNormalCalcs, avgChunks float64
	var avgRmSdf, avgRmHit, avgRmNormal, avgRmStep, avgRmRay float64
	
	err := s.db.QueryRow(query, s.config.Commit).Scan(
		&avgFPS, &minFPS, &maxFPS, &avgFrame,
		&avgRaymarch, &avgTexture, &avgNormal, &avgShading,
		&avgIterations, &avgSdfSamples, &avgNormalCalcs, &avgChunks,
		&avgRmSdf, &avgRmHit, &avgRmNormal, &avgRmStep, &avgRmRay,
	)
	
	if err != nil {
		log.Printf("Error generating report: %v", err)
		return
	}
	
	report += fmt.Sprintf("## Performance Summary\n\n")
	report += fmt.Sprintf("- **Average FPS**: %.1f (min: %.1f, max: %.1f)\n", avgFPS, minFPS, maxFPS)
	report += fmt.Sprintf("- **Average Frame Time**: %.2f ms\n", avgFrame)
	report += fmt.Sprintf("- **Chunks Rendered**: %.0f\n\n", avgChunks)
	
	report += fmt.Sprintf("## Frame Time Breakdown\n\n")
	total := avgRaymarch + avgTexture + avgNormal + avgShading
	report += fmt.Sprintf("| Operation | Time (ms) | Percentage |\n")
	report += fmt.Sprintf("|-----------|-----------|------------|\n")
	report += fmt.Sprintf("| Raymarch  | %.2f | %.1f%% |\n", avgRaymarch, avgRaymarch/total*100)
	report += fmt.Sprintf("| Texture   | %.2f | %.1f%% |\n", avgTexture, avgTexture/total*100)
	report += fmt.Sprintf("| Normal    | %.2f | %.1f%% |\n", avgNormal, avgNormal/total*100)
	report += fmt.Sprintf("| Shading   | %.2f | %.1f%% |\n", avgShading, avgShading/total*100)
	report += fmt.Sprintf("\n")
	report += fmt.Sprintf("## Raymarch Operation Breakdown\n\n")
	totalRm := avgRmSdf + avgRmHit + avgRmNormal + avgRmStep + avgRmRay
	if totalRm > 0 {
		report += fmt.Sprintf("| Raymarch Operation | Time (ms) | Percentage of Raymarch |\n")
		report += fmt.Sprintf("|-------------------|-----------|------------------------|\n")
		report += fmt.Sprintf("| SDF Sampling      | %.2f | %.1f%% |\n", avgRmSdf, avgRmSdf/totalRm*100)
		report += fmt.Sprintf("| Hit Detection     | %.2f | %.1f%% |\n", avgRmHit, avgRmHit/totalRm*100)
		report += fmt.Sprintf("| Normal Calc       | %.2f | %.1f%% |\n", avgRmNormal, avgRmNormal/totalRm*100)
		report += fmt.Sprintf("| Step Size Calc    | %.2f | %.1f%% |\n", avgRmStep, avgRmStep/totalRm*100)
		report += fmt.Sprintf("| Ray Advancement   | %.2f | %.1f%% |\n", avgRmRay, avgRmRay/totalRm*100)
		report += fmt.Sprintf("\n")
	}
	report += fmt.Sprintf("**Average Raymarch Iterations**: %.0f\n", avgIterations)
	report += fmt.Sprintf("**Average SDF Samples**: %.0f\n", avgSdfSamples)
	report += fmt.Sprintf("**Average Normal Calculations**: %.0f\n", avgNormalCalcs)
	
	// Write to file
	err = os.WriteFile(outputFile, []byte(report), 0644)
	if err != nil {
		log.Printf("Error writing report: %v", err)
	} else {
		fmt.Printf("Report written to %s\n", outputFile)
	}
	
	// Also print to stdout
	fmt.Print(report)
}

func getCurrentBranch() string {
	cmd := exec.Command("git", "branch", "--show-current")
	output, err := cmd.Output()
	if err != nil {
		return "unknown"
	}
	return strings.TrimSpace(string(output))
}

func openBrowser(url string) {
	var cmd string
	var args []string
	
	switch runtime.GOOS {
	case "darwin":
		cmd = "open"
		args = []string{url}
	case "windows":
		cmd = "cmd"
		args = []string{"/c", "start", url}
	default: // linux
		cmd = "xdg-open"
		args = []string{url}
	}
	
	exec.Command(cmd, args...).Start()
}