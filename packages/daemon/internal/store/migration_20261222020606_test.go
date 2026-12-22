package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// statePublishedVersion is the version of the migration this file tests.
const statePublishedVersion = 20261222020606

// 20261222020606 adds state_published. Its way back, the last paragraph of the migration's header
// (migrations.WayBack), is one transaction that deletes each queued worker_event row carrying a
// tick, which the release before cannot decode (a tick after another event in one message among
// them), drops the table and deletes the migration's version row, and runs again with no error.
// Every other queued row comes through it whole: a worker_event row of a kind the release before
// knows (a launch) and a row of another kind (a role message); and the state lane's own counter
// (state_publication), which the release before reads, is left as it was. The roll forward makes
// the table again, empty.
func TestTheStatePublishedMigrationsWayBackKeepsEveryRowTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := emptyStore(t)
	migrateThrough(t, store, statePublishedVersion)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	queue := func(kind, issue, payload string) {
		t.Helper()
		exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values ($1, $2, $3::jsonb, 1, now(), 'attempt failed')`,
			kind, issue, payload)
	}
	const message = `{"project":"LEGION","run":"5f0c7a3e-2b9d-4e61-8c47-1d3a9b6e2f80","at":"2026-12-22T01:00:00Z","events":[%s]}`
	launch := `{"kind":"launch","issue":"LEGION-1","role":"implementer","session":"ses-1","model":"@default","release":"v1","start":"fresh"}`
	tick := `{"kind":"tick","state_seq":7}`
	queue("role_message", "LEGION-208", `{"role":"legion-legion-legion-208-implementer","body":"CI settled at head"}`)
	queue("worker_event", "LEGION", strings.Replace(message, "%s", launch, 1))
	exec(`insert into state_publication (project, last_seq, last_at, last_tx) values ('LEGION', 9, '2026-12-22T01:00:00Z', 4)`)
	exec(`insert into state_published (project, seq) values ('LEGION', 7)`)
	kept := rowsAsText(t, store, pendingRows)
	const counter = `select row(project, last_seq, last_at, last_tx, store_id)::text from state_publication order by project`
	counted := rowsAsText(t, store, counter)
	queue("worker_event", "LEGION", strings.Replace(message, "%s", tick, 1))
	queue("worker_event", "LEGION", strings.Replace(message, "%s", launch+","+tick, 1))
	if got := len(rowsAsText(t, store, pendingRows)); got != len(kept)+2 {
		t.Fatalf("the outbox holds %d rows before the way back, want %d", got, len(kept)+2)
	}

	block := wayBackOf(t, statePublishedVersion, "the release that publishes the worker lane's tick")
	lines := strings.Split(block, "\n")
	if lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %d is %q, want one transaction between begin; and commit;", statePublishedVersion, block)
	}
	for run := 1; run <= 2; run++ {
		if _, err := store.Pool().Exec(ctx, block); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
	}
	if got := rowsAsText(t, store, `select coalesce(to_regclass('state_published')::text, '<none>')`); !reflect.DeepEqual(got, []string{"<none>"}) {
		t.Fatalf("after the way back state_published is %v, want it dropped", got)
	}
	const versionQuery = `select count(*)::text from schema_version where version = 20261222020606`
	if got := rowsAsText(t, store, versionQuery); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("version rows after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, store, pendingRows); !slices.Equal(got, kept) {
		t.Fatalf("the queued rows after the way back = %v, want the role message and the launch whole: %v", got, kept)
	}
	if got := rowsAsText(t, store, counter); !slices.Equal(got, counted) {
		t.Fatalf("state_publication after the way back = %v, want it as it was: %v", got, counted)
	}
	migrateThrough(t, store, statePublishedVersion)
	if got := rowsAsText(t, store, `select count(*)::text from state_published`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("after the roll forward state_published holds %v rows, want the table again, empty", got)
	}
}
