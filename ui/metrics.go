package ui

import (
	"fmt"
	"math"
	"slices"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/NimbleMarkets/ntcharts/v2/canvas"
	"github.com/NimbleMarkets/ntcharts/v2/linechart"
	"github.com/dotvezz/cacheProxyBench/benchmark"
)

// MetricUnit represents a vertical-axis unit family. At most two distinct units
// may be active on the chart simultaneously (left Y1 and right Y2).
type MetricUnit int

const (
	UnitTime MetricUnit = iota
	UnitRPS
	UnitCPU
	UnitMemory
)

func (u MetricUnit) Name() string {
	switch u {
	case UnitTime:
		return "Time"
	case UnitRPS:
		return "RPS"
	case UnitCPU:
		return "CPU%"
	case UnitMemory:
		return "RAM"
	default:
		return ""
	}
}

func (u MetricUnit) DefaultMax() float64 {
	switch u {
	case UnitTime:
		return 1.0 // 1 ms
	case UnitRPS:
		return 10.0 // 10 req/s
	case UnitCPU:
		return 100.0 // 100%
	case UnitMemory:
		return 1024 * 1024 // 1 MiB
	default:
		return 1.0
	}
}

// LabelFormatter returns a pure-ASCII ntcharts axis label formatter so byte length
// always equals terminal column width during linechart layout calculation.
func (u MetricUnit) LabelFormatter() linechart.LabelFormatter {
	return func(_ int, v float64) string {
		if math.Abs(v) < 1e-9 {
			switch u {
			case UnitTime:
				return "0ms"
			case UnitCPU:
				return "0%"
			case UnitMemory:
				return "0B"
			default:
				return "0"
			}
		}
		switch u {
		case UnitTime:
			// v is in milliseconds
			switch {
			case v >= 1000:
				return fmt.Sprintf("%.1fs", v/1000.0)
			case v >= 100:
				return fmt.Sprintf("%.0fms", v)
			case v >= 10:
				return fmt.Sprintf("%.1fms", v)
			case v >= 1:
				return fmt.Sprintf("%.2fms", v)
			default:
				return fmt.Sprintf("%.0fus", v*1000.0)
			}
		case UnitRPS:
			switch {
			case v >= 1_000_000:
				return fmt.Sprintf("%.1fM", v/1_000_000.0)
			case v >= 10_000:
				return fmt.Sprintf("%.0fk", v/1_000.0)
			case v >= 1_000:
				return fmt.Sprintf("%.1fk", v/1_000.0)
			case v >= 10:
				return fmt.Sprintf("%.0f", v)
			default:
				return fmt.Sprintf("%.1f", v)
			}
		case UnitCPU:
			if v >= 100 {
				return fmt.Sprintf("%.0f%%", v)
			}
			return fmt.Sprintf("%.1f%%", v)
		case UnitMemory:
			const (
				kib = 1024.0
				mib = 1024.0 * kib
				gib = 1024.0 * mib
			)
			switch {
			case v >= gib:
				return fmt.Sprintf("%.1fG", v/gib)
			case v >= mib:
				return fmt.Sprintf("%.0fM", v/mib)
			case v >= kib:
				return fmt.Sprintf("%.0fK", v/kib)
			default:
				return fmt.Sprintf("%.0fB", v)
			}
		default:
			return fmt.Sprintf("%.1f", v)
		}
	}
}

type MetricID int

const (
	MetricLatency MetricID = iota
	MetricTTFB
	MetricRPS
	MetricHits
	MetricMisses
	MetricCollapsed
	MetricErrors
	MetricCPU
	MetricRAM
)

type MetricDef struct {
	ID             MetricID
	HotKey         rune
	Label          string
	Unit           MetricUnit
	ColorHex       string
	NeedsResources bool
	DefaultEnabled bool
}

func (d MetricDef) Style() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(d.ColorHex))
}

func (d MetricDef) BoldStyle() lipgloss.Style {
	return lipgloss.NewStyle().Foreground(lipgloss.Color(d.ColorHex)).Bold(true)
}

