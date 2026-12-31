package main

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/testwait"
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

	snapshot, err := projectVisibilities(database.Pool, nil)(ctx)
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
	snapshot, err := projectVisibilities(database.Pool, nil)(ctx)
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

func seedAPrivateAndAPublicProjectOfOneRepository(t *testing.T, pool *store.Pool) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, owner, visibility) values
			('PRIV', 'Private', 'olga@example.com', 'olga@example.com', 'private'),
			('PUB', 'Public', 'olga@example.com', 'olga@example.com', 'public');
	`); err != nil {
		t.Fatalf("seed a private and a public project: %v", err)
	}
	setDefaultRepository(t, pool, "PRIV", "acme/priv-default")
	createIssueNaming(t, pool, "PRIV-1", "PRIV", 1, "acme/priv-issue")
	createIssueNaming(t, pool, "PRIV-2", "PRIV", 2, "acme/shared")
	createIssueNaming(t, pool, "PUB-1", "PUB", 1, "acme/shared")
}

func TestThePublicRepositoriesStayOutOfAPrivateProjectsList(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedAPrivateAndAPublicProjectOfOneRepository(t, database.Pool)
	for _, row := range []struct {
		name   string
		public []string
		priv   []string
	}{
		{"no public repository", nil, []string{"acme/priv-default", "acme/priv-issue", "acme/shared"}},
		{"acme/shared is public", []string{"acme/shared"}, []string{"acme/priv-default", "acme/priv-issue"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			projects, err := projectVisibilities(database.Pool, row.public)(t.Context())
			if err != nil {
				t.Fatalf("read the list of projects: %v", err)
			}
			read := map[string][]string{}
			for _, project := range projects {
				read[project.Project] = project.Repositories
			}
			if !slices.Equal(read["PRIV"], row.priv) {
				t.Errorf("the private project's list is %q, want %q", read["PRIV"], row.priv)
			}
			if want := []string{"acme/shared"}; !slices.Equal(read["PUB"], want) {
				t.Errorf("the public project's list is %q, want %q", read["PUB"], want)
			}
		})
	}
}

type listStore struct {
	URL        string
	mu         sync.Mutex
	statements []string
}

func (s *listStore) sent(holds func(statement string) bool) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var matched []string
	for _, statement := range s.statements {
		if holds(statement) {
			matched = append(matched, statement)
		}
	}
	return matched
}

func readsTheList(statement string) bool {
	return strings.HasPrefix(statement, "SELECT") && strings.Contains(statement, "FROM events.project_visibility")
}

func storesTheList(statement string) bool {
	return strings.HasPrefix(statement, "INSERT INTO events.project_visibility")
}

func migratesTheStore(statement string) bool {
	return strings.HasPrefix(statement, "CREATE") || strings.Contains(statement, "legion_schema_versions")
}

func startListStore(t *testing.T) *listStore {
	t.Helper()
	recorded := &listStore{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "cannot read the statement", http.StatusBadRequest)
			return
		}
		statement := string(body)
		recorded.mu.Lock()
		recorded.statements = append(recorded.statements, statement)
		recorded.mu.Unlock()
		switch {
		case readsTheList(statement):
			_, _ = io.WriteString(w, `{"project":"PP","held_visibility":"private","newest_event_id":1,"held_repositories":["acme/before"],"has_snapshot":1}`+"\n")
		case migratesTheStore(statement):
			http.Error(w, "the test's store applies no migration", http.StatusServiceUnavailable)
		}
	}))
	t.Cleanup(server.Close)
	recorded.URL = server.URL
	return recorded
}

func TestAWorkerThatKeepsTheListAloneSendsNoMigration(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into people (email, member_kind) values ('olga@example.com', 'full');
		insert into projects (key, name, default_assignee, owner) values ('PP', 'P', 'olga@example.com', 'olga@example.com');
	`); err != nil {
		t.Fatalf("seed a project: %v", err)
	}
	for _, row := range []struct {
		name         string
		projectsOnly bool
	}{
		{"the list alone", true},
		{"control: the migrations too", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			clickHouse := startListStore(t)
			ctx, stop := context.WithCancel(t.Context())
			var worker sync.WaitGroup
			defer worker.Wait()
			defer stop()
			worker.Go(func() {
				runEventStore(ctx, telemetry.Config{URL: clickHouse.URL, Schema: telemetry.Login{User: "legion_projects"}, ProjectsOnly: row.projectsOnly}, database, nil, nil)
			})
			testwait.Until(t, "the worker's second read of the list the store holds", func() (int, bool) {
				reads := len(clickHouse.sent(readsTheList))
				return reads, reads >= 2
			})
			if len(clickHouse.sent(storesTheList)) == 0 {
				t.Error("the worker stored no list, want PP's")
			}
			switch migrations := clickHouse.sent(migratesTheStore); {
			case row.projectsOnly && len(migrations) != 0:
				t.Errorf("the worker that keeps the list alone sent the migrations' statements %q, want none", migrations)
			case !row.projectsOnly && !slices.ContainsFunc(migrations, func(statement string) bool { return strings.Contains(statement, "legion_schema_versions") }):
				t.Errorf("control: the worker that migrates sent %q, none of which names legion_schema_versions, so the check cannot fail", migrations)
			}
		})
	}
}

