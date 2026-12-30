package main

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

func TestTheBootSnapshotReadsEachProjectAtItsOwnVisibilityEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, owner) values
			('PP', 'P', 'olga@example.com', 'olga@example.com'),
			('QQ', 'Q', 'olga@example.com', 'olga@example.com');
	`); err != nil {
		t.Fatalf("seed two public projects: %v", err)
	}
	by := model.Actor{Kind: "user", ID: "olga@example.com"}

	inFlight, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = inFlight.Rollback(ctx) }()
	if _, err := access.LockForAccessWrite(ctx, inFlight, "PP", "", ""); err != nil {
		t.Fatalf("take P's lock: %v", err)
	}
	_, x, err := access.SetVisibility(ctx, inFlight, events.NewBroker(), "PP", model.ProjectPrivate, by)
	if err != nil {
		t.Fatalf("make P private in the open transaction: %v", err)
	}

	committed, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = committed.Rollback(ctx) }()
	_, y, err := access.SetVisibility(ctx, committed, events.NewBroker(), "QQ", model.ProjectPrivate, by)
	if err != nil {
		t.Fatalf("make Q private: %v", err)
	}
	if err := committed.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if y.ID <= x.ID {
		t.Fatalf("Q's change took id %d, not above P's in-flight %d, so the in-flight case is not reached", y.ID, x.ID)
	}

	snapshot, err := projectVisibilities(database.Pool)(ctx)
	if err != nil {
		t.Fatalf("read the boot snapshot: %v", err)
	}
	newest := newestEventID(t, database.Pool.BeginTx)
	if err := inFlight.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	read := map[string]telemetry.Visibility{}
	for _, project := range snapshot {
		read[project.Project] = project
	}
	keepsInFlight := func(p telemetry.Visibility) error {
		if p.Visibility != model.ProjectPublic || p.EventID >= uint64(x.ID) {
			return fmt.Errorf("the snapshot reads P %q at event %d, want public at an id below its in-flight change's %d", p.Visibility, p.EventID, x.ID)
		}
		return nil
	}
	if err := keepsInFlight(read["PP"]); err != nil {
		t.Error(err)
	}
	if q := read["QQ"]; q.Visibility != model.ProjectPrivate || q.EventID != uint64(y.ID) {
		t.Errorf("the snapshot reads Q %q at event %d, want private at its change's %d", q.Visibility, q.EventID, y.ID)
	}
	if err := keepsInFlight(telemetry.Visibility{Project: "PP", Visibility: read["PP"].Visibility, EventID: uint64(newest)}); err == nil {
		t.Errorf("control: P's row stamped with the log's newest id %d passes the check, so the check cannot tell it from P's own id", newest)
	}
	t.Logf("P's in-flight change took %d, Q's %d; the snapshot read P public at %d and Q private at %d; the log's newest visible id was %d", x.ID, y.ID, read["PP"].EventID, read["QQ"].EventID, newest)
}

func TestTheBootSnapshotCarriesEachProjectsRepositories(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, owner) values
			('PP', 'P', 'olga@example.com', 'olga@example.com'),
			('QQ', 'Q', 'olga@example.com', 'olga@example.com'),
			('RR', 'R', 'olga@example.com', 'olga@example.com'),
			('SS', 'S', 'olga@example.com', 'olga@example.com');
		insert into repo_projects (repo, project, created_by, renamed_to) values
			('acme/pp-legacy', 'PP', '{"kind":"user","id":"olga@example.com"}', 'acme/pp-legacy-new');
	`); err != nil {
		t.Fatalf("seed four projects and a legacy repo_projects row: %v", err)
	}
	setDefaultRepository(t, database.Pool, "PP", "acme/pp-default")
	setDefaultRepository(t, database.Pool, "SS", "acme/ss-default")
	createIssueNaming(t, database.Pool, "PP-1", "PP", 1, "acme/pp-tools")
	createIssueNaming(t, database.Pool, "PP-2", "PP", 2, "acme/pp-default")
	createIssueNaming(t, database.Pool, "PP-3", "PP", 3, "")
	createIssueNaming(t, database.Pool, "RR-1", "RR", 1, "acme/rr")
	snapshot, err := projectVisibilities(database.Pool)(ctx)
	if err != nil {
		t.Fatalf("read the boot snapshot: %v", err)
	}
	read := map[string][]string{}
	for _, project := range snapshot {
		read[project.Project] = project.Repositories
	}
	for project, want := range map[string][]string{
		"PP": {"acme/pp-default", "acme/pp-tools"},
		"QQ": {},
		"RR": {"acme/rr"},
		"SS": {"acme/ss-default"},
	} {
		if got, ok := read[project]; !ok || !slices.Equal(got, want) {
			t.Errorf("the snapshot reads %s's repositories %q (read: %t), want %q", project, got, ok, want)
		}
	}
	t.Logf("the snapshot's repositories: %v", read)
}