var allMetrics = []MetricDef{
	{ID: MetricLatency, HotKey: '1', Label: "Latency", Unit: UnitTime, ColorHex: "#00D7FF", DefaultEnabled: true},
	{ID: MetricTTFB, HotKey: '2', Label: "TTFB", Unit: UnitTime, ColorHex: "#5F87FF", DefaultEnabled: true},
	{ID: MetricRPS, HotKey: '3', Label: "RPS", Unit: UnitRPS, ColorHex: "#FFD700", DefaultEnabled: true},
	{ID: MetricHits, HotKey: '4', Label: "Hits/s", Unit: UnitRPS, ColorHex: "#00D787"},
	{ID: MetricMisses, HotKey: '5', Label: "Misses/s", Unit: UnitRPS, ColorHex: "#FF8700"},
	{ID: MetricCollapsed, HotKey: '6', Label: "Collapsed/s", Unit: UnitRPS, ColorHex: "#AF87FF"},
	{ID: MetricErrors, HotKey: '7', Label: "Errors/s", Unit: UnitRPS, ColorHex: "#FF5F5F"},
	{ID: MetricCPU, HotKey: '8', Label: "CPU%", Unit: UnitCPU, ColorHex: "#FF5FAF", NeedsResources: true},
	{ID: MetricRAM, HotKey: '9', Label: "RAM", Unit: UnitMemory, ColorHex: "#87FF5F", NeedsResources: true},
}

func metricDefByID(id MetricID) MetricDef {
	for _, m := range allMetrics {
		if m.ID == id {
			return m
		}
	}
	return allMetrics[0]
}

// MetricSelection manages active metric toggles while enforcing the maximum of
// two distinct vertical-axis units at any time.
type MetricSelection struct {
	enabled   map[MetricID]bool
	unitOrder []MetricUnit
}

func NewMetricSelection() MetricSelection {
	ms := MetricSelection{
		enabled: make(map[MetricID]bool, len(allMetrics)),
	}
	for _, m := range allMetrics {
		if m.DefaultEnabled {
			ms.enabled[m.ID] = true
			if !slices.Contains(ms.unitOrder, m.Unit) && len(ms.unitOrder) < 2 {
				ms.unitOrder = append(ms.unitOrder, m.Unit)
			}
		}
	}
	return ms
}

func (ms *MetricSelection) IsEnabled(id MetricID, hasResources bool) bool {
	def := metricDefByID(id)
	if def.NeedsResources && !hasResources {
		return false
	}
	return ms.enabled[id]
}

// ActiveUnits returns the 0, 1, or 2 currently displayed vertical-axis units in axis order (left Y1, right Y2).
func (ms *MetricSelection) ActiveUnits(hasResources bool) []MetricUnit {
	active := make([]MetricUnit, 0, 2)
	for _, u := range ms.unitOrder {
		if ms.unitHasEnabledMetric(u, hasResources) {
			active = append(active, u)
		}
	}
	return active
}

func (ms *MetricSelection) unitHasEnabledMetric(u MetricUnit, hasResources bool) bool {
	for _, m := range allMetrics {
		if m.Unit == u && ms.IsEnabled(m.ID, hasResources) {
			return true
		}
	}
	return false
}

// CanToggle reports whether a metric hotkey is currently allowed.
// A currently enabled metric can always be toggled off. A disabled metric can be toggled on
// only if its data source is available and enabling it would not introduce a 3rd unit.
func (ms *MetricSelection) CanToggle(id MetricID, hasResources bool) bool {
	def := metricDefByID(id)
	if def.NeedsResources && !hasResources {
		return false
	}
	if ms.enabled[id] {
		return true
	}
	units := ms.ActiveUnits(hasResources)
	if slices.Contains(units, def.Unit) {
		return true
	}
	return len(units) < 2
}

// Toggle flips a metric if allowed under the 2-unit rule and returns whether state changed.
func (ms *MetricSelection) Toggle(id MetricID, hasResources bool) bool {
	if !ms.CanToggle(id, hasResources) {
		return false
	}
	def := metricDefByID(id)
	if ms.enabled[id] {
		delete(ms.enabled, id)
		if !ms.unitHasEnabledMetric(def.Unit, hasResources) {
			ms.unitOrder = slices.DeleteFunc(ms.unitOrder, func(u MetricUnit) bool {
				return u == def.Unit
			})
		}
		return true
	}

	ms.enabled[id] = true
	if !slices.Contains(ms.unitOrder, def.Unit) {
		ms.unitOrder = append(ms.unitOrder, def.Unit)
	}
	return true
}

