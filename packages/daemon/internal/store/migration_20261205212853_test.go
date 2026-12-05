package store

import (
	"context"
	"reflect"
	"testing"
)

// claimLaunchFailureTimesVersion is the version of the migration this file tests, so the test can
// migrate through everything before it whatever lands beside it.
const claimLaunchFailureTimesVersion = 20261205212853

// claimLaunchFailureTimesRelease names the release whose way back the migration's header carries,
// as a failure to read that block names it.
const claimLaunchFailureTimesRelease = "the release that holds a claim to its failed launches within the hour"

// 20261205212853 adds claims.launch_failure_times, the moments of a claim's failed launches within
// the hour (supervise.Claim.LaunchFailureTimes, dispatch://INFRA-8048 R3). Every claim the release
// before left takes the default, the empty array, which counts no failed launch, and so does every
// row that release inserts after the upgrade, since it names no such column. That release's write
// of a claim it already holds names the columns it writes, so it leaves the moments this release
// recorded as they stand.
//
// The way back, the last paragraph of the migration's header (migrations.WayBack), drops the column
// and deletes the version row, and runs again with no error; the roll forward then runs the
// migration again, which gives every claim the empty array.
func TestTheClaimKeepsItsFailedLaunchesAndTheWayBackForgetsThem(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, claimLaunchFailureTimesVersion-1)
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	// The release before's write of a claim names each column it writes, and launch_failure_times is
	// none of them.
	const releaseBeforesClaim = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 'ses_i', '', $2, 0, 0, 0, 0)
		on conflict (token) do update set state = excluded.state, launch_failures = excluded.launch_failures`
	exec(releaseBeforesClaim, "legion-legion-legion-208-implementer", "failed")
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the moments of a claim's failed launches: %v", err)
	}
	moments := `select concat(token, '=', launch_failure_times::text) from claims order by token`
	if got := rowsAsText(t, store, moments); !reflect.DeepEqual(got, []string{"legion-legion-legion-208-implementer={}"}) {
		t.Fatalf("the claims after the migration = %v, want the release before's claim counting no failed launch", got)
	}

	exec(releaseBeforesClaim, "legion-legion-legion-209-implementer", "idle")
	exec(`update claims set launch_failure_times = array['2026-12-05T16:42:54Z', '2026-12-05T16:43:56Z']::timestamptz[]
		where token = 'legion-legion-legion-208-implementer'`)
	exec(releaseBeforesClaim, "legion-legion-legion-208-implementer", "launching")
	if got := rowsAsText(t, store, `select count(*)::text from claims
		where token = 'legion-legion-legion-208-implementer' and state = 'launching' and cardinality(launch_failure_times) = 2`); !reflect.DeepEqual(got, []string{"1"}) {
		t.Fatalf("the claim the release before wrote again counts %v, want its two failed launches kept", rowsAsText(t, store, moments))
	}
	if got := rowsAsText(t, store, `select launch_failure_times::text from claims where token = 'legion-legion-legion-209-implementer'`); !reflect.DeepEqual(got, []string{"{}"}) {
		t.Fatalf("the claim the release before inserted after the upgrade counts %v, want no failed launch", got)
	}

	for run := 1; run <= 2; run++ {
		exec(wayBackOf(t, claimLaunchFailureTimesVersion, claimLaunchFailureTimesRelease))
		if columns := rowsAsText(t, store, `select column_name::text from information_schema.columns
			where table_name = 'claims' and column_name = 'launch_failure_times'`); len(columns) != 0 {
			t.Fatalf("the columns of claims after way back run %d hold %v, want no launch_failure_times", run, columns)
		}
		if got := timesRecorded(t, store, claimLaunchFailureTimesVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", run, got)
		}
	}

	if applied, err := store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, %v; want the one the way back re-armed", applied, err)
	}
	if got := rowsAsText(t, store, moments); !reflect.DeepEqual(got,
		[]string{"legion-legion-legion-208-implementer={}", "legion-legion-legion-209-implementer={}"}) {
		t.Fatalf("the claims after the roll forward = %v, want each counting no failed launch", got)
	}
}
