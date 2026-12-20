package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each project create, POST /api/v1/projects and POST /api/v2/projects alike, inserts the
// project's row of project_rank_orders in its own transaction, naming only the key, and neither
// its answer nor its project.created carries a rank_order: of this release's reads, only the
// cutover's check (deliveryRankCutoverMade) takes the row.
// Before the delivery-rank cutover the column's default is null, and the row holds null; after it
// (DeliveryRankCutover, run as the startup announcer runs it, in a transaction of its own), the
// row of a project created by this build's route holds the cutover's default, one_board_order,
// which the release before refuses to rank by. A row stored by hand for a key no project holds
// refuses the create, and leaves no project and no project.created of that key: the project's
// insert and the row's are one transaction.
func TestAProjectCreateInsertsItsRankOrderRow(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	routes := []struct{ path, suffix string }{{"/api/v1/projects", "1"}, {"/api/v2/projects", "2"}}

	created := func(path, key string, stored *string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, path, map[string]string{"key": key, "name": key}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s at %s: status=%d body=%s", key, path, response.Code, response.Body.String())
		}
		if got, carried := decodeBody[map[string]json.RawMessage](t, response)["rank_order"]; carried {
			t.Errorf("create %s at %s answered rank_order %s, want no such member", key, path, got)
		}
		var rows int
		var setting *string
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*), max(rank_order) from project_rank_orders where project_key = $1
		`, key).Scan(&rows, &setting); err != nil {
			t.Fatalf("read %s's row of project_rank_orders: %v", key, err)
		}
		if rows != 1 || (setting == nil) != (stored == nil) || (setting != nil && *setting != *stored) {
			t.Errorf("create %s at %s left %d rows of project_rank_orders holding %q (null: %t), want one holding %q (null: %t)",
				key, path, rows, deref(setting), setting == nil, deref(stored), stored == nil)
		}
		var events int
		var carried bool
		if err := database.Pool.QueryRow(t.Context(), `
			select count(*), coalesce(bool_or(payload ? 'rank_order'), false)
			from events where project_key = $1 and type = 'project.created'
		`, key).Scan(&events, &carried); err != nil {
			t.Fatalf("read %s's project.created: %v", key, err)
		}
		if events != 1 || carried {
			t.Errorf("create %s at %s appended %d project.created events (one carrying rank_order: %t), want one carrying none", key, path, events, carried)
		}
	}

	for _, route := range routes {
		created(route.path, "PLAIN"+route.suffix, nil)
	}

	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(t.Context()) }()
	committed, err := DeliveryRankCutover(deps, "6648664866486648664866486648664866486648")(t.Context(), tx)
	if err != nil {
		t.Fatalf("make the delivery-rank cutover: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatalf("commit the delivery-rank cutover: %v", err)
	}
	if committed != nil {
		committed()
	}
	oneBoardOrder := "one_board_order"
	for _, route := range routes {
		created(route.path, "AFTER"+route.suffix, &oneBoardOrder)
	}

	for _, route := range routes {
		key := "HELD" + route.suffix
		seedExec(t, database, "a row for a key no project holds", `insert into project_rank_orders (project_key, rank_order) values ($1, 'board_rank_alone')`, key)
		response := dispatchRequest(t, handler, http.MethodPost, route.path, map[string]string{"key": key, "name": key}, "alice")
		if code, _ := refusalOf(t, response); response.Code != http.StatusConflict || code != "PROJECT_EXISTS" {
			t.Errorf("create %s at %s over a stored row: status=%d body=%s, want 409 PROJECT_EXISTS", key, route.path, response.Code, response.Body.String())
		}
		var projects, events int
		if err := database.Pool.QueryRow(t.Context(), `
			select (select count(*) from projects where key = $1),
				(select count(*) from events where project_key = $1 and type = 'project.created')
		`, key).Scan(&projects, &events); err != nil {
			t.Fatalf("read what the refused create of %s left: %v", key, err)
		}
		if projects != 0 || events != 0 {
			t.Errorf("the refused create of %s at %s left %d projects rows and %d project.created events, want none", key, route.path, projects, events)
		}
	}
}

// projectCreateOpen is the longest a project create's transaction may be seen open: it inserts the
// project, tries its row of project_rank_orders for 1 ms and appends one event, where one that
// waits inside for the table stays open as long as the table's holder does.
const projectCreateOpen = time.Second

// projectRankTableHeldSpan is how long the test holds project_rank_orders as the delivery-rank
// cutover's transaction does: past two of the create's waits for it, each a try of
// store.SessionLockTry.
const projectRankTableHeldSpan = 4500 * time.Millisecond

// projectCreateSample reads, of the database's backends other than the holder's ($1) and the
// reader's, those whose transaction has written projects, as a create's has once it inserts its
// project, and has been open past $2 milliseconds; and the requests for project_rank_orders still
// queued by a backend that has not, which a create sends only outside its transaction.
const projectCreateSample = `
	with backends as (
		select a.pid, a.xact_start,
			exists (select from pg_locks p where p.pid = a.pid and p.granted and p.locktype = 'relation'
				and p.relation = 'projects'::regclass and p.mode = 'RowExclusiveLock') as creating
		from pg_stat_activity a
		where a.datname = current_database() and a.pid <> $1 and a.pid <> pg_backend_pid())
	select
		count(*) filter (where creating and xact_start < clock_timestamp() - make_interval(secs => $2::float8 / 1000)),
		(select count(*) from pg_locks q join backends b on b.pid = q.pid
			where q.locktype = 'relation' and q.relation = 'project_rank_orders'::regclass and not q.granted and not b.creating)
	from backends`

// While another transaction holds project_rank_orders in access exclusive mode, as the
// delivery-rank cutover's does, past two of the create's waits for it, a project create, POST
// /api/v1/projects and POST /api/v2/projects alike, waits for the table outside its transaction:
// its insert of the project's row is a try (store.TryWrite, lock_timeout 1 ms) whose refusal rolls
// the create back, and it waits for the table in rolled-back tries of that insert alone
// (store.Pool.RunHolding). No transaction that has written projects is seen open past
// projectCreateOpen, and the row's insert is seen queued for the table outside any such
// transaction. Once the holder ends, the create answers 201 and stores its project and its row.
func TestAProjectCreateWaitsForAHeldRankOrderTableOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	for _, route := range []struct{ path, key string }{{"/api/v1/projects", "HELD1"}, {"/api/v2/projects", "HELD2"}} {
		t.Run(route.path, func(t *testing.T) {
			ctx := context.Background()
			holder, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(ctx) }()
			if _, err := holder.Exec(ctx, `lock table project_rank_orders in access exclusive mode`); err != nil {
				t.Fatalf("hold project_rank_orders as the delivery-rank cutover does: %v", err)
			}
			request := newDispatchRequest(t, http.MethodPost, route.path, map[string]string{"key": route.key, "name": route.key}, "alice")
			answered := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				answered <- response
			}()
			open, outside := 0, 0
			for sampled := time.Now(); time.Since(sampled) < projectRankTableHeldSpan; {
				select {
				case response := <-answered:
					t.Fatalf("create %s answered %d before the table's holder let go: %s", route.key, response.Code, response.Body.String())
				default:
				}
				var long, queued int
				if err := database.Pool.QueryRow(ctx, projectCreateSample, int64(holder.Conn().PgConn().PID()), projectCreateOpen.Milliseconds()).Scan(&long, &queued); err != nil {
					t.Fatalf("sample the create's transactions and the table's queue: %v", err)
				}
				open, outside = open+long, outside+queued
				testwait.Span(t, 20*time.Millisecond, "the samples are spread across the hold, which is the stimulus: no state of the create shows how long it has waited")
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			response := testwait.Receive(t, "the create once the table's holder let go", answered)
			if response.Code != http.StatusCreated {
				t.Fatalf("create %s once the table's holder let go: status=%d body=%s, want 201", route.key, response.Code, response.Body.String())
			}
			if open > 0 {
				t.Errorf("%d samples saw a transaction that wrote projects open past %s while project_rank_orders was held: the create waited for the table inside its transaction", open, projectCreateOpen)
			}
			if outside < 2 {
				t.Errorf("%d samples saw the create's row queued for project_rank_orders outside its transaction, want at least 2", outside)
			}
			var projects, rows int
			if err := database.Pool.QueryRow(ctx, `
				select (select count(*) from projects where key = $1), (select count(*) from project_rank_orders where project_key = $1)
			`, route.key).Scan(&projects, &rows); err != nil {
				t.Fatalf("read what the create of %s stored: %v", route.key, err)
			}
			if projects != 1 || rows != 1 {
				t.Errorf("the create of %s stored %d projects rows and %d rows of project_rank_orders, want one of each", route.key, projects, rows)
			}
		})
	}
}

// project.created's row carries the project's visibility as the create's insert left it, which
// Legion's event store reads to keep a private project's rows out of what every tailnet member
// reads, at POST /api/v1/projects and POST /api/v2/projects alike, and the create's answer carries
// none, as a project read does. Public under the column's default; under a default of private, set
// in this test's own database, the event carries private, so it reads the inserted row.
func TestAProjectCreateCarriesItsVisibilityOnItsEvent(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	routes := []struct{ path, suffix string }{{"/api/v1/projects", "1"}, {"/api/v2/projects", "2"}}
	created := func(path, key, want string) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, path, map[string]string{"key": key, "name": key}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s at %s: status=%d body=%s", key, path, response.Code, response.Body.String())
		}
		if answered, ok := decodeBody[map[string]json.RawMessage](t, response)["visibility"]; ok {
			t.Errorf("create %s at %s answered visibility %s, which a project read does not answer", key, path, answered)
		}
		var carried string
		if err := database.Pool.QueryRow(t.Context(), `
			select coalesce(payload->>'visibility', 'no visibility') from events where project_key = $1 and type = 'project.created'
		`, key).Scan(&carried); err != nil {
			t.Fatalf("read %s's project.created: %v", key, err)
		}
		if carried != want {
			t.Errorf("create %s at %s appended project.created carrying %q, want visibility %s", key, path, carried, want)
		}
	}
	for _, route := range routes {
		created(route.path, "OPEN"+route.suffix, model.ProjectPublic)
	}
	seedExec(t, database, "a default of private", `alter table projects alter column visibility set default 'private'`)
	for _, route := range routes {
		created(route.path, "SHUT"+route.suffix, model.ProjectPrivate)
	}
}
