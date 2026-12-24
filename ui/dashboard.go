package ui

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/NimbleMarkets/ntcharts/v2/canvas"
	"github.com/NimbleMarkets/ntcharts/v2/canvas/graph"
	"github.com/NimbleMarkets/ntcharts/v2/linechart"
	"github.com/charmbracelet/x/ansi"
	"github.com/dotvezz/cacheProxyBench/benchmark"
	"github.com/dotvezz/cacheProxyBench/profiles"
)

const (
	defaultTermWidth  = 100
	defaultTermHeight = 30
	minChartWidth     = 44
	minChartHeight    = 8
	chromeLineCount   = 13
	zoomStepFactor    = 1.5
	minZoomWindow     = 20 * time.Millisecond
)

var (
	axisLineStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("#6C6C6C"))
	axisLabelStyle     = lipgloss.NewStyle().Foreground(lipgloss.Color("#A8A8A8"))
	mutedStyle         = lipgloss.NewStyle().Foreground(lipgloss.Color("#8A8A8A"))
	disabledStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("#4E4E4E"))
	offLabelStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("#B8B8B8"))
	keyBadgeStyle      = lipgloss.NewStyle().Foreground(lipgloss.Color("#E0E0E0"))
	headerTitleStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("#FFFFFF")).Bold(true)
	runningBadgeStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("#00D7FF")).Bold(true)
	completeBadgeStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("#00D787")).Bold(true)
	tableHeaderStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("#9E9E9E")).Bold(true)
)

// dashboard manages shared viewport dimensions, zoom/pan state, metric toggles,
// scratch buffers, and ntcharts rendering for both in-progress and result views.
type dashboard struct {
	profile   profiles.Profile
	timeline  *benchmark.Timeline
	width     int
	height    int
	selection MetricSelection

	zoomLevel  int
	centerFrac float64 // normalized [0..1] center along total timeline when zoomed

	resultsBuf []benchmark.Result
	scratch    summaryScratch

	cachedSummary       WindowSummary
	lastSummaryAt       time.Time
	lastSummaryResCount int
	lastSummaryViewMin  time.Duration
	lastSummaryViewMax  time.Duration
}

func newDashboard(profile profiles.Profile, timeline *benchmark.Timeline) dashboard {
	return dashboard{
		profile:    profile,
		timeline:   timeline,
		width:      defaultTermWidth,
		height:     defaultTermHeight,
		selection:  NewMetricSelection(),
		centerFrac: 0.5,
	}
}

func (d *dashboard) setSize(w, h int) {
	if w > 0 {
		d.width = w
	}
	if h > 0 {
		d.height = h
	}
}

func (d *dashboard) chartDimensions(extraChromeLines int) (w, h int) {
	w = max(minChartWidth, d.width-1)
	h = max(minChartHeight, d.height-(chromeLineCount+extraChromeLines))
	return w, h
}

func (d *dashboard) hasResources() bool {
	if d.timeline == nil {
		return false
	}
	return d.timeline.HasResourceMetrics() || d.timeline.TargetContainer() != ""
}

// timelineBounds returns (totalDuration, activeElapsed) for the timeline.
// During an in-progress run, totalDuration is at least profile.Duration() while
// activeElapsed tracks actual elapsed wall time so the chart fills left-to-right.
func (d *dashboard) timelineBounds(inProgress bool, results []benchmark.Result, resources []benchmark.ResourceSample) (totalDur, activeDur time.Duration) {
	planned := d.profile.Duration()
	if planned <= 0 {
		planned = time.Second
	}

	var maxObserved time.Duration
	for i := range results {
		if results[i].Completed > maxObserved {
			maxObserved = results[i].Completed
		}
	}
	for i := range resources {
		if resources[i].At > maxObserved {
			maxObserved = resources[i].At
		}
	}

	if inProgress {
		var elapsed time.Duration
		if d.timeline != nil && !d.timeline.StartTime().IsZero() {
			elapsed = time.Since(d.timeline.StartTime())
		}
		if maxObserved > elapsed {
			elapsed = maxObserved
		}
		if elapsed < 0 {
			elapsed = 0
		}
		totalDur = max(planned, elapsed)
		activeDur = elapsed
		return totalDur, activeDur
	}

	totalDur = max(planned, maxObserved)
	return totalDur, totalDur
}

