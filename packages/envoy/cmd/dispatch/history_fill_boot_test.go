package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// historyFillBootIssue is the issue TestTheServerServesWhileAHistoryFillRuns stores before the
// histories' triggers, with its project and its title.
const (
	historyFillBootProject = "HFB"
	historyFillBootIssue   = "HFB-1"
	historyFillBootTitle   = "Stored before the histories"
)

// TestTheServerServesWhileAHistoryFillRuns boots a server on a database whose history fills are owed
// and wait (store.RunHistoryFills, which the boot starts and waits for none of), with the migrate
// step off and with it on. The database holds every migration but the history fills' progress rows
// (openBeforeTheHistoryFills) and holds an issue whose creating event was stored with every
// history's trigger off, as an event stored before the triggers is (seedIssueBeforeTheHistories). A
// transaction that took its id before the boot is held open, so the progress rows the migrations
// write, the boot's with the step off and `envoy-dispatch migrate`'s with it on, record a
// migration_xid newer than it, and every fill waits for it. With the step on, `envoy-dispatch
// migrate` exits 0 and the server's readiness gate opens while that transaction is open. With that
// transaction open, the server logs that the issues fill waits, answers /readyz 200 with no
// prerequisite missing and /healthz 200, and answers the issue's read at a cut after its creation
// with its title, which only the payload derivation reads, since no history holds a row of its
// event; the issues fill's progress row still reads its cursor at 0. Once the transaction ends, the
// fills finish, and the same read answers the same bytes through the history readers.
//
// Negative controls, each failing at the binary's deadline less testwait's margin, since a wait
// takes no bound of its own (docs/testing/the-fixtures-a-test-takes-rather-than-copies.md): a boot
// that runs the fills before it listens (store.RunHistoryFills called in startStoreLoops in place
// of started) never listens while the transaction is open, and the wait for the server to be
// healthy or ready fails; a migrate step that runs them (store.RunHistoryFills called in
// migrateRelease) never exits, and the step-on row's migrate fails; a readiness check that lists an
// owed history fill among the release prerequisites (readiness.Check) answers /readyz 503 naming
// it, and the step-on row's wait for /readyz to name none fails.
func TestTheServerServesWhileAHistoryFillRuns(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		migrateStep bool
	}{
		{"with the migrate step off", false},
		{"with the migrate step on", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := openBeforeTheHistoryFills(t)
			seedIssueBeforeTheHistories(t, ctx, database)
			var cut time.Time
			if err := database.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&cut); err != nil {
				t.Fatalf("read the database's clock: %v", err)
			}

			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the transaction the fills wait for: %v", err)
			}
			t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
			var held string
			if err := holder.QueryRow(ctx, `select pg_current_xact_id()::text`).Scan(&held); err != nil {
				t.Fatalf("take the held transaction's id: %v", err)
			}

			databaseURL := databaseURLOf(t, database)
			var process *dispatchProcess
			if row.migrateStep {
				env := map[string]string{
					"DISPATCH_WEB_DIST": migrateDashboard(t), "DISPATCH_MIGRATE_STEP": "on", "DATABASE_URL": databaseURL,
				}
				releaseResult(t, env, 0, "", "migrate")
				process = startDispatchProcessWith(t, databaseURL, dispatchOptions{WebDist: env["DISPATCH_WEB_DIST"], Env: env})
				waitReadyz(t, process)
			} else {
				process = startDispatchProcess(t, databaseURL)
				process.waitHealthy(t)
				requireReadyz(t, process.url(""), 2*time.Second)
			}
			process.awaitLog(t, "dispatch: the issues history fill is waiting for transactions older than the migration")
			if healthz := process.send(t, http.MethodGet, "/healthz", "", nil); healthz.status != http.StatusOK {
				t.Fatalf("/healthz answers %d while the history fills wait for the transaction %s: %s", healthz.status, held, healthz.body)
			}
			target := "/api/v1/issues/" + historyFillBootIssue + "?" + url.Values{"as_of": {cut.UTC().Format(time.RFC3339Nano)}}.Encode()
			header := http.Header{"X-Dispatch-User": {"alice"}}
			during := process.send(t, http.MethodGet, target, "", header)
			requireHistoryFillBootIssue(t, "while the history fills wait", during)
			var cursor int64
			var done bool
			if err := database.Pool.QueryRow(ctx, `select cursor, done from public.issues_history_fill`).Scan(&cursor, &done); err != nil {
				t.Fatalf("read the issues history fill's progress row: %v", err)
			}
			if cursor != 0 || done {
				t.Fatalf("the issues history fill's progress row reads cursor %d, done %t, while the transaction %s it waits for is open; want cursor 0, not done",
					cursor, done, held)
			}

			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("end the transaction the fills wait for: %v", err)
			}
			process.awaitLog(t, "dispatch: the "+store.HistoryEntities[len(store.HistoryEntities)-1]+" history fill finished")
			after := process.send(t, http.MethodGet, target, "", header)
			requireHistoryFillBootIssue(t, "once the history fills finished", after)
			if !bytes.Equal(after.body, during.body) {
				t.Errorf("GET %s answers, once the history fills finished:\n%s\nand answered while they waited:\n%s", target, after.body, during.body)
			}
		})
	}
}

