package driver

import (
	"slices"

	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

func cloneCoreState(s core.State) core.State {
	s.Started = slices.Clone(s.Started)
	s.Taken = slices.Clone(s.Taken)
	s.Joined = slices.Clone(s.Joined)
	s.Waiting = slices.Clone(s.Waiting)
	s.Calls = slices.Clone(s.Calls)
	s.Stops = slices.Clone(s.Stops)
	for i := range s.Stops {
		s.Stops[i].Settled = slices.Clone(s.Stops[i].Settled)
	}
	s.Awaiting = slices.Clone(s.Awaiting)
	s.Held = slices.Clone(s.Held)
	s.AwaitingEvidence = slices.Clone(s.AwaitingEvidence)
	return s
}
