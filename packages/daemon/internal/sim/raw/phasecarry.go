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
	if !ok || phase.To == PhaseDone {
		return held, PhaseChanged{}, fmt.Errorf("carried input is not an open physical phase")
	}
	return held, phase, nil
}

// seedCarriedPhases runs once after pre-reach Dispatch history, before ordinary lines. The
// collector has fenced native exits; the reader also binds the observation to the retained
// Dispatch generation. It changes only initial phase state, never ready marks, holds or boots.
func (b *traceBuilder) seedCarriedPhases(phases []PhaseChanged) {
	for _, phase := range phases {
		iss := b.t.issues[phase.Issue]
		if iss == nil || iss.project != b.t.project {
			b.unplaced("phase", phase.Issue, "pre-reach physical phase at %s has no applicable Dispatch issue", phase.Time.Format(time.RFC3339Nano))
			continue
		}
		fenced := false
		var generations []DispatchEvent
		for index, key := range [2]string{phase.Issue, phase.Tree} {
			if index == 1 && key == phase.Issue {
				continue
			}
			if owner := b.t.issues[key]; owner != nil {
				status := ""
				for _, ev := range owner.dispatch {
					if ev.Issue == nil {
						continue
					}
					if ev.Issue.Status == "todo" && (status == "" || OutOfWorkflow(status)) {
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
		if v := iss.openVisit(); v != nil {
			if v.enter.Equal(b.t.start) {
				*v = visit{phase: foldPhase(phase.To), enter: b.t.start, before: true}
				iss.movedInto(phase.Tree, b.t.start)
				continue
			}
			v.exit = b.t.start
		}
		iss.visits = append(iss.visits, visit{phase: foldPhase(phase.To), enter: b.t.start, before: true})
		iss.movedInto(phase.Tree, b.t.start)
	}
}
