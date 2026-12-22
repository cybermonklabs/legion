package store

import (
	"reflect"
	"testing"
)

// coreRunnerVersion is the version of 20261217084903_core_runner, the oldest migration of the
// release that runs the composed workflow core: the ways back above coreRunnerVersion-1 roll a
// database back to the release before it.
const coreRunnerVersion = 20261217084903

// The release before the composed workflow core decodes each outbox row strictly, and it knows no
// core_outage kind, no core_point kind, no core-obligation-owner notice, no
// core-obligation-controller or core-obligation-alert controller notice, and no owedEffect,
// obligation or obligationGeneration key of a queued start. The ways back above
// coreRunnerVersion-1 run newest first for the project LEGION. The fixture applies every
// migration before outbox.lane, which carries no way back and leaves its column in place.
// The ways back delete each core_outage and core_point row and each of the three notices, take
// the three keys off each queued start, keep every other row and key, including the alert's
// message on its issue, and leave the schema of the release before. The control is each way
// back without its delete or its strip, under which that row or that key stays.
func TestTheWayBackOfTheComposedCoreLeavesOnlyRowsTheReleaseBeforeDecodes(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, outboxLaneMigrationVersion-1)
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
	runTheWaysBack(t, openWayBackConn(t, st), coreRunnerVersion-1, 0, "LEGION")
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
	if got, want := schemaShape(t, st), schemaShape(t, before); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the way back left a schema other than the release before's: extra %q; missing %q", extra, missing)
	}
}
