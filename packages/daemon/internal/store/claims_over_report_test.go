package store

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// A claim write answers the over mark it left on the claim's row (putClaim, upsertClaim's
// returning clause), which the store's trigger computes from the state the write gives the claim
// and its issue's status (claims_over_follows_state), and each read of the claim reads that mark
// (claimColumns, scanClaim). A queued claim of an issue done, in triage or in the icebox is over:
// ReadClaim and ClaimOfProject read it over, and the live read (LiveClaims) leaves it out. A claim
// in any other state of such an issue, a queued claim of an issue in backlog, to do or in
// progress, of an issue the store records no row of, and the project's controller are not over,
// and are live. The mark is the store's alone: a claim that says it is over is written not over
// where its row is not.
//
// The answer is the mark the write left, not the one the row held before it: the write of a
// claim whose session ended after its issue left the workflow, queued, answers over, a launch's
// write of the same claim clears it, and a write of a claim as it stands answers the mark a move
// of its issue's status left on the row (issues_status_moves_claims_over). The admission
// (AdmitClaim) answers on the claim it answers the mark its write left.
//
// The fault each half catches: a write that answers no mark, or the mark the claim carried
// (the mark not read back from the statement), fails the over and the not-over cases; a read that
// leaves claims.over out reads every claim not over and fails the reads of the over ones.
func TestAClaimWriteAnswersTheOverMarkItLeft(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-2', 'LEGION-1', 'LEGION', 'a closed child', 'done', 1, 'done', 'B', 1),
		('LEGION-3', 'LEGION-1', 'LEGION', 'a child in triage', 'implementing', 1, 'triage', 'C', 1),
		('LEGION-4', 'LEGION-1', 'LEGION', 'a child in the icebox', 'implementing', 1, 'icebox', 'D', 1),
		('LEGION-5', 'LEGION-1', 'LEGION', 'a child in backlog', 'implementing', 1, 'backlog', 'E', 1),
		('LEGION-6', 'LEGION-1', 'LEGION', 'a child to do', 'implementing', 1, 'todo', 'F', 1)`)
	claimOf := func(issue string, role claim.Role, state supervise.ClaimState) supervise.Claim {
		t.Helper()
		token, err := claim.NewToken("legion", issue, role)
		if err != nil {
			t.Fatal(err)
		}
		return supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: issue, Role: role,
			Generation: 1, State: state, Session: "ses-" + string(token)}
	}
	write := func(c supervise.Claim) bool {
		t.Helper()
		var over bool
		if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
			written, err := st.putClaim(ctx, tx, c)
			over = written.over
			return err
		}); err != nil {
			t.Fatalf("write the %s claim %s: %v", c.State, c.Token, err)
		}
		return over
	}
	controller := supervise.Claim{Token: claim.ControllerToken("legion"), Project: "legion", Role: claim.RoleController,
		Generation: 1, State: supervise.StateQueued, Session: "ses-controller"}
	saysOver := claimOf("LEGION-6", claim.RoleTester, supervise.StateQueued)
	saysOver.Over = true

	cases := []struct {
		name string
		c    supervise.Claim
		over bool
	}{
		{"a queued claim of a done issue", claimOf("LEGION-2", claim.RoleImplementer, supervise.StateQueued), true},
		{"a queued claim of an issue in triage", claimOf("LEGION-3", claim.RoleImplementer, supervise.StateQueued), true},
		{"a queued claim of an issue in the icebox", claimOf("LEGION-4", claim.RoleImplementer, supervise.StateQueued), true},
		{"a launching claim of a done issue", claimOf("LEGION-2", claim.RoleTester, supervise.StateLaunching), false},
		{"a working claim of a done issue", claimOf("LEGION-2", claim.RoleReviewer, supervise.StateWorking), false},
		{"an idle claim of an issue in triage", claimOf("LEGION-3", claim.RoleTester, supervise.StateIdle), false},
		{"a failed claim of an issue in the icebox", claimOf("LEGION-4", claim.RoleTester, supervise.StateFailed), false},
		{"a queued claim of an issue in backlog", claimOf("LEGION-5", claim.RoleImplementer, supervise.StateQueued), false},
		{"a queued claim of an issue to do", claimOf("LEGION-6", claim.RoleImplementer, supervise.StateQueued), false},
		{"a queued claim of an issue in progress", claimOf("LEGION-1", claim.RoleArchitect, supervise.StateQueued), false},
		{"a queued claim of an issue the store records no row of", claimOf("LEGION-9", claim.RoleImplementer, supervise.StateQueued), false},
		{"the project's controller, queued", controller, false},
		{"a queued claim of an issue to do that says it is over", saysOver, false},
	}
	for _, tc := range cases {
		if got := write(tc.c); got != tc.over {
			t.Errorf("%s: the write answered over %t, want %t", tc.name, got, tc.over)
		}
		read, found, err := st.ReadClaim(ctx, tc.c.Token)
		if err != nil || !found || read.Over != tc.over {
			t.Errorf("%s: ReadClaim = over %t, found %t, %v; want over %t", tc.name, read.Over, found, err, tc.over)
		}
		ofProject, found, err := st.ClaimOfProject(ctx, "legion", tc.c.Token)
		if err != nil || !found || ofProject.Over != tc.over {
			t.Errorf("%s: ClaimOfProject = over %t, found %t, %v; want over %t", tc.name, ofProject.Over, found, err, tc.over)
		}
	}
	live, err := st.LiveClaims(ctx, "legion")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range cases {
		listed := slices.ContainsFunc(live, func(c supervise.Claim) bool { return c.Token == tc.c.Token })
		if listed == tc.over {
			t.Errorf("%s: the live read lists it %t, want %t", tc.name, listed, !tc.over)
		}
	}

	// The tester of the closed issue, launching above, ends its session: queued, it is over; its
	// next launch clears the mark.
	ended := claimOf("LEGION-2", claim.RoleTester, supervise.StateQueued)
	if !write(ended) {
		t.Error("the end of a session of a claim of a done issue answered not over")
	}
	ended.State = supervise.StateLaunching
	if write(ended) {
		t.Error("a launch of a claim of a done issue answered over")
	}

	// The queued claim of the issue to do, written above not over, is written again as it stands
	// after its issue is done, and again after the issue is back to do: each answers the mark the
	// move of the status left on the row.
	todo := claimOf("LEGION-6", claim.RoleImplementer, supervise.StateQueued)
	execAll(t, st, `update issues set status = 'done' where key = 'LEGION-6'`)
	if !write(todo) {
		t.Error("a write of the queued claim of an issue moved to done answered not over")
	}
	execAll(t, st, `update issues set status = 'todo' where key = 'LEGION-6'`)
	if write(todo) {
		t.Error("a write of the queued claim of an issue moved back to do answered over")
	}

	if _, err := st.OpenTreeLifecycle(ctx, "legion", "LEGION-1", treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("open the lifecycle of LEGION-1: %v", err)
	}
	admittedSaysOver := claimOf("LEGION-5", claim.RoleTester, supervise.StateQueued)
	admittedSaysOver.Over = true
	for _, tc := range []struct {
		name string
		c    supervise.Claim
		over bool
	}{
		{"a queued claim of an issue in the icebox", claimOf("LEGION-4", claim.RolePlanner, supervise.StateQueued), true},
		{"a launching claim of an issue in the icebox", claimOf("LEGION-4", claim.RoleReviewer, supervise.StateLaunching), false},
		{"a queued claim of an issue in backlog", claimOf("LEGION-5", claim.RolePlanner, supervise.StateQueued), false},
		{"a queued claim of an issue in backlog that says it is over", admittedSaysOver, false},
		{"the project's controller, queued", controller, false},
	} {
		admitted, err := st.AdmitClaim(ctx, tc.c)
		if err != nil {
			t.Errorf("admit %s: %v", tc.name, err)
			continue
		}
		if admitted.Over != tc.over {
			t.Errorf("the admission of %s answered over %t, want %t", tc.name, admitted.Over, tc.over)
		}
		if read, _, err := st.ReadClaim(ctx, tc.c.Token); err != nil || read.Over != tc.over {
			t.Errorf("after the admission of %s ReadClaim = over %t, %v; want %t", tc.name, read.Over, err, tc.over)
		}
	}
}

// Each claim write a machine makes answers the over mark its own statement left on the claim's row
// (supervise.Store): PutClaim, PutClaimAndDelivery, RetireDelivery and ReleaseHolds alike. The
// implementer of the done LEGION-2 written working answers not over, written queued answers over,
// and written launching answers not over again, since the launch's write clears the mark. A write
// the store refuses answers not over with its error, whatever the statement inside its rolled-back
// transaction left: the retirement of a delivery the row does not hold
// (supervise.ErrNoSuchDelivery), of the queued claim whose row stays over.
//
// The fault each case catches: a method that answers no mark, or the mark the claim carried (none
// here), fails its queued case; one that answers the mark the row held before the write fails its
// working and launching cases; one that answers the mark of a write that rolled back fails the
// refused retirement.
func TestEachClaimWriteOfAMachineAnswersTheOverMarkItLeft(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'root', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-2', 'LEGION-1', 'LEGION', 'a closed child', 'done', 1, 'done', 'B', 1)`)
	token, err := claim.NewToken("legion", "LEGION-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	claimIn := func(state supervise.ClaimState) supervise.Claim {
		return supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: "LEGION-2", Role: claim.RoleImplementer,
			Generation: 1, State: state, Session: "ses-implementer"}
	}
	task := func(id string) supervise.Delivery {
		return supervise.Delivery{ID: id, Task: "test it", QueuedAt: at(1)}
	}
	for _, w := range []struct {
		name  string
		write func(c supervise.Claim) (bool, error)
	}{
		{"PutClaim", func(c supervise.Claim) (bool, error) { return st.PutClaim(ctx, c) }},
		{"PutClaimAndDelivery", func(c supervise.Claim) (bool, error) { return st.PutClaimAndDelivery(ctx, c, task("delivery-1")) }},
		{"RetireDelivery", func(c supervise.Claim) (bool, error) {
			if _, err := st.PutClaimAndDelivery(ctx, claimIn(supervise.StateWorking), task("delivery-2")); err != nil {
				return false, err
			}
			return st.RetireDelivery(ctx, c, "delivery-2")
		}},
		{"ReleaseHolds", func(c supervise.Claim) (bool, error) {
			_, over, err := st.ReleaseHolds(ctx, c, nil)
			return over, err
		}},
	} {
		for _, tc := range []struct {
			state supervise.ClaimState
			over  bool
		}{
			{supervise.StateWorking, false},
			{supervise.StateQueued, true},
			{supervise.StateLaunching, false},
		} {
			over, err := w.write(claimIn(tc.state))
			if err != nil || over != tc.over {
				t.Errorf("%s of the %s implementer of the done LEGION-2 answered over %t, %v; want over %t", w.name, tc.state, over, err, tc.over)
			}
		}
	}

	if over, err := st.PutClaim(ctx, claimIn(supervise.StateQueued)); err != nil || !over {
		t.Fatalf("the queued implementer of the done LEGION-2 answered over %t, %v; want over", over, err)
	}
	over, err := st.RetireDelivery(ctx, claimIn(supervise.StateQueued), "delivery-held-by-no-row")
	if !errors.Is(err, supervise.ErrNoSuchDelivery) || over {
		t.Fatalf("the retirement of a delivery the row does not hold answered over %t, %v; want not over with %v", over, err, supervise.ErrNoSuchDelivery)
	}
	if read, found, err := st.ReadClaim(ctx, token); err != nil || !found || !read.Over {
		t.Fatalf("after the refused retirement ReadClaim = over %t, found %t, %v; want the row over still", read.Over, found, err)
	}
}
