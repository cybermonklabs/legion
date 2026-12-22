package store

import (
	"slices"
	"testing"
)

// The recovery migration admits a recovery step and a standalone receipt, records two turn
// times, and widens the pause index. Its way back deletes the two new queued operations, but
// keeps older work and restores the earlier database. The same migration then runs again.
func TestTheDaemonRecoveryMigrationAndItsWayBack(t *testing.T) {
	t.Parallel()
	const version = 20261222053042 // 20261222053042_daemon_recoveries.up.sql
	st := emptyStore(t)
	migrateThrough(t, st, version-1)

	const turnColumns = `select column_name || ' ' || data_type || ' ' || is_nullable
		from information_schema.columns where table_schema = current_schema() and table_name = 'claims'
		and column_name in ('clean_turn_at', 'provider_error_at') order by column_name`
	checkPauseOps := func(when string, want ...string) {
		t.Helper()
		var predicate string
		if err := st.Pool().QueryRow(t.Context(), `select pg_get_expr(indpred, indrelid) from pg_index
			where indexrelid = to_regclass('outbox_pause_due') and indrelid = 'outbox'::regclass and indisvalid`).Scan(&predicate); err != nil {
			t.Fatalf("read the partial outbox_pause_due index %s: %v", when, err)
		}
		got := rowsAsText(t, st, `select payload->>'op' from (values
			('supervise', '{"op":"compact"}'::jsonb), ('supervise', '{"op":"fresh_session"}'::jsonb),
			('supervise', '{"op":"retire_task"}'::jsonb), ('supervise', '{"op":"start"}'::jsonb)
			) as outbox(kind, payload) where `+predicate+` order by 1`)
		if !slices.Equal(got, want) {
			t.Fatalf("supervise operations in outbox_pause_due %s = %v, want %v", when, got, want)
		}
	}
	if tableExists(t, st, "recoveries") || timesRecorded(t, st, version) != 0 {
		t.Fatal("the previous schema already has the recoveries table or its migration version")
	}
	if columns := rowsAsText(t, st, turnColumns); len(columns) != 0 {
		t.Fatalf("recovery turn columns before the migration = %v, want none", columns)
	}
	checkPauseOps("before the migration", "start")

	execAll(t, st,
		`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			launch_failures, prompt_failures, prompt_retires, uncertain_streak)
			values ('legion-LEGION-1-architect', 'LEGION', 'LEGION-1', 'LEGION-1', 'architect', 1, '', '', 'idle', 0, 0, 0, 0)`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('supervise', 'LEGION-1', '{"op":"start","tree":"LEGION-1","role":"architect"}', 1, now(), 'retry'),
			('supervise', 'LEGION-2', '{"op":"end_session","tree":"LEGION-2","role":"tester"}', 0, now(), ''),
			('notice', 'LEGION-2', '{"kind":"worker-died","role":"tester","reason":"process exited"}', 0, now(), '')`,
	)
	const outboxRows = `select row_to_json(o)::text from outbox o order by id`
	oldRows := rowsAsText(t, st, outboxRows)
	if len(oldRows) != 3 {
		t.Fatalf("legacy outbox fixture has %d rows, want the ordinary start, a session end and an unrelated notice", len(oldRows))
	}
	before := databaseState(t, st)
	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("the upgrade applied %d migrations, want only %d", applied, version)
	}
	if !tableExists(t, st, "recoveries") || timesRecorded(t, st, version) != 1 {
		t.Fatal("the upgrade did not create the recoveries table and record its migration once")
	}
	if got, want := rowsAsText(t, st, turnColumns), []string{
		"clean_turn_at timestamp with time zone YES", "provider_error_at timestamp with time zone YES",
	}; !slices.Equal(got, want) {
		t.Fatalf("recovery turn columns after the upgrade = %v, want %v", got, want)
	}
	if got := rowsAsText(t, st, `select (clean_turn_at is null and provider_error_at is null)::text from claims`); !slices.Equal(got, []string{"true"}) {
		t.Fatalf("the existing claim's recovery times are both null = %v, want [true]", got)
	}
	if got := rowsAsText(t, st, `select tgname::text from pg_trigger where tgrelid = 'recoveries'::regclass and not tgisinternal`); !slices.Equal(got, []string{"recoveries_tree_fence"}) {
		t.Fatalf("triggers on recoveries after the upgrade = %v, want [recoveries_tree_fence]", got)
	}
	checkPauseOps("after the upgrade", "compact", "fresh_session", "start")
	upgraded := databaseState(t, st)

	// The new release can leave both stored records and queued recovery work behind.
	execAll(t, st,
		`update claims set clean_turn_at = now(), provider_error_at = now() where token = 'legion-LEGION-1-architect'`,
		`insert into recoveries (claim, recovery, step, op, outcome, queued_at)
			values ('legion-LEGION-1-architect', 'took-nothing', 1, 'compact', 'queued', now())`,
		`insert into recoveries (claim, recovery, told_at) values ('legion-LEGION-1-architect', 'provider-errors', now())`,
		`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
			('supervise', 'LEGION-1', '{"op":"compact","tree":"LEGION-1","role":"architect","recovery":{"case":"took-nothing","step":1}}', 0, now(), ''),
			('supervise', 'LEGION-1', '{"op":"fresh_session","tree":"LEGION-1","role":"architect","recovery":{"case":"took-nothing","step":2}}', 0, now(), '')`,
	)
	if got, want := rowsAsText(t, st, `select concat_ws('/', recovery, coalesce(step::text, '-'), coalesce(op, '-'),
		coalesce(outcome, '-'), (queued_at is not null)::text, (told_at is not null)::text) from recoveries order by recovery`), []string{
		"provider-errors/-/-/-/false/true", "took-nothing/1/compact/queued/true/false",
	}; !slices.Equal(got, want) {
		t.Fatalf("stored standalone receipt and recovery mark = %v, want %v", got, want)
	}

	block := wayBackOf(t, version, "the daemon recovery migration")
	if err := runWayBack(t, st, block); err != nil {
		t.Fatalf("run the daemon recovery way back: %v", err)
	}
	if got := rowsAsText(t, st, outboxRows); !slices.Equal(got, oldRows) {
		t.Fatalf("outbox after the way back = %v, want only the unchanged ordinary start, session end and notice %v", got, oldRows)
	}
	// Check before replay: a control that omits the drop must fail here, not on CREATE TABLE.
	if tableExists(t, st, "recoveries") {
		t.Fatal("recoveries table still exists after the way back")
	}
	if got := databaseState(t, st); !slices.Equal(got, before) {
		extra, missing := shapeDiff(got, before)
		t.Fatalf("database after the way back differs from before the migration:\nextra: %q\nmissing: %q", extra, missing)
	}

	if applied := migrateThrough(t, st, version); applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, want only %d", applied, version)
	}
	if got := databaseState(t, st); !slices.Equal(got, upgraded) {
		extra, missing := shapeDiff(got, upgraded)
		t.Fatalf("database after the roll forward differs from the first upgrade:\nextra: %q\nmissing: %q", extra, missing)
	}
}