// viewWindow returns the currently displayed [viewStart, viewEnd] time window.
func (d *dashboard) viewWindow(totalDur time.Duration) (viewStart, viewEnd time.Duration) {
	if totalDur <= 0 {
		totalDur = time.Second
	}
	if d.zoomLevel <= 0 {
		return 0, totalDur
	}

	factor := math.Pow(zoomStepFactor, float64(d.zoomLevel))
	span := time.Duration(float64(totalDur) / factor)
	if span < minZoomWindow {
		span = min(totalDur, minZoomWindow)
	}
	if span >= totalDur {
		return 0, totalDur
	}

	center := time.Duration(d.centerFrac * float64(totalDur))
	half := span / 2
	viewStart = center - half
	viewEnd = viewStart + span

	if viewStart < 0 {
		viewStart = 0
		viewEnd = span
	}
	if viewEnd > totalDur {
		viewEnd = totalDur
		viewStart = totalDur - span
	}
	return viewStart, viewEnd
}

func (d *dashboard) zoomIn(inProgress bool) {
	results := d.snapshotResults()
	var resources []benchmark.ResourceSample
	if d.timeline != nil {
		resources = d.timeline.ResourceSamples()
	}
	totalDur, activeDur := d.timelineBounds(inProgress, results, resources)
	if totalDur <= minZoomWindow {
		return
	}

	// When zooming in from full view during an active run, center on the active portion
	// so zooming inspects recorded progress rather than empty future space.
	if d.zoomLevel == 0 && inProgress && activeDur > 0 && activeDur < totalDur {
		d.centerFrac = clampFloat((float64(activeDur)*0.5)/float64(totalDur), 0, 1)
	}

	nextFactor := math.Pow(zoomStepFactor, float64(d.zoomLevel+1))
	if time.Duration(float64(totalDur)/nextFactor) < minZoomWindow &&
		time.Duration(float64(totalDur)/math.Pow(zoomStepFactor, float64(d.zoomLevel))) <= minZoomWindow {
		return
	}
	d.zoomLevel++
}

func (d *dashboard) zoomOut() {
	if d.zoomLevel > 0 {
		d.zoomLevel--
		if d.zoomLevel == 0 {
			d.centerFrac = 0.5
		}
	}
}

func (d *dashboard) resetZoom() {
	d.zoomLevel = 0
	d.centerFrac = 0.5
}

func (d *dashboard) pan(dir float64, inProgress bool) {
	if d.zoomLevel <= 0 {
		return
	}
	results := d.snapshotResults()
	var resources []benchmark.ResourceSample
	if d.timeline != nil {
		resources = d.timeline.ResourceSamples()
	}
	totalDur, _ := d.timelineBounds(inProgress, results, resources)
	if totalDur <= 0 {
		return
	}
	viewStart, viewEnd := d.viewWindow(totalDur)
	spanFrac := float64(viewEnd-viewStart) / float64(totalDur)
	step := spanFrac * 0.25 * dir
	halfSpan := spanFrac * 0.5
	d.centerFrac = clampFloat(d.centerFrac+step, halfSpan, 1.0-halfSpan)
}

func (d *dashboard) handleKey(msg tea.KeyPressMsg, inProgress bool) bool {
	keyStr := msg.String()
	switch keyStr {
	case "+", "=", "shift+=", "kp_add":
		d.zoomIn(inProgress)
		return true
	case "-", "_", "kp_subtract":
		d.zoomOut()
		return true
	case "0":
		d.resetZoom()
		return true
	case "left", "[":
		d.pan(-1, inProgress)
		return true
	case "right", "]":
		d.pan(1, inProgress)
		return true
	}

	if len(keyStr) == 1 {
		r := rune(keyStr[0])
		if r >= '1' && r <= '9' {
			d.selection.ToggleByHotKey(r, d.hasResources())
			return true
		}
	}
	if msg.Code >= '1' && msg.Code <= '9' {
		d.selection.ToggleByHotKey(msg.Code, d.hasResources())
		return true
	}
	return false
}

func (d *dashboard) snapshotResults() []benchmark.Result {
	if d.timeline == nil {
		return nil
	}
	d.resultsBuf = d.timeline.CopyResults(d.resultsBuf)
	return d.resultsBuf
}

