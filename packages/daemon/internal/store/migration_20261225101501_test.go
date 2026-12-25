package store

import (
	"reflect"
	"testing"
)

const treeLingerRemovedVersion = 20261225101501

func TestTheTreeLingerMigrationTurnsCloseRowsAndHasAWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, treeLingerRemovedVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, tree_generation, linger_until) values
		('LEGION-10', 'LEGION-10', 'LEGION', 'stopped root', 'done', 1, 'backlog', 'A', 1, 1, now() + interval '72 hours'),
		('LEGION-20', 'LEGION-20', 'LEGION', 'done root', 'done', 1, 'done', 'B', 1, 1, now() + interval '72 hours'),
		('LEGION-30', 'LEGION-30', 'LEGION', 'stopped root past its retros', 'done', 1, 'icebox', 'C', 1, 1, now() + interval '72 hours'),
		('LEGION-40', 'LEGION-40', 'LEGION', 'open root', 'implementing', 1, 'in_progress', 'D', 1, 1, null),
		('LEGION-41', 'LEGION-20', 'LEGION', 'member of the done root', 'implementing', 1, 'in_progress', 'E', 1, 1, null)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(11, 'linger_close', 'LEGION-10', '{"generation": 1}', 0, now() + interval '72 hours', ''),
		(12, 'linger_close', 'LEGION-20', '{"generation": 1}', 0, now() + interval '72 hours', ''),
		(13, 'linger_close', 'LEGION-30', '{"generation": 1, "retrosEnded": "2026-12-25T09:00:00Z"}', 0, '2026-12-25 10:00:00+00', ''),
		(14, 'supervise', 'LEGION-40', '{"op": "start", "tree": "LEGION-40", "role": "implementer", "generation": 1}', 0, now(), '')`,
		`select setval(pg_get_serial_sequence('outbox', 'id'), (select max(id) from outbox))`)
	before := rowsAsText(t, st, `select now()::text`)[0]

	migrateThrough(t, st, treeLingerRemovedVersion)

	if got, want := rowsAsText(t, st, `select id || ' ' || kind || ' ' || payload::text from outbox order by id`), []string{
		`12 tree_close_due {"generation": 1}`,
		`13 tree_close_due {"generation": 1, "retrosEnded": "2026-12-25T09:00:00Z"}`,
		`14 supervise {"op": "start", "role": "implementer", "tree": "LEGION-40", "generation": 1}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the migration holds %q, want %q: the stopped root's deadline row deleted, the done root's and the retrosEnded row turned to tree_close_due, every other row kept",
			got, want)
	}
	if got := rowsAsText(t, st, `select (next_at <= now() and next_at >= $1::timestamptz)::text from outbox where id = 12`, before); !reflect.DeepEqual(got, []string{"true"}) {
		t.Errorf("the done root's close row is due now = %v, want true: it was due 72 hours on", got)
	}
	if got := rowsAsText(t, st, `select (next_at = '2026-12-25 10:00:00+00')::text from outbox where id = 13`); !reflect.DeepEqual(got, []string{"true"}) {
		t.Errorf("the retrosEnded row keeps its due time = %v, want true", got)
	}
	if got := rowsAsText(t, st, `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'issues' and column_name = 'linger_until'`); len(got) != 0 {
		t.Errorf("the columns of issues after the migration hold %v, want no linger_until", got)
	}
	if got := rowsAsText(t, st, `select indexname::text from pg_indexes where schemaname = current_schema() and indexname = 'issues_lingering_roots'`); len(got) != 0 {
		t.Errorf("the indexes after the migration hold %v, want no issues_lingering_roots", got)
	}
	const dueIndexKinds = `select (indexdef like '%tree_close_due%')::text || ' ' || (indexdef like '%linger_close%')::text
		from pg_indexes where schemaname = current_schema() and indexname = 'outbox_project_kind_due'`
	if got := rowsAsText(t, st, dueIndexKinds); !reflect.DeepEqual(got, []string{"true false"}) {
		t.Errorf("outbox_project_kind_due names tree_close_due and linger_close = %v, want tree_close_due alone", got)
	}
	const witness = `select coalesce(step_run_witness($1, $2)->>'lingers', 'no answer')`
	for _, tc := range []struct{ issue, tree, want string }{
		{issue: "LEGION-41", tree: "LEGION-20", want: "true"},
		{issue: "LEGION-10", tree: "LEGION-10", want: "true"},
		{issue: "LEGION-40", tree: "LEGION-40", want: "false"},
	} {
		if got := rowsAsText(t, st, witness, tc.issue, tc.tree); !reflect.DeepEqual(got, []string{tc.want}) {
			t.Errorf("step_run_witness(%s, %s) says the tree left = %v, want %s", tc.issue, tc.tree, got, tc.want)
		}
	}

	execAll(t, st, wayBackOf(t, treeLingerRemovedVersion, "the release before the tree linger's removal"))

	if got := rowsAsText(t, st, `select data_type::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'issues' and column_name = 'linger_until'`); !reflect.DeepEqual(got, []string{"timestamp with time zone"}) {
		t.Errorf("issues.linger_until after the way back = %v, want the timestamptz column back", got)
	}
	if got, want := rowsAsText(t, st, `select key || ' ' || (linger_until is not null)::text from issues order by key`), []string{
		"LEGION-10 true", "LEGION-20 true", "LEGION-30 true", "LEGION-40 false", "LEGION-41 false",
	}; !reflect.DeepEqual(got, want) {
		t.Errorf("the deadlines after the way back = %q, want %q: each root at done whose tree is not cleaned up gets one", got, want)
	}
	if got := rowsAsText(t, st, `select indexname::text from pg_indexes where schemaname = current_schema() and indexname = 'issues_lingering_roots'`); !reflect.DeepEqual(got, []string{"issues_lingering_roots"}) {
		t.Errorf("the indexes after the way back hold %v, want issues_lingering_roots back", got)
	}
	if got, want := rowsAsText(t, st, `select id || ' ' || kind from outbox order by id`), []string{"12 linger_close", "13 linger_close", "14 supervise"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the outbox after the way back holds %q, want %q: the close rows back as linger_close", got, want)
	}
	if got := rowsAsText(t, st, dueIndexKinds); !reflect.DeepEqual(got, []string{"false true"}) {
		t.Errorf("outbox_project_kind_due after the way back names tree_close_due and linger_close = %v, want linger_close alone", got)
	}
	if got := rowsAsText(t, st, witness, "LEGION-41", "LEGION-20"); !reflect.DeepEqual(got, []string{"true"}) {
		t.Errorf("step_run_witness after the way back says the done root's tree lingers = %v, want true from its deadline", got)
	}
	if got := timesRecorded(t, st, treeLingerRemovedVersion); got != 0 {
		t.Errorf("the version rows of the migration after the way back = %d, want none, so a roll forward runs it again", got)
	}

	migrateThrough(t, st, treeLingerRemovedVersion)
	if got, want := rowsAsText(t, st, `select id || ' ' || kind from outbox order by id`), []string{"12 tree_close_due", "13 tree_close_due", "14 supervise"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the outbox after the roll forward holds %q, want %q", got, want)
	}
}