func (ms *MetricSelection) ToggleByHotKey(r rune, hasResources bool) bool {
	for _, m := range allMetrics {
		if m.HotKey == r {
			return ms.Toggle(m.ID, hasResources)
		}
	}
	return false
}

// ChartData holds resolution-aligned series points and per-unit vertical maxima
// for the currently visible timeline slice.
type ChartData struct {
	Series  map[MetricID][]canvas.Float64Point
	UnitMax map[MetricUnit]float64
	NumBins int
	BinDur  time.Duration
}

// BuildChartData buckets timeline results and resource samples to align with numBins
// across [viewStart, viewEnd], stopping at plotLimit so in-progress runs fill proportionally.
func BuildChartData(
	results []benchmark.Result,
	resources []benchmark.ResourceSample,
	viewStart, viewEnd, plotLimit time.Duration,
	numBins int,
	inProgress bool,
) ChartData {
	if numBins < 2 {
		numBins = 2
	}
	if viewEnd <= viewStart {
		viewEnd = viewStart + time.Millisecond
	}

	viewSpan := viewEnd - viewStart
	binDurFloat := float64(viewSpan) / float64(numBins)
	cd := ChartData{
		Series:  make(map[MetricID][]canvas.Float64Point, len(allMetrics)),
		UnitMax: make(map[MetricUnit]float64, 4),
		NumBins: numBins,
		BinDur:  time.Duration(math.Max(1, math.Round(binDurFloat))),
	}

	effectiveLimit := min(plotLimit, viewEnd)
	if effectiveLimit <= viewStart {
		return cd
	}

	activeSpan := float64(effectiveLimit - viewStart)
	filledBins := int(math.Ceil(activeSpan / binDurFloat))
	if filledBins < 1 {
		filledBins = 1
	}
	if filledBins > numBins {
		filledBins = numBins
	}

	type reqBin struct {
		reqs      int
		hits      int
		misses    int
		collapsed int
		errs      int
		latSumMs  float64
		latCount  int
		ttfbSumMs float64
		ttfbCount int
	}
	bins := make([]reqBin, filledBins)

	for i := range results {
		r := &results[i]
		t := r.Completed
		if t < viewStart || t > effectiveLimit {
			continue
		}
		b := int(float64(t-viewStart) / binDurFloat)
		if b < 0 {
			b = 0
		} else if b >= filledBins {
			b = filledBins - 1
		}

		slot := &bins[b]
		slot.reqs++
		if r.Error != nil {
			slot.errs++
		}
		if r.Hit {
			slot.hits++
		} else {
			slot.misses++
		}
		if r.Collapsed {
			slot.collapsed++
		}

		lat := r.Completed - r.Sent
		if lat < 0 {
			lat = 0
		}
		slot.latSumMs += float64(lat) / float64(time.Millisecond)
		slot.latCount++

		if r.FirstByte > 0 && r.FirstByte >= r.Sent {
			ttfb := r.FirstByte - r.Sent
			slot.ttfbSumMs += float64(ttfb) / float64(time.Millisecond)
			slot.ttfbCount++
		}
	}

	// Determine last bin eligible for rate (RPS) plotting to avoid partial-tip flicker while live.
	rateBins := filledBins
	if inProgress && filledBins > 1 {
		lastBinStart := float64(viewStart) + float64(filledBins-1)*binDurFloat
		lastSlice := float64(effectiveLimit) - lastBinStart
		if lastSlice < 0.35*binDurFloat {
			rateBins = filledBins - 1
		}
	}

	rpsPts := make([]canvas.Float64Point, 0, rateBins)
	hitPts := make([]canvas.Float64Point, 0, rateBins)
	missPts := make([]canvas.Float64Point, 0, rateBins)
	colPts := make([]canvas.Float64Point, 0, rateBins)
	errPts := make([]canvas.Float64Point, 0, rateBins)
	latPts := make([]canvas.Float64Point, 0, filledBins)
	ttfbPts := make([]canvas.Float64Point, 0, filledBins)

	for b := 0; b < filledBins; b++ {
		binStartNs := float64(viewStart) + float64(b)*binDurFloat
		binEndNs := min(float64(effectiveLimit), binStartNs+binDurFloat)
		durSec := (binEndNs - binStartNs) / float64(time.Second)

		var xSec float64
		switch {
		case b == 0:
			xSec = float64(viewStart) / float64(time.Second)
		case b == filledBins-1:
			xSec = binEndNs / float64(time.Second)
		default:
			xSec = (binStartNs + binEndNs) * 0.5 / float64(time.Second)
		}

		slot := &bins[b]
		if b < rateBins && durSec > 0 {
			rateX := xSec
			if b == rateBins-1 && rateBins < filledBins {
				rateX = binEndNs / float64(time.Second)
			}
			rpsPts = append(rpsPts, canvas.Float64Point{X: rateX, Y: float64(slot.reqs) / durSec})
			hitPts = append(hitPts, canvas.Float64Point{X: rateX, Y: float64(slot.hits) / durSec})
			missPts = append(missPts, canvas.Float64Point{X: rateX, Y: float64(slot.misses) / durSec})
			colPts = append(colPts, canvas.Float64Point{X: rateX, Y: float64(slot.collapsed) / durSec})
			errPts = append(errPts, canvas.Float64Point{X: rateX, Y: float64(slot.errs) / durSec})
		}

		if slot.latCount > 0 {
			latPts = append(latPts, canvas.Float64Point{X: xSec, Y: slot.latSumMs / float64(slot.latCount)})
		}
		if slot.ttfbCount > 0 {
			ttfbPts = append(ttfbPts, canvas.Float64Point{X: xSec, Y: slot.ttfbSumMs / float64(slot.ttfbCount)})
		}
	}

	cd.Series[MetricRPS] = rpsPts
	cd.Series[MetricHits] = hitPts
	cd.Series[MetricMisses] = missPts
	cd.Series[MetricCollapsed] = colPts
	cd.Series[MetricErrors] = errPts
	cd.Series[MetricLatency] = latPts
	cd.Series[MetricTTFB] = ttfbPts

	if len(resources) > 0 {
		cd.Series[MetricCPU], cd.Series[MetricRAM] = buildResourceSeries(
			resources, viewStart, effectiveLimit, binDurFloat, filledBins,
		)
	}

	return cd
}

