package store

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// pauseStopPodVersion is the version of the migration this file tests, which the test applies
// last (migrateAllBut).
const pauseStopPodVersion = 20261205195710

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
// finds names no pod (NULL), so a stopped one reads Unbound until the daemon binds it, and the
// rows stay as they were. The way back the header gives drops the index and the column and deletes
// its version row, the stop rows staying, and the roll forward runs the migration again, every row
// naming no pod again. The negative control is the store before the migration, whose table holds
// no such column.
func TestMigrationPauseStopPodAddsTheColumnNullOnEveryRowAndItsWayBackDropsIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateAllBut(t, store, pauseStopPodVersion)
	if _, err := store.pool.Exec(ctx, `update project_pause_stops set pod_uid = ''`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("update project_pause_stops set pod_uid before the migration = %v, want the column unknown: the fixture is not the old shape", err)
	}
	seedPauseClaims(t, store)
	pause, _ := pauseLegion(t, store, pausedAt)
	if _, err := store.pool.Exec(ctx, `update project_pause_stops set ended_at = $2, ended_as = 'stopped'
		where pause_id = $1 and claim = 'legion-legion-legion-208-implementer'`, pause.ID, pausedAt.Add(time.Minute)); err != nil {
		t.Fatalf("end the implementer's stop as the release before records it: %v", err)
	}
	const shape = `select issue || ' ' || coalesce(ended_as, 'open') || ' ' || coalesce(pod_uid, '<null>')
		from project_pause_stops order by issue`
	const index = `select count(*)::text from pg_indexes where indexname = 'project_pause_stops_stopped_pods'`
	stopPods := func(what string, want pods.PauseStopPods) {
		t.Helper()
		got, err := store.PauseStopPodsOf(ctx, "LEGION", []string{"LEGION-208", "LEGION-209"})
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if len(got) != 1 || !samePauseStopPods(got["LEGION-208"], want) {
			t.Fatalf("%s: the stop pods = %+v, want LEGION-208's alone, %+v", what, got, want)
		}
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the pause stop's pod: %v", err)
	}
	if got := rowsAsText(t, store, shape); len(got) != 2 || got[0] != "LEGION-208 stopped <null>" || got[1] != "LEGION-209 open <null>" {
		t.Fatalf("the stop rows after the upgrade = %q, want both as they were, naming no pod", got)
	}
	if got := rowsAsText(t, store, index); got[0] != "1" {
		t.Fatalf("indexes named project_pause_stops_stopped_pods after the upgrade = %s, want 1", got[0])
	}
	stopPods("after the upgrade", pods.PauseStopPods{Unbound: true})
	if err := store.BindPauseStopPods(ctx, "LEGION", "LEGION-208", "pod-a"); err != nil {
		t.Fatal(err)
	}
	stopPods("once bound", pods.PauseStopPods{Pods: []string{"pod-a"}})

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
	stopPods("after the roll forward", pods.PauseStopPods{Unbound: true})
}
