package profiles

import (
	"fmt"
	"sync"
	"time"

	"github.com/dotvezz/cacheProxyBench/throttle"
)

type Track struct {
	Name   string           `yaml:"name,omitempty"`
	Paths  []string         `yaml:"paths"`
	Speeds []throttle.Speed `yaml:"speeds,omitempty"`
	RPS    int              `yaml:"rps,omitempty"`
	From   time.Duration    `yaml:"from,omitempty"`
	To     time.Duration    `yaml:"to,omitempty"`

	pathI     int
	pathMutex *sync.Mutex

	speedI     int
	speedMutex *sync.Mutex

	plannedRequestCount int
}

func (t *Track) NextPath() string {
	if t.pathMutex == nil {
		t.pathMutex = &sync.Mutex{}
	}
	if len(t.Paths) == 0 {
		return ""
	}
	t.pathMutex.Lock()
	defer t.pathMutex.Unlock()
	i := (t.pathI) % len(t.Paths)
	t.pathI++

	return t.Paths[i]
}

func (t *Track) NextSpeed() throttle.Speed {
	if t.speedMutex == nil {
		t.speedMutex = &sync.Mutex{}
	}
	if len(t.Speeds) == 0 {
		return 0
	}
	t.speedMutex.Lock()
	defer t.speedMutex.Unlock()
	i := (t.speedI) % len(t.Speeds)
	t.speedI++

	return t.Speeds[i]
}

func (t *Track) PlannedRequestCount() (count int) {
	if t.plannedRequestCount > 0 {
		return t.plannedRequestCount
	}
	t.plannedRequestCount = int((t.To - t.From).Seconds() * float64(t.RPS))
	return t.plannedRequestCount
}

type Profile struct {
	Name        string  `yaml:"name"`
	TargetName  string  `yaml:"target_name"`
	Description string  `yaml:"description,omitempty"`
	AllowError  bool    `yaml:"allow_error,omitempty"`
	Tracks      []Track `yaml:"tracks"`

	plannedRequestCount int
}

func (p *Profile) PlannedRequestCount() int {
	if p.plannedRequestCount > 0 {
		return p.plannedRequestCount
	}

	for _, track := range p.Tracks {
		p.plannedRequestCount += track.PlannedRequestCount()
	}

	return p.plannedRequestCount
}

// Duration returns the total planned timeline duration of the profile (the maximum track end time).
func (p *Profile) Duration() time.Duration {
	var maxTo time.Duration
	for _, track := range p.Tracks {
		if track.To > maxTo {
			maxTo = track.To
		}
	}
	return maxTo
}

func GetAll() []Profile {
	return GetIncluded()
}

func GetTarget(name string) (Profile, error) {
	all := GetAll()
	for _, p := range all {
		if p.TargetName == name {
			return p, nil
		}
	}

	return Profile{}, fmt.Errorf("target profile `%s` not found", name)
}