func buildResourceSeries(
	resources []benchmark.ResourceSample,
	viewStart, effectiveLimit time.Duration,
	binDurFloat float64,
	filledBins int,
) (cpuPts, ramPts []canvas.Float64Point) {
	// When bins are wider than the 100ms sampler interval, downsample into the chart bins.
	if binDurFloat >= float64(100*time.Millisecond) {
		type resBin struct {
			cpuSum float64
			ramSum float64
			count  int
		}
		rbins := make([]resBin, filledBins)
		for i := range resources {
			s := &resources[i]
			if s.At < viewStart || s.At > effectiveLimit {
				continue
			}
			b := int(float64(s.At-viewStart) / binDurFloat)
			if b < 0 {
				b = 0
			} else if b >= filledBins {
				b = filledBins - 1
			}
			rbins[b].cpuSum += s.CPUPercent
			rbins[b].ramSum += float64(s.MemoryBytes)
			rbins[b].count++
		}
		for b := 0; b < filledBins; b++ {
			if rbins[b].count == 0 {
				continue
			}
			binStartNs := float64(viewStart) + float64(b)*binDurFloat
			binEndNs := min(float64(effectiveLimit), binStartNs+binDurFloat)
			var xSec float64
			switch {
			case b == 0:
				xSec = float64(viewStart) / float64(time.Second)
			case b == filledBins-1:
				xSec = binEndNs / float64(time.Second)
			default:
				xSec = (binStartNs + binEndNs) * 0.5 / float64(time.Second)
			}
			c := float64(rbins[b].count)
			cpuPts = append(cpuPts, canvas.Float64Point{X: xSec, Y: rbins[b].cpuSum / c})
			ramPts = append(ramPts, canvas.Float64Point{X: xSec, Y: rbins[b].ramSum / c})
		}
		return cpuPts, ramPts
	}

	// When zoomed in finer than 100ms, emit direct samples plus interpolated window boundaries.
	startSec := float64(viewStart) / float64(time.Second)
	endSec := float64(effectiveLimit) / float64(time.Second)

	if cpu, ram, ok := interpolateResourceAt(resources, viewStart); ok {
		cpuPts = append(cpuPts, canvas.Float64Point{X: startSec, Y: cpu})
		ramPts = append(ramPts, canvas.Float64Point{X: startSec, Y: ram})
	}
	for i := range resources {
		s := &resources[i]
		if s.At <= viewStart || s.At >= effectiveLimit {
			continue
		}
		xSec := float64(s.At) / float64(time.Second)
		cpuPts = append(cpuPts, canvas.Float64Point{X: xSec, Y: s.CPUPercent})
		ramPts = append(ramPts, canvas.Float64Point{X: xSec, Y: float64(s.MemoryBytes)})
	}
	if cpu, ram, ok := interpolateResourceAt(resources, effectiveLimit); ok {
		cpuPts = append(cpuPts, canvas.Float64Point{X: endSec, Y: cpu})
		ramPts = append(ramPts, canvas.Float64Point{X: endSec, Y: ram})
	}
	return cpuPts, ramPts
}