func TestAWorkerStoresAPrivateProjectsListWithoutThePublicRepositories(t *testing.T) {
	t.Parallel()
	clickHouse := startListStore(t)
	database := storetest.Open(t)
	seedAPrivateAndAPublicProjectOfOneRepository(t, database.Pool)
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	state := &startupState{
		ctx: ctx, runner: jobRunner{roles: workerRole}, database: database,
		boot: bootConfig{
			ClickHouse:                   telemetry.Config{URL: clickHouse.URL, Schema: telemetry.Login{User: "legion_projects"}, ProjectsOnly: true},
			ClickHousePublicRepositories: []string{"acme/shared"},
		},
	}
	state.startEventStoreMigrations()
	stored := testwait.Until(t, "the worker's first list", func() ([]string, bool) {
		lists := clickHouse.sent(storesTheList)
		return lists, len(lists) > 0
	})
	for project, want := range map[string]string{
		"PRIV": `"repositories":["acme/priv-default","acme/priv-issue"]`,
		"PUB":  `"repositories":["acme/shared"]`,
	} {
		if !strings.Contains(stored[0], `"project_key":"`+project+`"`) || !strings.Contains(stored[0], want) {
			t.Errorf("the worker stored the list %s, want %s with %s", stored[0], project, want)
		}
	}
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
	stored := &listedProjects{}
	refresh := &projectsRefresh{read: projectVisibilities(database.Pool, nil), store: stored, timeout: time.Second, current: time.Now()}
	refresh.migrated.Store(true)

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
		_, err := projectVisibilities(database.Pool, nil)(unbounded)
		control <- err
	}()

	started := time.Now()
	_, err = refresh.pass(ctx)
	took := time.Since(started)
	if err == nil || took < refresh.timeout || took > refresh.timeout+5*time.Second {
		t.Fatalf("a pass while a lock holds projects returned %v after %s, want an error after its %s deadline", err, took, refresh.timeout)
	}
	if stored.writes != 0 {
		t.Errorf("a pass that gave up stored %d updates, want none", stored.writes)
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
	if _, err := refresh.pass(ctx); err != nil {
		t.Fatalf("the next pass, after the lock ended: %v", err)
	}
	if stored.writes != 1 || len(stored.held) != 1 || stored.held[0].Project != "PP" {
		t.Fatalf("the next pass stored %d updates and the store holds %v, want one update of PP", stored.writes, stored.held)
	}
	t.Logf("the next pass, after the lock ended, stored %v", stored.held)
}
