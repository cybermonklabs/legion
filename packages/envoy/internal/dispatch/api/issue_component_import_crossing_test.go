package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type countedDeadlocks struct {
	*heldStatement
	ended atomic.Int32
}

func (c *countedDeadlocks) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if store.ReadSQLState(data.Err).Is(pgerrcode.DeadlockDetected) {
		c.ended.Add(1)
	}
	c.heldStatement.TraceQueryEnd(ctx, conn, data)
}

// An import deletes each component of its source and stores it again. The create of an issue links a component and holds
// its project, which the import takes last. So a lock on the component would end one of the two as a deadlock.
func TestAnArchitectureImportBesideACreateThatLinksItsComponentBothSucceed(t *testing.T) {
	t.Parallel()
	const deletesComponents, linksComponent = "delete from components where project_key", "insert into issue_component_members"
	for _, order := range []struct {
		name, held     string
		importFirst    bool
		locksComponent bool
	}{
		{"the import has deleted its components", deletesComponents, true, false},
		{"the create has linked the component", linksComponent, false, false},
		{"control: a link that locks its component", deletesComponents, true, true},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			fake := &fakeGitHubApp{
				installations: map[string]string{"legion/arch": "read"},
				repos:         map[string]*fakeArchitectureRepo{"legion/arch": {commit: shaOne, files: componentTreeFiles()}},
			}
			options, tracer := architectureAppOptions(t, fake), &countedDeadlocks{heldStatement: newHeldStatement(t, order.held)}
			options.tracer = tracer
			handler, database, _ := newTestServer(t, options)
			createTestProject(t, handler, "CORE")
			putSource(t, handler, "CORE", "legion/arch", "main")
			syncComponentTree(t, handler, "legion/arch")
			link := map[string]any{"mode": "explicit", "ids": []string{"daemon"}}
			alone := createComponentIssue(t, handler, "Linked with nothing beside it", nil, link)
			if order.locksComponent {
				seedExec(t, database, "a lock on the component that a link names", `create function lock_linked_component() returns trigger language plpgsql as $$
					begin
						perform 1 from components where project_key = new.project_key and id = new.component_id for key share;
						return new;
					end $$`)
				seedExec(t, database, "its trigger", `create trigger lock_linked_component before insert on issue_component_members
					for each row execute function lock_linked_component()`)
			}
			fake.repos["legion/arch"].commit = shaTwo
			fake.repos["legion/arch"].files["daemon.md"] = "---\ntitle: Daemon, imported again\nparent: legion\n---\nThe daemon.\n"

			send := func(method, path string, body any) <-chan *httptest.ResponseRecorder {
				answered := make(chan *httptest.ResponseRecorder, 1)
				go func() { answered <- dispatchRequest(t, handler, method, path, body, "alice") }()
				return answered
			}
			imports := func() <-chan *httptest.ResponseRecorder {
				return send(http.MethodPost, sourcePath("CORE", "legion/arch")+"/sync", nil)
			}
			creates := func() <-chan *httptest.ResponseRecorder {
				return send(http.MethodPost, "/api/v1/issues", map[string]any{"project": "CORE", "title": "Linked beside an import", "force": true, "components": link})
			}
			first, second := imports, creates
			if !order.importFirst {
				first, second = creates, imports
			}
			tracer.armed.Store(true)
			holder := first()
			testwait.Until(t, "the first write to be held", func() (string, bool) {
				select {
				case <-tracer.reached:
					return "held", true
				case response := <-holder:
					t.Fatalf("the first write answered before %q was held: status=%d body=%s", order.held, response.Code, response.Body.String())
				default:
				}
				return "not yet run", false
			})
			beside := second()
			testwait.Until(t, "the second write to answer or to wait on a lock (the waiting sessions)", func() (int, bool) {
				waiting, err := storetest.CountLockWaits(context.Background(), database, "%")
				if err != nil {
					t.Fatal(err)
				}
				return waiting, waiting > 0 || len(beside) > 0
			})
			tracer.let()
			imported, created := awaitAnswer(t, holder, "the first write"), awaitAnswer(t, beside, "the second write")
			if !order.importFirst {
				imported, created = created, imported
			}
			if order.locksComponent {
				if tracer.ended.Load() == 0 && imported.Code == http.StatusOK {
					t.Errorf("a create that locks the component it links met no deadlock with the import: the import answered %s, the create %d",
						imported.Body.String(), created.Code)
				}
				return
			}
			if ended := tracer.ended.Load(); ended != 0 {
				t.Errorf("PostgreSQL ended %d statements as deadlocks, want none", ended)
			}
			if created.Code != http.StatusCreated {
				t.Fatalf("the create beside an import: status=%d body=%s", created.Code, created.Body.String())
			}
			if imported.Code != http.StatusOK {
				t.Fatalf("the import beside a create: status=%d body=%s", imported.Code, imported.Body.String())
			}
			if source := decodeStrict[architectureSourceWrite](t, imported); source.LastError != nil || source.LastCommit == nil || *source.LastCommit != shaTwo {
				t.Errorf("the import beside a create left the source at %+v, want %s and no error", source, shaTwo)
			}
			if daemon := treeComponent(t, readTree(t, handler), "daemon"); daemon.Title != "Daemon, imported again" || daemon.OwnTotal != 2 {
				t.Errorf("the component is %+v, want its new title and both issues", daemon)
			}
			issue := decodeBody[model.Issue](t, created)
			if !slices.Equal(issue.Components.IDs, []string{"daemon"}) || len(issue.Components.Unknown) != 0 {
				t.Errorf("the issue's components are %+v, want the daemon alone", issue.Components)
			}
			want, got := keysOfALink(t, database, alone.Key), keysOfALink(t, database, issue.Key)
			if !slices.Equal(got, want) || len(want) < 4 || slices.ContainsFunc(want, func(row string) bool { return !strings.Contains(row, `"CORE"`) }) {
				t.Errorf("the rows of the link hold the keys\n%s\nand those of a link with nothing beside it\n%s\nwant the same, each with CORE",
					strings.Join(got, "\n"), strings.Join(want, "\n"))
			}
		})
	}
}

func keysOfALink(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		with stored(place, held) as (
			select 'issue_components', to_jsonb(t) from issue_components t where issue_key = $1
			union all select 'issue_component_members', to_jsonb(t) from issue_component_members t where issue_key = $1
			union all select 'the node of the issue', to_jsonb(t) from graph_nodes t where kind = 'issue' and id = $1
			union all select 'the link', to_jsonb(t) from graph_tuples t where from_kind = 'issue' and from_id = $1 and to_kind = 'component'
			union all select 'the node of the component', to_jsonb(t) from graph_nodes t where kind = 'component' and id = 'CORE/daemon')
		select place || ' ' || (select coalesce(jsonb_object_agg(key, value), '{}') from jsonb_each(held) where key = any($2))::text
		from stored order by 1`, issue, []string{"project_key", "subject_project", "owner", "parties", "subject_parties",
		"target_project_keys", "target_owner_required", "target_parties", "copied_project_keys", "copied_owner_required", "copied_parties"})
	if err != nil {
		t.Fatal(err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return keys
}