func (d *dashboard) render(inProgress bool) string {
	results := d.snapshotResults()
	var (
		resources     []benchmark.ResourceSample
		containerName string
	)
	if d.timeline != nil {
		resources = d.timeline.ResourceSamples()
		containerName = d.timeline.TargetContainer()
	}
	hasRes := len(resources) > 0 || containerName != ""

	totalDur, activeDur := d.timelineBounds(inProgress, results, resources)
	viewStart, viewEnd := d.viewWindow(totalDur)
	plotLimit := viewEnd
	if inProgress {
		plotLimit = min(viewEnd, activeDur)
	}

	togglesStr, toggleLines := d.renderToggles(hasRes)
	// Base chromeLineCount assumes 2 toggle lines; adjust chart height if narrow terminal wraps toggles.
	chartW, chartH := d.chartDimensions(toggleLines - 2)
	chartView, binDur := d.renderChart(results, resources, viewStart, viewEnd, plotLimit, chartW, chartH, hasRes, inProgress)

	isZoomed := d.zoomLevel > 0
	summary := d.getSummary(results, resources, containerName, viewStart, viewEnd, activeDur, isZoomed, inProgress)

	maxW := max(minChartWidth, d.width-1)
	var sb strings.Builder
	sb.WriteString(fitLineWidth(d.renderHeader(inProgress, activeDur, totalDur, containerName), maxW))
	sb.WriteByte('\n')
	sb.WriteString(fitLineWidth(d.renderAxisLegendBar(viewStart, viewEnd, totalDur, binDur, hasRes, chartW), maxW))
	sb.WriteByte('\n')
	sb.WriteString(chartView)
	sb.WriteString("\n\n")
	sb.WriteString(togglesStr)
	sb.WriteString("\n\n")
	sb.WriteString(fitMultilineWidth(d.renderSummary(summary, totalDur), maxW))

	return sb.String()
}

func (d *dashboard) getSummary(
	results []benchmark.Result,
	resources []benchmark.ResourceSample,
	containerName string,
	viewStart, viewEnd, activeDur time.Duration,
	isZoomed, inProgress bool,
) WindowSummary {
	now := time.Now()
	// Cache exact percentile sorts across rapid ticks during massive high-RPS bursts,
	// while always updating immediately when zoomed/panned, small, or finished.
	if inProgress &&
		len(results) > 50_000 &&
		viewStart == d.lastSummaryViewMin &&
		viewEnd == d.lastSummaryViewMax &&
		now.Sub(d.lastSummaryAt) < 250*time.Millisecond &&
		d.lastSummaryResCount > 0 {
		return d.cachedSummary
	}

	ws := ComputeWindowSummary(
		results,
		resources,
		d.profile.PlannedRequestCount(),
		containerName,
		viewStart,
		viewEnd,
		activeDur,
		isZoomed,
		&d.scratch,
	)
	d.cachedSummary = ws
	d.lastSummaryAt = now
	d.lastSummaryResCount = len(results)
	d.lastSummaryViewMin = viewStart
	d.lastSummaryViewMax = viewEnd
	return ws
}

