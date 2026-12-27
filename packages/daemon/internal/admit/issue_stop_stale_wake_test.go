package admit

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestARootsResumeAndAStaleWakeReenterNoStoppedMember(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		shown string
	}{
		{name: "a child released to todo that waits at admitted", at: phase.Admitted, shown: "todo"},
		{name: "a child at work whose Dispatch status still shows todo", at: phase.Implementing, shown: "todo"},
		{name: "a child moved to todo before the stop that waits for its tree to run again", at: phase.Done, shown: "todo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, func(issues map[string]*record.Issue) {
				issues[ownerChild].Phase, issues[ownerChild].Status, issues[ownerChild].DispatchStatus = tc.at, tc.shown, tc.shown
			})
			before := issue(t, rig.pool, ownerChild)
			rig.personMove(ownerRoot, "backlog", true)
			stopped := issue(t, rig.pool, ownerChild)
			if stopped.Phase != phase.Done || stopped.StoppedBy != ownerRoot {
				t.Fatalf("premise: %s after its root's backlog stands at %s, stopped by %q; want done, stopped by %s",
					ownerChild, stopped.Phase, stopped.StoppedBy, ownerRoot)
			}
			var wake record.LingerClose
			for _, row := range rowsOf(t, rig.pool, ownerRoot) {
				if closing, ok := row.payload.(record.LingerClose); ok {
					wake = closing
				}
			}
			if root := issue(t, rig.pool, ownerRoot); !root.Lingers() || wake.Generation != root.Generation {
				t.Fatalf("premise: the stop left the root at generation %d with linger %v and queued wake %+v",
					root.Generation, root.LingerUntil, wake)
			}
			rig.personMove(ownerRoot, "todo", true)
			settleOwedPasses(t, rig.pool, rig.admission)
			if root := issue(t, rig.pool, ownerRoot); root.Lingers() || root.Generation != 2 {
				t.Fatalf("premise: %s after the person's todo stands at %s, generation %d, linger %v; want it re-admitted", ownerRoot, root.Phase,
					root.Generation, root.LingerUntil)
			}
			wantStopped := func(after string) {
				t.Helper()
				got := issue(t, rig.pool, ownerChild)
				if got.Phase != phase.Done || got.Generation != before.Generation || got.StoppedBy != ownerRoot {
					t.Fatalf("%s re-entered %s: it stands at %s, generation %d, stopped by %q; want done at generation %d, stopped by %s",
						after, ownerChild, got.Phase, got.Generation, got.StoppedBy, before.Generation, ownerRoot)
				}
				if starts := startsOf(t, rig.pool, ownerChild); len(starts) != 0 {
					t.Fatalf("the starts of %s after %s = %+v, want none", ownerChild, after, starts)
				}
			}
			wantStopped("the root's resume")
			if result, err := applyRankedFact(t, t.Context(), rig.pool, "outbox", workflow.LingerEventID(ownerRoot, wake.Generation),
				intake.LingerExpired{Issue: ownerRoot, Generation: wake.Generation, RetrosEnded: wake.RetrosEnded},
				rig.engine, rig.admission); err != nil || result.Refusal != nil {
				t.Fatalf("deliver the old run's queued linger wake: refusal %+v, error %v", result.Refusal, err)
			}
			wantStopped("the old run's queued linger wake")
			rig.personMove(ownerChild, "in_progress", false)
			wantStopped("a display move of the child")
			rig.personMove(ownerChild, "todo", false)
			if got := issue(t, rig.pool, ownerChild); got.Phase == phase.Done || got.Generation != before.Generation+1 || got.StoppedBy != "" {
				t.Fatalf("%s after its own todo stands at %s, generation %d, stopped by %q; want re-entry at generation %d with no stop",
					ownerChild, got.Phase, got.Generation, got.StoppedBy, before.Generation+1)
			}
		})
	}
}
