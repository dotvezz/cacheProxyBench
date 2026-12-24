package ui

import (
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/dotvezz/cacheProxyBench/benchmark"
	"github.com/dotvezz/cacheProxyBench/profiles"
)

func testProfile(dur time.Duration, rps int) profiles.Profile {
	return profiles.Profile{
		Name:       "UI Test Profile",
		TargetName: "ui-test",
		Tracks: []profiles.Track{
			{
				Name:  "main",
				From:  0,
				To:    dur,
				RPS:   rps,
				Paths: []string{"/small_css"},
			},
		},
	}
}

func TestMetricSelection_TwoUnitLimit(t *testing.T) {
	sel := NewMetricSelection()

	// Default active units: UnitTime (Latency + TTFB) and UnitRPS (RPS).
	units := sel.ActiveUnits(true)
	if len(units) != 2 || units[0] != UnitTime || units[1] != UnitRPS {
		t.Fatalf("default ActiveUnits = %v, want [UnitTime UnitRPS]", units)
	}

	// Hits/s shares UnitRPS -> allowed even when 2 units are active.
	if !sel.CanToggle(MetricHits, true) {
		t.Fatalf("expected MetricHits (UnitRPS) to be toggleable")
	}
	if !sel.ToggleByHotKey('4', true) || !sel.IsEnabled(MetricHits, true) {
		t.Fatalf("expected hotkey '4' to enable MetricHits")
	}

	// CPU% (UnitCPU) and RAM (UnitMemory) would introduce a 3rd unit -> blocked.
	if sel.CanToggle(MetricCPU, true) || sel.CanToggle(MetricRAM, true) {
		t.Fatalf("expected 3rd unit metrics (CPU, RAM) to be disabled while Time + RPS are active")
	}
	if sel.ToggleByHotKey('8', true) || sel.ToggleByHotKey('9', true) {
		t.Fatalf("expected hotkeys '8' and '9' to be ignored when 2 other units are active")
	}

	// Disable both active UnitRPS metrics ('3' and '4') -> frees the 2nd unit slot.
	sel.ToggleByHotKey('3', true)
	sel.ToggleByHotKey('4', true)
	if got := sel.ActiveUnits(true); len(got) != 1 || got[0] != UnitTime {
		t.Fatalf("ActiveUnits after clearing RPS = %v, want [UnitTime]", got)
	}

	// Now CPU% can be enabled (when container resources exist), filling the 2nd unit slot.
	if !sel.CanToggle(MetricCPU, true) {
		t.Fatalf("expected MetricCPU to become toggleable once only 1 unit is active")
	}
	if sel.CanToggle(MetricCPU, false) {
		t.Fatalf("expected MetricCPU to stay disabled when no container resources exist")
	}
	if !sel.ToggleByHotKey('8', true) {
		t.Fatalf("expected hotkey '8' to enable MetricCPU")
	}
	if sel.CanToggle(MetricRAM, true) || sel.CanToggle(MetricRPS, true) {
		t.Fatalf("expected RAM and RPS to be disabled while Time + CPU are active")
	}
}

func TestBuildChartData_InProgressFillAndResolution(t *testing.T) {
	var results []benchmark.Result
	// Populate requests only across the first 10s (50%) of a 20s timeline.
	for ms := 100; ms <= 10_000; ms += 100 {
		completed := time.Duration(ms) * time.Millisecond
		results = append(results, benchmark.Result{
			Sent:      completed - 5*time.Millisecond,
			FirstByte: completed - 2*time.Millisecond,
			Completed: completed,
			Hit:       true,
		})
	}

	// At 50% completion (10s of 20s), points must span [0s .. 10s] and never exceed 10.0s.
	cd100 := BuildChartData(results, nil, 0, 20*time.Second, 10*time.Second, 100, true)
	latPts := cd100.Series[MetricLatency]
	if len(latPts) == 0 {
		t.Fatalf("expected plotted latency points for first 50%% of timeline")
	}
	maxX := 0.0
	for _, p := range latPts {
		if p.X > maxX {
			maxX = p.X
		}
		if p.X > 10.0001 {
			t.Fatalf("in-progress point plotted past 50%% completion: X=%.4fs > 10s", p.X)
		}
	}
	if maxX < 9.8 {
		t.Errorf("expected in-progress series to reach ~10s (50%%), maxX=%.2fs", maxX)
	}

	// Doubling representable horizontal resolution halves bin duration; zooming 4x divides it by 4.
	cd200 := BuildChartData(results, nil, 0, 20*time.Second, 10*time.Second, 200, true)
	if cd100.BinDur != 200*time.Millisecond || cd200.BinDur != 100*time.Millisecond {
		t.Errorf("expected bin durations 200ms and 100ms, got %v and %v", cd100.BinDur, cd200.BinDur)
	}
	cdZoom := BuildChartData(results, nil, 2*time.Second, 7*time.Second, 10*time.Second, 200, true)
	if cdZoom.BinDur != 25*time.Millisecond {
		t.Errorf("expected zoomed bin duration 25ms, got %v", cdZoom.BinDur)
	}
}

