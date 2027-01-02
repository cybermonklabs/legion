//go:build testhooks

package dependencies_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/advisorystore"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

func kindNamed(t *testing.T, name string) dependencyKind {
	t.Helper()
	for _, kind := range dependencyKinds() {
		if kind.name == name {
			return kind
		}
	}
	t.Fatalf("no dependency kind is named %q", name)
	return dependencyKind{}
}

func repeated(t *testing.T, request *http.Request) func() *http.Request {
	t.Helper()
	body, err := io.ReadAll(request.Body)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(request.URL.Path, "/workflow/import") {
		keyed(request, uuid.NewString())
	}
	return func() *http.Request {
		again := request.Clone(request.Context())
		again.Body = io.NopCloser(bytes.NewReader(body))
		if caller, _ := request.Context().Value(sentAs{}).(testserver.TourCaller); caller.Broker != nil {
			signed := caller.Broker.Caller.Signed(t, again.Method, apitest.TestServerURL+again.URL.Path, caller.Token)
			again.Header.Set("DPoP", signed.Header.Get("DPoP"))
		}
		return again
	}
}

func projectEvents(t *testing.T, roles dependencyRoles) int {
	t.Helper()
	var count int
	if err := roles.rig.Database.Pool.QueryRow(t.Context(), `select count(*) from events where coalesce(issue_key, payload->>'issue') like $1 || '-%'`, roles.project).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

//nolint:paralleltest // it installs the process's default log.
func TestAGraphWriteEndedAsADeadlockCanBeSentAgain(t *testing.T) {
	logged := apitest.CaptureLog(t)
	apitest.ExpectConflict(t)
	rig := newDependencyRig(t)
	apitest.SeedExec(t, rig.Database, "the writes that PostgreSQL ends", `create sequence ended_writes`)
	apitest.SeedExec(t, rig.Database, "the writes that PostgreSQL ends", `
		create function end_writes() returns trigger language plpgsql as $$
		begin
			if nextval('ended_writes') <= tg_argv[0]::bigint then
				raise exception 'deadlock detected' using errcode = 'deadlock_detected';
			end if;
			return new;
		end $$`)
	ends := func(attempts int, request *http.Request) *httptest.ResponseRecorder {
		apitest.SeedExec(t, rig.Database, "start to end writes", `alter sequence ended_writes restart`)
		apitest.SeedExec(t, rig.Database, "start to end writes",
			fmt.Sprintf(`create trigger end_writes before insert on events for each row execute function end_writes('%d')`, attempts))
		defer apitest.SeedExec(t, rig.Database, "end no more writes", `drop trigger end_writes on events`)
		return rig.Serve(request)
	}
	const everyAttempt = 1 << 30
	keptNeeds := func(roles dependencyRoles) *http.Request {
		return roles.documentPlanRequest(2, apitest.GraphTask("work"))
	}
	for i, row := range []struct {
		name, kind, route string
		request           func(dependencyRoles) *http.Request
	}{
		{"a create", "a create with blockers", "POST /api/v2/issues", nil},
		{"a close", "a close", "PATCH /api/v2/issues/{key}", nil},
		{"a close by a state write", "a close by a state write", "PUT /api/v2/issues/{key}/state", nil},
		{"a plan that needs an issue", "a plan that needs an issue", "PUT /api/v2/issues/{key}/plans/{id}", nil},
		{"a plan that changes no need", "a new version of a plan that needs an issue", "PUT /api/v2/issues/{key}/plans/{id}", keptNeeds},
		{"an import", "an import of a plan", "PUT /api/v2/issues/{key}/workflow/import", nil},
		{"an admission", "check_admission", "PATCH /api/v1/issues/{key}", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			kind := kindNamed(t, row.kind)
			roles := kind.seed(t, rig, fmt.Sprintf("ENDED%d", i))
			if row.request == nil {
				row.request = kind.request
			}
			request := repeated(t, row.request(roles))
			graph, events, stored := rig.graph(t), projectEvents(t, roles), storedOf(t, rig.Database, roles.project+"-%")
			before := len(logged.String())
			wantConflict(t, ends(everyAttempt, request()))
			if rig.graph(t) != graph {
				t.Error("the ended write left a change of the graph")
			}
			var runs int
			if err := rig.Database.Pool.QueryRow(t.Context(), `select last_value from ended_writes`).Scan(&runs); err != nil || runs != 3 {
				t.Errorf("PostgreSQL ended %d runs of the write (%v), want 3", runs, err)
			}
			requireStored(t, rig.Database, roles.project+"-%", stored)
			wantConflictLogged(t, logged.String()[before:], `route="`+row.route+`"`, "PostgreSQL ended it as a deadlock", "error.sqlstate=40P01")
			if answer := rig.Serve(request()); answer.Code/100 != 2 {
				t.Fatalf("the same request again answered %d %s", answer.Code, answer.Body)
			}
			written := projectEvents(t, roles)
			if written == events {
				t.Error("the same request again wrote no event")
			}
			if answer := rig.Serve(request()); answer.Code/100 != 2 || projectEvents(t, roles) != written {
				t.Errorf("the request sent once more answered %d and wrote %d events, want none", answer.Code, projectEvents(t, roles)-written)
			}
		})
	}
	t.Run("an admission whose first attempt alone is ended", func(t *testing.T) {
		kind := kindNamed(t, "check_admission")
		roles := kind.seed(t, rig, "ENDEDONCE")
		counted := func() (writes int) {
			for line := range strings.Lines(string(api.ServerDepsForTest(rig.Served).Metrics.Text("envoy_dispatch_tree_lock_trees"))) {
				_, _ = fmt.Sscanf(line, "envoy_dispatch_tree_lock_trees_count %d", &writes)
			}
			return writes
		}
		before := counted()
		apitest.WantStatus(t, "the admission", ends(1, kind.request(roles)), http.StatusOK)
		if writes := counted() - before; writes != 1 {
			t.Errorf("the series count the trees of %d writes, want 1", writes)
		}
	})
}

