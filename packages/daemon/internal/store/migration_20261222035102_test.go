package store

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

// workerSendBacksVersion is the version of the migration this file tests.
const workerSendBacksVersion = 20261222035102

// 20261222035102 adds worker_send_backs. Its way back, the last paragraph of the migration's header
// (migrations.WayBack), is one transaction that deletes each queued worker_event row carrying a
// notice or a send_back, which the release before cannot decode, drops the table and deletes the
// migration's version row, and runs again with no error. Every other queued row comes through it
// whole: a worker_event row of a kind the release before knows (a launch), and rows of other kinds
// (a role message, an architect's notice whose own kind is "notice"). The roll forward makes the
// table again, empty.
func TestTheWorkerSendBacksMigrationsWayBackKeepsEveryRowTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	store := emptyStore(t)
	migrateThrough(t, store, workerSendBacksVersion)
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
	notice := `{"kind":"notice","issue":"LEGION-1","role":"architect","session":"","notice":"owner-step","reason":"owner decision required","text_sha256":"` +
		strings.Repeat("a", 64) + `"}`
	sendBack := `{"kind":"send_back","issue":"LEGION-1","role":"tester","from":"testing","to":"implementing","reason":"tester_failed","text_sha256":"` +
		strings.Repeat("b", 64) + `"}`
	queue("role_message", "LEGION-208", `{"role":"legion-legion-legion-208-implementer","body":"CI settled at head"}`)
	queue("worker_event", "LEGION", strings.Replace(message, "%s", launch, 1))
	queue("notice", "LEGION-209", `{"kind":"owner-step","role":"architect","phase":"accepting","reason":"Accept the widget.","ownerStep":{"task":"default","kind":"step","place":5,"starts":1}}`)
	kept := rowsAsText(t, store, pendingRows)
	queue("worker_event", "LEGION", strings.Replace(message, "%s", notice, 1))
	queue("worker_event", "LEGION", strings.Replace(message, "%s", sendBack, 1))
	queue("worker_event", "LEGION", strings.Replace(message, "%s", launch+","+notice, 1))
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-1', 'LEGION-1', 'LEGION', 'a send-back', 'implementing', 1, 'in_progress', 'A1', 1)`)
	exec(`insert into worker_send_backs (issue, generation, task, worker, entry, sender, from_phase, to_phase, reason)
		values ('LEGION-1', 1, '', 'implementer', 4, 'tester', 'testing', 'implementing', 'tester_failed')`)
	if got := len(rowsAsText(t, store, pendingRows)); got != len(kept)+3 {
		t.Fatalf("the outbox holds %d rows before the way back, want %d", got, len(kept)+3)
	}

	block := wayBackOf(t, workerSendBacksVersion, "the release that records notices and send-backs")
	lines := strings.Split(block, "\n")
	if lines[0] != "begin;" || lines[len(lines)-1] != "commit;" {
		t.Fatalf("the way back of %d is %q, want one transaction between begin; and commit;", workerSendBacksVersion, block)
	}
	for run := 1; run <= 2; run++ {
		if _, err := store.Pool().Exec(ctx, block); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
	}
	if got := rowsAsText(t, store, `select coalesce(to_regclass('worker_send_backs')::text, '<none>')`); !reflect.DeepEqual(got, []string{"<none>"}) {
		t.Fatalf("after the way back worker_send_backs is %v, want it dropped", got)
	}
	const versionQuery = `select count(*)::text from schema_version where version = 20261222035102`
	if got := rowsAsText(t, store, versionQuery); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("version rows after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, store, pendingRows); !slices.Equal(got, kept) {
		t.Fatalf("the queued rows after the way back = %v, want the role message, the launch and the architect's notice whole: %v", got, kept)
	}
	migrateThrough(t, store, workerSendBacksVersion)
	if got := rowsAsText(t, store, `select count(*)::text from worker_send_backs`); !reflect.DeepEqual(got, []string{"0"}) {
		t.Fatalf("after the roll forward worker_send_backs holds %v rows, want the table again, empty", got)
	}
}