func TestDashboard_ZoomPanAndWindowedSummary(t *testing.T) {
	const mib = 1024 * 1024
	p := testProfile(10*time.Second, 10)
	tl := benchmark.NewTimeline(100)
	tl.SetTargetContainer("caddy-mak")

	// First half (0s..5s): fast latency (4ms), fast TTFB (1ms), low CPU (20%), low RAM (64 MiB).
	for i := 1; i <= 50; i++ {
		end := time.Duration(i*100) * time.Millisecond
		tl.Append(benchmark.Result{
			Sent:      end - 4*time.Millisecond,
			FirstByte: end - 3*time.Millisecond, // 1ms TTFB
			Completed: end,
			Hit:       true,
		})
		tl.AppendResourceSample(benchmark.ResourceSample{
			At:          end,
			CPUPercent:  20.0,
			MemoryBytes: 64 * mib,
		})
	}

	// Second half (5.1s..10s): slow latency (80ms), slow TTFB (30ms), high CPU (240%), high RAM (256 MiB).
	for i := 51; i <= 100; i++ {
		end := time.Duration(i*100) * time.Millisecond
		tl.Append(benchmark.Result{
			Sent:      end - 80*time.Millisecond,
			FirstByte: end - 50*time.Millisecond, // 30ms TTFB
			Completed: end,
			Hit:       false,
		})
		tl.AppendResourceSample(benchmark.ResourceSample{
			At:          end,
			CPUPercent:  240.0,
			MemoryBytes: 256 * mib,
		})
	}

	resView := NewResults(p, tl)

	// Full view summary covers both halves.
	_ = resView.View()
	fullSummary := resView.dash.cachedSummary
	if fullSummary.IsZoomed || fullSummary.WindowRequests != 100 {
		t.Fatalf("expected unzoomed summary of 100 requests, got %+v", fullSummary)
	}
	if fullSummary.Latency.P50 != 4*time.Millisecond || fullSummary.Latency.P100 != 80*time.Millisecond {
		t.Errorf("unexpected full Latency dist: %+v", fullSummary.Latency)
	}
	if fullSummary.TTFB.P50 != 1*time.Millisecond || fullSummary.TTFB.P100 != 30*time.Millisecond {
		t.Errorf("unexpected full TTFB dist: %+v", fullSummary.TTFB)
	}
	if fullSummary.CPU.P50 != 20.0 || fullSummary.CPU.P100 != 240.0 {
		t.Errorf("unexpected full CPU dist: %+v", fullSummary.CPU)
	}
	if fullSummary.RAM.P50 != 64*mib || fullSummary.RAM.P100 != 256*mib {
		t.Errorf("unexpected full RAM dist: %+v", fullSummary.RAM)
	}

	// Zoom in 4 steps (10s / 1.5^4 ≈ 1.97s window) and pan all the way left into the fast first half.
	for range 4 {
		resView.Update(tea.KeyPressMsg{Code: '+', Text: "+"})
	}
	for range 10 {
		resView.Update(tea.KeyPressMsg{Code: tea.KeyLeft})
	}
	_ = resView.View()
	earlySummary := resView.dash.cachedSummary
	if !earlySummary.IsZoomed || earlySummary.WindowEnd > 5*time.Second {
		t.Fatalf("expected zoomed early window <= 5s, got [%v, %v]", earlySummary.WindowStart, earlySummary.WindowEnd)
	}
	if earlySummary.Latency.P100 != 4*time.Millisecond || earlySummary.TTFB.P100 != 1*time.Millisecond {
		t.Errorf("expected early window max Latency=4ms TTFB=1ms, got Lat=%+v TTFB=%+v", earlySummary.Latency, earlySummary.TTFB)
	}
	if earlySummary.CPU.P100 != 20.0 || earlySummary.RAM.P100 != 64*mib {
		t.Errorf("expected early window CPU=20%% RAM=64MiB, got CPU=%+v RAM=%+v", earlySummary.CPU, earlySummary.RAM)
	}

	// Pan all the way right into the slow second half.
	for range 20 {
		resView.Update(tea.KeyPressMsg{Code: tea.KeyRight})
	}
	_ = resView.View()
	lateSummary := resView.dash.cachedSummary
	if lateSummary.WindowStart < 5100*time.Millisecond {
		t.Fatalf("expected zoomed late window >= 5.1s, got [%v, %v]", lateSummary.WindowStart, lateSummary.WindowEnd)
	}
	if lateSummary.Latency.P50 != 80*time.Millisecond || lateSummary.TTFB.P50 != 30*time.Millisecond {
		t.Errorf("expected late window P50 Latency=80ms TTFB=30ms, got Lat=%+v TTFB=%+v", lateSummary.Latency, lateSummary.TTFB)
	}
	if lateSummary.CPU.P50 != 240.0 || lateSummary.RAM.P50 != 256*mib {
		t.Errorf("expected late window P50 CPU=240%% RAM=256MiB, got CPU=%+v RAM=%+v", lateSummary.CPU, lateSummary.RAM)
	}

	// Press '0' to reset back to full timeline.
	resView.Update(tea.KeyPressMsg{Code: '0', Text: "0"})
	_ = resView.View()
	resetSummary := resView.dash.cachedSummary
	if resetSummary.IsZoomed || resetSummary.WindowRequests != 100 || resetSummary.WindowEnd != 10*time.Second {
		t.Errorf("expected '0' to reset to full 10s timeline with 100 requests, got %+v", resetSummary)
	}
}

