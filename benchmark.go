package main

import (
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

type Benchmark struct {
	Scenario   string    `json:"scenario"`
	Commit     string    `json:"commit"`
	Timestamp  int64     `json:"timestamp"`
	AvgFPS     float64   `json:"avgFPS"`
	MinFPS     float64   `json:"minFPS"`
	MaxFPS     float64   `json:"maxFPS"`
	FrameTime  float64   `json:"frameTime"`
	LOD        string    `json:"lod"`
	CameraPos  CameraPos `json:"cameraPos"`
	Screenshot string    `json:"screenshot"`
}

type CameraPos struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	Z float64 `json:"z"`
}

type CommitSummary struct {
	Commit        string  `json:"commit"`
	Timestamp     int64   `json:"timestamp"`
	AvgFPS        float64 `json:"avgFPS"`
	ScenarioCount int     `json:"scenarioCount"`
	Screenshot    string  `json:"screenshot"`
}

func runBenchmark(scenario, lod string, duration int) error {
	fmt.Printf("\n📊 Running benchmark: scenario=%s, lod=%s, duration=%ds\n", scenario, lod, duration)
	
	args := []string{"run", "--release", "--"}
	args = append(args, "--benchmark")
	
	if scenario != "" {
		args = append(args, "--scenario", scenario)
	}
	if lod != "" {
		args = append(args, "--lod", lod)
	}
	args = append(args, "--duration", fmt.Sprintf("%d", duration))
	
	cmd := exec.Command("cargo", args...)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	
	return cmd.Run()
}

func loadBenchmarks(db *sql.DB) ([]Benchmark, error) {
	query := `
		SELECT 
			scenario,
			commit_hash,
			timestamp,
			avg_fps,
			min_fps,
			max_fps,
			frame_time_ms,
			lod_level,
			camera_pos_x,
			camera_pos_y,
			camera_pos_z,
			screenshot_data
		FROM benchmark_results 
		ORDER BY timestamp DESC
	`
	
	rows, err := db.Query(query)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	
	var benchmarks []Benchmark
	for rows.Next() {
		var b Benchmark
		var screenshotData []byte
		
		err := rows.Scan(
			&b.Scenario,
			&b.Commit,
			&b.Timestamp,
			&b.AvgFPS,
			&b.MinFPS,
			&b.MaxFPS,
			&b.FrameTime,
			&b.LOD,
			&b.CameraPos.X,
			&b.CameraPos.Y,
			&b.CameraPos.Z,
			&screenshotData,
		)
		if err != nil {
			log.Printf("Error scanning row: %v", err)
			continue
		}
		
		if len(screenshotData) > 0 {
			b.Screenshot = base64.StdEncoding.EncodeToString(screenshotData)
		}
		
		benchmarks = append(benchmarks, b)
	}
	
	return benchmarks, nil
}

func groupByCommit(benchmarks []Benchmark) []CommitSummary {
	commitMap := make(map[string]*CommitSummary)
	
	for _, b := range benchmarks {
		if _, exists := commitMap[b.Commit]; !exists {
			commitMap[b.Commit] = &CommitSummary{
				Commit:    b.Commit,
				Timestamp: b.Timestamp,
			}
		}
		
		summary := commitMap[b.Commit]
		summary.AvgFPS = (summary.AvgFPS*float64(summary.ScenarioCount) + b.AvgFPS) / float64(summary.ScenarioCount+1)
		summary.ScenarioCount++
		
		// Use first available screenshot
		if summary.Screenshot == "" && b.Screenshot != "" {
			summary.Screenshot = b.Screenshot
		}
	}
	
	// Convert to slice and sort by timestamp
	var summaries []CommitSummary
	for _, s := range commitMap {
		summaries = append(summaries, *s)
	}
	
	// Sort by timestamp (newest first)
	for i := 0; i < len(summaries)-1; i++ {
		for j := i + 1; j < len(summaries); j++ {
			if summaries[i].Timestamp < summaries[j].Timestamp {
				summaries[i], summaries[j] = summaries[j], summaries[i]
			}
		}
	}
	
	return summaries
}

