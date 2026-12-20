package store

import (
	"context"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// coreRunnerVersion is the version of 20261217084903_core_runner, the oldest migration of the
// release that runs the composed workflow core: the ways back above coreRunnerVersion-1 are that
// release's alone.
const coreRunnerVersion = 20261217084903

// The release before the composed workflow core decodes each outbox row strictly, and it knows no
// core_outage kind, no core_point kind, no core-obligation-owner notice, no
// core-obligation-controller or core-obligation-alert controller notice, and no owedEffect,
// obligation or obligationGeneration key of a queued start. The ways back of the composed-core
// release, run newest first on a store that holds every migration, delete each core_outage and
// core_point row and each of the three notices, take the three keys off each queued start and keep
// every other row and key, the alert's message on its issue among them, and leave the schema of the
// release before. The control is each way back without its delete or its strip, under which that
// row or that key stays.
func TestTheWayBackOfTheComposedCoreLeavesOnlyRowsTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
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
		('dispatch_status', 'LEGION-208', '{}', 0, now(), '')`)
	runTheWaysBack(t, openWayBackConn(t, st), coreRunnerVersion-1, 0)
	if got, want := rowsAsText(t, st, `select kind || ' ' || payload::text from outbox order by id`), []string{
		`dispatch_message {"body": "open at its alert point"}`,
		`notice {"kind": "worker-background-stalled"}`,
		`supervise {"op": "start", "role": "implementer", "task": "continue"}`,
		`dispatch_status {}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the way back = %q, want %q: each row the release before cannot decode deleted, the start's three keys taken off and every other row and key kept", got, want)
	}
	before := emptyStore(t)
	migrateThrough(t, before, coreRunnerVersion-1)
	// The earlier release includes main's later-stamped defect-head widening. Its way back
	// deliberately leaves that wider constraint in place, so it belongs in the comparison.
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	for _, migration := range all {
		if migration.Version == 20261217212751 {
			execAll(t, before, migration.SQL)
			found++
		}
	}
	if found != 1 {
		t.Fatalf("defect-head widening migrations = %d, want one", found)
	}
	if got, want := schemaShape(t, st), schemaShape(t, before); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back left a schema other than the release before's: extra %q; missing %q", extra, missing)
	}
}