func (d *dashboard) renderChart(
	results []benchmark.Result,
	resources []benchmark.ResourceSample,
	viewStart, viewEnd, plotLimit time.Duration,
	chartW, chartH int,
	hasRes, inProgress bool,
) (string, time.Duration) {
	activeUnits := d.selection.ActiveUnits(hasRes)

	minX := viewStart.Seconds()
	maxX := viewEnd.Seconds()
	if maxX <= minX {
		maxX = minX + 0.001
	}

	estBins := max(4, (chartW-14)*2)
	cd := BuildChartData(results, resources, viewStart, viewEnd, plotLimit, estBins, inProgress)

	leftUnit := UnitTime
	leftMax := 1.0
	if len(activeUnits) >= 1 {
		leftUnit = activeUnits[0]
		leftMax = cd.MaxForUnit(leftUnit, &d.selection, hasRes)
	}

	xStep := max(10, chartW/8)
	yStep := max(2, chartH/5)
	windowSpan := viewEnd - viewStart

	opts := []linechart.Option{
		linechart.WithXYSteps(xStep, yStep),
		linechart.WithStyles(axisLineStyle, axisLabelStyle, axisLabelStyle),
		linechart.WithXLabelFormatter(timeAxisFormatter(windowSpan)),
		linechart.WithYLabelFormatter(leftUnit.LabelFormatter()),
	}

	var rightUnit MetricUnit
	var hasRight bool
	if len(activeUnits) >= 2 {
		hasRight = true
		rightUnit = activeUnits[1]
		rightMax := cd.MaxForUnit(rightUnit, &d.selection, hasRes)
		opts = append(opts, linechart.WithY2Axis(linechart.Axis{
			Min:            0,
			Max:            rightMax,
			LabelFormatter: rightUnit.LabelFormatter(),
			LabelStyle:     d.primaryStyleForUnit(rightUnit, hasRes),
		}))
	}

	lc := linechart.New(chartW, chartH, minX, maxX, 0, leftMax, opts...)

	// Re-bucket to align data resolution with the exact representable Braille pixel width (GraphWidth * 2).
	if lc.GraphWidth() > 0 {
		exactBins := max(2, lc.GraphWidth()*2)
		if exactBins != estBins {
			cd = BuildChartData(results, resources, viewStart, viewEnd, plotLimit, exactBins, inProgress)
			if len(activeUnits) >= 1 {
				newLeftMax := cd.MaxForUnit(leftUnit, &d.selection, hasRes)
				lc.SetYRange(0, newLeftMax)
				lc.SetViewYRange(0, newLeftMax)
			}
			if hasRight {
				newRightMax := cd.MaxForUnit(rightUnit, &d.selection, hasRes)
				lc.SetY2Axis(linechart.Axis{
					Min:            0,
					Max:            newRightMax,
					LabelFormatter: rightUnit.LabelFormatter(),
					LabelStyle:     d.primaryStyleForUnit(rightUnit, hasRes),
				})
			}
		}
	}

	lc.Clear()
	lc.DrawXYAxisAndLabel()

	// Colorize Left Y-axis labels to match the left unit's active metric color while keeping X-axis labels neutral.
	if len(activeUnits) >= 1 {
		leftStyle := d.primaryStyleForUnit(leftUnit, hasRes)
		for y := 0; y <= lc.Origin().Y; y++ {
			for x := 0; x < lc.Origin().X; x++ {
				pt := canvas.Point{X: x, Y: y}
				cell := lc.Canvas.Cell(pt)
				if cell.Rune != 0 && cell.Rune != ' ' {
					lc.Canvas.SetCellStyle(pt, leftStyle)
				}
			}
		}
	}

	gw := lc.GraphWidth()
	gh := lc.GraphHeight()
	if gw > 0 && gh > 0 {
		startX := 0
		if lc.YStep() > 0 {
			startX = lc.Origin().X + 1
		}

		for _, m := range allMetrics {
			if !d.selection.IsEnabled(m.ID, hasRes) {
				continue
			}
			pts := cd.Series[m.ID]
			if len(pts) == 0 {
				continue
			}

			useRight := hasRight && m.Unit == rightUnit
			scaled := make([]canvas.Float64Point, 0, len(pts))
			for _, p := range pts {
				if useRight {
					p.Y = lc.Y2ToY(p.Y)
					if math.IsNaN(p.Y) {
						continue
					}
				}
				sp := lc.ScaleFloat64PointForLine(p)
				sp.Y = clampFloat(sp.Y, 0, float64(gh))
				scaled = append(scaled, sp)
			}
			if len(scaled) == 0 {
				continue
			}

			bGrid := graph.NewBrailleGrid(gw, gh, 0, float64(gw), 0, float64(gh))
			for i := 0; i < len(scaled); i++ {
				j := i + 1
				if j >= len(scaled) {
					j = i
				}
				p1, p2 := scaled[i], scaled[j]
				if (p1.X < 0 && p2.X < 0) || (p1.X > float64(gw) && p2.X > float64(gw)) {
					continue
				}
				gp1 := bGrid.GridPoint(p1)
				gp2 := bGrid.GridPoint(p2)
				for _, gp := range graph.GetLinePointsWithLimit(gp1, gp2, lc.MaxInterpolationPoints) {
					bGrid.Set(gp)
				}
			}

			graph.DrawBraillePatterns(&lc.Canvas, canvas.Point{X: startX, Y: 0}, bGrid.BraillePatterns(), m.Style())
		}
	}

	return lc.View(), cd.BinDur
}

func (d *dashboard) primaryStyleForUnit(u MetricUnit, hasRes bool) lipgloss.Style {
	for _, m := range allMetrics {
		if m.Unit == u && d.selection.IsEnabled(m.ID, hasRes) {
			return m.Style()
		}
	}
	return axisLabelStyle
}

