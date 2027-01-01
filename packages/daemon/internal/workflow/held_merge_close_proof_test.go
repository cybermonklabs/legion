package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func heldMergedChildOnItsNextChange(t *testing.T) *waitRig {
	t.Helper()
	rig := heldChild(t, stoppedBeforeItsFirstStep)
	child := rig.issue(waitChild)
	child.NextChange, child.NextChanges = waitGeneration, 1
	seedIssue(t, rig.pool, child)
	rig.mergeChild()
	return rig
}

// The done that stands a child held with its task stopped in verifying is the owning architect's, by a session Dispatch
// proved, whose claim holds its role: the same architect whose done closes a child that waits (owningArchitectsClose).
func TestAHeldMergedChildStaysHeldOnADoneOfItsArchitectsSessionThatIsNotProvenOrHoldsNoRole(t *testing.T) {
	t.Parallel()
	for _, shape := range []struct {
		name string
		rig  func(t *testing.T) *waitRig
	}{
		{name: "a held merged child", rig: func(t *testing.T) *waitRig { return heldMergedChild(t, stoppedBeforeItsFirstStep) }},
		{name: "a held child whose next change merged", rig: heldMergedChildOnItsNextChange},
	} {
		for _, tc := range []struct {
			name   string
			proven bool
			state  supervise.ClaimState
			stands bool
		}{
			{name: "a done Dispatch marks unproven stays held", proven: false},
			{name: "a proven done whose architect claim is retired stays held", proven: true, state: supervise.StateRetired},
			{name: "control: a proven done whose architect claim holds its role stands it in verifying", proven: true, stands: true},
		} {
			t.Run(shape.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				rig := shape.rig(t)
				if tc.state != "" {
					tag, err := rig.pool.Exec(t.Context(), `update claims set state = $1 where session = 'session-architect' and role = 'architect'`,
						string(tc.state))
					if err != nil || tag.RowsAffected() != 1 {
						t.Fatalf("set the architect claim of session-architect to %s: %d rows, %v; want one", tc.state, tag.RowsAffected(), err)
					}
				}
				rig.fact(intake.DispatchIssue{Key: waitChild, ResolvedRepo: waitRepo, Seq: 2, Type: "issue.closed", Status: "done", Title: waitChild,
					Parent: waitRoot, Rank: "V", ActorSession: "session-architect", SessionProven: tc.proven})
				if tc.stands {
					rig.stands(waitChild, phase.Verifying, "testing")
					return
				}
				staysHeld(rig, phase.Admitted, "todo", "the done")
				assertTask(t, tasksOf(t, rig.pool, rig.engine, waitChild), "a", record.TaskStopped, record.TaskPlace{})
				notices := append(noticesOfKind(t, rig.pool, waitRoot, "close-waits"), noticesOfKind(t, rig.pool, waitChild, "close-waits")...)
				if len(notices) != 1 || !strings.HasSuffix(notices[0].Reason, heldDoneSetBack) {
					t.Fatalf("close-waits notices = %+v, want the one set-back that says the child stays held with its task stopped", notices)
				}
				// A passing check neither stands it in verifying nor closes it. (On its next change the read of that open
				// change still publishes its wait, as it does with no done.)
				rig.read(waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
				rig.stands(waitChild, phase.Held, "todo")
				if hold := rig.issue(waitChild).Hold; hold == nil || hold.From != phase.Admitted || hold.Reason != record.HoldTaskStopped {
					t.Fatalf("%s's hold after a passing check = %+v, want it held from admitted for its stopped task", waitChild, hold)
				}
				for _, status := range []string{"testing", "done"} {
					if got := rig.statusWrites(waitChild, status); got != 0 {
						t.Fatalf("%s's %s status writes after a passing check = %d, want none: it stays held", waitChild, status, got)
					}
				}
			})
		}
	}
}
