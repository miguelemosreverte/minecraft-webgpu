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
	"sort"
	"strings"
	"time"

	_ "github.com/mattn/go-sqlite3"
)

type Benchmark struct {
	ID          int64       `json:"id"`
	Scenario    string      `json:"scenario"`
	Commit      string      `json:"commit"`
	SourceHash  string      `json:"sourceHash"`
	Timestamp   int64       `json:"timestamp"`
	AvgFPS      float64     `json:"avgFPS"`
	MinFPS      float64     `json:"minFPS"`
	MaxFPS      float64     `json:"maxFPS"`
	FrameTime   float64     `json:"frameTime"`
	LOD         string      `json:"lod"`
	CameraPos   CameraPos   `json:"cameraPos"`
	Screenshot  string      `json:"screenshot"`
	Screenshots []string    `json:"screenshots"` // Multiple screenshots
	TimeSeries  []float64   `json:"timeSeries"`
}

type CameraPos struct {
	X float64 `json:"x"`
	Y float64 `json:"y"`
	Z float64 `json:"z"`
}

type ScenarioGroup struct {
	Scenario      string      `json:"scenario"`
	LOD           string      `json:"lod"`
	AvgFPS        float64     `json:"avgFPS"`
	MinFPS        float64     `json:"minFPS"`
	MaxFPS        float64     `json:"maxFPS"`
	FrameTime     float64     `json:"frameTime"`
	RunCount      int         `json:"runCount"`
	Screenshot    string      `json:"screenshot"`
	Runs          []Benchmark `json:"runs"`
	AvgTimeSeries []float64   `json:"avgTimeSeries"`
}

type CommitSummary struct {
	Commit        string  `json:"commit"`
	Timestamp     int64   `json:"timestamp"`
	AvgFPS        float64 `json:"avgFPS"`
	ScenarioCount int     `json:"scenarioCount"`
	Screenshot    string  `json:"screenshot"`
}

