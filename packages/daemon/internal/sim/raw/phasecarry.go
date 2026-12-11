package raw

import (
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// RawCarriedPhasesFile holds the applicable generation's last pre-reach physical phase.
const RawCarriedPhasesFile = "carried/phases.jsonl"

// ParseCarriedPhaseLine reuses SourcedLine's exact-byte codec and source-digest validation.
// A completed phase is an exit, not initial work to seed.
func ParseCarriedPhaseLine(content []byte) (SourcedLine, PhaseChanged, error) {
	var held SourcedLine
	if err := decodeStrict(content, &held); err != nil {
		return held, PhaseChanged{}, err
	}
	line, err := held.parse()
	if err != nil {
		return held, PhaseChanged{}, err
	}
	phase, ok := line.(PhaseChanged)
	if !ok || phase.PhysicalPhase() == PhaseDone {
		return held, PhaseChanged{}, fmt.Errorf("carried input is not an open physical phase")
	}
	return held, phase, nil
}

// seedCarriedPhases runs once after pre-reach Dispatch history, before ordinary lines. The
// collector has fenced native exits; the reader also binds the observation to the retained
// Dispatch generation. It changes only initial phase state: the visit the issue stands in from
// the reach and, for a carried ready move (a move whose phases fold to the same phase, which moved
// reads as a ready mark), that mark at the reach, where the seeded visit enters. The mark is part
// of the phase the reader normalizes, and every reader of ready marks counts one from the start of
// the current visit. No other pre-reach effect is replayed: no transition, hold or boot.
func (b *traceBuilder) seedCarriedPhases(phases []PhaseChanged) {
	for index, phase := range phases {
		iss := b.t.issues[phase.Issue]
		if iss == nil || iss.project != b.t.project {
			b.unplaced("phase", phase.Issue, "pre-reach physical phase at %s has no applicable Dispatch issue", phase.Time.Format(time.RFC3339Nano))
			continue
		}
		fenced := false
		var generations []DispatchEvent
		for place, key := range [2]string{phase.Issue, phase.Tree} {
			if place == 1 && key == phase.Issue {
				continue
			}
			if owner := b.t.issues[key]; owner != nil {
				status := ""
				for _, ev := range owner.dispatch {
					if ev.Issue == nil {
						continue
					}
					if StartsGeneration(status, ev.Issue.Status) {
						if ev.At.After(phase.Time) {
							fenced = true
						}
						if key == phase.Issue {
							generations = append(generations, ev)
						}
					}
					status = ev.Issue.Status
				}
			}
		}
		if fenced {
			continue
		}
		// Pre-reach native leaves are not replayed. Reconcile retained generation entries
		// before seeding, including a todo whose later active status cleared awaitingLeave.
		for _, generation := range generations {
			if entry := iss.entry(); entry == nil || generation.At.After(entry.At) {
				if v := iss.openVisit(); v != nil {
					v.exit = generation.At
				}
				b.enter(iss, generation, generation.At)
			}
		}
		delete(b.awaitingLeave, iss.key)
		if iss.leftAt(b.t.start) {
			continue
		}
		if len(iss.entries) == 0 {
			iss.entries = append(iss.entries, window.Entry{At: b.t.start, Tree: phase.Tree, Generation: 1})
		}
		if entry := iss.entry(); entry.At.After(phase.Time) && entry.At.Before(b.t.start) {
			continue
		}
		if phase.Task != "" {
			if reason := b.taskEmitterUnread(phase); reason != "" {
				b.unreadReentry(iss, phase.Time, reason)
				continue
			}
		}
		iss.initialPhase = &phases[index]
		physical := phase
		physical.To = phase.PhysicalPhase()
		iss.observePhase(physical)
		if phase.Task != "" {
			iss.taskMoves = append(iss.taskMoves, taskMoveOf(phase))
			if proves, _ := b.history.provesStartAt(phase.Time, phase.From, phase.To); proves {
				iss.taskWork = append(iss.taskWork, phase.Time)
			}
		}
		from, to := foldPhase(phase.From), foldPhase(physical.To)
		if phase.Task == "" && from == to {
			iss.ready = append(iss.ready, b.t.start)
		}
		if v := iss.openVisit(); v != nil {
			if v.enter.Equal(b.t.start) {
				*v = visit{phase: to, enter: b.t.start, before: true}
				continue
			}
			v.exit = b.t.start
		}
		iss.visits = append(iss.visits, visit{phase: to, enter: b.t.start, before: true})
	}
}
