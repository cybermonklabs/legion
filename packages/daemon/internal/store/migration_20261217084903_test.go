package store

import (
	"context"
	"errors"
	"math"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const coreRunnerVersion = 20261217084903

// taskWorkflowImportsVersion is the first migration that carries no way back and needs migrations
// that have one: it makes tree fence triggers, which call legion_tree_fence (treeFenceVersion), and
// its capture reads plan_tasks.block_id (AttestationBlockIdentityVersion). The ways back from above
// it to a release below those leave its objects in place without them, and no store of that release
// can take it, so the schema the release before holds with it is not one a store can be built to.
// A comparison of the schema those ways back leave runs over the migrations below it, on both sides
// (requireTheWaysBackBelowTheImportsLeaveTheReleaseBefore), and
// TestTheImportsAndLaunchCustodyHoldTheirFenceAndBlockIdentityOnTheCurrentStore checks the
// imports and the launch custody on the current store, with their dependencies.
const taskWorkflowImportsVersion = 20261224031757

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
	runTheWaysBack(t, openWayBackConn(t, st), coreRunnerVersion-1, 0, "LEGION")
	if got, want := rowsAsText(t, st, `select kind || ' ' || payload::text from outbox order by id`), []string{
		`dispatch_message {"body": "open at its alert point"}`,
		`notice {"kind": "worker-background-stalled"}`,
		`supervise {"op": "start", "role": "implementer", "task": "continue"}`,
		`dispatch_status {}`,
	}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the outbox after the way back = %q, want %q: each row the release before cannot decode deleted, the start's three keys taken off and every other row and key kept", got, want)
	}
	requireTheWaysBackBelowTheImportsLeaveTheReleaseBefore(t, coreRunnerVersion-1)
}

// requireTheWaysBackBelowTheImportsLeaveTheReleaseBefore migrates a store through the migration
// before taskWorkflowImportsVersion, runs every way back above below from there, and requires the
// schema of the release at below with the migrations of that interval that carry no way back.
func requireTheWaysBackBelowTheImportsLeaveTheReleaseBefore(t *testing.T, below int) {
	t.Helper()
	through := taskWorkflowImportsVersion - 1
	st := emptyStore(t)
	migrateThrough(t, st, through)
	runTheWaysBack(t, openWayBackConn(t, st), below, through, "LEGION")
	before := emptyStore(t)
	migrateThrough(t, before, below)
	applyNoWayBackBetween(t, before, below, through)
	if got, want := schemaShape(t, st), schemaShape(t, before); !reflect.DeepEqual(got, want) {
		extra, missing := shapeDiff(got, want)
		t.Fatalf("the ways back from %d to %d left a schema other than the release before's with the migrations of that interval that carry no way back: extra %q; missing %q",
			through, below, extra, missing)
	}
}

func applyNoWayBackAbove(t *testing.T, store *Store, version int) {
	t.Helper()
	applyNoWayBackBetween(t, store, version, math.MaxInt)
}

// applyNoWayBackBetween applies each migration above below and at or below through that carries
// no way back.
func applyNoWayBackBetween(t *testing.T, store *Store, below, through int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version <= below || migration.Version > through {
			continue
		}
		if _, err := migrations.WayBack(migration.Version); errors.Is(err, migrations.ErrNoWayBack) {
			applyVersion(t, store, migration.Version)
		}
	}
}
