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
	TimeSeries []float64 `json:"timeSeries"`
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
                    <a href="index.html" class="bg-blue-600 hover:bg-blue-700 text-white px-4 py-2 rounded transition-colors">
                        Latest Commit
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
                    <a href="index.html" class="text-blue-400 hover:text-blue-300">Latest</a>
                    <a href="overview.html" class="text-blue-400 hover:text-blue-300">Overview</a>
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
            <canvas id="fpsChart"></canvas>
        </div>
        
        <div class="bg-gray-800 p-6 rounded-lg">
            <h2 class="text-xl font-semibold mb-4">FPS Time Series (Averaged per Scenario)</h2>
            <canvas id="avgTimeSeriesChart"></canvas>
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
            <h3 class="text-sm text-gray-400 mb-2">Reproduce these results:</h3>
            <div class="font-mono text-sm space-y-2">
                <div class="flex items-center">
                    <span class="text-gray-500 mr-2">$</span>
                    <code class="text-green-400">git checkout %s</code>
                </div>
                <div class="flex items-center">
                    <span class="text-gray-500 mr-2">$</span>
                    <code class="text-green-400">cargo run --release -- --benchmark --scenario %s%s --duration 3</code>
                </div>
            </div>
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
   commit, scenario.Scenario, lodParam,
   scenario.AvgFPS, scenario.MinFPS, scenario.MaxFPS, scenario.FrameTime, scenario.RunCount)
	
	// Display each individual run
	for i, run := range scenario.Runs {
		screenshotHTML := `<div class="w-full h-48 bg-gray-700 rounded-t-lg flex items-center justify-center">
                    <span class="text-gray-500">No screenshot</span>
                </div>`
		
		if run.Screenshot != "" {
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
            <canvas id="runChart"></canvas>
        </div>
        
        <div class="bg-gray-800 p-6 rounded-lg">
            <h2 class="text-xl font-semibold mb-4">FPS Time Series (Per Run)</h2>
            <canvas id="timeSeriesChart"></canvas>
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
	
	// Generate overview.html (all commits view)
	overviewHTML := generateIndexHTML(commits)
	overviewPath := filepath.Join(outputDir, "overview.html")
	if err := os.WriteFile(overviewPath, []byte(overviewHTML), 0644); err != nil {
		return fmt.Errorf("failed to write overview.html: %v", err)
	}
	fmt.Printf("Generated %s\n", overviewPath)
	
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
	
	// Write the latest commit as index.html with adjusted paths
	if latestCommitHTML != "" {
		indexPath := filepath.Join(outputDir, "index.html")
		if err := os.WriteFile(indexPath, []byte(latestCommitHTML), 0644); err != nil {
			return fmt.Errorf("failed to write index.html: %v", err)
		}
		fmt.Printf("Generated %s (latest commit view)\n", indexPath)
		
		// Adjust paths for root level index.html
		rootHTML := latestCommitHTML
		// Fix scenario links to point into benchmark-static
		rootHTML = strings.ReplaceAll(rootHTML, `href="scenario_`, `href="benchmark-static/scenario_`)
		// Fix commit links
		rootHTML = strings.ReplaceAll(rootHTML, `href="commit_`, `href="benchmark-static/commit_`)
		// Fix overview link
		rootHTML = strings.ReplaceAll(rootHTML, `href="overview.html"`, `href="benchmark-static/overview.html"`)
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