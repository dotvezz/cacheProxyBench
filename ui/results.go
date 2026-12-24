package ui

import (
	tea "charm.land/bubbletea/v2"
	"github.com/dotvezz/cacheProxyBench/benchmark"
	"github.com/dotvezz/cacheProxyBench/profiles"
)

func NewResults(profile profiles.Profile, timeline *benchmark.Timeline) *Results {
	return &Results{
		dash: newDashboard(profile, timeline),
	}
}

func newResultsFromDashboard(d dashboard) *Results {
	// Reset summary throttle state so the final completed dataset computes exact stats immediately.
	d.lastSummaryResCount = 0
	return &Results{
		dash: d,
	}
}

type Results struct {
	dash dashboard
}

func (r *Results) Init() tea.Cmd {
	return nil
}

func (r *Results) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		r.dash.setSize(msg.Width, msg.Height)
		return r, nil
	case tea.KeyPressMsg:
		switch msg.String() {
		case "q", "Q", "ctrl+c":
			return r, tea.Quit
		}
		r.dash.handleKey(msg, false)
	}

	return r, nil
}

func (r *Results) View() tea.View {
	v := tea.NewView(r.dash.render(false))
	v.AltScreen = true
	return v
}
