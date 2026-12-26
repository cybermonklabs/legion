package store

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// A project's boot retires its own obsolete work and records. A pod hold carries the project's
// token, as its writer did (claim.ProjectToken), and the outbox its Dispatch key. The boot holds only its own project
// lock, so another project of the database keeps what its older daemon still runs.
func TestTheBootRetiresOnlyItsOwnProjectsLeftPodCloseAndHolds(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	execAll(t, st,
		`insert into issues (key, tree, project, parent, title, phase, generation, tree_generation, status, rank, last_dispatch_seq) values
		('LEGION-100', 'LEGION-100', 'LEGION', null, 'The booting project', 'implementing', 2, 17, 'in_progress', 'A', 1),
		('LEGION-102', 'LEGION-100', 'LEGION', 'LEGION-100', 'Left child whose close named its pod', 'done', 4, 17, 'backlog', 'B', 2),
		('LEGION-108', 'LEGION-100', 'LEGION', 'LEGION-100', 'Child its done event closes', 'done', 5, 17, 'done', 'C', 3),
		('OSSV-5', 'OSSV-5', 'OSSV', null, 'Another project of the database', 'implementing', 3, 11, 'in_progress', 'A', 1)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(21, 'supervise', 'LEGION-102', '{"op":"end_session","tree":"LEGION-100","role":"implementer","generation":4,"reason":"LEGION-102 left the workflow","turnStart":"2000-01-01T02:00:00Z","podUid":"pod-roles"}', 0, now(), ''),
		(22, 'issue_suspend', 'LEGION-102', '{"tree":"LEGION-100","generation":4,"treeGeneration":17,"turnStart":"2000-01-01T02:00:00Z","podUid":"pod-roles"}', 0, now(), ''),
		(31, 'supervise', 'LEGION-108', '{"op":"end_session","tree":"LEGION-100","role":"implementer","generation":5,"reason":"LEGION-108 is done"}', 0, now(), ''),
		(32, 'issue_suspend', 'LEGION-108', '{"tree":"LEGION-100","generation":5,"treeGeneration":17}', 0, now(), ''),
		(52, 'supervise', 'OSSV-5', '{"op":"end_session","tree":"OSSV-5","role":"implementer","generation":3,"reason":"OSSV-5 left the workflow","turnStart":"2000-01-01T02:00:00Z","podUid":"pod-ossv"}', 0, now(), ''),
		(53, 'issue_suspend', 'OSSV-5', '{"tree":"OSSV-5","generation":3,"treeGeneration":11,"turnStart":"2000-01-01T02:00:00Z","podUid":"pod-ossv"}', 0, now(), '')`,
		`select setval(pg_get_serial_sequence('outbox', 'id'), (select max(id) from outbox))`,
		`insert into pod_holds (project, issue, reason, detail, first_at, at, passes) values
		('legion', 'LEGION-100', 'background_work', 'async-job', now(), now(), 4),
		('ossv', 'OSSV-5', 'background_work', 'async-job', now(), now(), 2)`)

	decodes := func(id int) error {
		t.Helper()
		var issue, kind string
		var payload []byte
		if err := st.Pool().QueryRow(t.Context(), `select issue, kind, payload from outbox where id = $1`, id).Scan(&issue, &kind, &payload); err != nil {
			t.Fatalf("read outbox row %d: %v", id, err)
		}
		_, err := record.DecodeOutboxPayload(record.OutboxRow{Issue: issue, Kind: record.OutboxKind(kind), Payload: payload})
		return err
	}
	for _, id := range []int{21, 22, 52, 53} {
		if err := decodes(id); err == nil {
			t.Fatalf("this release decodes the left pod close's row %d, want it refused: the boot would retire a row it can run", id)
		}
	}

	if err := st.RetireObsoleteWorkAtBoot(t.Context(), "LEGION"); err != nil {
		t.Fatal(err)
	}

	if got, want := rowsAsText(t, st, `select id || ' ' || kind from outbox order by id`),
		[]string{"31 supervise", "32 issue_suspend", "52 supervise", "53 issue_suspend"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after LEGION's boot the outbox holds %q, want %q: its left pod close's rows gone, its done event's rows and OSSV's rows kept", got, want)
	}
	for _, id := range []int{31, 32} {
		if err := decodes(id); err != nil {
			t.Errorf("after the boot this release cannot decode the done event's row %d: %v", id, err)
		}
	}
	if got, want := rowsAsText(t, st, `select project || ' ' || issue from pod_holds order by project`),
		[]string{"ossv OSSV-5"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after LEGION's boot the pod holds are %q, want %q: its own hold gone and OSSV's kept", got, want)
	}

	if err := st.RetireObsoleteWorkAtBoot(t.Context(), "OSSV"); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsAsText(t, st, `select id || ' ' || kind from outbox order by id`),
		[]string{"31 supervise", "32 issue_suspend"}; !reflect.DeepEqual(got, want) {
		t.Errorf("after OSSV's own boot the outbox holds %q, want %q", got, want)
	}
	if got := rowsAsText(t, st, `select project || ' ' || issue from pod_holds`); len(got) != 0 {
		t.Errorf("after OSSV's own boot the pod holds are %q, want none", got)
	}
}
