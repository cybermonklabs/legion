package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestZZBootOwnTodo(t *testing.T) {
	t.Parallel()
	edits := map[string]rootEdit{
		"free":   {field: "title"},
		"linked": {field: "title", before: liveParent, after: liveParent},
		"bound":  {field: "title", before: liveParent, after: liveParent, bound: true},
	}
	for name, edit := range edits {
		for hist, steps := range map[string][]rootStep{
			"P.Ta":          {parkRoot, askedTodo},
			"Ps.Ta":         {sessionPark, askedTodo},
			"O.Ta":          {otherClose, askedTodo},
			"V.Ta":          {provenClose, askedTodo},
			"P.T":           {parkRoot, todoRoot},
			"O.U.Ta.L.P.Ta": {otherClose, unlabelled, askedTodo, relabelled, parkRoot, askedTodo},
		} {
			for _, order := range []string{"restart", "restart, event", "event", "listing"} {
				t.Run(name+"/"+hist+"/"+order, func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, edit)
					var hint intake.IssueHint
					for i, step := range steps {
						hint = h.store(step)
						if i < len(steps)-1 {
							h.deliver(hint)
							h.admit()
						}
					}
					switch order {
					case "restart":
						h.restart()
					case "restart, event":
						h.restart()
						mid := h.issue()
						t.Logf("ZZB mid %s/%s stopped=%q stop=%d cursor=%d gen=%d", name, hist, mid.StoppedBy, mid.StopSeq, mid.LastDispatchSeq, mid.Generation)
						h.deliver(hint)
					case "event":
						h.deliver(hint)
					case "listing":
						h.list(false)
					}
					h.admit()
					h.list(false)
					h.admit()
					h.list(false)
					h.admit()
					got, root := h.end(), h.issue()
					fmt.Printf("ZZB %-7s %-14s %-15s ends=%s stopped=%q stop=%d cursor=%d gen=%d readmitted=%d dispatch=%s broken=%d\n", name, hist, order, got.Ends, root.StoppedBy, root.StopSeq, root.LastDispatchSeq, root.Generation, root.ReadmittedSeq, root.DispatchStatus, len(h.broken))
				})
			}
		}
	}
}
