package store

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// relaunchOwedVersion is 20261222063251_claims_relaunch_owed.
const relaunchOwedVersion = 20261222063251

// The upgrade adds the mark of a boot relaunch owed with every row the table holds reading none,
// and a claim write records the mark and the read gives it back, set and cleared. The way back
// drops the column and leaves every claim as it stands, and runs again with no error. The claim
// the upgrade finds is written by this release and then taken back to the release before's schema
// by the way back, since this release's claim write names the column the release before lacks:
// the mark it held goes with the column, and the upgrade over that row reads none.
func TestTheUpgradeRecordsTheBootRelaunchOwedOfAClaim(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, relaunchOwedVersion)
	// Apply the later columns the current claim reader and writer name.
	applyVersion(t, st, stoppedStartRowVersion)
	applyVersion(t, st, launchFromVersion)
	applyVersion(t, st, startFenceVersion)
	block := wayBackOf(t, relaunchOwedVersion, "the boot relaunch owed")
	held := tmuxClaim("legion-LEGION-209-implementer")
	held.RelaunchOwedAt = time.Date(2026, 12, 20, 15, 0, 0, 0, time.UTC)
	if _, err := st.PutClaim(ctx, held); err != nil {
		t.Fatal(err)
	}
	if err := runWayBack(t, st, block); err != nil {
		t.Fatalf("take the database back to the release before: %v", err)
	}

	migrateThrough(t, st, relaunchOwedVersion)

	if got := rowsAsText(t, st, `select token || ' ' || (relaunch_owed_at is null)::text from claims order by token`); !reflect.DeepEqual(got,
		[]string{"legion-LEGION-209-implementer true"}) {
		t.Fatalf("after the upgrade the claims read %q, want the one claim owed no relaunch", got)
	}
	c := tmuxClaim("legion-LEGION-210-implementer")
	c.State, c.Locator = supervise.StateQueued, nil
	owed := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{owed, {}} {
		c.RelaunchOwedAt = at
		if _, err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
		got, found, err := st.ReadClaim(ctx, c.Token)
		if err != nil || !found || !got.RelaunchOwedAt.Equal(at) {
			t.Fatalf("the claim written with RelaunchOwedAt %s reads %s (found %t, error %v)", at, got.RelaunchOwedAt, found, err)
		}
	}

	for _, run := range []string{"first", "second"} {
		if err := runWayBack(t, st, block); err != nil {
			t.Fatalf("run the way back a %s time: %v", run, err)
		}
	}
	if left := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_name = 'claims' and column_name = 'relaunch_owed_at'`); len(left) != 0 {
		t.Fatalf("after the way back the claims table still has the column %q", left)
	}
	if got, want := rowsAsText(t, st, `select token || ' ' || state from claims order by token`), []string{
		"legion-LEGION-209-implementer " + string(held.State),
		"legion-LEGION-210-implementer queued",
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back the claims are %q, want %q", got, want)
	}
}

// The release before names each claims column it writes and never relaunch_owed_at, so a database
// rolled back without the way back keeps the mark through its writes: a stop of a claim owed a
// boot relaunch, written as that release writes it, leaves the mark the stop should have cleared,
// and the roll forward reads the stopped claim as a boot relaunch owed, which its boot relaunches.
// The way back, run before the release before starts, drops the mark with the column, so the roll
// forward reads the stopped claim as one no relaunch is owed. The stop the release before writes
// is its upsert's update of the claim's row, which sets the columns that release knows and leaves
// this one as it stands.
func TestARollBackWithoutTheWayBackRelaunchesAStoppedClaimAtTheRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name    string
		wayBack bool
		owed    bool
	}{
		{name: "without the way back", wayBack: false, owed: true},
		{name: "with the way back", wayBack: true, owed: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := emptyStore(t)
			migrateThrough(t, st, relaunchOwedVersion)
			applyVersion(t, st, stoppedStartRowVersion)
			applyVersion(t, st, launchFromVersion)
			applyVersion(t, st, startFenceVersion)
			token := claim.Token("legion-LEGION-209-implementer")
			c := tmuxClaim(token)
			c.State, c.Locator = supervise.StateQueued, nil
			c.RelaunchOwedAt = time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
			if _, err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}

			// The rollback: the release before starts, with or without the way back run first.
			if tc.wayBack {
				if err := runWayBack(t, st, wayBackOf(t, relaunchOwedVersion, "the boot relaunch owed")); err != nil {
					t.Fatalf("run the way back: %v", err)
				}
			}
			// The release before's stop of the claim: queued, its session ended, written by an
			// upsert that names no relaunch_owed_at.
			execAll(t, st, `update claims set state = 'queued', locator = null, session = '', session_file = '',
				updated_at = now() where token = 'legion-LEGION-209-implementer'`)

			// The roll forward.
			migrateThrough(t, st, relaunchOwedVersion)
			got, found, err := st.ReadClaim(ctx, token)
			if err != nil || !found {
				t.Fatalf("read the claim after the roll forward: found %t, %v", found, err)
			}
			if owes := got.OwedBootRelaunch(); owes != tc.owed {
				t.Fatalf("after the roll forward the stopped claim owes a boot relaunch %t (mark %s), want %t", owes, got.RelaunchOwedAt, tc.owed)
			}
		})
	}
}
