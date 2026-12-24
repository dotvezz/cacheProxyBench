package ui

import (
	"fmt"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/dotvezz/cacheProxyBench/benchmark"
	"github.com/dotvezz/cacheProxyBench/profiles"
)

func NewRunner(profile profiles.Profile) *Runner {
	tl := benchmark.NewTimeline(profile.PlannedRequestCount())
	return &Runner{
		dash: newDashboard(profile, tl),
	}
}

type tickMsg time.Time
type jobDoneMsg struct{}

func tickCmd() tea.Cmd {
	return tea.Tick(100*time.Millisecond, func(t time.Time) tea.Msg {
		return tickMsg(t)
	})
}

func waitJobCmd(job *benchmark.Job) tea.Cmd {
	return func() tea.Msg {
		job.Wait()
		return jobDoneMsg{}
	}
}

type Runner struct {
	dash dashboard
	done bool
	job  *benchmark.Job
}

func (r *Runner) Init() tea.Cmd {
	r.job = benchmark.Run(r.dash.profile, r.dash.timeline)

	return tea.Batch(tickCmd(), waitJobCmd(r.job))
}

func (r *Runner) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		r.dash.setSize(msg.Width, msg.Height)
		return r, nil
	case tickMsg:
		if r.done {
			return newResultsFromDashboard(r.dash), nil
		}
		return r, tickCmd()
	case jobDoneMsg:
		r.done = true
		return newResultsFromDashboard(r.dash), nil
	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "Q", "ctrl+c":
			if r.job != nil {
				r.job.Cancel()
			}
			return r, tea.Quit
		}
		r.dash.handleKey(msg, true)
	}

	return r, nil
}

func (r *Runner) View() tea.View {
	v := tea.NewView(r.dash.render(!r.done))
	v.AltScreen = true
	return v
}

func formatBytes(b uint64) string {
	const (
		kib = 1024
		mib = 1024 * kib
		gib = 1024 * mib
	)
	switch {
	case b >= gib:
		return fmt.Sprintf("%.2fGiB", float64(b)/float64(gib))
	case b >= mib:
		return fmt.Sprintf("%.1fMiB", float64(b)/float64(mib))
	case b >= kib:
		return fmt.Sprintf("%.1fKiB", float64(b)/float64(kib))
	default:
		return fmt.Sprintf("%dB", b)
	}
}