func interpolateResourceAt(resources []benchmark.ResourceSample, target time.Duration) (cpu, ram float64, ok bool) {
	if len(resources) == 0 {
		return 0, 0, false
	}
	if target < resources[0].At || target > resources[len(resources)-1].At {
		return 0, 0, false
	}
	for i := range resources {
		if resources[i].At == target {
			return resources[i].CPUPercent, float64(resources[i].MemoryBytes), true
		}
		if resources[i].At > target && i > 0 {
			prev := resources[i-1]
			next := resources[i]
			span := float64(next.At - prev.At)
			if span <= 0 {
				return next.CPUPercent, float64(next.MemoryBytes), true
			}
			frac := float64(target-prev.At) / span
			c := prev.CPUPercent + frac*(next.CPUPercent-prev.CPUPercent)
			m := float64(prev.MemoryBytes) + frac*(float64(next.MemoryBytes)-float64(prev.MemoryBytes))
			return c, m, true
		}
	}
	return 0, 0, false
}

// MaxForUnit computes a padded vertical axis ceiling across all currently enabled metrics sharing unit u.
func (cd *ChartData) MaxForUnit(u MetricUnit, sel *MetricSelection, hasResources bool) float64 {
	var maxVal float64
	for _, m := range allMetrics {
		if m.Unit != u || !sel.IsEnabled(m.ID, hasResources) {
			continue
		}
		for _, p := range cd.Series[m.ID] {
			if p.Y > maxVal {
				maxVal = p.Y
			}
		}
	}
	if maxVal <= 0 {
		return u.DefaultMax()
	}
	return maxVal * 1.08
}

type DurationDist struct {
	Count int
	Avg   time.Duration
	P50   time.Duration
	P90   time.Duration
	P99   time.Duration
	P100  time.Duration
}

type FloatDist struct {
	Count int
	Avg   float64
	P50   float64
	P90   float64
	P99   float64
	P100  float64
}

type ByteDist struct {
	Count int
	Avg   uint64
	P50   uint64
	P90   uint64
	P99   uint64
	P100  uint64
}

type WindowSummary struct {
	TotalRunRequests int
	PlannedRequests  int

	WindowStart time.Duration
	WindowEnd   time.Duration
	IsZoomed    bool

	WindowRequests  int
	WindowRPS       float64
	WindowHits      int
	WindowMisses    int
	WindowCollapsed int
	WindowErrors    int

	Latency DurationDist
	TTFB    DurationDist

	HasResources  bool
	ContainerName string
	CPU           FloatDist
	RAM           ByteDist
}

type summaryScratch struct {
	latencies []time.Duration
	ttfbs     []time.Duration
	cpus      []float64
	rams      []uint64
}