func generateIndexHTML(commits []CommitSummary) string {
	html := `<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>Performance Dashboard</title>
    <script src="https://cdn.tailwindcss.com"></script>
</head>
<body class="bg-gray-900 text-gray-100">
    <div class="container mx-auto px-4 py-8 max-w-7xl">
        <div class="mb-8">
            <h1 class="text-4xl font-bold mb-2">Performance Dashboard</h1>
            <p class="text-gray-400">Voxel Engine Benchmark Results</p>
        </div>
        
        <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-6">
`
	
	for _, commit := range commits {
		shortCommit := commit.Commit
		if len(shortCommit) > 7 {
			shortCommit = shortCommit[:7]
		}
		
		screenshotHTML := `<div class="w-full h-48 bg-gray-700 rounded-t-lg flex items-center justify-center">
                    <span class="text-gray-500">No screenshot</span>
                </div>`
		
		if commit.Screenshot != "" {
			screenshotHTML = fmt.Sprintf(`<img src="data:image/png;base64,%s" 
                     alt="Benchmark screenshot" 
                     class="w-full h-48 object-cover rounded-t-lg">`, commit.Screenshot)
		}
		
		timestamp := time.Unix(commit.Timestamp, 0).Format("2006-01-02 15:04")
		
		html += fmt.Sprintf(`
            <a href="commit_%s.html" 
               class="block bg-gray-800 rounded-lg overflow-hidden hover:bg-gray-700 transition-colors">
                %s
                <div class="p-4">
                    <h3 class="font-mono text-sm mb-2">%s</h3>
                    <div class="flex justify-between items-center mb-2">
                        <span class="text-2xl font-bold">%.1f</span>
                        <span class="text-sm text-gray-500">avg FPS</span>
                    </div>
                    <div class="text-sm text-gray-400">
                        %d scenarios
                    </div>
                    <div class="text-xs text-gray-500 mt-2">
                        %s
                    </div>
                </div>
            </a>
`, commit.Commit, screenshotHTML, shortCommit, commit.AvgFPS, commit.ScenarioCount, timestamp)
	}
	
	html += `
        </div>
    </div>
</body>
</html>`
	
	return html
}

