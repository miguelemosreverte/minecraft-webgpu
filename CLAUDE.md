# Project Context and AI Workflow

## Valve Protocol: Monotonic Code Improvement Workflow

### Overview
This document defines the Valve Protocol - a system ensuring that all code changes move KPIs forward, never backward. Like a one-way valve in engineering, changes can only flow in the direction of improvement.

### Core Principle
**Every code change must maintain or improve ALL existing metrics. Regressions are blocked at the system level.**

## Project KPIs and Baselines

### Current Metrics
- [x] Test Coverage: 0% (No tests implemented yet)
- [x] Performance: Benchmark system implemented! Run `./run_benchmarks.sh`
- [x] Code Quality Score: 4 warnings from clippy (reduced from 5)
- [x] Test Count: 3 benchmark scenarios (chunk-near, chunk-far, sdf)
- [x] Build Time: 0.14s (release mode)
- [x] Bundle Size: 4.6MB (binary size)

### Goals for This Session
- [x] Implement comprehensive benchmark system with scenario testing
- [x] Add LOD (Level of Detail) control for different rendering modes
- [x] Create SQLite-based performance tracking with screenshots
- [x] Build Go + Tailwind web dashboard for results visualization

### Completed Improvements
- **Benchmark System**: Full scenario-based testing framework with CLI parameters
- **LOD Modes**: Implemented near/far/auto LOD with configurable chunk grid sizes
- **Performance Database**: SQLite storage with commit tracking and screenshots
- **Web Dashboard**: Go backend with Tailwind UI for viewing benchmark results
- **Reproducibility**: Camera position/rotation storage for exact test reproduction

## Workflow Rules for AI Agents

### 1. Before Making Any Changes
- Read all existing documentation
- Check current test coverage
- Run existing tests to establish baseline
- Review recent commits for context

### 2. When Implementing Changes
Follow this strict order:
1. **Write tests first** (TDD approach)
2. **Implement minimal code** to pass tests
3. **Refactor** only if all metrics improve
4. **Document** changes in this file

### 3. Code Change Checklist
Before considering any change complete:
- [ ] All existing tests pass
- [ ] New tests added for new functionality
- [ ] No performance regression
- [ ] Code follows project style guide
- [ ] Documentation updated if needed

### 4. Continuous Improvement Rules
- **Small increments**: Make many small improvements rather than large changes
- **Test everything**: If it's not tested, it doesn't exist
- **Measure first**: Before optimizing, measure current state
- **Lock in gains**: Once improved, update baselines

## AI-Specific Instructions

### For Claude Code
- Use TodoWrite to track all tasks
- Consolidate project understanding in this file
- Run tests after every significant change
- Use --continue flag to maintain context across sessions

### For Gemini CLI
- Read this file first to understand project state
- Follow the same workflow as Claude
- Update metrics section after improvements
- Use checkpointing to save progress

## Session Management

### Starting a Session
```bash
# 1. Check project status
npm test
npm run lint

# 2. Review this document
cat CLAUDE.md

# 3. Set session goals (update Goals section above)
```

### During the Session
```bash
# Continuous validation
npm test -- --watch
npm run lint -- --watch

# Before each commit
npm test -- --coverage
npm run build
```

### Ending a Session
```bash
# 1. Run full test suite
npm test -- --coverage

# 2. Update metrics in this file

# 3. Commit with descriptive message
git add -A
git commit -m "feat: [description] - Coverage: X%, Tests: +N"
```

## Project-Specific Context

### Architecture Overview
- **Language**: Rust
- **Graphics API**: WebGPU (wgpu 0.19)
- **Window System**: winit 0.29
- **Math Library**: cgmath 0.18
- **Rendering**: Voxel-based signed distance field (SDF) renderer
- **Performance Monitoring**: Tracy profiler + SQLite database + Go server

### Key Dependencies
- `wgpu`: WebGPU implementation for graphics rendering
- `winit`: Cross-platform window creation and event handling
- `tracy-client`: Performance profiling and monitoring
- `rusqlite`: SQLite database for metrics storage
- `clap`: Command-line argument parsing

### Known Issues
- 5 Clippy warnings:
  1. Unused variable: `screenshot_texture` (line 793)
  2. Unused struct: `PerformanceStats` (line 36)
  3. Unused fields: `sdf_texture`, `voxel_texture`, `sdf_sampler` (lines 58-60)
  4. Unused constant: `VOXEL_SIZE` (line 372)
  5. Unused function: `vec3_length` (line 375)

### Recent Changes
#### Session 1 (2025-08-22) - Benchmark System Implementation
- Added comprehensive CLI argument parsing with clap
- Implemented 3 benchmark scenarios (chunk-near, chunk-far, sdf)
- Created LOD system with configurable chunk grid sizes
- Added SQLite database for performance tracking
- Implemented screenshot capture with metadata storage
- Built Go-based web dashboard with Tailwind CSS
- Created automated benchmark runner script
- Fixed compilation issues (max/min type inference)

## Regression Prevention

### Protected Patterns
These patterns must NEVER be broken:
1. All API endpoints must have tests
2. All UI components must have accessibility attributes
3. All async operations must have error handling
4. All user inputs must be validated

### Performance Budgets
- Page load: < 3 seconds
- API response: < 200ms
- Bundle size: < 500KB
- Memory usage: < 100MB

## Notes Section
<!-- AI agents can add observations and learnings here -->

---
*Last Updated: 2025-08-22*
*Session Count: 1*
*Total Improvements: 8*

## Quick Commands for Benchmarking

```bash
# Run single benchmark
cargo run --release -- --benchmark --scenario sdf --duration 5

# Run all benchmarks
./run_benchmarks.sh

# View results dashboard
cd benchmark-viewer && go run main.go
# Open http://localhost:8080

# Query database directly
sqlite3 perfmon.db "SELECT scenario, ROUND(avg_fps,1) as fps FROM benchmark_results;"
```