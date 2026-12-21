package daemon

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A hook prompt to a released role waits past its hour only while the workflow can wake that role.
func TestAKeptRoleMessageToAReleasedRoleWaitsPastItsHourOnlyWhileAWakeCanCome(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status string
		ends   bool
	}{
		{name: "the workflow still wakes the role", status: "in_progress"},
		{name: "the issue has left the workflow", status: "backlog", ends: true},
	} {
		t.Run("a hook prompt: "+tc.name, func(t *testing.T) {
			t.Parallel()
			publisher := &holderPublisher{}
			runner, _, pool := runnerIn(t, phase.Implementing, tc.status, publisher, quietLogger())
			holdSlot(t, pool, "LEGION-208")
			publisher.setAbsent(notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer)))
			machine := recordedReleasedClaim(t, runner, claim.RoleImplementer)
			hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-2*time.Hour))

			drainAt(t, runner, 0, "the row's first attempt, past its hour")
			if tc.ends {
				if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
					t.Fatalf("hook prompt rows left = %d, want the row ended at its hour: the issue left the workflow", left)
				}
				if attempts, _ := publisher.snapshot(); attempts != 0 {
					t.Fatalf("publish attempts = %d, want none for a prompt past its hour", attempts)
				}
				if held := machine.Claim(); !held.Released() {
					t.Fatalf("the implementer is %s by %s, want it left released", held.State, held.SuspendedBy)
				}
				held := heldMessages(t, pool)
				if len(held) != 1 {
					t.Fatalf("messages on the issue = %+v, want one naming the prompt", held)
				}
				requireSays(t, held[0].body, "the hour after the hook fired passed and no session of the implementer took it", firedHook.Prompt)
				return
			}
			if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
				t.Fatalf("hook prompt rows left = %d, want one while its released role is woken past its hour", left)
			}
			if held := machine.Claim(); held.Released() {
				t.Fatalf("the implementer is still %s by %s, want the prompt to have woken it", held.State, held.SuspendedBy)
			}
			drainAt(t, runner, 2*time.Minute, "the row's attempt while the woken role launches")
			if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
				t.Fatalf("hook prompt rows left = %d, want one waiting for the woken session", left)
			}
			if held := heldMessages(t, pool); len(held) != 0 {
				t.Fatalf("messages on the issue = %+v, want none while the role's wake is under way", held)
			}
		})
	}
}
