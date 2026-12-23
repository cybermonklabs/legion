package store

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// pauseStopPodVersion is the version of the migration this file tests, which the test applies
// last (migrateAllBut).
const pauseStopPodVersion = 20261222022812

// pauseStopPodRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const pauseStopPodRelease = "the release that names a pause stop's pod"

// migrateAllBut applies every embedded migration but version, in version order: the shape of a
// database that the release before this migration upgraded. A migration's version is the moment
// its author created it, so a database can hold migrations newer than this one, which merged
// first; the store applies whichever it has not recorded (Store.migrate), and the code that seeds
// the rows writes their columns too.
func migrateAllBut(t *testing.T, store *Store, version int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	for _, migration := range all {
		if migration.Version == version {
			continue
		}
		if _, err := store.apply(context.Background(), migration); err != nil {
			t.Fatalf("apply %s: %v", migration.Name, err)
		}
	}
}

// The migration adds project_pause_stops.pod_uid and its partial index: every stop row the upgrade
// finds names no pod (NULL), and the rows stay as they were. Nothing on this release reads or
// writes the column: its pause stops cover no pod. So the test checks the migration alone, as main
// has it: the operator's pause of LEGION and its two stop rows are seeded with SQL in the columns
// the table holds, the implementer's of LEGION-208 stopped and the tester's of LEGION-209 open, as
// main's pause wrote them, and no store code of this release writes a stop row of its own (such as
// the controller's, 20261222232927). The way back the header gives drops the index
// and the column and deletes its version row, the stop rows staying, and the roll forward runs the
// migration again, every row naming no pod again. The negative control is the store before the
// migration, whose table holds no such column.
func TestMigrationPauseStopPodAddsTheColumnNullOnEveryRowAndItsWayBackDropsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateAllBut(t, store, pauseStopPodVersion)
	if _, err := store.pool.Exec(ctx, `update project_pause_stops set pod_uid = ''`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("update project_pause_stops set pod_uid before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}
	if _, err := store.pool.Exec(ctx, `with pause as (
			insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION', $1, 'operator', 'the model provider is down')
			returning id)
		insert into project_pause_stops (pause_id, project, claim, issue, role, asked_at, ended_at, ended_as)
		select pause.id, 'LEGION', claim, issue, role, $1, ended_at, ended_as from pause, (values
			('legion-legion-legion-208-implementer', 'LEGION-208', 'implementer', $2::timestamptz, 'stopped'),
			('legion-legion-legion-209-tester', 'LEGION-209', 'tester', null, null)) stop(claim, issue, role, ended_at, ended_as)`,
		pausedAt, pausedAt.Add(time.Minute)); err != nil {
		t.Fatalf("seed the pause and its stops as the release before records them: %v", err)
	}
	const shape = `select issue || ' ' || coalesce(ended_as, 'open') || ' ' || coalesce(pod_uid, '<null>')
		from project_pause_stops order by issue`
	const index = `select count(*)::text from pg_indexes where indexname = 'project_pause_stops_stopped_pods'`

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the pause stop's pod: %v", err)
	}
	if got := rowsAsText(t, store, shape); len(got) != 2 || got[0] != "LEGION-208 stopped <null>" || got[1] != "LEGION-209 open <null>" {
		t.Fatalf("the stop rows after the upgrade = %q, want both as they were, naming no pod", got)
	}
	if got := rowsAsText(t, store, index); got[0] != "1" {
		t.Fatalf("indexes named project_pause_stops_stopped_pods after the upgrade = %s, want 1", got[0])
	}

	if _, err := store.pool.Exec(ctx, wayBackOf(t, pauseStopPodVersion, pauseStopPodRelease)); err != nil {
		t.Fatalf("run the way back: %v", err)
	}
	if _, err := store.pool.Exec(ctx, `update project_pause_stops set pod_uid = ''`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("update project_pause_stops set pod_uid after the way back = %v, want the column gone", err)
	}
	if got := rowsAsText(t, store, index); got[0] != "0" {
		t.Fatalf("indexes named project_pause_stops_stopped_pods after the way back = %s, want none", got[0])
	}
	if got := rowsAsText(t, store, `select count(*)::text from schema_version where version = $1`, pauseStopPodVersion); got[0] != "0" {
		t.Fatalf("schema_version rows of %d after the way back = %s, want none", pauseStopPodVersion, got[0])
	}
	if got := rowsAsText(t, store, `select count(*)::text from project_pause_stops`); got[0] != "2" {
		t.Fatalf("stop rows after the way back = %s, want the two it found", got[0])
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got := rowsAsText(t, store, shape); len(got) != 2 || got[0] != "LEGION-208 stopped <null>" || got[1] != "LEGION-209 open <null>" {
		t.Fatalf("the stop rows after the roll forward = %q, want both naming no pod again", got)
	}
}

// The migration adds idle_release_declines.told_reason, the reason of the last update-stalled
// notice a decline row queued for the controller, and sets it to the reason of each row that told
// the controller under the release before, a row whose role is the controller and that names a told
// pod (told_pod), where that reason is work the read found. Where it is a read that could not be
// made (workspace_unread), a silent failed read can have moved the reason while it told nobody, so
// the row reads NULL. Nothing on this release reads or writes the column (recordDecline reads the
// row's reason), so the test checks the migration alone, as main has it. A controller row that
// names no told pod queued the controller no notice, and a row of another role told the controller
// nothing, so both read NULL. The way back the header gives drops the column, the rows staying,
// and runs a second time with no error, and the roll forward sets the column again as the upgrade
// did. The negative control is the store before the migration, whose table holds no such column.
// The wrong copies are a backfill of every controller row of a told pod, which sets LEGION-1's to
// workspace_unread, and no backfill, which leaves LEGION-4's NULL.
func TestMigrationPauseStopPodSetsTheToldReasonOfEachRowThatToldTheControllerOfWorkAndItsWayBackDropsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateAllBut(t, store, pauseStopPodVersion)
	const setToldReason = `update idle_release_declines set told_reason = reason`
	if _, err := store.pool.Exec(ctx, setToldReason); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("%s before the migration = %v, want the column unknown: the fixture is not the old shape", setToldReason, err)
	}
	// The rows as the release before writes them: the controller's row of a pod it was told of,
	// whose reason is a failed read, which a silent failed read can have moved; a controller row that
	// names no told pod; the architect's row of a pod it was told of; and the controller's row of a
	// pod it was told of, whose reason is work the read found.
	if _, err := store.pool.Exec(ctx, `insert into idle_release_declines
		(project, issue, declined_at, checked_at, role, reason, head, commits, changed, started_row, pod_uid, told_pod)
		values ('legion', 'LEGION-1', now() - interval '1 hour', now(), 'controller', 'workspace_unread', 'abc', 1, false, 0, 'pod-a', 'pod-a'),
			('legion', 'LEGION-2', now() - interval '1 hour', now(), 'controller', 'unpushed_work', 'abc', 1, false, 0, 'pod-b', null),
			('legion', 'LEGION-3', now() - interval '1 hour', now(), 'architect', 'unpushed_work', 'abc', 1, false, 0, 'pod-c', 'pod-c'),
			('legion', 'LEGION-4', now() - interval '1 hour', now(), 'controller', 'unpushed_work', 'abc', 1, false, 0, 'pod-d', 'pod-d')`); err != nil {
		t.Fatalf("seed the decline rows as the release before writes them: %v", err)
	}
	const shape = `select issue || ' ' || role || ' ' || reason || ' ' || coalesce(told_reason, '<null>')
		from idle_release_declines order by issue`
	upgraded := []string{
		"LEGION-1 controller workspace_unread <null>",
		"LEGION-2 controller unpushed_work <null>",
		"LEGION-3 architect unpushed_work <null>",
		"LEGION-4 controller unpushed_work unpushed_work",
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the told reason: %v", err)
	}
	if got := rowsAsText(t, store, shape); !slices.Equal(got, upgraded) {
		t.Fatalf("the decline rows after the upgrade = %q, want %q: only the controller's row of a told pod whose reason is work takes its reason as told", got, upgraded)
	}

	wayBack := wayBackOf(t, pauseStopPodVersion, pauseStopPodRelease)
	for _, run := range []string{"first", "second"} {
		if _, err := store.pool.Exec(ctx, wayBack); err != nil {
			t.Fatalf("run the way back a %s time: %v", run, err)
		}
	}
	if _, err := store.pool.Exec(ctx, setToldReason); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("%s after the way back = %v, want the column gone", setToldReason, err)
	}
	if got := rowsAsText(t, store, `select count(*)::text from idle_release_declines`); got[0] != "4" {
		t.Fatalf("decline rows after the way back = %s, want the four it found", got[0])
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got := rowsAsText(t, store, shape); !slices.Equal(got, upgraded) {
		t.Fatalf("the decline rows after the roll forward = %q, want %q again", got, upgraded)
	}
}
