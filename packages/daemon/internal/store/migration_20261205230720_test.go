package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// claimStartingSinceVersion is the version of the migration this file tests.
const claimStartingSinceVersion = 20261205230720

// claimStartingSinceRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const claimStartingSinceRelease = "the release that dates a claim's start"

// 20261205230720 adds claims.starting_since, the moment a claim's start under way began, and the
// way back, the last paragraph of its header (migrations.WayBack), drops it again with the
// migration's version row: the release before writes claims without it, so a moment left in it
// would outlive the start it dated. Run over a store this release wrote: a slot holder with a
// claim launching, whose start the store dated, and a ready claim beside it, which holds no such
// moment. The way back takes away the column and the version row and leaves every row the release
// before reads, by the columns it names; it runs a second time with no error and leaves the store
// as the first run left it. Migrate then runs this migration again, and no other, and the
// launching claim reads with no moment, as at the first upgrade.
func TestTheClaimStartingSinceWayBackLeavesWhatTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := record.NewStore()
	issue := slotsReadingIssue()
	if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if err := records.PutIssue(ctx, tx, issue); err != nil {
			return err
		}
		return records.PutSlot(ctx, tx, record.Slot{Issue: issue.Key, AdmittedAt: time.Date(2026, 12, 5, 9, 0, 0, 0, time.UTC)})
	}); err != nil {
		t.Fatalf("seed the store this release writes: %v", err)
	}
	starting, err := claim.NewToken("acme", issue.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	ready, err := claim.NewToken("acme", issue.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		token claim.Token
		role  claim.Role
		state supervise.ClaimState
	}{
		{starting, claim.RoleImplementer, supervise.StateLaunching},
		{ready, claim.RoleArchitect, supervise.StateReady},
	} {
		if err := st.PutClaim(ctx, supervise.Claim{Token: c.token, Project: "acme", Tree: issue.Key, Issue: issue.Key,
			Role: c.role, Generation: 1, TreeEpoch: 1, State: c.state}); err != nil {
			t.Fatalf("record the claim %s %s: %v", c.token, c.state, err)
		}
	}
	// startsOf reads the moment each claim's start began through the slots reading's own read, by
	// its token, the zero time where it holds none.
	startsOf := func() map[claim.Token]time.Time {
		t.Helper()
		var claims []record.HolderClaim
		if err := Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			claims, err = records.HolderClaims(ctx, tx, "acme")
			return err
		}); err != nil {
			t.Fatalf("read the claims of the slot holder: %v", err)
		}
		starts := map[claim.Token]time.Time{}
		for _, held := range claims {
			starts[held.Token] = held.StartingSince
		}
		return starts
	}
	var written time.Time
	if err := st.Pool().QueryRow(ctx, `select updated_at from claims where token = $1`, string(starting)).Scan(&written); err != nil {
		t.Fatalf("read when the launching claim was written: %v", err)
	}
	if got, want := startsOf(), map[claim.Token]time.Time{starting: written.UTC(), ready: {}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the starts this release dated = %v, want %v", got, want)
	}

	const gone = `select count(*)::text from information_schema.columns where table_schema = current_schema()
		and table_name = 'claims' and column_name = 'starting_since'
		union all select count(*)::text from schema_version where version = 20261205230720`
	const kept = `select line from (select 1 as part, key || ' ' || phase as line from issues
		union all select 2, issue from slots union all select 3, token || ' ' || state from claims) kept
		order by part, line`
	for run := 1; run <= 2; run++ {
		if _, err := st.Pool().Exec(ctx, wayBackOf(t, claimStartingSinceVersion, claimStartingSinceRelease)); err != nil {
			t.Fatalf("run %d of the way back of %s: %v", run, claimStartingSinceRelease, err)
		}
		if got, want := rowsAsText(t, st, gone), []string{"0", "0"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the column and the version row after way back run %d count %v, want %v", run, got, want)
		}
		// What the release before reads stands: the issue, its slot and the claims, by the columns
		// it names.
		if got, want := rowsAsText(t, st, kept), []string{"ACME-1 held", "ACME-1",
			string(ready) + " ready", string(starting) + " launching"}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the rows the release before reads after way back run %d = %v, want %v", run, got, want)
		}
	}

	applied, err := st.Migrate(ctx)
	if err != nil {
		t.Fatalf("migrate forward again: %v", err)
	}
	if applied != 1 {
		t.Fatalf("the roll-forward applied %d migrations, want this one alone, again", applied)
	}
	if got, want := startsOf(), map[claim.Token]time.Time{starting: {}, ready: {}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the starts after the roll-forward = %v, want none: a start under way at the upgrade has no recorded moment", got)
	}
}