// ComputeWindowSummary calculates exact percentiles (p50, p90, p99, p100/max) and counts
// for the portion of the timeline currently in the graph view [viewStart, viewEnd].
func ComputeWindowSummary(
	results []benchmark.Result,
	resources []benchmark.ResourceSample,
	plannedRequests int,
	containerName string,
	viewStart, viewEnd, activeLimit time.Duration,
	isZoomed bool,
	scratch *summaryScratch,
) WindowSummary {
	if scratch == nil {
		scratch = &summaryScratch{}
	}

	ws := WindowSummary{
		TotalRunRequests: len(results),
		PlannedRequests:  plannedRequests,
		WindowStart:      viewStart,
		WindowEnd:        viewEnd,
		IsZoomed:         isZoomed,
		HasResources:     len(resources) > 0 || containerName != "",
		ContainerName:    containerName,
	}

	lats := scratch.latencies[:0]
	ttfbs := scratch.ttfbs[:0]
	var latSum, ttfbSum time.Duration

	for i := range results {
		r := &results[i]
		if isZoomed && (r.Completed < viewStart || r.Completed > viewEnd) {
			continue
		}
		ws.WindowRequests++
		if r.Error != nil {
			ws.WindowErrors++
		}
		if r.Hit {
			ws.WindowHits++
		} else {
			ws.WindowMisses++
		}
		if r.Collapsed {
			ws.WindowCollapsed++
		}

		lat := r.Completed - r.Sent
		if lat < 0 {
			lat = 0
		}
		lats = append(lats, lat)
		latSum += lat

		if r.FirstByte > 0 && r.FirstByte >= r.Sent {
			ttfb := r.FirstByte - r.Sent
			ttfbs = append(ttfbs, ttfb)
			ttfbSum += ttfb
		}
	}

	effectiveEnd := min(viewEnd, activeLimit)
	if effectiveEnd > viewStart && ws.WindowRequests > 0 {
		ws.WindowRPS = float64(ws.WindowRequests) / (effectiveEnd - viewStart).Seconds()
	}

	if n := len(lats); n > 0 {
		slices.Sort(lats)
		ws.Latency = DurationDist{
			Count: n,
			Avg:   latSum / time.Duration(n),
			P50:   percentileItem(lats, 50),
			P90:   percentileItem(lats, 90),
			P99:   percentileItem(lats, 99),
			P100:  lats[n-1],
		}
	}

	if n := len(ttfbs); n > 0 {
		slices.Sort(ttfbs)
		ws.TTFB = DurationDist{
			Count: n,
			Avg:   ttfbSum / time.Duration(n),
			P50:   percentileItem(ttfbs, 50),
			P90:   percentileItem(ttfbs, 90),
			P99:   percentileItem(ttfbs, 99),
			P100:  ttfbs[n-1],
		}
	}

	cpus := scratch.cpus[:0]
	rams := scratch.rams[:0]
	var cpuSum float64
	var ramSum uint64

	for i := range resources {
		s := &resources[i]
		if isZoomed && (s.At < viewStart || s.At > viewEnd) {
			continue
		}
		cpus = append(cpus, s.CPUPercent)
		cpuSum += s.CPUPercent
		rams = append(rams, s.MemoryBytes)
		ramSum += s.MemoryBytes
	}

	// If zoomed tightly between two 100ms resource ticks, interpolate the midpoint so CPU/RAM stay populated.
	if isZoomed && len(cpus) == 0 && len(resources) > 0 {
		mid := viewStart + (viewEnd-viewStart)/2
		if c, m, ok := interpolateResourceAt(resources, mid); ok {
			cpus = append(cpus, c)
			cpuSum = c
			ramVal := uint64(math.Round(m))
			rams = append(rams, ramVal)
			ramSum = ramVal
		}
	}

	if n := len(cpus); n > 0 {
		slices.Sort(cpus)
		ws.CPU = FloatDist{
			Count: n,
			Avg:   cpuSum / float64(n),
			P50:   percentileItem(cpus, 50),
			P90:   percentileItem(cpus, 90),
			P99:   percentileItem(cpus, 99),
			P100:  cpus[n-1],
		}
	}

	if n := len(rams); n > 0 {
		slices.Sort(rams)
		ws.RAM = ByteDist{
			Count: n,
			Avg:   ramSum / uint64(n),
			P50:   percentileItem(rams, 50),
			P90:   percentileItem(rams, 90),
			P99:   percentileItem(rams, 99),
			P100:  rams[n-1],
		}
	}

	scratch.latencies = lats
	scratch.ttfbs = ttfbs
	scratch.cpus = cpus
	scratch.rams = rams
	return ws
}

func percentileItem[T any](sorted []T, pct float64) T {
	n := len(sorted)
	idx := int(math.Ceil((pct/100.0)*float64(n))) - 1
	if idx < 0 {
		idx = 0
	} else if idx >= n {
		idx = n - 1
	}
	return sorted[idx]
}