type SourceCodeGroup struct {
	SourceHash    string  `json:"sourceHash"`
	Scenario      string  `json:"scenario"`
	LOD           string  `json:"lod"`
	AvgFPS        float64 `json:"avgFPS"`
	MinFPS        float64 `json:"minFPS"`
	MaxFPS        float64 `json:"maxFPS"`
	FrameTime     float64 `json:"frameTime"`
	RunCount      int     `json:"runCount"`
	CommitCount   int     `json:"commitCount"`
	Commits       []string `json:"commits"`
	Screenshot    string  `json:"screenshot"`
	Runs          []Benchmark `json:"runs"`
	AvgTimeSeries []float64 `json:"avgTimeSeries"`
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

func loadAdditionalScreenshots(db *sql.DB, benchmarkID int64) []string {
	query := `
		SELECT screenshot_data 
		FROM benchmark_screenshots 
		WHERE benchmark_id = ? 
		ORDER BY screenshot_index
	`
	
	rows, err := db.Query(query, benchmarkID)
	if err != nil {
		return nil
	}
	defer rows.Close()
	
	var screenshots []string
	for rows.Next() {
		var screenshotData []byte
		if err := rows.Scan(&screenshotData); err == nil && len(screenshotData) > 0 {
			screenshots = append(screenshots, base64.StdEncoding.EncodeToString(screenshotData))
		}
	}
	return screenshots
}

func loadBenchmarks(db *sql.DB) ([]Benchmark, error) {
	query := `
		SELECT 
			id,
			scenario,
			commit_hash,
			COALESCE(source_hash, '') as source_hash,
			timestamp,
			avg_fps,
			min_fps,
			max_fps,
			frame_time_ms,
			lod_level,
			camera_pos_x,
			camera_pos_y,
			camera_pos_z,
			screenshot_data,
			COALESCE(fps_time_series, '[]') as fps_time_series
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
		var timeSeriesJSON string
		
		err := rows.Scan(
			&b.ID,
			&b.Scenario,
			&b.Commit,
			&b.SourceHash,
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
			&timeSeriesJSON,
		)
		if err != nil {
			log.Printf("Error scanning row: %v", err)
			continue
		}
		
		// Cap FPS values at 120 (anomalies can spike to 4000+)
		const maxReasonableFPS = 120.0
		if b.AvgFPS > maxReasonableFPS {
			b.AvgFPS = maxReasonableFPS
		}
		if b.MinFPS > maxReasonableFPS {
			b.MinFPS = maxReasonableFPS
		}
		if b.MaxFPS > maxReasonableFPS {
			b.MaxFPS = maxReasonableFPS
		}
		
		if len(screenshotData) > 0 {
			b.Screenshot = base64.StdEncoding.EncodeToString(screenshotData)
		}
		
		// Load additional screenshots from the benchmark_screenshots table
		additionalScreenshots := loadAdditionalScreenshots(db, b.ID)
		
		// Combine main screenshot with additional ones
		if b.Screenshot != "" {
			b.Screenshots = append([]string{b.Screenshot}, additionalScreenshots...)
		} else {
			b.Screenshots = additionalScreenshots
		}
		
		// Ensure we always have a main screenshot
		if b.Screenshot == "" && len(b.Screenshots) > 0 {
			b.Screenshot = b.Screenshots[0]
		}
		
		// Parse time series JSON
		if timeSeriesJSON != "" && timeSeriesJSON != "[]" {
			json.Unmarshal([]byte(timeSeriesJSON), &b.TimeSeries)
			// Cap time series values as well
			for i := range b.TimeSeries {
				if b.TimeSeries[i] > maxReasonableFPS {
					b.TimeSeries[i] = maxReasonableFPS
				}
			}
		}
		
		benchmarks = append(benchmarks, b)
	}
	
	return benchmarks, nil
}

func groupBySourceAndScenario(benchmarks []Benchmark) []SourceCodeGroup {
	groupMap := make(map[string]*SourceCodeGroup)
	commitsSeen := make(map[string]map[string]bool) // key -> commits
	
	for _, b := range benchmarks {
		// Group by source hash + scenario + lod
		key := fmt.Sprintf("%s-%s-%s", b.SourceHash, b.Scenario, b.LOD)
		
		if _, exists := groupMap[key]; !exists {
			groupMap[key] = &SourceCodeGroup{
				SourceHash: b.SourceHash,
				Scenario:   b.Scenario,
				LOD:        b.LOD,
				MinFPS:     999999,
				MaxFPS:     0,
				Commits:    []string{},
			}
			commitsSeen[key] = make(map[string]bool)
		}
		
		group := groupMap[key]
		group.Runs = append(group.Runs, b)
		group.RunCount++
		
		// Track unique commits
		if !commitsSeen[key][b.Commit] {
			commitsSeen[key][b.Commit] = true
			group.Commits = append(group.Commits, b.Commit[:7]) // Short commit hash
			group.CommitCount++
		}
		
		// Update aggregated stats
		group.AvgFPS = (group.AvgFPS*float64(group.RunCount-1) + b.AvgFPS) / float64(group.RunCount)
		group.FrameTime = (group.FrameTime*float64(group.RunCount-1) + b.FrameTime) / float64(group.RunCount)
		
		// Track overall min/max across all runs
		if b.MinFPS < group.MinFPS {
			group.MinFPS = b.MinFPS
		}
		if b.MaxFPS > group.MaxFPS {
			group.MaxFPS = b.MaxFPS
		}
		
		// Use first available screenshot
		if group.Screenshot == "" && b.Screenshot != "" {
			group.Screenshot = b.Screenshot
		}
	}
	
	// Calculate averaged time series for each group
	for _, g := range groupMap {
		if len(g.Runs) > 0 {
			// Find max length of time series
			maxLen := 0
			for _, run := range g.Runs {
				if len(run.TimeSeries) > maxLen {
					maxLen = len(run.TimeSeries)
				}
			}
			
			// Average the time series
			if maxLen > 0 {
				g.AvgTimeSeries = make([]float64, maxLen)
				counts := make([]int, maxLen)
				
				for _, run := range g.Runs {
					for i, fps := range run.TimeSeries {
						if i < maxLen {
							g.AvgTimeSeries[i] += fps
							counts[i]++
						}
					}
				}
				
				// Calculate averages
				for i := range g.AvgTimeSeries {
					if counts[i] > 0 {
						g.AvgTimeSeries[i] /= float64(counts[i])
					}
				}
			}
		}
	}
	
	// Convert to slice and sort for consistent ordering
	var groups []SourceCodeGroup
	for _, g := range groupMap {
		groups = append(groups, *g)
	}
	
	// Sort by source hash, scenario name, then by LOD for consistent ordering
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].SourceHash != groups[j].SourceHash {
			return groups[i].SourceHash < groups[j].SourceHash
		}
		if groups[i].Scenario != groups[j].Scenario {
			return groups[i].Scenario < groups[j].Scenario
		}
		return groups[i].LOD < groups[j].LOD
	})
	
	return groups
}

func groupByScenario(benchmarks []Benchmark) []ScenarioGroup {
	groupMap := make(map[string]*ScenarioGroup)
	
	for _, b := range benchmarks {
		key := fmt.Sprintf("%s-%s", b.Scenario, b.LOD)
		
		if _, exists := groupMap[key]; !exists {
			groupMap[key] = &ScenarioGroup{
				Scenario: b.Scenario,
				LOD:      b.LOD,
				MinFPS:   999999,
				MaxFPS:   0,
			}
		}
		
		group := groupMap[key]
		group.Runs = append(group.Runs, b)
		group.RunCount++
		
		// Update aggregated stats
		group.AvgFPS = (group.AvgFPS*float64(group.RunCount-1) + b.AvgFPS) / float64(group.RunCount)
		group.FrameTime = (group.FrameTime*float64(group.RunCount-1) + b.FrameTime) / float64(group.RunCount)
		
		// Track overall min/max across all runs
		if b.MinFPS < group.MinFPS {
			group.MinFPS = b.MinFPS
		}
		if b.MaxFPS > group.MaxFPS {
			group.MaxFPS = b.MaxFPS
		}
		
		// Use first available screenshot
		if group.Screenshot == "" && b.Screenshot != "" {
			group.Screenshot = b.Screenshot
		}
	}
	
	// Calculate averaged time series for each group
	for _, g := range groupMap {
		if len(g.Runs) > 0 {
			// Find max length of time series
			maxLen := 0
			for _, run := range g.Runs {
				if len(run.TimeSeries) > maxLen {
					maxLen = len(run.TimeSeries)
				}
			}
			
			// Average the time series
			if maxLen > 0 {
				g.AvgTimeSeries = make([]float64, maxLen)
				counts := make([]int, maxLen)
				
				for _, run := range g.Runs {
					for i, fps := range run.TimeSeries {
						g.AvgTimeSeries[i] += fps
						counts[i]++
					}
				}
				
				for i := range g.AvgTimeSeries {
					if counts[i] > 0 {
						g.AvgTimeSeries[i] /= float64(counts[i])
					}
				}
			}
		}
	}
	
	// Convert to slice and sort for consistent ordering
	var groups []ScenarioGroup
	for _, g := range groupMap {
		groups = append(groups, *g)
	}
	
	// Sort by scenario name, then by LOD for consistent ordering
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].Scenario != groups[j].Scenario {
			return groups[i].Scenario < groups[j].Scenario
		}
		return groups[i].LOD < groups[j].LOD
	})
	
	return groups
}

func groupByCommit(benchmarks []Benchmark) []CommitSummary {
	commitMap := make(map[string]*CommitSummary)
	scenariosSeen := make(map[string]map[string]bool) // commit -> scenarios
	
	for _, b := range benchmarks {
		if _, exists := commitMap[b.Commit]; !exists {
			commitMap[b.Commit] = &CommitSummary{
				Commit:    b.Commit,
				Timestamp: b.Timestamp,
			}
			scenariosSeen[b.Commit] = make(map[string]bool)
		}
		
		summary := commitMap[b.Commit]
		scenarioKey := fmt.Sprintf("%s-%s", b.Scenario, b.LOD)
		
		// Count unique scenarios
		if !scenariosSeen[b.Commit][scenarioKey] {
			scenariosSeen[b.Commit][scenarioKey] = true
			summary.ScenarioCount++
		}
		
		// Calculate average FPS across all runs
		summary.AvgFPS = (summary.AvgFPS*float64(len(scenariosSeen[b.Commit])-1) + b.AvgFPS) / float64(len(scenariosSeen[b.Commit]))
		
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
            <div class="flex justify-between items-start">
                <div>
                    <h1 class="text-4xl font-bold mb-2">Performance Dashboard</h1>
                    <p class="text-gray-400">Voxel Engine Benchmark Results - All Commits</p>
                </div>
                <div class="flex gap-2">
                    <a href="../index.html" class="bg-blue-600 hover:bg-blue-700 text-white px-4 py-2 rounded transition-colors">
                        Aggregated View
                    </a>
                </div>
            </div>
        </div>
        
        <div class="max-w-5xl mx-auto space-y-4">
`
	
	for i, commit := range commits {
		shortCommit := commit.Commit
		if len(shortCommit) > 7 {
			shortCommit = shortCommit[:7]
		}
		
		screenshotHTML := `<div class="w-48 h-32 bg-gray-700 rounded-l-lg flex items-center justify-center flex-shrink-0">
                    <span class="text-gray-500">No screenshot</span>
                </div>`
		
		if commit.Screenshot != "" {
			screenshotHTML = fmt.Sprintf(`<img src="data:image/png;base64,%s" 
                     alt="Benchmark screenshot" 
                     class="w-48 h-32 object-cover rounded-l-lg flex-shrink-0">`, commit.Screenshot)
		}
		
		timestamp := time.Unix(commit.Timestamp, 0).Format("2006-01-02 15:04")
		
		// Add a "NEW" badge for the most recent commit
		newBadge := ""
		if i == 0 {
			newBadge = `<span class="bg-green-600 text-white text-xs px-2 py-1 rounded ml-2">LATEST</span>`
		}
		
		html += fmt.Sprintf(`
            <a href="commit_%s.html" 
               class="flex bg-gray-800 rounded-lg overflow-hidden hover:bg-gray-700 transition-colors">
                %s
                <div class="flex-1 p-4">
                    <div class="flex items-center mb-2">
                        <h3 class="font-mono text-sm">%s</h3>
                        %s
                    </div>
                    <div class="grid grid-cols-2 gap-4">
                        <div>
                            <div class="text-3xl font-bold">%.1f</div>
                            <div class="text-sm text-gray-500">avg FPS</div>
                        </div>
                        <div>
                            <div class="text-2xl font-semibold">%d</div>
                            <div class="text-sm text-gray-500">scenarios tested</div>
                        </div>
                    </div>
                    <div class="text-xs text-gray-400 mt-3">
                        %s
                    </div>
                </div>
            </a>
`, commit.Commit, screenshotHTML, shortCommit, newBadge, commit.AvgFPS, commit.ScenarioCount, timestamp)
	}
	
	html += `
        </div>
    </div>
</body>
</html>`
	
	return html
}

func generateSourceGroupHTML(sourceGroups []SourceCodeGroup) string {
	return generateSourceGroupHTMLWithPaths(sourceGroups, false)
}

func generateSourceGroupHTMLWithPaths(sourceGroups []SourceCodeGroup, isRoot bool) string {
	if len(sourceGroups) == 0 {
		return "<p>No benchmark data available</p>"
	}
	
	// Determine the correct path for overview link
	overviewPath := "overview.html"
	if isRoot {
		overviewPath = "benchmark-static/overview.html"
	}
	
	// Get source hash for display
	sourceHash := ""
	if len(sourceGroups) > 0 {
		sourceHash = sourceGroups[0].SourceHash
		if len(sourceHash) > 8 {
			sourceHash = sourceHash[:8]
		}
	}
	
	html := fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>Performance Dashboard - Current Source</title>
    <script src="https://cdn.tailwindcss.com"></script>
    <script src="https://cdn.jsdelivr.net/npm/chart.js"></script>
</head>
<body class="bg-gray-900 text-gray-100">
    <div class="container mx-auto px-4 py-8 max-w-7xl">
        <div class="mb-8">
            <div class="flex justify-between items-start mb-4">
                <div>
                    <h1 class="text-4xl font-bold mb-2">Aggregated Performance (Current Source)</h1>
                    <p class="text-gray-400">Source Hash: %s | Showing accumulated statistics across multiple runs</p>
                </div>
                <div class="flex gap-2">
                    <a href="%s" class="bg-blue-600 hover:bg-blue-700 text-white px-4 py-2 rounded transition-colors">View Individual Commits</a>
                </div>
            </div>
        </div>
        
        <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-6 mb-8">
`, sourceHash, overviewPath)
	
	// Generate cards for each scenario
	for _, g := range sourceGroups {
		screenshotHTML := `<div class="w-full h-48 bg-gray-700 rounded-t-lg flex items-center justify-center">
                    <span class="text-gray-500">No screenshot</span>
                </div>`
		
		if g.Screenshot != "" {
			screenshotHTML = fmt.Sprintf(`<img src="data:image/png;base64,%s" 
                     alt="%s" 
                     class="w-full h-48 object-cover rounded-t-lg">`, g.Screenshot, g.Scenario)
		}
		
		// Show commits involved
		commitList := ""
		if len(g.Commits) > 3 {
			commitList = fmt.Sprintf("%s... (+%d more)", strings.Join(g.Commits[:3], ", "), len(g.Commits)-3)
		} else {
			commitList = strings.Join(g.Commits, ", ")
		}
		
		// Generate filename for aggregated scenario page
		scenarioFile := fmt.Sprintf("aggregated_%s_%s.html", g.Scenario, g.LOD)
		
		html += fmt.Sprintf(`
            <a href="benchmark-static/%s" class="block hover:transform hover:scale-105 transition-transform">
                <div class="bg-gray-800 rounded-lg overflow-hidden hover:ring-2 hover:ring-blue-500">
                    %s
                    <div class="p-4">
                        <div class="flex justify-between items-start mb-2">
                            <h3 class="font-semibold text-lg">%s</h3>
                            <span class="text-xs bg-green-600 px-2 py-1 rounded">%d runs</span>
                        </div>
                        <div class="text-sm text-gray-400 mb-2">LOD: %s</div>
                        <div class="flex justify-between items-center">
                            <span class="text-2xl font-bold">%.1f</span>
                            <span class="text-sm text-gray-500">avg FPS</span>
                        </div>
                        <div class="text-xs text-gray-500 mt-2">
                            Frame time: %.2fms
                        </div>
                        <div class="text-xs text-gray-400 mt-1">
                            Range: %.1f - %.1f FPS
                        </div>
                        <div class="text-xs text-gray-400 mt-2">
                            Commits: %s
                        </div>
                    </div>
                </div>
            </a>
`, scenarioFile, screenshotHTML, g.Scenario, g.RunCount, g.LOD, g.AvgFPS, g.FrameTime, g.MinFPS, g.MaxFPS, commitList)
	}
	
	html += `
        </div>
        
        <div class="mb-8">
            <h2 class="text-2xl font-semibold mb-4">Performance Comparison</h2>
            <div class="bg-gray-800 p-4 rounded-lg">
                <div style="min-height: 300px; max-height: 40vh; position: relative;">
                    <canvas id="perfChart"></canvas>
                </div>
            </div>
        </div>
        
        <div class="mb-8">
            <h2 class="text-2xl font-semibold mb-4">FPS Time Series (Averaged)</h2>
            <div class="bg-gray-800 p-4 rounded-lg">
                <div style="min-height: 300px; max-height: 40vh; position: relative;">
                    <canvas id="timeSeriesChart"></canvas>
                </div>
            </div>
        </div>
    </div>
    
    <script>`
	
	// Add chart data
	chartGroups := make([]map[string]interface{}, len(sourceGroups))
	for i, g := range sourceGroups {
		chartGroups[i] = map[string]interface{}{
			"scenario":      g.Scenario,
			"lod":          g.LOD,
			"avgFPS":       g.AvgFPS,
			"minFPS":       g.MinFPS,
			"maxFPS":       g.MaxFPS,
			"frameTime":    g.FrameTime,
			"runCount":     g.RunCount,
			"avgTimeSeries": g.AvgTimeSeries,
		}
	}
	
	groupsJSON, _ := json.Marshal(chartGroups)
	html += fmt.Sprintf(`
        const scenarios = %s;
        
        // Performance comparison chart
        const perfCanvas = document.getElementById('perfChart');
        if (perfCanvas) {
            const perfChart = new Chart(perfCanvas, {
                type: 'bar',
                data: {
                    labels: scenarios.map(s => {
                        if (s.lod === 'default' || s.lod === 'auto') {
                            return s.scenario + ' (' + s.runCount + ' runs)';
                        }
                        return s.scenario + ' [lod:' + s.lod + '] (' + s.runCount + ' runs)';
                    }),
                    datasets: [{
                        label: 'Average FPS',
                        data: scenarios.map(s => s.avgFPS),
                        backgroundColor: 'rgba(34, 197, 94, 0.7)',
                        borderColor: 'rgb(34, 197, 94)',
                        borderWidth: 1
                    }]
                },
                options: {
                    responsive: true,
                    maintainAspectRatio: false,
                    plugins: {
                        legend: {
                            position: 'right',
                        },
                        title: {
                            display: true,
                            text: 'Performance by Scenario (with run counts)'
                        }
                    },
                    scales: {
                        y: {
                            beginAtZero: true,
                            title: {
                                display: true,
                                text: 'Frames Per Second'
                            }
                        }
                    }
                }
            });
        }
        
        // Time series chart
        const timeSeriesCanvas = document.getElementById('timeSeriesChart');
        if (timeSeriesCanvas) {
            const avgTimeSeriesDatasets = scenarios
                .filter(s => s.avgTimeSeries && s.avgTimeSeries.length > 0)
                .map((scenario, idx) => ({
                    label: scenario.lod === 'default' || scenario.lod === 'auto' 
                        ? scenario.scenario + ' (' + scenario.runCount + ' runs avg)'
                        : scenario.scenario + ' [lod:' + scenario.lod + '] (' + scenario.runCount + ' runs avg)',
                    data: scenario.avgTimeSeries.map((fps, i) => ({ x: i * 0.1, y: fps })),
                    borderColor: [
                        'rgb(34, 197, 94)',
                        'rgb(59, 130, 246)',
                        'rgb(251, 191, 36)',
                        'rgb(239, 68, 68)',
                    ][idx %% 4],
                    backgroundColor: 'transparent',
                    tension: 0.1
                }));
            
            if (avgTimeSeriesDatasets.length > 0) {
                new Chart(timeSeriesCanvas, {
                    type: 'line',
                    data: {
                        datasets: avgTimeSeriesDatasets
                    },
                    options: {
                        responsive: true,
                        maintainAspectRatio: false,
                        plugins: {
                            legend: {
                                position: 'right',
                            },
                            title: {
                                display: true,
                                text: 'FPS Over Time (Averaged Across All Runs)'
                            }
                        },
                        scales: {
                            x: {
                                type: 'linear',
                                title: {
                                    display: true,
                                    text: 'Time (seconds)'
                                }
                            },
                            y: {
                                beginAtZero: true,
                                title: {
                                    display: true,
                                    text: 'Frames Per Second'
                                }
                            }
                        }
                    }
                });
            }
        }
    </script>
</body>
</html>`, string(groupsJSON))
	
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
	
	// Group scenarios
	scenarios := groupByScenario(commitBenchmarks)
	
	// Calculate overall stats
	var avgFPS, bestFPS float64
	for _, s := range scenarios {
		avgFPS += s.AvgFPS
		if s.AvgFPS > bestFPS {
			bestFPS = s.AvgFPS
		}
	}
	avgFPS /= float64(len(scenarios))
	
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
            <div class="flex justify-between items-start mb-4">
                <a href="overview.html" class="text-blue-400 hover:text-blue-300">← All Commits</a>
                <div class="flex gap-2">
                    <a href="../index.html" class="text-blue-400 hover:text-blue-300">Aggregated View</a>
                    <a href="overview.html" class="text-blue-400 hover:text-blue-300">All Commits</a>
                </div>
            </div>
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
                <h3 class="text-sm text-gray-400 mb-1">Unique Scenarios</h3>
                <p class="text-2xl font-bold">%d</p>
            </div>
            <div class="bg-gray-800 p-4 rounded-lg">
                <h3 class="text-sm text-gray-400 mb-1">Date</h3>
                <p class="text-lg">%s</p>
            </div>
        </div>
        
        <!-- Reproducibility Info -->
        <div class="bg-gray-800 p-4 rounded-lg mb-6">
            <h3 class="text-sm text-gray-400 mb-2">Reproduce this commit's benchmarks:</h3>
            <div class="font-mono text-sm">
                <span class="text-gray-500">$</span>
                <code class="text-green-400">git checkout %s</code>
            </div>
        </div>
        
        <h2 class="text-2xl font-semibold mb-4">Scenario Performance (Averaged)</h2>
        <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-6 mb-8">
`, shortCommit, commit, avgFPS, bestFPS, len(scenarios), timestamp, commit)
	
	for i, s := range scenarios {
		screenshotHTML := `<div class="w-full h-48 bg-gray-700 rounded-t-lg flex items-center justify-center">
                    <span class="text-gray-500">No screenshot</span>
                </div>`
		
		if s.Screenshot != "" {
			screenshotHTML = fmt.Sprintf(`<img src="data:image/png;base64,%s" 
                     alt="%s" 
                     class="w-full h-48 object-cover rounded-t-lg">`, s.Screenshot, s.Scenario)
		}
		
		// Show run count indicator
		runIndicator := ""
		if s.RunCount > 1 {
			runIndicator = fmt.Sprintf(`<span class="text-xs bg-blue-600 px-2 py-1 rounded">%d runs</span>`, s.RunCount)
		}
		
		html += fmt.Sprintf(`
            <a href="scenario_%s_%d.html" class="block bg-gray-800 rounded-lg overflow-hidden hover:bg-gray-700 transition-colors">
                %s
                <div class="p-4">
                    <div class="flex justify-between items-start mb-2">
                        <h3 class="font-semibold text-lg">%s</h3>
                        %s
                    </div>
                    <div class="text-sm text-gray-400 mb-2">LOD: %s</div>
                    <div class="flex justify-between items-center">
                        <span class="text-2xl font-bold">%.1f</span>
                        <span class="text-sm text-gray-500">avg FPS</span>
                    </div>
                    <div class="text-xs text-gray-500 mt-2">
                        Frame time: %.2fms
                    </div>
                    <div class="text-xs text-gray-400 mt-1">
                        Range: %.1f - %.1f FPS
                    </div>
                </div>
            </a>
`, commit, i, screenshotHTML, s.Scenario, runIndicator, s.LOD, s.AvgFPS, s.FrameTime, s.MinFPS, s.MaxFPS)
	}
	
	// Convert scenarios to JSON for the chart (exclude screenshots for performance)
	chartScenarios := make([]map[string]interface{}, len(scenarios))
	for i, s := range scenarios {
		chartScenarios[i] = map[string]interface{}{
			"scenario":      s.Scenario,
			"lod":           s.LOD,
			"avgFPS":        s.AvgFPS,
			"minFPS":        s.MinFPS,
			"maxFPS":        s.MaxFPS,
			"frameTime":     s.FrameTime,
			"runCount":      s.RunCount,
			"avgTimeSeries": s.AvgTimeSeries,
		}
	}
	scenariosJSON, _ := json.Marshal(chartScenarios)
	
	html += fmt.Sprintf(`
        </div>
        
        <div class="bg-gray-800 p-6 rounded-lg mb-6">
            <h2 class="text-xl font-semibold mb-4">Performance Comparison</h2>
            <div style="min-height: 300px; max-height: 40vh; position: relative;">
                <canvas id="fpsChart"></canvas>
            </div>
        </div>
        
        <div class="bg-gray-800 p-6 rounded-lg">
            <h2 class="text-xl font-semibold mb-4">FPS Time Series (Averaged per Scenario)</h2>
            <div style="min-height: 300px; max-height: 40vh; position: relative;">
                <canvas id="avgTimeSeriesChart"></canvas>
            </div>
        </div>
    </div>
    
    <script>
        // Parse scenarios data
        const scenarios = %s;
        
        console.log('Scenarios data:', scenarios);
        console.log('Number of scenarios:', scenarios.length);
        
        // Performance Comparison Chart with Error Bars
        const perfCanvas = document.getElementById('fpsChart');
        if (perfCanvas) {
            try {
                // Custom plugin for error bars
                const errorBarPlugin = {
                    id: 'errorBars',
                    afterDatasetsDraw(chart) {
                        const ctx = chart.ctx;
                        const meta = chart.getDatasetMeta(0);
                        
                        ctx.save();
                        ctx.strokeStyle = 'rgba(156, 163, 175, 0.6)';
                        ctx.lineWidth = 2;
                        
                        meta.data.forEach((bar, index) => {
                            const scenario = scenarios[index];
                            const x = bar.x;
                            const yMin = chart.scales.y.getPixelForValue(scenario.minFPS);
                            const yMax = chart.scales.y.getPixelForValue(scenario.maxFPS);
                            
                            // Draw vertical line
                            ctx.beginPath();
                            ctx.moveTo(x, yMin);
                            ctx.lineTo(x, yMax);
                            ctx.stroke();
                            
                            // Draw caps
                            const capWidth = 10;
                            ctx.beginPath();
                            // Bottom cap
                            ctx.moveTo(x - capWidth, yMin);
                            ctx.lineTo(x + capWidth, yMin);
                            // Top cap  
                            ctx.moveTo(x - capWidth, yMax);
                            ctx.lineTo(x + capWidth, yMax);
                            ctx.stroke();
                        });
                        
                        ctx.restore();
                    }
                };
                
                const perfChart = new Chart(perfCanvas, {
                    type: 'bar',
                    data: {
                        labels: scenarios.map(s => {
                            if (s.lod === 'default' || s.lod === 'auto') {
                                return s.scenario;
                            }
                            return s.scenario + ' [lod:' + s.lod + ']';
                        }),
                        datasets: [{
                            label: 'Average FPS',
                            data: scenarios.map(s => s.avgFPS),
                            backgroundColor: 'rgba(34, 197, 94, 0.7)',
                            borderColor: 'rgb(34, 197, 94)',
                            borderWidth: 2
                        }]
                    },
                    options: {
                        responsive: true,
                        maintainAspectRatio: false,
                        plugins: {
                            legend: {
                                position: 'right',
                                labels: { color: 'rgb(209, 213, 219)' }
                            },
                            tooltip: {
                                callbacks: {
                                    afterLabel: function(context) {
                                        const scenario = scenarios[context.dataIndex];
                                        return 'Min: ' + scenario.minFPS.toFixed(1) + ' FPS\n' +
                                               'Max: ' + scenario.maxFPS.toFixed(1) + ' FPS\n' +
                                               'Frame Time: ' + scenario.frameTime.toFixed(2) + 'ms\n' +
                                               'Runs: ' + scenario.runCount;
                                    }
                                }
                            }
                        },
                        scales: {
                            x: {
                                ticks: { color: 'rgb(156, 163, 175)' },
                                grid: { color: 'rgb(55, 65, 81)' }
                            },
                            y: {
                                beginAtZero: true,
                                max: 130, // Slightly above our 120 FPS cap for padding
                                ticks: { color: 'rgb(156, 163, 175)' },
                                grid: { color: 'rgb(55, 65, 81)' },
                                title: {
                                    display: true,
                                    text: 'FPS',
                                    color: 'rgb(156, 163, 175)'
                                }
                            }
                        }
                    },
                    plugins: [errorBarPlugin]
                });
                console.log('Performance chart created successfully');
            } catch (error) {
                console.error('Error creating performance chart:', error);
            }
        } else {
            console.error('Could not find fpsChart canvas element');
        }
        
        // Averaged Time Series Chart
        const tsCanvas = document.getElementById('avgTimeSeriesChart');
        if (tsCanvas) {
            try {
                const avgTimeSeriesDatasets = scenarios
                    .filter(s => s.avgTimeSeries && s.avgTimeSeries.length > 0)
                    .map((scenario, idx) => ({
                        label: scenario.lod === 'default' || scenario.lod === 'auto' 
                            ? scenario.scenario 
                            : scenario.scenario + ' [lod:' + scenario.lod + ']',
                        data: scenario.avgTimeSeries.map((fps, i) => ({ x: i * 0.1, y: fps })),
                        borderColor: [
                            'rgb(34, 197, 94)',
                            'rgb(59, 130, 246)',
                            'rgb(239, 68, 68)',
                            'rgb(251, 191, 36)',
                            'rgb(168, 85, 247)'
                        ][idx %% 5],
                        backgroundColor: 'transparent',
                        borderWidth: 2,
                        pointRadius: 0,
                        tension: 0.1
                    }));
                
                console.log('Time series datasets:', avgTimeSeriesDatasets);
                
                if (avgTimeSeriesDatasets.length > 0) {
                    const tsChart = new Chart(tsCanvas, {
                type: 'line',
                data: { datasets: avgTimeSeriesDatasets },
                options: {
                    responsive: true,
                    maintainAspectRatio: false,
                    interaction: {
                        mode: 'index',
                        intersect: false
                    },
                    plugins: {
                        legend: {
                            position: 'right',
                            labels: { color: 'rgb(209, 213, 219)' }
                        },
                        tooltip: {
                            callbacks: {
                                title: (items) => 'Time: ' + items[0].parsed.x.toFixed(1) + 's',
                                label: (item) => item.dataset.label + ': ' + item.parsed.y.toFixed(1) + ' FPS'
                            }
                        }
                    },
                    scales: {
                        x: {
                            type: 'linear',
                            title: {
                                display: true,
                                text: 'Time (seconds)',
                                color: 'rgb(156, 163, 175)'
                            },
                            ticks: { color: 'rgb(156, 163, 175)' },
                            grid: { color: 'rgb(55, 65, 81)' }
                        },
                        y: {
                            title: {
                                display: true,
                                text: 'FPS',
                                color: 'rgb(156, 163, 175)'
                            },
                            ticks: { color: 'rgb(156, 163, 175)' },
                            grid: { color: 'rgb(55, 65, 81)' }
                        }
                    }
                }
            });
            console.log('Time series chart created successfully');
                } else {
                    tsCanvas.parentElement.innerHTML += 
                        '<p class="text-gray-500 text-center mt-4">No time series data available</p>';
                }
            } catch (error) {
                console.error('Error creating time series chart:', error);
            }
        } else {
            console.error('Could not find avgTimeSeriesChart canvas element');
        }
    </script>
</body>
</html>`, string(scenariosJSON))
	
	return html
}