func generateCommitHTML(commit string, benchmarks []Benchmark) string {
	// Filter benchmarks for this commit
	var commitBenchmarks []Benchmark
	for _, b := range benchmarks {
		if b.Commit == commit {
			commitBenchmarks = append(commitBenchmarks, b)
		}
	}
	
	if len(commitBenchmarks) == 0 {
		return ""
	}
	
	// Calculate stats
	var avgFPS, bestFPS float64
	for _, b := range commitBenchmarks {
		avgFPS += b.AvgFPS
		if b.AvgFPS > bestFPS {
			bestFPS = b.AvgFPS
		}
	}
	avgFPS /= float64(len(commitBenchmarks))
	
	shortCommit := commit
	if len(shortCommit) > 7 {
		shortCommit = shortCommit[:7]
	}
	
	timestamp := time.Unix(commitBenchmarks[0].Timestamp, 0).Format("2006-01-02")
	
	html := fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>Commit %s - Performance Dashboard</title>
    <script src="https://cdn.tailwindcss.com"></script>
    <script src="https://cdn.jsdelivr.net/npm/chart.js"></script>
</head>
<body class="bg-gray-900 text-gray-100">
    <div class="container mx-auto px-4 py-8 max-w-7xl">
        <div class="mb-8">
            <a href="index.html" class="text-blue-400 hover:text-blue-300 mb-4 inline-block">← Back to Overview</a>
            <h1 class="text-4xl font-bold mb-2">Commit Details</h1>
            <p class="font-mono text-xl text-gray-400">%s</p>
        </div>
        
        <div class="grid grid-cols-2 md:grid-cols-4 gap-4 mb-8">
            <div class="bg-gray-800 p-4 rounded-lg">
                <h3 class="text-sm text-gray-400 mb-1">Avg FPS</h3>
                <p class="text-2xl font-bold">%.1f</p>
            </div>
            <div class="bg-gray-800 p-4 rounded-lg">
                <h3 class="text-sm text-gray-400 mb-1">Best FPS</h3>
                <p class="text-2xl font-bold">%.1f</p>
            </div>
            <div class="bg-gray-800 p-4 rounded-lg">
                <h3 class="text-sm text-gray-400 mb-1">Scenarios</h3>
                <p class="text-2xl font-bold">%d</p>
            </div>
            <div class="bg-gray-800 p-4 rounded-lg">
                <h3 class="text-sm text-gray-400 mb-1">Date</h3>
                <p class="text-lg">%s</p>
            </div>
        </div>
        
        <h2 class="text-2xl font-semibold mb-4">Benchmark Scenarios</h2>
        <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-6 mb-8">
`, shortCommit, commit, avgFPS, bestFPS, len(commitBenchmarks), timestamp)
	
	for _, b := range commitBenchmarks {
		screenshotHTML := `<div class="w-full h-48 bg-gray-700 rounded-t-lg flex items-center justify-center">
                    <span class="text-gray-500">No screenshot</span>
                </div>`
		
		if b.Screenshot != "" {
			screenshotHTML = fmt.Sprintf(`<img src="data:image/png;base64,%s" 
                     alt="%s" 
                     class="w-full h-48 object-cover rounded-t-lg">`, b.Screenshot, b.Scenario)
		}
		
		html += fmt.Sprintf(`
            <div class="bg-gray-800 rounded-lg overflow-hidden">
                %s
                <div class="p-4">
                    <h3 class="font-semibold text-lg mb-2">%s</h3>
                    <div class="text-sm text-gray-400 mb-2">LOD: %s</div>
                    <div class="flex justify-between items-center">
                        <span class="text-2xl font-bold">%.1f</span>
                        <span class="text-sm text-gray-500">FPS</span>
                    </div>
                    <div class="text-xs text-gray-500 mt-2">
                        Frame time: %.2fms
                    </div>
                    <div class="text-xs text-gray-500">
                        Min: %.1f | Max: %.1f
                    </div>
                </div>
            </div>
`, screenshotHTML, b.Scenario, b.LOD, b.AvgFPS, b.FrameTime, b.MinFPS, b.MaxFPS)
	}
	
	// Convert benchmarks to JSON for the chart
	benchmarksJSON, _ := json.Marshal(commitBenchmarks)
	
	html += fmt.Sprintf(`
        </div>
        
        <div class="bg-gray-800 p-6 rounded-lg">
            <h2 class="text-xl font-semibold mb-4">Performance Comparison</h2>
            <canvas id="fpsChart"></canvas>
        </div>
    </div>
    
    <script>
        const benchmarks = %s;
        
        const ctx = document.getElementById('fpsChart').getContext('2d');
        new Chart(ctx, {
            type: 'bar',
            data: {
                labels: benchmarks.map(b => b.scenario + '-' + b.lod),
                datasets: [{
                    label: 'Average FPS',
                    data: benchmarks.map(b => b.avgFPS),
                    backgroundColor: 'rgba(34, 197, 94, 0.8)'
                }, {
                    label: 'Min FPS',
                    data: benchmarks.map(b => b.minFPS),
                    backgroundColor: 'rgba(239, 68, 68, 0.8)'
                }]
            },
            options: {
                responsive: true,
                plugins: {
                    legend: {
                        labels: { color: 'rgb(209, 213, 219)' }
                    }
                },
                scales: {
                    x: {
                        ticks: { color: 'rgb(156, 163, 175)' },
                        grid: { color: 'rgb(55, 65, 81)' }
                    },
                    y: {
                        ticks: { color: 'rgb(156, 163, 175)' },
                        grid: { color: 'rgb(55, 65, 81)' }
                    }
                }
            }
        });
    </script>
</body>
</html>`, string(benchmarksJSON))
	
	return html
}

func generateStaticSite(db *sql.DB, outputDir string) error {
	// Create output directory
	if err := os.MkdirAll(outputDir, 0755); err != nil {
		return fmt.Errorf("failed to create output directory: %v", err)
	}
	
	// Load all benchmarks
	benchmarks, err := loadBenchmarks(db)
	if err != nil {
		return fmt.Errorf("failed to load benchmarks: %v", err)
	}
	
	fmt.Printf("Loaded %d benchmark results\n", len(benchmarks))
	
	// Group by commit
	commits := groupByCommit(benchmarks)
	fmt.Printf("Found %d unique commits\n", len(commits))
	
	// Generate index.html
	indexHTML := generateIndexHTML(commits)
	indexPath := filepath.Join(outputDir, "index.html")
	if err := os.WriteFile(indexPath, []byte(indexHTML), 0644); err != nil {
		return fmt.Errorf("failed to write index.html: %v", err)
	}
	fmt.Printf("Generated %s\n", indexPath)
	
	// Generate individual commit pages
	for _, commit := range commits {
		commitHTML := generateCommitHTML(commit.Commit, benchmarks)
		if commitHTML != "" {
			commitPath := filepath.Join(outputDir, fmt.Sprintf("commit_%s.html", commit.Commit))
			if err := os.WriteFile(commitPath, []byte(commitHTML), 0644); err != nil {
				return fmt.Errorf("failed to write commit page: %v", err)
			}
			shortCommit := commit.Commit
			if len(shortCommit) > 7 {
				shortCommit = shortCommit[:7]
			}
			fmt.Printf("Generated page for commit %s\n", shortCommit)
		}
	}
	
	return nil
}

func printUsage() {
	fmt.Println("Usage: go run benchmark.go [OPTIONS]")
	fmt.Println()
	fmt.Println("Options:")
	fmt.Println("  -run              Run benchmarks")
	fmt.Println("  -generate         Generate static HTML site from database")
	fmt.Println("  -all              Run benchmarks and generate site")
	fmt.Println("  -scenario string  Benchmark scenario (chunk-near, chunk-far, sdf)")
	fmt.Println("  -lod string       LOD level (near, far)")
	fmt.Println("  -duration int     Benchmark duration in seconds (default 3)")
	fmt.Println("  -output string    Output directory for static site (default 'benchmark-static')")
	fmt.Println()
	fmt.Println("Examples:")
	fmt.Println("  go run benchmark.go -all                    # Run all benchmarks and generate site")
	fmt.Println("  go run benchmark.go -run -scenario sdf      # Run SDF benchmark")
	fmt.Println("  go run benchmark.go -generate               # Generate static site only")
}

func main() {
	var (
		runBenchmarks = flag.Bool("run", false, "Run benchmarks")
		generateSite  = flag.Bool("generate", false, "Generate static site")
		runAll        = flag.Bool("all", false, "Run benchmarks and generate site")
		scenario      = flag.String("scenario", "", "Benchmark scenario")
		lod           = flag.String("lod", "", "LOD level")
		duration      = flag.Int("duration", 3, "Benchmark duration in seconds")
		outputDir     = flag.String("output", "benchmark-static", "Output directory for static site")
		help          = flag.Bool("help", false, "Show usage")
	)
	
	flag.Parse()
	
	if *help || (!*runBenchmarks && !*generateSite && !*runAll) {
		printUsage()
		return
	}
	
	// Build the project first if running benchmarks
	if *runBenchmarks || *runAll {
		fmt.Println("🔨 Building in release mode...")
		cmd := exec.Command("cargo", "build", "--release")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			log.Fatalf("Failed to build: %v", err)
		}
		
		if *scenario != "" {
			// Run specific scenario
			if err := runBenchmark(*scenario, *lod, *duration); err != nil {
				log.Printf("Benchmark failed: %v", err)
			}
		} else {
			// Run all default scenarios
			scenarios := []struct {
				scenario string
				lod      string
			}{
				{"chunk-near", "near"},
				{"chunk-far", "far"},
				{"sdf", ""},
			}
			
			for _, s := range scenarios {
				if err := runBenchmark(s.scenario, s.lod, *duration); err != nil {
					log.Printf("Benchmark %s failed: %v", s.scenario, err)
				}
				time.Sleep(1 * time.Second)
			}
		}
		
		fmt.Println("\n✅ Benchmarks complete!")
	}
	
	// Generate static site if requested
	if *generateSite || *runAll {
		fmt.Println("\n🌐 Generating static HTML dashboard...")
		
		// Open database
		db, err := sql.Open("sqlite3", "perfmon.db")
		if err != nil {
			log.Fatalf("Failed to open database: %v", err)
		}
		defer db.Close()
		
		// Generate site
		if err := generateStaticSite(db, *outputDir); err != nil {
			log.Fatalf("Failed to generate site: %v", err)
		}
		
		fmt.Printf("\n✅ Static site generated in '%s' directory\n", *outputDir)
		fmt.Printf("📊 Open %s/index.html to view the dashboard\n", *outputDir)
	}
}