//nolint:paralleltest // it installs the process's default log.
func TestAStatusChangeWhoseLaterStepEndsAsADeadlockKeepsItsEarlierSteps(t *testing.T) {
	const route = "POST /api/v1/issues/{key}/status-change"
	logged := apitest.CaptureLog(t)
	apitest.ExpectConflict(t)
	rig := newDependencyRig(t)
	apitest.SeedExec(t, rig.Database, "the step that PostgreSQL ends", `create sequence closes_of_the_issue`)
	apitest.SeedExec(t, rig.Database, "the step that PostgreSQL ends", `
		create function end_first_close() returns trigger language plpgsql as $$
		begin
			if nextval('closes_of_the_issue') = 1 then
				raise exception 'deadlock detected' using errcode = 'deadlock_detected';
			end if;
			return new;
		end $$`)
	for i, sent := range []struct{ name, key string }{{"without a key", ""}, {"with a key", uuid.NewString()}} {
		t.Run(sent.name, func(t *testing.T) {
			roles := planting("issue").then(func(roles dependencyRoles) { roles.plant("child", "issue") })(t, rig, fmt.Sprintf("STEPS%d", i))
			apitest.SeedExec(t, rig.Database, "start to end steps", `alter sequence closes_of_the_issue restart`)
			apitest.SeedExec(t, rig.Database, "start to end steps", fmt.Sprintf(`create trigger end_first_close before update on issues for each row
				when (new.key = '%s' and new.status = 'done' and old.status <> 'done') execute function end_first_close()`, roles.key("issue")))
			defer apitest.SeedExec(t, rig.Database, "end no more steps", `drop trigger end_first_close on issues`)
			change := requesting(http.MethodPost, "v1", "issue", "/status-change", func(dependencyRoles) map[string]any {
				return map[string]any{"status": "done", "include_children": true}
			})
			send := func() *httptest.ResponseRecorder {
				request := change(roles)
				if sent.key != "" {
					keyed(request, sent.key)
				}
				return rig.Serve(request)
			}

			before := len(logged.String())
			answer := send()
			wantConflict(t, answer)
			refusal := apitest.DecodeBody[core.StatusChangeRefusalForTest](t, answer)
			if len(refusal.Changed) != 1 || refusal.Changed[0].Key != roles.key("child") ||
				!strings.HasPrefix(refusal.Error, "another write was in the way of this one; the changes that this answer lists stand. ") {
				t.Errorf("the refusal is %+v, want one that lists the change of %s, which stands", refusal, roles.key("child"))
			}
			requireStatusOf(t, roles, "child", "done")
			requireStatusOf(t, roles, "issue", "todo")
			requireSeries(t, rig, fmt.Sprintf(`envoy_dispatch_write_conflicts_total{route=%q} %d`, route, i+1),
				fmt.Sprintf(`envoy_dispatch_write_attempts_retried_total{route=%q} 0`, route))
			lines := logged.String()[before:]
			wantConflictLogged(t, lines, `route="`+route+`"`, "PostgreSQL ended it as a deadlock", "attempt=1", "error.sqlstate=40P01")
			if strings.Contains(lines, "API handler failed") {
				t.Errorf("the log calls the conflict a failure of the handler:\n%s", lines)
			}

			events := eventsOf(t, rig.Database, roles.key("child"))
			apitest.WantStatus(t, "the same request again", send(), http.StatusOK)
			requireStatusOf(t, roles, "issue", "done")
			if again := eventsOf(t, rig.Database, roles.key("child")); again != events {
				t.Errorf("the same request again wrote %d events of the child, want none", again-events)
			}
			for _, role := range []string{"child", "issue"} {
				if closes := apitest.CountRows(t, rig.Database, `select count(*) from events where issue_key = $1 and type = 'issue.closed'`, roles.key(role)); closes != 1 {
					t.Errorf("the %s was closed %d times, want once", role, closes)
				}
			}
		})
	}
}