func generateScenarioHTML(commit string, scenarioIndex int, benchmarks []Benchmark) string {
	// Filter benchmarks for this commit
	var commitBenchmarks []Benchmark
	for _, b := range benchmarks {
		if b.Commit == commit {
			commitBenchmarks = append(commitBenchmarks, b)
		}
	}
	
	// Group scenarios
	scenarios := groupByScenario(commitBenchmarks)
	
	if scenarioIndex >= len(scenarios) {
		return ""
	}
	
	scenario := scenarios[scenarioIndex]
	shortCommit := commit
	if len(shortCommit) > 7 {
		shortCommit = shortCommit[:7]
	}
	
	// Build the exact command for reproducibility
	lodParam := ""
	if scenario.LOD != "" && scenario.LOD != "default" {
		lodParam = fmt.Sprintf(" --lod %s", scenario.LOD)
	}
	
	html := fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>%s - %s - Performance Details</title>
    <script src="https://cdn.tailwindcss.com"></script>
    <script src="https://cdn.jsdelivr.net/npm/chart.js"></script>
    <script defer src="https://cdn.jsdelivr.net/npm/alpinejs@3.x.x/dist/cdn.min.js"></script>
</head>
<body class="bg-gray-900 text-gray-100">
    <div class="container mx-auto px-4 py-8 max-w-7xl">
        <div class="mb-8">
            <a href="commit_%s.html" class="text-blue-400 hover:text-blue-300 mb-4 inline-block">← Back to Commit</a>
            <h1 class="text-4xl font-bold mb-2">Scenario Details</h1>
            <p class="text-xl text-gray-400">%s (LOD: %s) - Commit %s</p>
        </div>
        
        <!-- Reproducibility Commands -->
        <div class="bg-gray-800 p-4 rounded-lg mb-6">
            <h3 class="text-sm text-gray-400 mb-2">📊 Reproduce benchmark results:</h3>
            <div class="font-mono text-sm space-y-2 mb-4">
                <div class="flex items-center">
                    <span class="text-gray-500 mr-2">$</span>
                    <code class="text-green-400">git checkout %s</code>
                </div>
                <div class="flex items-center">
                    <span class="text-gray-500 mr-2">$</span>
                    <code class="text-green-400">cargo run --release -- --benchmark --scenario %s%s --duration 3</code>
                </div>
            </div>
            
            <h3 class="text-sm text-gray-400 mb-2 mt-4">🎮 Interactive exploration:</h3>
            <div class="font-mono text-sm space-y-2">
                <div class="flex items-center">
                    <span class="text-gray-500 mr-2">$</span>
                    <code class="text-blue-400">cargo run --release -- --scenario %s%s</code>
                </div>
            </div>
            <p class="text-xs text-gray-500 mt-2">Controls: WASD to move • Mouse to look • L to cycle LOD • ESC to release mouse</p>
        </div>
        
        <div class="grid grid-cols-2 md:grid-cols-5 gap-4 mb-8">
            <div class="bg-gray-800 p-4 rounded-lg">
                <h3 class="text-sm text-gray-400 mb-1">Avg FPS</h3>
                <p class="text-2xl font-bold">%.1f</p>
            </div>
            <div class="bg-gray-800 p-4 rounded-lg">
                <h3 class="text-sm text-gray-400 mb-1">Min FPS</h3>
                <p class="text-2xl font-bold">%.1f</p>
            </div>
            <div class="bg-gray-800 p-4 rounded-lg">
                <h3 class="text-sm text-gray-400 mb-1">Max FPS</h3>
                <p class="text-2xl font-bold">%.1f</p>
            </div>
            <div class="bg-gray-800 p-4 rounded-lg">
                <h3 class="text-sm text-gray-400 mb-1">Frame Time</h3>
                <p class="text-2xl font-bold">%.2fms</p>
            </div>
            <div class="bg-gray-800 p-4 rounded-lg">
                <h3 class="text-sm text-gray-400 mb-1">Total Runs</h3>
                <p class="text-2xl font-bold">%d</p>
            </div>
        </div>
        
        <h2 class="text-2xl font-semibold mb-4">Individual Runs</h2>
        <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-6 mb-8">
`, scenario.Scenario, scenario.LOD, commit, scenario.Scenario, scenario.LOD, shortCommit,
   commit, scenario.Scenario, lodParam, scenario.Scenario, lodParam,
   scenario.AvgFPS, scenario.MinFPS, scenario.MaxFPS, scenario.FrameTime, scenario.RunCount)
	
	// Display each individual run
	for i, run := range scenario.Runs {
		screenshotHTML := `<div class="w-full h-48 bg-gray-700 rounded-t-lg flex items-center justify-center">
                    <span class="text-gray-500">No screenshot</span>
                </div>`
		
		// Check if we have multiple screenshots
		if len(run.Screenshots) > 1 {
			// Create a carousel for multiple screenshots
			screenshotHTML = fmt.Sprintf(`<div class="relative w-full h-48 bg-gray-700 rounded-t-lg overflow-hidden" x-data="{ currentSlide: 0, totalSlides: %d }">
                    <div class="flex transition-transform duration-300" :style="'transform: translateX(-' + (currentSlide * 100) + '%%)'">`, len(run.Screenshots))
			
			for j, screenshot := range run.Screenshots {
				screenshotHTML += fmt.Sprintf(`
                        <img src="data:image/png;base64,%s" 
                             alt="Run %d - View %d" 
                             class="w-full h-48 object-cover flex-shrink-0">`, screenshot, i+1, j+1)
			}
			
			screenshotHTML += `
                    </div>
                    <button @click="currentSlide = (currentSlide - 1 + totalSlides) % totalSlides" 
                            class="absolute left-2 top-1/2 -translate-y-1/2 bg-black/50 text-white p-1 rounded hover:bg-black/70">
                        <svg class="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                            <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M15 19l-7-7 7-7"></path>
                        </svg>
                    </button>
                    <button @click="currentSlide = (currentSlide + 1) % totalSlides" 
                            class="absolute right-2 top-1/2 -translate-y-1/2 bg-black/50 text-white p-1 rounded hover:bg-black/70">
                        <svg class="w-4 h-4" fill="none" stroke="currentColor" viewBox="0 0 24 24">
                            <path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 5l7 7-7 7"></path>
                        </svg>
                    </button>
                    <div class="absolute bottom-2 left-1/2 -translate-x-1/2 flex space-x-1">
                        <template x-for="(_, index) in Array(totalSlides).fill()" :key="index">
                            <button @click="currentSlide = index" 
                                    :class="currentSlide === index ? 'bg-white' : 'bg-white/50'"
                                    class="w-2 h-2 rounded-full transition-colors"></button>
                        </template>
                    </div>
                </div>`
		} else if run.Screenshot != "" {
			screenshotHTML = fmt.Sprintf(`<img src="data:image/png;base64,%s" 
                     alt="Run %d" 
                     class="w-full h-48 object-cover rounded-t-lg">`, run.Screenshot, i+1)
		}
		
		runTime := time.Unix(run.Timestamp, 0).Format("15:04:05")
		
		html += fmt.Sprintf(`
            <div class="bg-gray-800 rounded-lg overflow-hidden">
                %s
                <div class="p-4">
                    <h3 class="font-semibold text-lg mb-2">Run #%d</h3>
                    <div class="text-xs text-gray-400 mb-3">%s</div>
                    <div class="space-y-2">
                        <div class="flex justify-between">
                            <span class="text-sm text-gray-400">Avg FPS:</span>
                            <span class="font-mono">%.1f</span>
                        </div>
                        <div class="flex justify-between">
                            <span class="text-sm text-gray-400">Min FPS:</span>
                            <span class="font-mono">%.1f</span>
                        </div>
                        <div class="flex justify-between">
                            <span class="text-sm text-gray-400">Max FPS:</span>
                            <span class="font-mono">%.1f</span>
                        </div>
                        <div class="flex justify-between">
                            <span class="text-sm text-gray-400">Frame Time:</span>
                            <span class="font-mono">%.2fms</span>
                        </div>
                    </div>
                </div>
            </div>
`, screenshotHTML, i+1, runTime, run.AvgFPS, run.MinFPS, run.MaxFPS, run.FrameTime)
	}
	
	// Convert runs to JSON for the chart (exclude screenshots)
	chartRuns := make([]map[string]interface{}, len(scenario.Runs))
	for i, r := range scenario.Runs {
		chartRuns[i] = map[string]interface{}{
			"scenario":   r.Scenario,
			"avgFPS":     r.AvgFPS,
			"minFPS":     r.MinFPS,
			"maxFPS":     r.MaxFPS,
			"frameTime":  r.FrameTime,
			"timeSeries": r.TimeSeries,
		}
	}
	runsJSON, _ := json.Marshal(chartRuns)
	
	html += fmt.Sprintf(`
        </div>
        
        <div class="bg-gray-800 p-6 rounded-lg mb-6">
            <h2 class="text-xl font-semibold mb-4">Run-to-Run Performance</h2>
            <div style="min-height: 300px; max-height: 40vh; position: relative;">
                <canvas id="runChart"></canvas>
            </div>
        </div>
        
        <div class="bg-gray-800 p-6 rounded-lg">
            <h2 class="text-xl font-semibold mb-4">FPS Time Series (Per Run)</h2>
            <div style="min-height: 300px; max-height: 40vh; position: relative;">
                <canvas id="timeSeriesChart"></canvas>
            </div>
        </div>
    </div>
    
    <script>
        const runs = %s;
        
        const ctx = document.getElementById('runChart').getContext('2d');
        new Chart(ctx, {
            type: 'line',
            data: {
                labels: runs.map((r, i) => 'Run #' + (i + 1)),
                datasets: [{
                    label: 'Average FPS',
                    data: runs.map(r => r.avgFPS),
                    borderColor: 'rgb(34, 197, 94)',
                    backgroundColor: 'rgba(34, 197, 94, 0.1)',
                    tension: 0.1
                }, {
                    label: 'Min FPS',
                    data: runs.map(r => r.minFPS),
                    borderColor: 'rgb(239, 68, 68)',
                    backgroundColor: 'rgba(239, 68, 68, 0.1)',
                    tension: 0.1
                }, {
                    label: 'Max FPS',
                    data: runs.map(r => r.maxFPS),
                    borderColor: 'rgb(59, 130, 246)',
                    backgroundColor: 'rgba(59, 130, 246, 0.1)',
                    tension: 0.1
                }]
            },
            options: {
                responsive: true,
                maintainAspectRatio: false,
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
        
        // Time Series Chart
        const timeSeriesCtx = document.getElementById('timeSeriesChart').getContext('2d');
        
        // Prepare time series data
        const timeSeriesDatasets = runs.map((run, idx) => {
            const data = run.timeSeries || [];
            return {
                label: 'Run #' + (idx + 1),
                data: data.map((fps, i) => ({ x: i * 0.1, y: fps })), // Assuming 10Hz sampling
                borderColor: [
                    'rgb(34, 197, 94)',
                    'rgb(59, 130, 246)',
                    'rgb(239, 68, 68)',
                    'rgb(251, 191, 36)',
                    'rgb(168, 85, 247)'
                ][idx %% 5],
                backgroundColor: 'transparent',
                borderWidth: 2,
                pointRadius: 0,
                tension: 0.1
            };
        }).filter(ds => ds.data.length > 0);
        
        if (timeSeriesDatasets.length > 0) {
            new Chart(timeSeriesCtx, {
                type: 'line',
                data: { datasets: timeSeriesDatasets },
                options: {
                    responsive: true,
                    maintainAspectRatio: false,
                    interaction: {
                        mode: 'index',
                        intersect: false
                    },
                    plugins: {
                        legend: {
                            position: 'right',
                            labels: { color: 'rgb(209, 213, 219)' }
                        },
                        tooltip: {
                            callbacks: {
                                title: (items) => 'Time: ' + items[0].parsed.x.toFixed(1) + 's',
                                label: (item) => item.dataset.label + ': ' + item.parsed.y.toFixed(1) + ' FPS'
                            }
                        }
                    },
                    scales: {
                        x: {
                            type: 'linear',
                            title: {
                                display: true,
                                text: 'Time (seconds)',
                                color: 'rgb(156, 163, 175)'
                            },
                            ticks: { color: 'rgb(156, 163, 175)' },
                            grid: { color: 'rgb(55, 65, 81)' }
                        },
                        y: {
                            title: {
                                display: true,
                                text: 'FPS',
                                color: 'rgb(156, 163, 175)'
                            },
                            ticks: { color: 'rgb(156, 163, 175)' },
                            grid: { color: 'rgb(55, 65, 81)' }
                        }
                    }
                }
            });
        } else {
            document.getElementById('timeSeriesChart').parentElement.innerHTML += 
                '<p class="text-gray-500 text-center mt-4">No time series data available</p>';
        }
    </script>
</body>
</html>`, string(runsJSON))
	
	return html
}

// generateAggregatedScenarioHTML generates a detail page for a specific scenario across all commits
func generateAggregatedScenarioHTML(db *sql.DB, scenario string, lod string, benchmarks []Benchmark) string {
	// Filter benchmarks for this scenario+lod combination
	var scenarioBenchmarks []Benchmark
	for _, b := range benchmarks {
		if b.Scenario == scenario && b.LOD == lod {
			scenarioBenchmarks = append(scenarioBenchmarks, b)
		}
	}
	
	if len(scenarioBenchmarks) == 0 {
		return "<p>No data available for this scenario</p>"
	}
	
	// Group by commit for display
	commitGroups := make(map[string][]Benchmark)
	for _, b := range scenarioBenchmarks {
		commitGroups[b.Commit] = append(commitGroups[b.Commit], b)
	}
	
	// Calculate aggregate statistics
	var totalFPS, minFPS, maxFPS float64
	minFPS = scenarioBenchmarks[0].MinFPS
	maxFPS = scenarioBenchmarks[0].MaxFPS
	
	for _, b := range scenarioBenchmarks {
		totalFPS += b.AvgFPS
		if b.MinFPS < minFPS {
			minFPS = b.MinFPS
		}
		if b.MaxFPS > maxFPS {
			maxFPS = b.MaxFPS
		}
	}
	avgFPS := totalFPS / float64(len(scenarioBenchmarks))
	
	// Get screenshots from most recent run (including additional screenshots)
	var screenshots []string
	var mostRecentBenchmark Benchmark
	
	// Find the most recent benchmark with screenshots
	for _, b := range scenarioBenchmarks {
		if b.Screenshot != "" {
			mostRecentBenchmark = b
			break // scenarioBenchmarks should already be sorted by timestamp desc
		}
	}
	
	// Load additional screenshots if we have a benchmark with a main screenshot
	if mostRecentBenchmark.Screenshot != "" && db != nil {
		// Load additional screenshots from the benchmark_screenshots table
		additionalScreenshots := loadAdditionalScreenshots(db, mostRecentBenchmark.ID)
		
		// Combine main screenshot with additional ones
		screenshots = append([]string{mostRecentBenchmark.Screenshot}, additionalScreenshots...)
	} else if mostRecentBenchmark.Screenshot != "" {
		// If no db connection, just use main screenshot
		screenshots = []string{mostRecentBenchmark.Screenshot}
	}
	
	// Generate screenshot HTML (carousel if multiple, single image if one)
	screenshotHTML := `<div class="w-full h-64 bg-gray-700 rounded-lg flex items-center justify-center">
                    <span class="text-gray-500">No screenshot</span>
                </div>`
	
	if len(screenshots) > 0 {
		if len(screenshots) == 1 {
			// Single screenshot
			screenshotHTML = fmt.Sprintf(`<img src="data:image/png;base64,%s" 
					 alt="Benchmark screenshot" 
					 class="w-full h-64 object-cover rounded-lg">`, screenshots[0])
		} else {
			// Multiple screenshots - create carousel
			screenshotHTML = fmt.Sprintf(`
				<div x-data="{ currentSlide: 0, totalSlides: %d }" class="relative">
					<div class="overflow-hidden rounded-lg">
						<div class="flex transition-transform duration-300" 
							 :style="'transform: translateX(-' + (currentSlide * 100) + '%%)'">
							`, len(screenshots))
			
			for _, screenshot := range screenshots {
				screenshotHTML += fmt.Sprintf(`
					<div class="w-full flex-shrink-0">
						<img src="data:image/png;base64,%s" 
							 alt="Benchmark screenshot" 
							 class="w-full h-64 object-cover">
					</div>`, screenshot)
			}
			
			screenshotHTML += `
						</div>
					</div>
					
					<!-- Navigation buttons -->
					<button @click="currentSlide = (currentSlide - 1 + totalSlides) % totalSlides" 
							class="absolute left-2 top-1/2 -translate-y-1/2 bg-black/50 hover:bg-black/70 text-white p-2 rounded-full">
						<svg class="w-6 h-6" fill="none" stroke="currentColor" viewBox="0 0 24 24">
							<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M15 19l-7-7 7-7"></path>
						</svg>
					</button>
					<button @click="currentSlide = (currentSlide + 1) % totalSlides" 
							class="absolute right-2 top-1/2 -translate-y-1/2 bg-black/50 hover:bg-black/70 text-white p-2 rounded-full">
						<svg class="w-6 h-6" fill="none" stroke="currentColor" viewBox="0 0 24 24">
							<path stroke-linecap="round" stroke-linejoin="round" stroke-width="2" d="M9 5l7 7-7 7"></path>
						</svg>
					</button>
					
					<!-- Dots indicator -->
					<div class="absolute bottom-2 left-1/2 -translate-x-1/2 flex space-x-2">
						<template x-for="i in totalSlides" :key="i">
							<button @click="currentSlide = i - 1" 
									:class="currentSlide === i - 1 ? 'bg-white' : 'bg-white/50'" 
									class="w-2 h-2 rounded-full transition-colors"></button>
						</template>
					</div>
				</div>`
		}
	}
	
	// Sort commits by timestamp (newest first)
	var sortedCommits []string
	for commit := range commitGroups {
		sortedCommits = append(sortedCommits, commit)
	}
	
	// Sort by first benchmark timestamp in each commit group
	for i := 0; i < len(sortedCommits)-1; i++ {
		for j := i + 1; j < len(sortedCommits); j++ {
			if commitGroups[sortedCommits[i]][0].Timestamp < commitGroups[sortedCommits[j]][0].Timestamp {
				sortedCommits[i], sortedCommits[j] = sortedCommits[j], sortedCommits[i]
			}
		}
	}
	
	html := fmt.Sprintf(`<!DOCTYPE html>
<html lang="en">
<head>
    <meta charset="UTF-8">
    <meta name="viewport" content="width=device-width, initial-scale=1.0">
    <title>%s (LOD: %s) - Aggregated Results</title>
    <script src="https://cdn.tailwindcss.com"></script>
    <script src="https://cdn.jsdelivr.net/npm/chart.js"></script>
    <script defer src="https://unpkg.com/alpinejs@3.x.x/dist/cdn.min.js"></script>
</head>
<body class="bg-gray-900 text-gray-100">
    <div class="container mx-auto px-4 py-8 max-w-7xl">
        <div class="mb-8">
            <div class="flex justify-between items-start mb-4">
                <a href="../index.html" class="text-blue-400 hover:text-blue-300">← Aggregated View</a>
                <div class="flex gap-2">
                    <a href="overview.html" class="text-blue-400 hover:text-blue-300">All Commits</a>
                </div>
            </div>
            <h1 class="text-4xl font-bold mb-2">%s</h1>
            <p class="text-xl text-gray-400">LOD: %s | %d total runs across %d commits</p>
        </div>
        
        <div class="bg-gray-800 rounded-lg p-4 mb-6">
            <h3 class="text-lg font-semibold mb-3">📊 Reproduce this benchmark:</h3>
            <code class="text-sm text-green-400 block bg-gray-900 p-3 rounded mb-3">cargo run --release -- --benchmark --scenario %s --lod %s --duration 3</code>
            
            <h3 class="text-lg font-semibold mb-3 mt-4">🎮 Interactive/Sandbox mode:</h3>
            <code class="text-sm text-blue-400 block bg-gray-900 p-3 rounded mb-2">cargo run --release -- --scenario %s --lod %s</code>
            <p class="text-xs text-gray-500 mt-2">Use WASD to move, mouse to look around, L to cycle LOD modes, ESC to release mouse</p>
        </div>
        
        <div class="grid grid-cols-1 lg:grid-cols-2 gap-8 mb-8">
            <div>
                %s
            </div>
            <div class="bg-gray-800 rounded-lg p-6">
                <h3 class="text-xl font-semibold mb-4">Aggregate Statistics</h3>
                <div class="grid grid-cols-3 gap-4">
                    <div>
                        <div class="text-3xl font-bold text-green-400">%.1f</div>
                        <div class="text-sm text-gray-500">Avg FPS</div>
                    </div>
                    <div>
                        <div class="text-2xl font-semibold text-yellow-400">%.1f</div>
                        <div class="text-sm text-gray-500">Min FPS</div>
                    </div>
                    <div>
                        <div class="text-2xl font-semibold text-blue-400">%.1f</div>
                        <div class="text-sm text-gray-500">Max FPS</div>
                    </div>
                </div>
                <div class="mt-4 pt-4 border-t border-gray-700">
                    <div class="text-sm text-gray-400">
                        <p>Total Runs: %d</p>
                        <p>Unique Commits: %d</p>
                    </div>
                </div>
            </div>
        </div>
        
        <div class="mb-8">
            <h2 class="text-2xl font-bold mb-4">Performance Over Time</h2>
            <div class="bg-gray-800 rounded-lg p-6">
                <canvas id="timeSeriesChart" width="400" height="200"></canvas>
            </div>
        </div>
        
        <div>
            <h2 class="text-2xl font-bold mb-4">Runs by Commit</h2>
            <div class="space-y-4">`, scenario, lod, scenario, lod, len(scenarioBenchmarks), len(commitGroups),
		scenario, lod, scenario, lod, screenshotHTML, avgFPS, minFPS, maxFPS, len(scenarioBenchmarks), len(commitGroups))
	
	// Add commit groups
	for _, commit := range sortedCommits {
		runs := commitGroups[commit]
		shortCommit := commit
		if len(shortCommit) > 7 {
			shortCommit = shortCommit[:7]
		}
		
		timestamp := time.Unix(runs[0].Timestamp, 0).Format("2006-01-02 15:04:05")
		
		// Find the scenario index for this specific scenario in this commit
		// Group benchmarks by scenario for this commit to find the index
		scenarioIndex := -1
		var commitScenarios []string
		scenarioSeen := make(map[string]bool)
		
		for _, b := range benchmarks {
			if b.Commit == commit {
				key := fmt.Sprintf("%s_%s", b.Scenario, b.LOD)
				if !scenarioSeen[key] {
					scenarioSeen[key] = true
					commitScenarios = append(commitScenarios, key)
				}
			}
		}
		
		targetKey := fmt.Sprintf("%s_%s", scenario, lod)
		for i, key := range commitScenarios {
			if key == targetKey {
				scenarioIndex = i
				break
			}
		}
		
		// Get screenshots for thumbnail display
		var thumbnailHTML string
		if runs[0].Screenshot != "" {
			// Load additional screenshots if available
			var allScreenshots []string
			if db != nil {
				additionalScreenshots := loadAdditionalScreenshots(db, runs[0].ID)
				allScreenshots = append([]string{runs[0].Screenshot}, additionalScreenshots...)
			} else {
				allScreenshots = []string{runs[0].Screenshot}
			}
			
			// Create thumbnail grid (show up to 3 screenshots)
			thumbnailHTML = `<div class="flex gap-2 mb-4">`
			maxThumbnails := 3
			if len(allScreenshots) < maxThumbnails {
				maxThumbnails = len(allScreenshots)
			}
			
			for i := 0; i < maxThumbnails; i++ {
				thumbnailHTML += fmt.Sprintf(`
					<img src="data:image/png;base64,%s" 
						 alt="Screenshot %d" 
						 class="w-24 h-16 object-cover rounded">`, allScreenshots[i], i+1)
			}
			
			if len(allScreenshots) > 3 {
				thumbnailHTML += fmt.Sprintf(`
					<div class="w-24 h-16 bg-gray-700 rounded flex items-center justify-center text-sm text-gray-400">
						+%d more
					</div>`, len(allScreenshots)-3)
			}
			thumbnailHTML += `</div>`
		}
		
		html += fmt.Sprintf(`
                <div class="bg-gray-800 rounded-lg p-6 hover:bg-gray-750 transition-colors">
                    %s
                    <div class="flex justify-between items-start mb-4">
                        <div>
                            <a href="scenario_%s_%d.html" class="font-mono text-lg text-blue-400 hover:text-blue-300">%s</a>
                            <p class="text-sm text-gray-400 mt-1">%s | %d run(s)</p>
                        </div>
                        <div class="text-right">
                            <div class="text-2xl font-bold">%.1f FPS</div>
                            <div class="text-sm text-gray-500">average</div>
                        </div>
                    </div>`, thumbnailHTML, commit, scenarioIndex, shortCommit, timestamp, len(runs), runs[0].AvgFPS)
		
		// Add individual runs if more than one
		if len(runs) > 1 {
			html += `<div class="mt-4 pt-4 border-t border-gray-700">
                        <p class="text-sm text-gray-400 mb-2">Individual runs:</p>
                        <div class="grid grid-cols-2 md:grid-cols-4 gap-2">`
			
			for i, run := range runs {
				runTime := time.Unix(run.Timestamp, 0).Format("15:04:05")
				html += fmt.Sprintf(`
                            <div class="text-sm">
                                <span class="text-gray-500">Run %d:</span>
                                <span class="text-gray-300">%.1f FPS</span>
                                <span class="text-gray-600">(%s)</span>
                            </div>`, i+1, run.AvgFPS, runTime)
			}
			
			html += `</div>
                    </div>`
		}
		
		html += `</div>`
	}
	
	html += `
            </div>
        </div>
    </div>
    
    <script>
        // Prepare time series data
        const timeSeriesData = [`
	
	// Add time series data
	for _, b := range scenarioBenchmarks {
		html += fmt.Sprintf(`{
            timestamp: %d,
            avgFPS: %.2f,
            commit: '%s'
        },`, b.Timestamp, b.AvgFPS, b.Commit[:7])
	}
	
	html += `];
        
        // Create time series chart
        if (timeSeriesData.length > 0) {
            const ctx = document.getElementById('timeSeriesChart').getContext('2d');
            new Chart(ctx, {
                type: 'line',
                data: {
                    labels: timeSeriesData.map(d => new Date(d.timestamp * 1000).toLocaleString()),
                    datasets: [{
                        label: 'Average FPS',
                        data: timeSeriesData.map(d => d.avgFPS),
                        borderColor: 'rgb(34, 197, 94)',
                        backgroundColor: 'rgba(34, 197, 94, 0.1)',
                        tension: 0.1
                    }]
                },
                options: {
                    responsive: true,
                    maintainAspectRatio: false,
                    plugins: {
                        legend: {
                            labels: { color: 'rgb(156, 163, 175)' }
                        },
                        tooltip: {
                            callbacks: {
                                afterLabel: function(context) {
                                    return 'Commit: ' + timeSeriesData[context.dataIndex].commit;
                                }
                            }
                        }
                    },
                    scales: {
                        y: {
                            beginAtZero: true,
                            ticks: { color: 'rgb(156, 163, 175)' },
                            grid: { color: 'rgba(107, 114, 128, 0.3)' }
                        },
                        x: {
                            ticks: { color: 'rgb(156, 163, 175)' },
                            grid: { color: 'rgba(107, 114, 128, 0.3)' }
                        }
                    }
                }
            });
        }
    </script>
</body>
</html>`
	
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
	
	// Generate source-based grouping view (the real stats)
	sourceGroups := groupBySourceAndScenario(benchmarks)
	fmt.Printf("Found %d unique source+scenario combinations\n", len(sourceGroups))
	
	// Generate overview.html (all commits view - original hierarchy)
	overviewHTML := generateIndexHTML(commits)
	overviewPath := filepath.Join(outputDir, "overview.html")
	if err := os.WriteFile(overviewPath, []byte(overviewHTML), 0644); err != nil {
		return fmt.Errorf("failed to write overview.html: %v", err)
	}
	fmt.Printf("Generated %s (all commits view)\n", overviewPath)
	
	// Filter for current source code only
	var currentSourceGroups []SourceCodeGroup
	latestSourceHash := ""
	if len(sourceGroups) > 0 {
		// Get the most recent source hash (from most recent benchmark)
		var mostRecentTime int64
		for _, g := range sourceGroups {
			for _, run := range g.Runs {
				if run.Timestamp > mostRecentTime {
					mostRecentTime = run.Timestamp
					latestSourceHash = g.SourceHash
				}
			}
		}
		
		// Get all groups for this source hash
		for _, g := range sourceGroups {
			if g.SourceHash == latestSourceHash {
				currentSourceGroups = append(currentSourceGroups, g)
			}
		}
	}
	
	// Generate the source-based view for index.html
	sourceBasedHTML := ""
	if len(currentSourceGroups) > 0 {
		sourceBasedHTML = generateSourceGroupHTMLWithPaths(currentSourceGroups, true) // true because this will be at root
		fmt.Printf("Generated source-based view with %d scenarios for latest source hash\n", len(currentSourceGroups))
	}
	
	// Note: commits are already sorted by timestamp (newest first)
	
	// Generate individual commit pages and scenario detail pages
	var latestCommitHTML string
	for i, commit := range commits {
		commitHTML := generateCommitHTML(commit.Commit, benchmarks)
		if commitHTML != "" {
			// Save as regular commit page
			commitPath := filepath.Join(outputDir, fmt.Sprintf("commit_%s.html", commit.Commit))
			if err := os.WriteFile(commitPath, []byte(commitHTML), 0644); err != nil {
				return fmt.Errorf("failed to write commit page: %v", err)
			}
			shortCommit := commit.Commit
			if len(shortCommit) > 7 {
				shortCommit = shortCommit[:7]
			}
			fmt.Printf("Generated page for commit %s\n", shortCommit)
			
			// Save the latest commit HTML for index
			if i == 0 {
				latestCommitHTML = commitHTML
			}
			
			// Generate scenario detail pages for this commit
			var commitBenchmarks []Benchmark
			for _, b := range benchmarks {
				if b.Commit == commit.Commit {
					commitBenchmarks = append(commitBenchmarks, b)
				}
			}
			
			scenarios := groupByScenario(commitBenchmarks)
			for i := range scenarios {
				scenarioHTML := generateScenarioHTML(commit.Commit, i, benchmarks)
				if scenarioHTML != "" {
					scenarioPath := filepath.Join(outputDir, fmt.Sprintf("scenario_%s_%d.html", commit.Commit, i))
					if err := os.WriteFile(scenarioPath, []byte(scenarioHTML), 0644); err != nil {
						return fmt.Errorf("failed to write scenario page: %v", err)
					}
				}
			}
		}
	}
	
	// Generate aggregated scenario pages (for clicking from aggregated view)
	uniqueScenarios := make(map[string]bool)
	for _, g := range sourceGroups {
		key := fmt.Sprintf("%s_%s", g.Scenario, g.LOD)
		if !uniqueScenarios[key] {
			uniqueScenarios[key] = true
			
			scenarioHTML := generateAggregatedScenarioHTML(db, g.Scenario, g.LOD, benchmarks)
			if scenarioHTML != "" {
				filename := fmt.Sprintf("aggregated_%s_%s.html", g.Scenario, g.LOD)
				scenarioPath := filepath.Join(outputDir, filename)
				if err := os.WriteFile(scenarioPath, []byte(scenarioHTML), 0644); err != nil {
					return fmt.Errorf("failed to write aggregated scenario page: %v", err)
				}
				fmt.Printf("Generated aggregated scenario page: %s\n", filename)
			}
		}
	}
	
	// Write the source-based view as index.html (or fall back to latest commit if no source view)
	htmlToUse := sourceBasedHTML
	if htmlToUse == "" {
		htmlToUse = latestCommitHTML
	}
	
	if htmlToUse != "" {
		indexPath := filepath.Join(outputDir, "index.html")
		if err := os.WriteFile(indexPath, []byte(htmlToUse), 0644); err != nil {
			return fmt.Errorf("failed to write index.html: %v", err)
		}
		fmt.Printf("Generated %s (source-based view with true run counts)\n", indexPath)
		
		// Adjust paths for root level index.html
		rootHTML := htmlToUse
		// Fix scenario links to point into benchmark-static
		rootHTML = strings.ReplaceAll(rootHTML, `href="scenario_`, `href="benchmark-static/scenario_`)
		// Fix commit links
		rootHTML = strings.ReplaceAll(rootHTML, `href="commit_`, `href="benchmark-static/commit_`)
		// Note: overview link is already correct from generateSourceGroupHTMLWithPaths when isRoot=true
		// Fix index link (self-reference stays at root)
		rootHTML = strings.ReplaceAll(rootHTML, `href="benchmark-static/index.html"`, `href="index.html"`)
		
		// Backup existing root index.html
		rootIndex := "index.html"
		if _, err := os.Stat(rootIndex); err == nil {
			backupPath := "index.html.backup"
			os.Rename(rootIndex, backupPath)
			fmt.Printf("Backed up existing index.html to %s\n", backupPath)
		}
		
		// Write the adjusted HTML to root
		if err := os.WriteFile(rootIndex, []byte(rootHTML), 0644); err != nil {
			return fmt.Errorf("failed to write root index: %v", err)
		}
		fmt.Printf("📊 Dashboard available at: %s (shows latest commit)\n", rootIndex)
	}
	
	return nil
}

func printUsage() {
	fmt.Println("Usage: go run benchmark.go [OPTIONS]")
	fmt.Println()
	fmt.Println("Options:")
	fmt.Println("  -run              Run benchmarks")
	fmt.Println("  -generate         Generate static HTML site from database")
	fmt.Println("  -all              Run benchmarks and generate site (auto-commits)")
	fmt.Println("  -rerun-recent N   Re-run benchmarks for N most recent commits")
	fmt.Println("  -scenario string  Benchmark scenario (chunk-near, chunk-far, sdf)")
	fmt.Println("  -lod string       LOD level (near, far)")
	fmt.Println("  -duration int     Benchmark duration in seconds (default 3)")
	fmt.Println("  -output string    Output directory for static site (default 'benchmark-static')")
	fmt.Println("  -no-commit        Skip auto-commit before benchmarking")
	fmt.Println()
	fmt.Println("Examples:")
	fmt.Println("  go run benchmark.go -all                    # Run all benchmarks and generate site")
	fmt.Println("  go run benchmark.go -run -scenario sdf      # Run SDF benchmark")
	fmt.Println("  go run benchmark.go -generate               # Generate static site only")
	fmt.Println("  go run benchmark.go -rerun-recent 5         # Re-benchmark last 5 commits")
	fmt.Println()
	fmt.Println("Notes:")
	fmt.Println("  - Running benchmarks auto-commits with 'wip:' prefix unless -no-commit is used")
	fmt.Println("  - The root index.html shows the latest commit's benchmarks")
	fmt.Println("  - overview.html shows all commits")
	fmt.Println("  - Re-running recent commits improves statistical confidence")
}

func autoCommit() error {
	// Check if there are uncommitted changes
	cmd := exec.Command("git", "diff", "--quiet")
	if err := cmd.Run(); err == nil {
		// No changes to commit
		return nil
	}
	
	// Get current timestamp for unique commit message
	timestamp := time.Now().Format("20060102-150405")
	commitMsg := fmt.Sprintf("wip: benchmark run %s", timestamp)
	
	fmt.Println("📝 Auto-committing current changes...")
	
	// Stage all changes
	cmd = exec.Command("git", "add", "-A")
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to stage changes: %v", err)
	}
	
	// Commit with wip tag
	cmd = exec.Command("git", "commit", "-m", commitMsg)
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to commit: %v", err)
	}
	
	fmt.Printf("✅ Committed as: %s\n", commitMsg)
	return nil
}

func getRecentCommits(n int) ([]string, error) {
	// Get the N most recent commit hashes
	cmd := exec.Command("git", "log", fmt.Sprintf("-%d", n), "--format=%H")
	output, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("failed to get recent commits: %v", err)
	}
	
	lines := strings.Split(strings.TrimSpace(string(output)), "\n")
	var commits []string
	for _, line := range lines {
		if line != "" {
			commits = append(commits, line)
		}
	}
	
	return commits, nil
}

func rerunRecentCommits(numCommits int, duration int) error {
	commits, err := getRecentCommits(numCommits)
	if err != nil {
		return err
	}
	
	fmt.Printf("\n🔄 Re-running benchmarks for %d recent commits...\n", len(commits))
	fmt.Println("════════════════════════════════════════════")
	
	// Get current commit to restore later
	currentCmd := exec.Command("git", "rev-parse", "HEAD")
	currentCommitBytes, err := currentCmd.Output()
	if err != nil {
		return fmt.Errorf("failed to get current commit: %v", err)
	}
	currentCommit := strings.TrimSpace(string(currentCommitBytes))
	
	// Define standard benchmark scenarios
	scenarios := []struct {
		scenario string
		lod      string
	}{
		{"chunk-near", "near"},
		{"chunk-far", "far"},
		{"sdf", ""},
	}
	
	for i, commit := range commits {
		shortCommit := commit
		if len(shortCommit) > 7 {
			shortCommit = shortCommit[:7]
		}
		
		fmt.Printf("\n📌 [%d/%d] Checking out commit %s...\n", i+1, len(commits), shortCommit)
		
		// Checkout the commit
		cmd := exec.Command("git", "checkout", commit)
		if err := cmd.Run(); err != nil {
			log.Printf("Failed to checkout %s: %v", shortCommit, err)
			continue
		}
		
		// Build at this commit
		fmt.Printf("🔨 Building at %s...\n", shortCommit)
		cmd = exec.Command("cargo", "build", "--release")
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		if err := cmd.Run(); err != nil {
			log.Printf("Failed to build at %s: %v", shortCommit, err)
			continue
		}
		
		// Run benchmarks for this commit
		fmt.Printf("📊 Running benchmarks for %s...\n", shortCommit)
		for _, s := range scenarios {
			if err := runBenchmark(s.scenario, s.lod, duration); err != nil {
				log.Printf("Benchmark %s at %s failed: %v", s.scenario, shortCommit, err)
			}
			time.Sleep(1 * time.Second)
		}
		
		fmt.Printf("✅ Completed benchmarks for %s\n", shortCommit)
	}
	
	// Restore original commit
	fmt.Printf("\n🔙 Restoring original commit %s...\n", currentCommit[:7])
	cmd := exec.Command("git", "checkout", currentCommit)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to restore original commit: %v", err)
	}
	
	// Rebuild at original commit
	fmt.Println("🔨 Rebuilding at original commit...")
	cmd = exec.Command("cargo", "build", "--release")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("failed to rebuild at original commit: %v", err)
	}
	
	fmt.Println("\n✅ Re-run of recent commits complete!")
	return nil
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
		noCommit      = flag.Bool("no-commit", false, "Skip auto-commit")
		rerunRecent   = flag.Int("rerun-recent", 0, "Re-run benchmarks for N most recent commits")
		help          = flag.Bool("help", false, "Show usage")
	)
	
	flag.Parse()
	
	if *help || (!*runBenchmarks && !*generateSite && !*runAll && *rerunRecent == 0) {
		printUsage()
		return
	}
	
	// Handle re-running recent commits
	if *rerunRecent > 0 {
		if err := rerunRecentCommits(*rerunRecent, *duration); err != nil {
			log.Fatalf("Failed to re-run recent commits: %v", err)
		}
		// After re-running, generate the site
		*generateSite = true
	}
	
	// Auto-commit unless disabled
	if (*runBenchmarks || *runAll) && !*noCommit {
		if err := autoCommit(); err != nil {
			log.Printf("Warning: Auto-commit failed: %v", err)
			// Continue anyway - user might have already committed
		}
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
		fmt.Printf("📊 Dashboard available at:\n")
		fmt.Printf("   - index.html (latest commit)\n")
		fmt.Printf("   - %s/overview.html (all commits)\n", *outputDir)
	}
}