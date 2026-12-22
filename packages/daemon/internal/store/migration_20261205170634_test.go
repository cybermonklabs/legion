package store

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const claimRoleEntriesVersion = 20261205170634

// A claim the earlier schema wrote reads back as a claim of one role, recording no other role's
// entries, with its delivery of its own role. Once migrated, the entries of another role the claim
// was given and the role of its pending task are written and read back with it. The way back drops
// both columns and this version's row and keeps the claim and its delivery, and the roll forward
// reads them back as the earlier schema left them.
func TestTheEntriesOfAClaimsOtherRolesSurviveRestoreAndItsWayBackKeepsTheClaim(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, claimRoleEntriesVersion-1)
	const columns = `select table_name::text || '.' || column_name::text from information_schema.columns
		where table_name in ('claims', 'pending_task_deliveries') order by 1`
	before := rowsAsText(t, st, columns)
	if slices.Contains(before, "claims.role_entries") || slices.Contains(before, "pending_task_deliveries.role") {
		t.Fatal("the database before this migration already has claims.role_entries or pending_task_deliveries.role")
	}
	const token = claim.Token("legion-legion-legion-209-tester")
	if _, err := st.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, deaths, prompt_failures, prompt_retires, uncertain_streak, given_entry)
		values ($1, 'legion', 'LEGION-209', 'LEGION-209', 'tester', 1, '', '', 'idle', 0, 0, 0, 0, 0, 4)`, string(token)); err != nil {
		t.Fatalf("write a claim with the earlier schema: %v", err)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate the earlier database: %v", err)
	}
	// Later migrations add columns to claims (20261205212853: claims.launch_failure_times and
	// claims.readmissions), and a rollback runs their ways back first, newest first, so this way
	// back alone removes only its own two columns: the columns after it are the migrated ones less
	// those two, and every column of the earlier schema stands.
	migrated := rowsAsText(t, st, columns)
	own := []string{"claims.role_entries", "pending_task_deliveries.role"}
	for _, column := range own {
		if !slices.Contains(migrated, column) {
			t.Fatalf("the migrated database has no %s, so the way back has nothing of its own to drop", column)
		}
	}
	read := func() supervise.Claim {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, token)
		if err != nil || !found {
			t.Fatalf("read the claim: found %t, err %v", found, err)
		}
		return c
	}
	if c := read(); c.GivenEntry != 4 || c.RoleEntries != nil {
		t.Fatalf("the migrated claim was given %d and records %+v of other roles, want 4 and none", c.GivenEntry, c.RoleEntries)
	}

	c := read()
	c.RoleEntries = supervise.RoleEntries{claim.RoleReviewer: {Given: 1, Served: 0}}
	task := supervise.Delivery{ID: "outbox:41", Task: "review task b", Phase: phase.Reviewing, Generation: 1, Entry: 1,
		Role: claim.RoleReviewer, QueuedAt: time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)}
	if _, err := st.PutClaimAndDelivery(ctx, c, task); err != nil {
		t.Fatalf("write the reviewer's task and entry: %v", err)
	}
	got := read()
	if got.RoleEntries[claim.RoleReviewer] != (supervise.RoleEntry{Given: 1}) || got.GivenEntry != 4 ||
		got.Pending == nil || got.Pending.Role != claim.RoleReviewer || got.Pending.Entry != 1 {
		t.Fatalf("the claim read back records %+v of other roles, given %d, holding %+v; want the reviewer's entry 1, 4, and the reviewer's task of entry 1",
			got.RoleEntries, got.GivenEntry, got.Pending)
	}

	block := wayBackOf(t, claimRoleEntriesVersion, "the release that keeps the entries of the other roles a claim works")
	if _, err := st.Pool().Exec(ctx, block); err != nil {
		t.Fatalf("run the way back of the other roles' entries: %v", err)
	}
	after := rowsAsText(t, st, columns)
	if want := slices.DeleteFunc(slices.Clone(migrated), func(column string) bool { return slices.Contains(own, column) }); !slices.Equal(after, want) {
		t.Fatalf("the columns after the way back = %v, want the migrated %v less %v", after, migrated, own)
	}
	// A later migration that drops a column of the earlier schema (20261222043458:
	// claims.stopped_at) has taken it before this way back runs, so the earlier columns this way
	// back must keep are those the migrated database still holds.
	for _, column := range before {
		if slices.Contains(migrated, column) && !slices.Contains(after, column) {
			t.Fatalf("the columns after the way back = %v, want each column of the earlier schema, %s among them", after, column)
		}
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261205170634`); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("version rows after the way back = %v, want zero", got)
	}
	if got := rowsAsText(t, st, `select given_entry::text || ' ' || d.entry::text from claims c join pending_task_deliveries d on d.claim_token = c.token`); !slices.Equal(got, []string{"4 1"}) {
		t.Fatalf("the claim and its task after the way back = %v, want given 4 and its task of entry 1", got)
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if c := read(); c.RoleEntries != nil || c.Pending == nil || c.Pending.Role != "" {
		t.Fatalf("the rolled-forward claim records %+v of other roles and holds %+v, want none and a task of its own role", c.RoleEntries, c.Pending)
	}
}