type lockTake func(context.Context, pgx.Tx) error

//nolint:paralleltest // The rig turns on the process-wide writer of qualified plan needs.
func TestAGraphWriteEndedAsADeadlockBeforeItsTreesCanBeSentAgain(t *testing.T) {
	apitest.ExpectConflict(t)
	rig := newDependencyRig(t)
	inOrder := func(number string, names ...string) []string {
		rows, err := rig.Database.Pool.Query(t.Context(), `select name from unnest($1::text[]) name order by `+number, names)
		if err != nil {
			t.Fatal(err)
		}
		ordered, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return ordered
	}
	for _, row := range []struct {
		name, project string
		seed          dependencySeed
		request       func(dependencyRoles) *http.Request
		takes         func(dependencyRoles) []lockTake
	}{
		{
			name: "a status change under the owners of its plan", project: "PLANNED",
			seed: planting("issue").then(func(roles dependencyRoles) {
				roles.plant("one", "issue")
				roles.plant("two", "issue")
			}),
			request: requesting(http.MethodPost, "v1", "issue", "/status-change", func(dependencyRoles) map[string]any {
				return map[string]any{"status": "done", "unlink_children": true}
			}),
			takes: func(roles dependencyRoles) []lockTake {
				var takes []lockTake
				for _, owner := range inOrder(`hashtext('issue:' || name)`, roles.key("issue"), roles.key("one"), roles.key("two")) {
					takes = append(takes, func(ctx context.Context, tx pgx.Tx) error { return store.LockOwner(ctx, tx, store.IssueOwner(owner)) })
				}
				return takes
			},
		},
		{
			name: "a priority beside GitHub links", project: "RESERVED", seed: planting("issue"),
			request: patching("v1", "issue", map[string]any{"priority": 1, "external_links": []map[string]any{
				{"url": "https://github.com/acme/reserved/issues/1", "kind": "issue"},
				{"url": "https://github.com/acme/reserved/issues/2", "kind": "issue"},
				{"url": "https://github.com/acme/reserved/issues/3", "kind": "issue"},
			}}),
			takes: func(dependencyRoles) []lockTake {
				var takes []lockTake
				for _, link := range inOrder(`hashtextextended('external-link:' || name, 0)`, "acme/reserved#1", "acme/reserved#2", "acme/reserved#3") {
					takes = append(takes, func(ctx context.Context, tx pgx.Tx) error {
						_, err := advisorystore.TakeOf(&advisorystore.ExternalLink, advisorystore.Exclusive, advisorystore.Transaction, link).Exec(ctx, tx)
						return err
					})
				}
				return takes
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			roles := row.seed(t, rig, row.project)
			takes := row.takes(roles)
			gate, crossing := hold(t, rig.Database, takes[1]), hold(t, rig.Database, takes[2])
			request, events := repeated(t, row.request(roles)), projectEvents(t, roles)
			write := start(t, rig.Handler, request(), nil)
			write.waitsBehind(t, rig.Database, gate)
			crossed := make(chan error, 1)
			go func() { crossed <- takes[0](context.Background(), crossing.tx) }()
			testwait.Eventually(t, "the other transaction to wait for the write until its one look for a deadlock is over", func() bool {
				var waits bool
				if err := rig.Database.Pool.QueryRow(t.Context(), `select $1::int = any(pg_blocking_pids($2::int)) and exists (select from pg_locks
					where pid = $2 and not granted and waitstart < clock_timestamp() - 2 * current_setting('deadlock_timeout')::interval)`,
					write.backend.Load(), crossing.backend).Scan(&waits); err != nil {
					t.Fatal(err)
				}
				return waits
			})
			gate.release(t)
			if err := testwait.Receive(t, "the other transaction's lock", crossed); err != nil {
				t.Fatal(err)
			}
			crossing.release(t)
			apitest.WantStatus(t, "the write that PostgreSQL ended once", write.answers(t), http.StatusOK)
			written := projectEvents(t, roles)
			if written == events {
				t.Error("the write that PostgreSQL ended once wrote no event")
			}
			apitest.WantStatus(t, "the same request again", rig.Serve(request()), http.StatusOK)
			if again := projectEvents(t, roles); again != written {
				t.Errorf("the same request again wrote %d events, want none", again-written)
			}
		})
	}
}
