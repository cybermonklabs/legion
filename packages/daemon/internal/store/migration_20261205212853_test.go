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
// the hour (supervise.Claim.LaunchFailureTimes, dispatch://INFRA-8048 R3), claims.readmissions, the
// newest re-admission of each issue whose reset a claim took (supervise.Claim.Readmissions),
// issues.readmitted_generation and issues.readmitted_seq, the generation of an issue its newest
// re-admission opened and the sequence of that move in its Dispatch event log
// (record.Issue.ReadmittedGeneration, ReadmittedSeq), and the re-admission each wait of a start
// keeps, null for none: issues.children_wait_readmission, plan_tasks.children_wait_readmission and
// plan_tasks.start_readmission. Every claim the release before left takes the defaults, the empty
// array, which counts no failed launch, and the empty object, no re-admission, and so does every
// row that release inserts after the upgrade, since it names no such column. That release's write
// of a claim it already holds names the columns it writes, so it leaves what this release recorded
// as it stands.
//
// The way back, the last paragraph of the migration's header (migrations.WayBack), takes the key
// `readmission` of a re-admission's start (record.SuperviseRequest.Readmission), which the release
// before decodes strictly and knows nothing of, off each queued supervise row and leaves every
// other key and every other kind's row, drops the seven columns and deletes the version row, and
// runs again with no error; the roll forward then runs the migration again, which gives every row
// the defaults.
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
	// The release before's write of a claim names each column it writes, and none of the new ones
	// is among them.
	const releaseBeforesClaim = `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', 'LEGION-208', 'LEGION-208', 'implementer', 1, 'ses_i', '', $2, 0, 0, 0, 0)
		on conflict (token) do update set state = excluded.state, launch_failures = excluded.launch_failures`
	exec(releaseBeforesClaim, "legion-legion-legion-208-implementer", "failed")
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the moments of a claim's failed launches: %v", err)
	}
	moments := `select concat(token, '=', launch_failure_times::text, ' ', readmissions::text) from claims order by token`
	if got := rowsAsText(t, store, moments); !reflect.DeepEqual(got, []string{"legion-legion-legion-208-implementer={} {}"}) {
		t.Fatalf("the claims after the migration = %v, want the release before's claim counting no failed launch and taking no re-admission", got)
	}
	if got := rowsAsText(t, store, `select concat(table_name, '.', column_name, ' ', data_type, ' ', coalesce(column_default, 'null'), ' ', is_nullable)
		from information_schema.columns where (table_name = 'issues' and column_name in ('readmitted_generation', 'readmitted_seq', 'children_wait_readmission'))
		or (table_name = 'plan_tasks' and column_name in ('children_wait_readmission', 'start_readmission')) order by table_name, column_name`); !reflect.DeepEqual(got,
		[]string{"issues.children_wait_readmission jsonb null YES", "issues.readmitted_generation bigint 0 NO", "issues.readmitted_seq bigint 0 NO",
			"plan_tasks.children_wait_readmission jsonb null YES", "plan_tasks.start_readmission jsonb null YES"}) {
		t.Fatalf("the issue and plan task columns after the migration = %v, want the re-admitted generation and sequence at 0 and each wait's re-admission none", got)
	}

	exec(releaseBeforesClaim, "legion-legion-legion-209-implementer", "idle")
	exec(`update claims set launch_failure_times = array['2026-12-05T16:42:54Z', '2026-12-05T16:43:56Z']::timestamptz[],
		readmissions = '{"LEGION-208": 7}'
		where token = 'legion-legion-legion-208-implementer'`)
	exec(releaseBeforesClaim, "legion-legion-legion-208-implementer", "launching")
	if got := rowsAsText(t, store, `select count(*)::text from claims
		where token = 'legion-legion-legion-208-implementer' and state = 'launching' and cardinality(launch_failure_times) = 2
		and readmissions = '{"LEGION-208": 7}'`); !reflect.DeepEqual(got, []string{"1"}) {
		t.Fatalf("the claim the release before wrote again stands %v, want its two failed launches and its re-admission kept", rowsAsText(t, store, moments))
	}
	if got := rowsAsText(t, store, `select concat(launch_failure_times::text, ' ', readmissions::text) from claims
		where token = 'legion-legion-legion-209-implementer'`); !reflect.DeepEqual(got, []string{"{} {}"}) {
		t.Fatalf("the claim the release before inserted after the upgrade stands %v, want no failed launch and no re-admission", got)
	}

	const start = `{"op":"start","tree":"LEGION-208","role":"implementer","generation":1,"phase":"implementing","task":"Build it.","readmission":{"issue":"LEGION-208","seq":7}}`
	const notice = `{"kind":"task-stopped","role":"implementer","readmission":{"issue":"LEGION-208","seq":7}}`
	ids := map[string]int64{}
	for kind, payload := range map[string]string{"supervise": start, "notice": notice} {
		var id int64
		if err := store.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, 'LEGION-208', $2, 0, now(), '', '') returning id`, kind, payload).Scan(&id); err != nil {
			t.Fatalf("queue the %s row: %v", kind, err)
		}
		ids[kind] = id
	}

	for run := 1; run <= 2; run++ {
		exec(wayBackOf(t, claimLaunchFailureTimesVersion, claimLaunchFailureTimesRelease))
		if columns := rowsAsText(t, store, `select concat(table_name, '.', column_name) from information_schema.columns
			where (table_name = 'claims' and column_name in ('launch_failure_times', 'readmissions'))
			or (table_name = 'issues' and column_name in ('readmitted_generation', 'readmitted_seq', 'children_wait_readmission'))
			or (table_name = 'plan_tasks' and column_name in ('children_wait_readmission', 'start_readmission'))`); len(columns) != 0 {
			t.Fatalf("the columns after way back run %d hold %v, want none of the migration's", run, columns)
		}
		if got := timesRecorded(t, store, claimLaunchFailureTimesVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", run, got)
		}
		if got := rowsAsText(t, store, `select (payload ? 'readmission')::text || ' ' || coalesce(payload->>'task', '') from outbox where id = $1`,
			ids["supervise"]); !reflect.DeepEqual(got, []string{"false Build it."}) {
			t.Fatalf("the start after way back run %d = %v, want the key readmission taken off and its task kept", run, got)
		}
		if got := rowsAsText(t, store, `select (payload ? 'readmission')::text from outbox where id = $1`, ids["notice"]); !reflect.DeepEqual(got, []string{"true"}) {
			t.Fatalf("the notice after way back run %d = %v, want it as it was: the way back takes the key off supervise rows alone", run, got)
		}
	}

	if applied, err := store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, %v; want the one the way back re-armed", applied, err)
	}
	if got := rowsAsText(t, store, moments); !reflect.DeepEqual(got,
		[]string{"legion-legion-legion-208-implementer={} {}", "legion-legion-legion-209-implementer={} {}"}) {
		t.Fatalf("the claims after the roll forward = %v, want each counting no failed launch and taking no re-admission", got)
	}
}
