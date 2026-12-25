package store

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const leftPodCloseRemovedVersion = 20261225124047

func TestTheUpgradeDeletesOnlyTheRowsOfALeftPodsClose(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, leftPodCloseRemovedVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, parent, title, phase, generation, tree_generation, status, rank, last_dispatch_seq) values
		('LEGION-100', 'LEGION-100', 'LEGION', null, 'Running tree', 'implementing', 2, 17, 'in_progress', 'A', 1),
		('LEGION-102', 'LEGION-100', 'LEGION', 'LEGION-100', 'Left child whose close named its pod', 'done', 4, 1, 'backlog', 'B', 2),
		('LEGION-107', 'LEGION-100', 'LEGION', 'LEGION-100', 'Left child whose close named no pod', 'done', 9, 1, 'backlog', 'C', 3),
		('LEGION-108', 'LEGION-100', 'LEGION', 'LEGION-100', 'Child its done event closes', 'done', 5, 1, 'done', 'D', 4)`,
		`insert into outbox (id, kind, issue, payload, attempts, next_at, last_error) values
		(21, 'supervise', 'LEGION-102', '{"op":"end_session","tree":"LEGION-100","role":"implementer","generation":4,"reason":"LEGION-102 left the workflow","turnStart":"2000-01-01T02:00:00Z","podUid":"pod-roles"}', 0, now(), ''),
		(22, 'issue_suspend', 'LEGION-102', '{"tree":"LEGION-100","generation":4,"treeGeneration":17,"turnStart":"2000-01-01T02:00:00Z","podUid":"pod-roles"}', 0, now(), ''),
		(23, 'supervise', 'LEGION-107', '{"op":"end_session","tree":"LEGION-100","role":"tester","generation":9,"reason":"LEGION-107 left the workflow","turnStart":"0001-01-01T00:00:00Z"}', 0, now(), ''),
		(24, 'issue_suspend', 'LEGION-107', '{"tree":"LEGION-100","generation":9,"treeGeneration":17,"turnStart":"0001-01-01T00:00:00Z"}', 0, now(), ''),
		(31, 'supervise', 'LEGION-108', '{"op":"end_session","tree":"LEGION-100","role":"implementer","generation":5,"reason":"LEGION-108 is done"}', 0, now(), ''),
		(32, 'issue_suspend', 'LEGION-108', '{"tree":"LEGION-100","generation":5,"treeGeneration":17}', 0, now(), ''),
		(41, 'notice', 'LEGION-108', '{"kind":"volume-near-full","role":"architect","volume":{"podUid":"pod-done","trimmer":"trimmer-1","episode":1}}', 0, now(), '')`,
		`select setval(pg_get_serial_sequence('outbox', 'id'), (select max(id) from outbox))`)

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
	for _, id := range []int{21, 22, 23, 24} {
		if err := decodes(id); err == nil {
			t.Fatalf("before the upgrade this release decodes the left pod close's row %d, want it refused: the upgrade would delete a row it can run", id)
		}
	}

	migrateThrough(t, st, leftPodCloseRemovedVersion)

	if got, want := rowsAsText(t, st, `select id || ' ' || kind from outbox order by id`),
		[]string{"31 supervise", "32 issue_suspend", "41 notice"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the upgrade the outbox holds %q, want %q: every stop and suspension of a left pod's close gone, "+
			"and the done event's stop and suspension and the notice that names a pod kept", got, want)
	}
	for _, id := range []int{31, 32} {
		if err := decodes(id); err != nil {
			t.Errorf("after the upgrade this release cannot decode the done event's row %d: %v", id, err)
		}
	}
}