func (d *dashboard) renderHeader(inProgress bool, activeDur, totalDur time.Duration, containerName string) string {
	var badge string
	if inProgress {
		pct := 0.0
		if totalDur > 0 {
			pct = clampFloat(float64(activeDur)/float64(totalDur)*100.0, 0, 100)
		}
		badge = runningBadgeStyle.Render(fmt.Sprintf("● RUNNING %5.1f%%", pct))
	} else {
		badge = completeBadgeStyle.Render("✔ RESULTS")
	}

	title := headerTitleStyle.Render(d.profile.Name)
	meta := mutedStyle.Render(fmt.Sprintf("(%s)  [%s / %s]",
		d.profile.TargetName,
		formatShortDuration(activeDur),
		formatShortDuration(totalDur),
	))

	line := fmt.Sprintf("%s  %s %s", badge, title, meta)
	if containerName != "" {
		line += "  " + mutedStyle.Render("container:") + " " + lipgloss.NewStyle().Foreground(lipgloss.Color("#FF5FAF")).Render(containerName)
	}
	return line
}

func (d *dashboard) renderAxisLegendBar(viewStart, viewEnd, totalDur, binDur time.Duration, hasRes bool, chartW int) string {
	activeUnits := d.selection.ActiveUnits(hasRes)

	leftDesc := mutedStyle.Render("◄ Y1: (none)")
	if len(activeUnits) >= 1 {
		leftDesc = "◄ Y1 " + d.formatUnitMetrics(activeUnits[0], hasRes)
	}

	zoomRatio := 1.0
	if viewEnd > viewStart && totalDur > 0 {
		zoomRatio = float64(totalDur) / float64(viewEnd-viewStart)
	}
	var centerPlain string
	if d.zoomLevel == 0 {
		centerPlain = fmt.Sprintf("Timeline: %s – %s (1.0x | res %s)",
			formatWindowTime(viewStart), formatWindowTime(viewEnd), formatMetricDuration(binDur))
	} else {
		centerPlain = fmt.Sprintf("Zoom %.1fx: %s – %s (res %s)",
			zoomRatio, formatWindowTime(viewStart), formatWindowTime(viewEnd), formatMetricDuration(binDur))
	}
	centerDesc := mutedStyle.Render(centerPlain)

	var rightDesc string
	if len(activeUnits) >= 2 {
		rightDesc = d.formatUnitMetrics(activeUnits[1], hasRes) + " Y2 ►"
	}

	leftW := lipgloss.Width(leftDesc)
	centerW := lipgloss.Width(centerDesc)
	rightW := lipgloss.Width(rightDesc)

	totalContent := leftW + centerW + rightW
	if totalContent+4 >= chartW {
		if rightDesc != "" {
			return leftDesc + "  " + centerDesc + "  " + rightDesc
		}
		return leftDesc + "  " + centerDesc
	}

	remaining := chartW - totalContent
	padLeft := max(1, remaining/2)
	padRight := max(1, remaining-padLeft)
	if rightDesc == "" {
		return leftDesc + strings.Repeat(" ", padLeft) + centerDesc
	}
	return leftDesc + strings.Repeat(" ", padLeft) + centerDesc + strings.Repeat(" ", padRight) + rightDesc
}

func (d *dashboard) formatUnitMetrics(u MetricUnit, hasRes bool) string {
	var parts []string
	for _, m := range allMetrics {
		if m.Unit == u && d.selection.IsEnabled(m.ID, hasRes) {
			parts = append(parts, m.BoldStyle().Render(m.Label))
		}
	}
	return mutedStyle.Render(u.Name()+"(") + strings.Join(parts, mutedStyle.Render(",")) + mutedStyle.Render(")")
}

