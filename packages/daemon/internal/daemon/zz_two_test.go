package daemon

import (
	"maps"
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestZZTwoFindings(t *testing.T) {
	t.Parallel()
	linked := rootEdit{name: "linked", field: "title", before: liveParent, after: liveParent}
	free := rootEdit{name: "free", field: "title"}
	side := os.Getenv("ZZ_SIDE")
	lose := func(h *historyRig, hint intake.IssueHint) {
		h.served.mu.Lock()
		defer h.served.mu.Unlock()
		delete(h.served.events, gcEventKey{issue: xpRoot, id: hint.Event})
	}
	for _, edit := range []rootEdit{free, linked} {
		for _, omit := range []bool{false, true} {
			field := map[bool]string{false: "filled", true: "empty"}[omit]
			tell := func(t *testing.T, h *historyRig, what string) {
				got := h.issue()
				end := h.end()
				fail := end.Failing
				if len(fail) > 200 {
					fail = fail[:200]
				}
				t.Logf("ZZF %s|%s|%s|%s|%s gen=%d readmitted=%d stopped=%q at %d cursor=%d status=%s slot=%t|failing=%s", side, edit.name, field, what, end.Ends,
					got.Generation, got.ReadmittedSeq, got.StoppedBy, got.StopSeq, got.LastDispatchSeq, got.Status, h.slotted(), fail)
			}
			for name, steps := range map[string][]rootStep{
				"unproven close": {parkRoot, todoRoot, otherClose, editRoot, begunBySome},
				"proven close":   {parkRoot, todoRoot, verifiedClose, editRoot, begunBySome},
				"no close":       {parkRoot, todoRoot, editRoot, begunBySome},
				"close, todo":    {parkRoot, todoRoot, otherClose, editRoot, todoRoot},
			} {
				for _, order := range slices.Sorted(maps.Keys(readOrders)) {
					t.Run(edit.name+" "+field+" "+name+" "+order, func(t *testing.T) {
						t.Parallel()
						h := newHistoryRig(t, edit)
						h.served.omitLifecycle = omit
						h.deliver(h.store(steps[0]))
						h.admit()
						readOrders[order](h, steps[1:])
						h.list(false)
						h.admit()
						h.deliver()
						h.admit()
						tell(t, h, "H "+name+", "+order)
					})
				}
			}
			for name, read := range map[string]func(*historyRig, ...intake.IssueHint){
				"listings": func(h *historyRig, _ ...intake.IssueHint) {
					for range 3 {
						h.list(false)
						h.admit()
					}
				},
				"the event itself": func(h *historyRig, hints ...intake.IssueHint) {
					h.deliver(hints[0])
					h.admit()
				},
				"a later edit": func(h *historyRig, _ ...intake.IssueHint) {
					h.deliver(h.store(editRoot))
					h.admit()
				},
				"a later edit, then listings": func(h *historyRig, _ ...intake.IssueHint) {
					h.deliver(h.store(editRoot))
					h.list(false)
					h.admit()
					h.list(false)
					h.admit()
				},
				"a restart": func(h *historyRig, _ ...intake.IssueHint) {
					h.restart()
					h.list(true)
					h.admit()
					h.list(false)
					h.admit()
				},
			} {
				t.Run(edit.name+" "+field+" lost, "+name, func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, edit)
					h.served.omitLifecycle = omit
					lose(h, h.store(editRoot))
					read(h, h.store(parkRoot))
					tell(t, h, "L park, "+name)
				})
				t.Run(edit.name+" "+field+" lost todo, "+name, func(t *testing.T) {
					t.Parallel()
					h := newHistoryRig(t, edit)
					h.served.omitLifecycle = omit
					h.deliver(h.store(parkRoot))
					h.admit()
					lose(h, h.store(editRoot))
					read(h, h.store(todoRoot))
					tell(t, h, "L todo, "+name)
				})
			}
		}
	}
}