func setDefaultRepository(t *testing.T, pool *store.Pool, key, repo string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		update projects set default_repo = $2
		where key = $1 and default_repo is distinct from $2
	`, key, repo); err != nil {
		t.Fatalf("set %s's default repository to %s: %v", key, repo, err)
	}
}

func createIssueNaming(t *testing.T, pool *store.Pool, key, project string, number int, repo string) {
	t.Helper()
	var named *string
	if repo != "" {
		named = &repo
	}
	if _, err := pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank, repo)
		values ($1, $2, $3, $4, '{"kind":"user","id":"olga@example.com"}', $5, $6)
	`, key, project, number, "an issue of "+project, string(rune('T'+number)), named); err != nil {
		t.Fatalf("create issue %s naming repository %q: %v", key, repo, err)
	}
}

func newestEventID(t *testing.T, begin func(context.Context, pgx.TxOptions) (pgx.Tx, error)) int64 {
	t.Helper()
	ctx := context.Background()
	tx, err := begin(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var newest int64
	if err := tx.QueryRow(ctx, `select coalesce(max(id), 0) from events`).Scan(&newest); err != nil {
		t.Fatal(err)
	}
	return newest
}

type recordedProjects struct {
	updates [][]telemetry.Visibility
}

func (r *recordedProjects) Update(ctx context.Context, read func(context.Context) ([]telemetry.Visibility, error)) (int, error) {
	current, err := read(ctx)
	if err != nil {
		return 0, err
	}
	if len(r.updates) > 0 && reflect.DeepEqual(r.updates[len(r.updates)-1], current) {
		return 0, nil
	}
	r.updates = append(r.updates, current)
	return len(current), nil
}

func TestAProjectsRefreshGivesUpAtItsDeadlineWhileALockHoldsProjects(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(ctx, `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, owner) values ('PP', 'P', 'olga@example.com', 'olga@example.com');
	`); err != nil {
		t.Fatalf("seed a project: %v", err)
	}
	stored := &recordedProjects{}
	refresh := &projectsRefresh{read: currentProjectVisibilities(database.Pool), store: stored, timeout: time.Second, current: time.Now()}

	lock, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = lock.Rollback(ctx) }()
	if _, err := lock.Exec(ctx, "lock table projects in access exclusive mode"); err != nil {
		t.Fatalf("lock projects: %v", err)
	}
	unbounded, stopUnbounded := context.WithCancel(ctx)
	defer stopUnbounded()
	control := make(chan error, 1)
	go func() {
		_, err := currentProjectVisibilities(database.Pool)(unbounded)
		control <- err
	}()

	started := time.Now()
	err = refresh.pass(ctx)
	took := time.Since(started)
	if err == nil || took < refresh.timeout || took > refresh.timeout+5*time.Second {
		t.Fatalf("a pass while a lock holds projects returned %v after %s, want an error after its %s deadline", err, took, refresh.timeout)
	}
	if len(stored.updates) != 0 {
		t.Errorf("a pass that gave up stored %d updates, want none", len(stored.updates))
	}
	select {
	case err := <-control:
		t.Fatalf("control: a read with no deadline returned %v while the lock still held projects, so the check cannot fail", err)
	default:
	}
	t.Logf("while a lock held projects, the pass gave up after %s with %v; a read with no deadline was still waiting", took.Round(10*time.Millisecond), err)

	if err := lock.Rollback(ctx); err != nil {
		t.Fatalf("release the lock: %v", err)
	}
	if err := <-control; err != nil {
		t.Fatalf("control: the read with no deadline failed once the lock ended: %v", err)
	}
	if err := refresh.pass(ctx); err != nil {
		t.Fatalf("the next pass, after the lock ended: %v", err)
	}
	if len(stored.updates) != 1 || len(stored.updates[0]) != 1 || stored.updates[0][0].Project != "PP" {
		t.Fatalf("the next pass stored %v, want one update of PP", stored.updates)
	}
	t.Logf("the next pass, after the lock ended, stored %v", stored.updates[0])
}