func (d *dashboard) renderToggles(hasRes bool) (string, int) {
	renderBadge := func(m MetricDef) string {
		key := string(m.HotKey)
		if d.selection.IsEnabled(m.ID, hasRes) {
			return m.BoldStyle().Render(fmt.Sprintf("[%s] ● %s", key, m.Label))
		}
		if !d.selection.CanToggle(m.ID, hasRes) {
			return disabledStyle.Render(fmt.Sprintf("[%s] ○ %s", key, m.Label))
		}
		return keyBadgeStyle.Render("["+key+"]") + " " + m.Style().Render("○") + " " + offLabelStyle.Render(m.Label)
	}

	maxW := max(minChartWidth, d.width-1)
	var lines []string
	var curLine string
	curW := 0

	appendItem := func(item string) {
		w := lipgloss.Width(item)
		if curW == 0 {
			curLine = item
			curW = w
			return
		}
		if curW+2+w <= maxW {
			curLine += "  " + item
			curW += 2 + w
		} else {
			lines = append(lines, curLine)
			curLine = item
			curW = w
		}
	}

	for _, m := range allMetrics {
		appendItem(renderBadge(m))
	}
	if curW > 0 {
		lines = append(lines, curLine)
	}

	controls := keyBadgeStyle.Render("[+/-]") + " " + mutedStyle.Render("Zoom") + "  " +
		keyBadgeStyle.Render("[←/→]") + " " + mutedStyle.Render("Scrub") + "  " +
		keyBadgeStyle.Render("[0]") + " " + mutedStyle.Render("Full View") + "  " +
		keyBadgeStyle.Render("[Q]") + " " + mutedStyle.Render("Quit")

	ctrlWithSep := "   " + mutedStyle.Render("│") + "  " + controls
	lastIdx := len(lines) - 1
	if lastIdx >= 0 && lipgloss.Width(lines[lastIdx])+lipgloss.Width(ctrlWithSep) <= maxW {
		lines[lastIdx] += ctrlWithSep
	} else {
		lines = append(lines, controls)
	}

	return strings.Join(lines, "\n"), len(lines)
}

func (d *dashboard) renderSummary(ws WindowSummary, totalDur time.Duration) string {
	var sb strings.Builder

	scopeLabel := "Full Timeline"
	if ws.IsZoomed {
		scopeLabel = "Zoomed Window"
	}
	sb.WriteString(
		headerTitleStyle.Render(fmt.Sprintf("Summary — %s (%s – %s)",
			scopeLabel, formatWindowTime(ws.WindowStart), formatWindowTime(ws.WindowEnd))) +
			"  " +
			mutedStyle.Render(fmt.Sprintf("│  In View: %s reqs   Total Run: %s / %s",
				formatIntCommas(ws.WindowRequests),
				formatIntCommas(ws.TotalRunRequests),
				formatIntCommas(ws.PlannedRequests),
			)),
	)
	sb.WriteByte('\n')

	hitPct := 0.0
	if ws.WindowRequests > 0 {
		hitPct = float64(ws.WindowHits) / float64(ws.WindowRequests) * 100.0
	}
	rpsStyle := metricDefByID(MetricRPS).BoldStyle()
	hitStyle := metricDefByID(MetricHits).BoldStyle()
	missStyle := metricDefByID(MetricMisses).BoldStyle()
	colStyle := metricDefByID(MetricCollapsed).BoldStyle()
	errStyle := metricDefByID(MetricErrors).BoldStyle()

	sb.WriteString(strings.Join([]string{
		rpsStyle.Render(fmt.Sprintf("● RPS: %.0f/s", ws.WindowRPS)),
		hitStyle.Render(fmt.Sprintf("● Hits: %s (%.1f%%)", formatIntCommas(ws.WindowHits), hitPct)),
		missStyle.Render(fmt.Sprintf("● Misses: %s", formatIntCommas(ws.WindowMisses))),
		colStyle.Render(fmt.Sprintf("● Collapsed: %s", formatIntCommas(ws.WindowCollapsed))),
		errStyle.Render(fmt.Sprintf("● Errors: %s", formatIntCommas(ws.WindowErrors))),
	}, "   "))
	sb.WriteByte('\n')

	sb.WriteString(tableHeaderStyle.Render(
		fmt.Sprintf("%-13s %11s %11s %11s %11s %12s", "Metric", "Avg", "p50", "p90", "p99", "p100/Max"),
	))
	sb.WriteByte('\n')

	sb.WriteString(renderDurationDistRow(metricDefByID(MetricLatency), "Latency", ws.Latency))
	sb.WriteByte('\n')
	sb.WriteString(renderDurationDistRow(metricDefByID(MetricTTFB), "TTFB", ws.TTFB))
	sb.WriteByte('\n')
	sb.WriteString(renderCPUDistRow(metricDefByID(MetricCPU), ws.CPU, ws.HasResources))
	sb.WriteByte('\n')
	sb.WriteString(renderRAMDistRow(metricDefByID(MetricRAM), ws.RAM, ws.HasResources))

	return sb.String()
}

