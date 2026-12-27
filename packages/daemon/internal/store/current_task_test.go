package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const claimCurrentTaskVersion = 20261227174641

// The write that ends a turn moves the unreported task from its delivery row to the claim's row.
func TestAnUnreportedTaskMovesFromItsDeliveryRowToItsClaimsRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1)`)
	token, err := claim.NewToken("legion", "LEGION-1", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	c := supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleImplementer,
		Generation: 1, State: supervise.StateWorking, Session: "ses-implementer", GivenEntry: 1}
	task := supervise.Delivery{ID: "outbox:7", Task: "implement the plan", Phase: phase.Implementing, Generation: 1, Entry: 1,
		QueuedAt: at(1), ConfirmedAt: at(2)}
	if _, err := st.PutClaimAndDelivery(ctx, c, task); err != nil {
		t.Fatal(err)
	}
	read := func(when string) supervise.Claim {
		t.Helper()
		got, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found {
			t.Fatalf("read the claim %s: found %t, %v", when, found, err)
		}
		return got
	}
	if got := read("in its turn"); got.Pending == nil || got.Current != nil {
		t.Fatalf("in its turn the store holds the slot %+v and the current task %+v, want the slot alone", got.Pending, got.Current)
	}
	c.State, c.Current = supervise.StateIdle, &task
	if _, err := st.RetireDelivery(ctx, c, task.ID); err != nil {
		t.Fatal(err)
	}
	if got := read("after its turn"); got.Pending != nil || got.Current == nil || !reflect.DeepEqual(*got.Current, task) {
		t.Fatalf("after its turn the store holds the slot %+v and the current task %+v, want %+v as the current task alone", got.Pending, got.Current, task)
	}
	c.Current = nil
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := read("after its report"); got.Current != nil {
		t.Fatalf("after its report the store still keeps %+v", got.Current)
	}
}
