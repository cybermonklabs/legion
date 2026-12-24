package driver

import (
	"crypto/sha256"
	"encoding/json"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	core "github.com/sjawhar/legion/daemon/internal/core/agentsession"
)

// facts are the sums the driver reports from recorded events: the current turn's served model and
// spend, and the session's totals. A checkpoint carries them as of its covers_to_seq, so they
// outlive the events it covers.
type facts struct {
	turn event.CheckpointTurn
	// open is true from the turn's turn_started to its turn_ended.
	open     bool
	totals   event.CheckpointTotals
	child    bool
	childEnd *event.SessionEnded
}

// factsOf is the facts a checkpoint carries, its turn open when the core state it carries has one.
func factsOf(cp event.Checkpoint, state core.State) facts {
	f := facts{totals: cp.Totals, child: state.Parent != "", childEnd: cp.ChildEnd}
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
	case event.KindSessionEnded:
		if f.child {
			if end, err := event.Decode[event.SessionEnded](ev.Body); err == nil {
				f.childEnd = &end
			}
		}
	case event.KindModelReply:
		r, err := event.Decode[event.ModelReply](ev.Body)
		if err != nil {
			break
		}
		if f.open && r.Turn == f.turn.Turn {
			if r.Fault == nil {
				f.turn.Model = r.Model
				if r.ServedModel != "" {
					f.turn.Model = r.ServedModel
				}
				f.turn.Refusal, _ = sdkRefusals(r.Items, f.turn.Refusal)
				if f.child {
					var msgs []event.Item
					for _, item := range r.Items {
						if item.Type == event.ItemMessage && item.Role == event.RoleAssistant {
							msgs = append(msgs, item)
						}
					}
					if len(msgs) > 0 {
						f.turn.FinalMessage = msgs
					}
				}
			}
			f.turn.Usage = addUsage(f.turn.Usage, r.Usage)
		}
		f = f.spend(r.Usage, false)
	case event.KindCheckpoint:
		cp, err := event.Decode[event.Checkpoint](ev.Body)
		if err != nil {
			break
		}
		spent := cp.Usage
		for _, a := range cp.Attempts {
			spent = addUsage(spent, a.Usage)
		}
		f = f.spend(spent, true)
	case event.KindCompactionFailed:
		if b, err := event.Decode[event.CompactionFailed](ev.Body); err == nil {
			f = f.spend(b.Usage, true)
		}
	case event.KindToolStarted:
		if f.open && f.turn.Refusal.Count != 0 {
			if st, err := event.Decode[event.ToolStarted](ev.Body); err == nil {
				p := planned[core.CallID(st.CallID)]
				if p.Turn == f.turn.Turn && refusalFingerprint(p) != f.turn.Refusal.Fingerprint {
					f.turn.Refusal = event.RefusalStreak{}
				}
			}
		}
	case event.KindToolResult:
		r, err := event.Decode[event.ToolResult](ev.Body)
		if err != nil {
			break
		}
		p := planned[core.CallID(r.CallID)]
		if f.open && p.Turn == f.turn.Turn {
			f.turn.Refusal = refusalAfter(f.turn.Refusal, p, r.Refused)
		}
		if r.Status != event.StatusOK {
			break
		}
		// One copy per result that changed a new file, never one per path: an earlier facts
		// value, which a failed write keeps, may still hold the list as it was. The list is the
		// session's set of changed files, which checkpoints and the end summary carry; a lookup
		// is a scan of it, bounded by the files the session changed.
		var added []string
		for _, path := range changedPaths(p) {
			if !slices.Contains(f.totals.ChangedFiles, path) && !slices.Contains(added, path) {
				added = append(added, path)
			}
		}
		if len(added) > 0 {
			f.totals.ChangedFiles = append(slices.Clip(f.totals.ChangedFiles), added...)
		}
	}
	return f
}

// sdkRefusals folds calls the provider SDK answered with an error before any tool could run.
// The call and its output have the same id; an output alone cannot advance the streak.
func sdkRefusals(items []event.Item, streak event.RefusalStreak) (event.RefusalStreak, bool) {
	var refused bool
	var calls map[string]event.Item
	for _, result := range items {
		if result.Type != event.ItemFunctionCallOutput || result.Status != "incomplete" || result.CallID == "" {
			continue
		}
		if calls == nil {
			calls = make(map[string]event.Item)
			for _, item := range items {
				if item.Type == event.ItemFunctionCall {
					calls[item.CallID] = item
				}
			}
		}
		if call, ok := calls[result.CallID]; ok {
			args := []byte(call.Arguments)
			var v any
			d := json.NewDecoder(strings.NewReader(call.Arguments))
			d.UseNumber()
			if json.Valid(args) && d.Decode(&v) == nil {
				if canonical, err := json.Marshal(v); err == nil {
					args = canonical
				}
			}
			streak = refusalAfter(streak, event.ToolPlanned{Name: call.Name, Args: args}, true)
			refused = true
		}
	}
	return streak, refused
}

const refusalLimit = 3

func refusalAfter(previous event.RefusalStreak, plan event.ToolPlanned, refused bool) event.RefusalStreak {
	if !refused {
		return event.RefusalStreak{}
	}
	next := event.RefusalStreak{Fingerprint: refusalFingerprint(plan), Count: 1}
	if previous.Fingerprint == next.Fingerprint {
		next.Count += previous.Count
	}
	return next
}

func refusalFingerprint(plan event.ToolPlanned) (sum [32]byte) {
	h := sha256.New()
	h.Write([]byte(plan.Name))
	h.Write([]byte{0})
	h.Write(plan.Args)
	h.Sum(sum[:0])
	return sum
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