func renderDurationDistRow(def MetricDef, name string, dist DurationDist) string {
	label := fmt.Sprintf("● %-11s", name)
	if dist.Count == 0 {
		return def.Style().Render(label) + disabledStyle.Render(fmt.Sprintf(" %11s %11s %11s %11s %12s", "—", "—", "—", "—", "—"))
	}
	row := fmt.Sprintf("%s %11s %11s %11s %11s %12s",
		label,
		formatMetricDuration(dist.Avg),
		formatMetricDuration(dist.P50),
		formatMetricDuration(dist.P90),
		formatMetricDuration(dist.P99),
		formatMetricDuration(dist.P100),
	)
	return def.Style().Render(row)
}

func renderCPUDistRow(def MetricDef, dist FloatDist, hasRes bool) string {
	label := fmt.Sprintf("● %-11s", "CPU%")
	if !hasRes || dist.Count == 0 {
		return disabledStyle.Render(fmt.Sprintf("%s %11s %11s %11s %11s %12s", label, "—", "—", "—", "—", "—"))
	}
	row := fmt.Sprintf("%s %10.1f%% %10.1f%% %10.1f%% %10.1f%% %11.1f%%",
		label,
		dist.Avg,
		dist.P50,
		dist.P90,
		dist.P99,
		dist.P100,
	)
	return def.Style().Render(row)
}

func renderRAMDistRow(def MetricDef, dist ByteDist, hasRes bool) string {
	label := fmt.Sprintf("● %-11s", "RAM")
	if !hasRes || dist.Count == 0 {
		return disabledStyle.Render(fmt.Sprintf("%s %11s %11s %11s %11s %12s", label, "—", "—", "—", "—", "—"))
	}
	row := fmt.Sprintf("%s %11s %11s %11s %11s %12s",
		label,
		formatBytes(dist.Avg),
		formatBytes(dist.P50),
		formatBytes(dist.P90),
		formatBytes(dist.P99),
		formatBytes(dist.P100),
	)
	return def.Style().Render(row)
}

func timeAxisFormatter(windowSpan time.Duration) linechart.LabelFormatter {
	return func(_ int, v float64) string {
		if v < 0 && v > -1e-6 {
			v = 0
		}
		switch {
		case windowSpan >= 10*time.Second:
			return fmt.Sprintf("%.1fs", v)
		case windowSpan >= time.Second:
			return fmt.Sprintf("%.2fs", v)
		default:
			return fmt.Sprintf("%.3fs", v)
		}
	}
}

func formatShortDuration(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d >= time.Second {
		return fmt.Sprintf("%.1fs", d.Seconds())
	}
	return fmt.Sprintf("%dms", d.Milliseconds())
}

func formatWindowTime(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	if d >= 10*time.Second {
		return fmt.Sprintf("%.2fs", d.Seconds())
	}
	return fmt.Sprintf("%.3fs", d.Seconds())
}

func formatMetricDuration(d time.Duration) string {
	if d <= 0 {
		return "0us"
	}
	switch {
	case d >= time.Second:
		return fmt.Sprintf("%.2fs", d.Seconds())
	case d >= 10*time.Millisecond:
		return fmt.Sprintf("%.1fms", float64(d)/float64(time.Millisecond))
	case d >= time.Millisecond:
		return fmt.Sprintf("%.2fms", float64(d)/float64(time.Millisecond))
	default:
		return fmt.Sprintf("%.0fus", float64(d)/float64(time.Microsecond))
	}
}

func formatIntCommas(n int) string {
	s := strconv.Itoa(n)
	if n < 1000 && n > -1000 {
		return s
	}
	var out []byte
	start := 0
	if s[0] == '-' {
		out = append(out, '-')
		start = 1
	}
	digits := s[start:]
	rem := len(digits) % 3
	if rem > 0 {
		out = append(out, digits[:rem]...)
		if len(digits) > rem {
			out = append(out, ',')
		}
	}
	for i := rem; i < len(digits); i += 3 {
		out = append(out, digits[i:i+3]...)
		if i+3 < len(digits) {
			out = append(out, ',')
		}
	}
	return string(out)
}

func fitLineWidth(line string, maxW int) string {
	if maxW <= 0 || ansi.StringWidth(line) <= maxW {
		return line
	}
	return ansi.Truncate(line, maxW, "…")
}

func fitMultilineWidth(block string, maxW int) string {
	lines := strings.Split(block, "\n")
	for i, l := range lines {
		lines[i] = fitLineWidth(l, maxW)
	}
	return strings.Join(lines, "\n")
}

func clampFloat(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
