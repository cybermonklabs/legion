package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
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
