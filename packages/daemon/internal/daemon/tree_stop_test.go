package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A person's move of a root to backlog, or the removal of its legion label, stops every issue
// below it as well as the root (design row 31 of dispatch://INFRA-3570/artifact/design-2026-12-15-md,
// row 35): the daemon reads the child's ancestors, finds one stopped, and pauses the child through
// the backlog's own save, so its work is saved and its agents stop with their sessions kept. No
// status is written to Dispatch for the child, which keeps the status it shows. The root's todo, or
// the label put back, brings the child back to the same work: its pause ends at the same
// generation and phase, and its architect resumes on its session (R36).
func TestAStoppedRootStopsTheChildBelowItAndItsReturnRestoresTheChild(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		stop, back intake.DispatchIssue
	}{
		{name: "a move to backlog", stop: rootMoved(5, record.BacklogStatus, dispatch.LegionLabel), back: rootMoved(7, "todo", dispatch.LegionLabel)},
		{name: "the label taken off", stop: rootMoved(5, "in_progress"), back: rootMoved(7, "in_progress", dispatch.LegionLabel)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newChildArchitectRig(t)
			rootArchitect := superviseRunningRoot(t, rig)
			handleAll(t, rig.machine(doorRoot, claim.RoleArchitect), supervise.StreamTurnEnd{Claim: rootArchitect.Token})
			before, childArchitect := startedChild(t, rig)
			wrote := len(rig.dispatch.statuses)

			rig.apply("stop", tc.stop)
			rig.drain()
			if _, err := rig.pool.Exec(rig.ctx, `update outbox set next_at = now() where issue in ($1, $2)`, doorRoot, doorChild); err != nil {
				t.Fatal(err)
			}
			rig.drain()

			child := readIssue(t, rig.pool, doorChild)
			if child.Backlog == nil || child.Backlog.SavedAt == nil || child.Backlog.ReleasedAt == nil || child.Status != before.Status ||
				child.Phase != before.Phase || child.Generation != before.Generation || slotHeld(t, rig.pool, doorChild) {
				t.Fatalf("the child after its root stopped = %s at generation %d, status %s, pause %+v, slot held %t; want a saved pause that gave its slot back at %s and %d, its status %s kept",
					child.Phase, child.Generation, child.Status, child.Backlog, slotHeld(t, rig.pool, doorChild), before.Phase, before.Generation, before.Status)
			}
			if stopped := rig.machine(doorChild, claim.RoleArchitect).Claim(); stopped.State == childArchitect.State || stopped.Session != childArchitect.Session {
				t.Fatalf("the child's architect after its root stopped = %+v, want it stopped with its session %s kept", stopped, childArchitect.Session)
			}
			if got := rig.dispatch.statuses[wrote:]; len(got) != 0 {
				t.Fatalf("the stop wrote the statuses %v to Dispatch, want none", got)
			}
			called := len(rig.rt.Calls())

			rig.apply("back", tc.back)
			rig.drain()
			child = readIssue(t, rig.pool, doorChild)
			if child.Backlog != nil || child.Generation != before.Generation || child.Phase != before.Phase {
				t.Fatalf("the child after its root came back = %s at generation %d, pause %+v; want %s at %d with no pause",
					child.Phase, child.Generation, child.Backlog, before.Phase, before.Generation)
			}
			launches := launchesSince(rig.rt, childArchitect.Token, called)
			if len(launches) != 1 || launches[0].Method != "Resume" || launches[0].Spec.ResumeSessionFile != childArchitect.SessionFile {
				t.Fatalf("the root's return launched the child's architect %+v, want one resume of %s", launches, childArchitect.SessionFile)
			}
		})
	}
}