// requireHistoryFillBootIssue holds answer, a read of historyFillBootIssue at a cut after its
// creation, to 200 and the issue's title.
func requireHistoryFillBootIssue(t *testing.T, when string, answer httpAnswer) {
	t.Helper()
	var issue struct {
		Key   string `json:"key"`
		Title string `json:"title"`
	}
	if answer.status != http.StatusOK {
		t.Fatalf("the read of %s at a cut after its creation answers %d %s %s, want 200", historyFillBootIssue, answer.status, when, answer.body)
	}
	if err := json.Unmarshal(answer.body, &issue); err != nil {
		t.Fatalf("decode the read of %s at a cut %s: %v: %s", historyFillBootIssue, when, err, answer.body)
	}
	if issue.Key != historyFillBootIssue || issue.Title != historyFillBootTitle {
		t.Errorf("the read of %s at a cut after its creation answers %s %q %s, want its title %q", historyFillBootIssue, issue.Key, issue.Title, when, historyFillBootTitle)
	}
}

// openBeforeTheHistoryFills is a store this tree's runner migrated with every embedded migration but
// the history fills' progress rows: the store a deployment of the release before the fills holds,
// with the histories' tables and triggers, which a later Migrate, as the next release's boot runs
// it, brings to the progress rows alone, and with the search indexes that release's boot built
// (store.BuildSearchIndexes). A boot that found another migration pending that builds an index
// concurrently, or found the search indexes missing, would build them before it serves, and each
// concurrent build waits for every older snapshot, the test's held transaction among them, for up
// to pgmigrate.IndexBuildLockTimeout.
func openBeforeTheHistoryFills(t *testing.T) *store.Store {
	t.Helper()
	embedded := store.Migrations()
	entries, err := fs.ReadDir(embedded, "migrations")
	if err != nil {
		t.Fatalf("list the embedded migrations: %v", err)
	}
	fills := make(map[string]bool, len(store.HistoryEntities))
	for _, entity := range store.HistoryEntities {
		fills[entity+"_history_fill.up.sql"] = true
	}
	set := fstest.MapFS{}
	left := 0
	for _, entry := range entries {
		if _, name, _ := strings.Cut(entry.Name(), "_"); fills[name] {
			left++
			continue
		}
		data, err := fs.ReadFile(embedded, "migrations/"+entry.Name())
		if err != nil {
			t.Fatalf("read the embedded migration %s: %v", entry.Name(), err)
		}
		set["migrations/"+entry.Name()] = &fstest.MapFile{Data: data}
	}
	if left != len(store.HistoryEntities) {
		t.Fatalf("the embedded migrations hold %d history fills' progress rows, want one for each of the %d histories", left, len(store.HistoryEntities))
	}
	return storetest.OpenFrom(t, "this tree's runner, every migration but the history fills' progress rows (openBeforeTheHistoryFills)", func(databaseURL string) error {
		ctx := context.Background()
		database, err := store.Open(ctx, databaseURL)
		if err != nil {
			return fmt.Errorf("open the database: %w", err)
		}
		defer database.Pool.Close()
		if err := database.MigrateSet(ctx, set); err != nil {
			return err
		}
		if _, err := database.BuildSearchIndexes(ctx); err != nil {
			return fmt.Errorf("build the search indexes: %w", err)
		}
		return nil
	})
}

// seedIssueBeforeTheHistories writes historyFillBootIssue in its project, and its issue.created
// event as Dispatch appends one (events.Broker), with every history's trigger off, in one
// transaction: no history holds a row of the event, as none holds one of an event stored before
// the triggers.
func seedIssueBeforeTheHistories(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the seed: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(what, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", what, err)
		}
	}
	for _, entity := range store.HistoryEntities {
		exec("turn the "+entity+" history's trigger off", `alter table public.events disable trigger `+entity+`_history_capture`)
	}
	exec("seed the project", `insert into projects (key, name, default_assignee) values ($1, 'History fill boot', 'alice')`, historyFillBootProject)
	exec("seed the issue", `insert into issues (key, project_key, number, title, status, created_by, rank) values ($1, $2, 1, $3, 'open', '{"kind":"user","id":"alice"}', 'U')`,
		historyFillBootIssue, historyFillBootProject, historyFillBootTitle)
	key := historyFillBootIssue
	issue := model.Issue{Key: key, Project: historyFillBootProject, Number: 1, Title: historyFillBootTitle, Status: "open", Rank: "U"}
	if _, err := events.NewBroker().Append(ctx, tx, model.Event{
		IssueKey: &key, Type: "issue.created", Actor: model.Actor{Kind: "user", ID: "alice"},
		Payload: model.NewIssueEventPayload(issue, model.ReferenceChanges{}),
	}); err != nil {
		t.Fatalf("append the issue's issue.created: %v", err)
	}
	for _, entity := range store.HistoryEntities {
		exec("turn the "+entity+" history's trigger on", `alter table public.events enable trigger `+entity+`_history_capture`)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the seed: %v", err)
	}
}
