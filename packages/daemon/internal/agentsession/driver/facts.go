package driver

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// facts are the sums the driver reports from recorded events: the current turn's served model and
// spend, and the session's totals. A checkpoint carries them as of its covers_to_seq, so they
// outlive the events it covers.
type facts struct {
	turn event.CheckpointTurn
	// open is true from the turn's turn_started to its turn_ended.
	open   bool
	totals event.CheckpointTotals
}

// factsOf is the facts a checkpoint carries, its turn open when the core state it carries has one.
func factsOf(cp event.Checkpoint, state core.State) facts {
	f := facts{totals: cp.Totals}
	if cp.Turn != nil {
		f.turn = *cp.Turn
		f.open = state.Phase != core.Idle && int64(cp.Turn.Turn) == state.Turn
	}
	f.totals.ChangedFiles = slices.Clone(f.totals.ChangedFiles)
	return f
}

// add folds one event in: each model reply, faulted ones too, each compaction's spend, which also
// counts toward an open turn, and each file a successful write, edit or apply_patch changed.
func (f facts) add(ev event.Event, planned map[core.CallID]event.ToolPlanned) facts {
	switch ev.Kind {
	case event.KindTurnStarted:
		if b, err := event.Decode[event.TurnStarted](ev.Body); err == nil {
			f.turn, f.open = event.CheckpointTurn{Turn: b.Turn}, true
		}
	case event.KindTurnEnded:
		f.open = false
	case event.KindModelReply:
		r, err := event.Decode[event.ModelReply](ev.Body)
		if err != nil {
			break
		}
		if r.Turn == f.turn.Turn {
			f.turn.Model = r.Model
			if r.ServedModel != "" {
				f.turn.Model = r.ServedModel
			}
			if r.Fault == nil {
				f.turn.Provider, f.turn.API, f.turn.ModelID = r.Provider, r.API, r.Model
			}
			f.turn.Usage = addUsage(f.turn.Usage, r.Usage)
		}
		f = f.spend(r.Usage, false)
	case event.KindCheckpoint:
		cp, err := event.Decode[event.Checkpoint](ev.Body)
		if err != nil {
			break
		}
		var spent event.Usage
		if cp.Usage != nil {
			spent = *cp.Usage
		}
		// Older checkpoints stored only the chosen method's spend at the top level.
		for _, a := range cp.Attempts {
			if a.Outcome == "" && a.Usage != nil {
				spent = addUsage(spent, *a.Usage)
			}
		}
		f = f.spend(spent, true)
	case event.KindCompactionFailed:
		if b, err := event.Decode[event.CompactionFailed](ev.Body); err == nil {
			f = f.spend(b.Usage, true)
		}
	case event.KindToolResult:
		r, err := event.Decode[event.ToolResult](ev.Body)
		if err != nil || r.Status != event.StatusOK {
			break
		}
		for _, path := range changedPaths(planned[core.CallID(r.CallID)]) {
			if !slices.Contains(f.totals.ChangedFiles, path) {
				f.totals.ChangedFiles = append(slices.Clone(f.totals.ChangedFiles), path)
			}
		}
	}
	return f
}

// spend adds u to the totals and, for a compaction during an open turn, to the turn.
func (f facts) spend(u event.Usage, compaction bool) facts {
	f.totals.Tokens += int64(u.Input + u.Output)
	f.totals.CostUSD += u.CostUSD
	if compaction && f.open {
		f.turn.Usage = addUsage(f.turn.Usage, u)
	}
	return f
}