func TestRunnerAndResults_ResizeAndTransition(t *testing.T) {
	p := testProfile(10*time.Second, 5)
	runner := NewRunner(p)
	runner.dash.timeline.SetStartTime(time.Now().Add(-5 * time.Second))
	runner.dash.timeline.Append(benchmark.Result{
		Sent:      10 * time.Millisecond,
		FirstByte: 15 * time.Millisecond,
		Completed: 20 * time.Millisecond,
		Hit:       true,
	})

	// Narrow 80x24 terminal -> toggle rows wrap cleanly and total height stays exact (24 lines, <= 80 cols).
	runner.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	vNarrow := runner.View()
	linesNarrow := strings.Split(vNarrow.Content, "\n")
	if len(linesNarrow) != 24 {
		t.Errorf("rendered line count at 80x24 = %d, want 24", len(linesNarrow))
	}
	for i, line := range linesNarrow {
		if w := ansi.StringWidth(line); w > 80 {
			t.Errorf("narrow line %d visual width = %d > 80: %q", i, w, ansi.Strip(line))
		}
	}

	// Resize to 120x28 -> rendered output should match exact terminal row count (28 lines) and never overflow width.
	runner.Update(tea.WindowSizeMsg{Width: 120, Height: 28})
	vSmall := runner.View()
	linesSmall := strings.Split(vSmall.Content, "\n")
	if len(linesSmall) != 28 {
		t.Errorf("rendered line count at 120x28 = %d, want 28", len(linesSmall))
	}
	for i, line := range linesSmall {
		if w := ansi.StringWidth(line); w > 120 {
			t.Errorf("line %d visual width = %d > 120: %q", i, w, ansi.Strip(line))
		}
	}

	// Resize larger to 160x44 -> chart expands vertically and horizontally to fill the 44 rows.
	runner.Update(tea.WindowSizeMsg{Width: 160, Height: 44})
	runner.Update(tea.KeyPressMsg{Code: '+', Text: "+"})
	runner.Update(tea.KeyPressMsg{Code: '4', Text: "4"}) // toggle Hits/s on

	vLarge := runner.View()
	linesLarge := strings.Split(vLarge.Content, "\n")
	if len(linesLarge) != 44 {
		t.Errorf("rendered line count at 160x44 = %d, want 44", len(linesLarge))
	}
	if !strings.Contains(ansi.Strip(vLarge.Content), "RUNNING") {
		t.Errorf("expected RUNNING badge in runner view")
	}

	// Transition on jobDoneMsg -> preserves viewport dimensions, zoom, and toggles in Results view.
	nextModel, _ := runner.Update(jobDoneMsg{})
	resultsModel, ok := nextModel.(*Results)
	if !ok {
		t.Fatalf("expected Runner to transition to *Results on jobDoneMsg, got %T", nextModel)
	}
	if resultsModel.dash.width != 160 || resultsModel.dash.height != 44 || resultsModel.dash.zoomLevel != 1 {
		t.Errorf("expected viewport & zoom state preserved across transition, got w=%d h=%d zoom=%d",
			resultsModel.dash.width, resultsModel.dash.height, resultsModel.dash.zoomLevel)
	}
	if !resultsModel.dash.selection.IsEnabled(MetricHits, false) {
		t.Errorf("expected MetricHits toggle state preserved across transition")
	}
	resContent := ansi.Strip(resultsModel.View().Content)
	if !strings.Contains(resContent, "RESULTS") {
		t.Errorf("expected RESULTS badge in results view")
	}
}
