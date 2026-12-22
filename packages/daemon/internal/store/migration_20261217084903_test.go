package store

import (
	"errors"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// coreRunnerVersion is the version of 20261217084903_core_runner, the oldest migration of the
// release that runs the composed workflow core: the ways back above coreRunnerVersion-1 restore
// the schema of the release before it, except for migrations that carry no way back.
const coreRunnerVersion = 20261217084903

// The release before the composed workflow core decodes each outbox row strictly, and it knows no
// core_outage kind, no core_point kind, no core-obligation-owner notice, no
// core-obligation-controller or core-obligation-alert controller notice, and no owedEffect,
// obligation or obligationGeneration key of a queued start. The ways back run newest first for
// LEGION on a fully migrated database. They delete each core_outage and core_point row and each
// of the three notices, remove the three keys from each queued start, and keep every other row
// and key, including the alert's message on its issue. The schema comparison keeps migrations
// that carry no way back, including the retimed outbox.lane migration. The control is each way
// back without its delete or its strip, under which that row or that key stays.
func TestTheWayBackOfTheComposedCoreLeavesOnlyRowsTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	execAll(t, st, `insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('core_outage', 'LEGION-208', '{"action": "join"}', 0, now(), ''),
		('core_point', 'LEGION-208', '{"core": "workflow", "project": "LEGION", "id": 4, "due": 1, "obligation": {"kind": "step", "subject": "s", "episode": 3}, "point": "work"}', 0, now(), ''),
		('notice', 'LEGION-208', '{"kind": "core-obligation-owner", "obligation": {"kind": "step", "subject": "s", "episode": 1}}', 0, now(), ''),
		('controller_notice', 'LEGION-208', '{"kind": "core-obligation-controller", "obligation": {"kind": "step", "subject": "s", "episode": 1}}', 0, now(), ''),
		('controller_notice', 'LEGION-208', '{"kind": "core-obligation-alert", "reason": "open at its alert point", "obligation": {"kind": "step", "subject": "s", "episode": 1}}', 0, now(), ''),
		('dispatch_message', 'LEGION-208', '{"body": "open at its alert point"}', 0, now(), ''),
		('notice', 'LEGION-208', '{"kind": "worker-background-stalled"}', 0, now(), ''),
		('supervise', 'LEGION-208', '{"op": "start", "role": "implementer", "task": "continue", "owedEffect": 3, "obligation": {"kind": "step", "subject": "s", "episode": 3}, "obligationGeneration": 1}', 0, now(), ''),
		('dispatch_status', 'LEGION-208', '{"kind": "ordinary", "status": "testing", "observedStatus": "in_progress"}', 0, now(), '')`)
	execAll(t, st, `update outbox set lane = 'board' where kind in ('dispatch_message', 'dispatch_status')`)
	runTheWaysBack(t, openWayBackConn(t, st), coreRunnerVersion-1, 0, "LEGION")
	if got, want := rowsAsText(t, st, `select kind || ' ' || payload::text from outbox order by id`), []string{
		`dispatch_message {"body": "open at its alert point"}`,
		`notice {"kind": "worker-background-stalled"}`,
		`supervise {"op": "start", "role": "implementer", "task": "continue"}`,
		`dispatch_status {"kind": "ordinary", "status": "testing", "observedStatus": "in_progress"}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the way back = %q, want %q: each row the release before cannot decode deleted, the start's three keys taken off and every other row and key kept", got, want)
	}
	if got, want := rowsAsText(t, st, `select lane from outbox where kind = 'dispatch_message'`), []string{"board"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the alert's message lane after the way back = %q, want %q", got, want)
	}
	before := emptyStore(t)
	migrateThrough(t, before, coreRunnerVersion-1)
	applyNoWayBackAbove(t, before, coreRunnerVersion-1)
	if got, want := schemaShape(t, st), schemaShape(t, before); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back left a schema other than the release before's with the migrations that carry no way back: extra %q; missing %q", extra, missing)
	}
}

// applyNoWayBackAbove applies to store each embedded migration above version whose header says it
// carries no way back (migrations.ErrNoWayBack), the ones a rollback past version leaves in place.
func applyNoWayBackAbove(t *testing.T, store *Store, version int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version <= version {
			continue
		}
		if _, err := migrations.WayBack(migration.Version); errors.Is(err, migrations.ErrNoWayBack) {
			applyVersion(t, store, migration.Version)
		}
	}
}
