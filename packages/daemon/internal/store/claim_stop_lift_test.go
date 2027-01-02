package store

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

// A lift (LiftClaimStop) lowers the stored stop mark that the lifting machine read, or an older one, and the
// launch check then lets the claim start. A lift of an older mark than the one stored, as from a machine that
// had not read a stop the workflow recorded since (RecordClaimStartStop), lowers nothing; nor does a claim
// write from that snapshot.
func TestALiftLowersOnlyAStopNoNewerThanTheOneItRead(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	const read, newer = 58, 71
	c, err := st.AdmitClaim(ctx, supervise.Claim{Token: "legion-legion-legion-209-implementer",
		Project: "legion", Tree: rootIssue, Issue: childIssue, Role: claim.RoleImplementer,
		State: supervise.StateQueued, Generation: 2, ServingGeneration: 2, LastStartRow: read - 1})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.pool.Exec(ctx, `update claims set stopped_start_row = $2 where token = $1`, c.Token, read); err != nil {
		t.Fatal(err)
	}
	c.StoppedStartRow = read
	mark := func() int64 {
		t.Helper()
		got, found, err := st.ReadClaim(ctx, c.Token)
		if err != nil || !found {
			t.Fatalf("read claim %s: found %t, %v", c.Token, found, err)
		}
		return got.StoppedStartRow
	}
	looks := 0
	st.QueueNewsLooks(func(context.Context, pgx.Tx, string) error { looks++; return nil })
	wantLooks := func(after string, want int) {
		t.Helper()
		if looks != want {
			t.Fatalf("%d looks at the news after %s, want %d: each lift that lowers the mark queues one", looks, after, want)
		}
	}
	if got := mark(); got != read {
		t.Fatalf("the admitted claim stores stop mark %d, want %d", got, read)
	}
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		return RecordClaimStartStop(ctx, tx, c.Token, newer)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.LiftClaimStop(ctx, c.Token, read); err != nil {
		t.Fatal(err)
	}
	if got := mark(); got != newer {
		t.Fatalf("a lift of mark %d over the workflow's newer stop %d left mark %d, want %d", read, newer, got, newer)
	}
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	wantLooks("a lift under a newer stop", 0)
	if got := mark(); got != newer {
		t.Fatalf("a save from the snapshot at mark %d over the workflow's newer stop %d left mark %d, want %d", read, newer, got, newer)
	}
	c.LastStartRow = newer
	if err := st.CheckLaunch(ctx, c); err == nil {
		t.Fatalf("launch check of start row %d under the stop %d passed, want it refused", newer, newer)
	}

	if err := st.LiftClaimStop(ctx, c.Token, newer); err != nil {
		t.Fatal(err)
	}
	if got := mark(); got != 0 {
		t.Fatalf("a lift of the stored mark %d left mark %d, want 0", newer, got)
	}
	wantLooks("a lift of the stored mark", 1)
	if err := st.CheckLaunch(ctx, c); err != nil {
		t.Fatalf("launch check of start row %d after the lift: %v", c.LastStartRow, err)
	}
	c.StoppedStartRow = 0
	if _, err := st.PutClaim(ctx, c); err != nil {
		t.Fatal(err)
	}
	if got := mark(); got != 0 {
		t.Fatalf("a save after the lift left mark %d, want 0", got)
	}

	// The mark of a stop with no outbox row and no start row is -1 (supervise.stopMarkOf). A lift of it lowers
	// it, and does not lower a positive stop it never read.
	if _, err := st.pool.Exec(ctx, `update claims set stopped_start_row = -1 where token = $1`, c.Token); err != nil {
		t.Fatal(err)
	}
	if got := mark(); got != -1 {
		t.Fatalf("the claim stores stop mark %d, want -1", got)
	}
	if err := st.LiftClaimStop(ctx, c.Token, -1); err != nil {
		t.Fatal(err)
	}
	if got := mark(); got != 0 {
		t.Fatalf("a lift of mark -1 left mark %d, want 0", got)
	}
	wantLooks("a lift of mark -1", 2)
	if err := Transact(ctx, st.pool, func(ctx context.Context, tx pgx.Tx) error {
		return RecordClaimStartStop(ctx, tx, c.Token, newer+1)
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.LiftClaimStop(ctx, c.Token, -1); err != nil {
		t.Fatal(err)
	}
	if got := mark(); got != newer+1 {
		t.Fatalf("a lift of mark -1 over the workflow's stop %d left mark %d, want %d", newer+1, got, newer+1)
	}
	wantLooks("a lift of mark -1 under a newer stop", 2)
}

// A lift of an architect's stop queues again the step that the stop cancelled, once, with the lift. A lift that lowers no
// mark queues nothing, and nor does a lift of another role's stop: its task brings that role back.
func TestALiftOfAnArchitectsStopQueuesItsStepAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	if _, err := st.OpenTreeLifecycle(ctx, "legion", rootIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	type step struct {
		issue string
		token claim.Token
	}
	var steps []step
	st.QueueStoppedSteps(func(_ context.Context, _ pgx.Tx, issue string, token claim.Token) error {
		steps = append(steps, step{issue, token})
		return nil
	})
	const mark = 58
	for _, tc := range []struct {
		role  claim.Role
		steps int
	}{{claim.RoleArchitect, 1}, {claim.RoleImplementer, 0}} {
		steps = nil
		token, err := claim.NewToken("legion", rootIssue, tc.role)
		if err != nil {
			t.Fatal(err)
		}
		c, err := st.AdmitClaim(ctx, supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue,
			Role: tc.role, State: supervise.StateQueued, Generation: 2, ServingGeneration: 2, LastStartRow: mark - 1})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := st.pool.Exec(ctx, `update claims set stopped_start_row = $2 where token = $1`, c.Token, mark); err != nil {
			t.Fatal(err)
		}
		if err := st.LiftClaimStop(ctx, c.Token, mark-1); err != nil {
			t.Fatal(err)
		}
		if len(steps) != 0 {
			t.Fatalf("a lift of an older mark than the stored stop of the %s queued %+v, want nothing", tc.role, steps)
		}
		for range 2 {
			if err := st.LiftClaimStop(ctx, c.Token, mark); err != nil {
				t.Fatal(err)
			}
		}
		if len(steps) != tc.steps || tc.steps == 1 && steps[0] != (step{rootIssue, c.Token}) {
			t.Fatalf("the lift of the stop of the %s, and one more, queued %+v, want %d step of its claim", tc.role, steps, tc.steps)
		}
	}
}
