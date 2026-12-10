package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestConcurrentCreatesInOneProjectTakeDenseUniqueNumbers(t *testing.T) {
	t.Parallel()
	const project = "STORM"
	issuePath := "/api/v1/issues"
	newStorm := func(t *testing.T) (http.Handler, *store.Store) {
		t.Helper()
		handler, database, _ := newTestServer(t, testServerOptions{settle: time.Hour})
		createAdviceProject(t, handler, project)
		return handler, database
	}
	serve := func(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	file := func(t *testing.T, handler http.Handler, project, title string) string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, issuePath, map[string]any{
			"project": project, "title": title, "force": true,
		}, "alice")
		if response.Code != http.StatusCreated {
			t.Fatalf("create %s: status=%d body=%s", title, response.Code, response.Body)
		}
		return decodeBody[model.Issue](t, response).Key
	}
	t.Run("64 creates from 16 workers", func(t *testing.T) {
		handler, database := newStorm(t)
		// Put the parent and blocker outside STORM, so neither consumes a number in it.
		createAdviceProject(t, handler, "SUPPORT")
		parent := file(t, handler, "SUPPORT", "Existing parent")
		blocker := file(t, handler, "SUPPORT", "Existing blocker")
		const count, workers = 64, 16
		requests := make([]*http.Request, count)
		for i := range requests {
			body := map[string]any{"project": project, "title": fmt.Sprintf("Storm issue %d", i), "spec": "A storm spec.", "force": true}
			if i%2 == 0 {
				body["parent"] = parent
			}
			if i%4 == 0 {
				body["blocked_by"] = []string{blocker}
			}
			requests[i] = newDispatchRequest(t, http.MethodPost, issuePath, body, "alice").WithContext(t.Context())
		}
		start := make(chan struct{})
		answers := make(chan *httptest.ResponseRecorder, count)
		for worker := range workers {
			go func() {
				<-start
				for i := worker; i < count; i += workers {
					answers <- serve(handler, requests[i])
				}
			}()
		}
		close(start)
		numbers := make([]bool, count+1)
		for range count {
			answer := testwait.Receive(t, "a storm create to answer", answers)
			if answer.Code != http.StatusCreated {
				t.Errorf("create: status=%d body=%s", answer.Code, answer.Body)
				continue
			}
			issue := decodeBody[model.Issue](t, answer)
			if n := issue.Number; n < 1 || n > count || numbers[n] || issue.Key != fmt.Sprintf("%s-%d", project, n) {
				t.Errorf("issue key=%q number=%d, want a new number from 1 through %d", issue.Key, n, count)
			} else {
				numbers[n] = true
			}
		}
		rows, err := database.Pool.Query(t.Context(), `
			select i.number, i.parent_key,
			       array(select l.target_key from issue_links l where l.issue_key = i.key and l.kind = 'blocked_by'),
			       (select count(*) from artifacts a where a.issue_key = i.key and a.slug = 'spec' and a.kind = 'doc' and a.is_primary),
			       (select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id where a.issue_key = i.key),
			       (select count(*) from events e where e.issue_key = i.key and e.type = 'issue.created')
			from issues i where i.project_key = $1 order by i.number
		`, project)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var seen, children, blocked int
		for rows.Next() {
			seen++
			var number, specs, versions, events int
			var blockers []string
			var under *string
			if err := rows.Scan(&number, &under, &blockers, &specs, &versions, &events); err != nil {
				t.Fatal(err)
			}
			if number != seen || specs != 1 || versions != 1 || events != 1 {
				t.Errorf("stored row %d: number=%d specs=%d versions=%d issue.created=%d; want number %d and one of each", seen, number, specs, versions, events, seen)
			}
			if under != nil {
				children++
				if *under != parent {
					t.Errorf("issue %d has parent %s, want %s", number, *under, parent)
				}
			}
			if len(blockers) > 0 {
				blocked++
				if len(blockers) != 1 || blockers[0] != blocker {
					t.Errorf("issue %d has blockers %v, want only %s", number, blockers, blocker)
				}
			}
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		if seen != count || children != count/2 || blocked != count/4 {
			t.Fatalf("stored issues=%d children=%d blocked=%d, want %d, %d, %d", seen, children, blocked, count, count/2, count/4)
		}
		assertStormWaitGraphAcyclic(t, database)
	})

	t.Run("only one side of a wait cycle commits", func(t *testing.T) {
		handler, database := newStorm(t)
		parent := file(t, handler, project, "Existing parent")
		blocker := file(t, handler, project, "Existing blocker")
		create := newDispatchRequest(t, http.MethodPost, issuePath, map[string]any{
			"project": project, "title": "New child", "parent": parent, "blocked_by": []string{blocker}, "force": true,
		}, "alice").WithContext(t.Context())
		patch := newDispatchRequest(t, http.MethodPatch, issuePath+"/"+blocker, map[string]any{
			"blocked_by": []string{parent},
		}, "alice").WithContext(t.Context())
		holder := holdCreateStormTx(t, database)
		if err := lockProjectIssueDependencies(t.Context(), holder, project); err != nil {
			t.Fatal(err)
		}
		created, patched := make(chan *httptest.ResponseRecorder, 1), make(chan *httptest.ResponseRecorder, 1)
		go func() { created <- serve(handler, create) }()
		go func() { patched <- serve(handler, patch) }()
		storetest.WaitForLockWaiters(t, holder, 2)
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		child := testwait.Receive(t, "create to answer the wait cycle race", created)
		blocked := testwait.Receive(t, "PATCH to answer the wait cycle race", patched)
		var refused *httptest.ResponseRecorder
		switch {
		case child.Code == http.StatusCreated && blocked.Code == http.StatusConflict:
			refused = blocked
		case child.Code == http.StatusConflict && blocked.Code == http.StatusOK:
			refused = child
		default:
			t.Fatalf("create: %d %s; PATCH: %d %s; want one success and one conflict", child.Code, child.Body, blocked.Code, blocked.Body)
		}
		if code, _ := refusalOf(t, refused); code != "DEPENDENCY_CYCLE" {
			t.Fatalf("wait cycle refusal: %s", refused.Body)
		}
		assertStormWaitGraphAcyclic(t, database)
	})

	t.Run("external import rollback leaves no gap", func(t *testing.T) {
		handler, database := newStorm(t)
		holder := holdCreateStormTx(t, database)
		if err := store.LockOwner(t.Context(), holder, store.ProjectOwner(project)); err != nil {
			t.Fatal(err)
		}
		answers := make(chan *httptest.ResponseRecorder, 2)
		for range 2 {
			request := newDispatchRequest(t, http.MethodPost, issuePath, map[string]string{
				"project": project, "external": "owner/repo#777",
			}, "alice").WithContext(t.Context())
			go func() { answers <- serve(handler, request) }()
		}
		// Both passed the existing-external-issue read. The second must try the write and roll back.
		storetest.WaitForLockWaiters(t, holder, 2)
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		statuses := map[int]int{}
		for range 2 {
			answer := testwait.Receive(t, "external import to answer", answers)
			statuses[answer.Code]++
			if issue := decodeBody[model.Issue](t, answer); issue.Key != project+"-1" || issue.Number != 1 {
				t.Fatalf("import: status=%d body=%s, want %s-1", answer.Code, answer.Body, project)
			}
		}
		if statuses[http.StatusCreated] != 1 || statuses[http.StatusOK] != 1 {
			t.Fatalf("import statuses = %v, want one 201 and one 200", statuses)
		}
		next := file(t, handler, project, "After rolled-back import")
		if next != project+"-2" {
			t.Fatalf("next issue = %s, want %s-2", next, project)
		}
	})
}

func holdCreateStormTx(t *testing.T, database *store.Store) pgx.Tx {
	t.Helper()
	holder, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	return holder
}

// An issue's finish waits for its start and its children's finish; its start waits for its
// parent's start and its blockers' finish. A recursive walk finds a cycle in those stored edges.
func assertStormWaitGraphAcyclic(t *testing.T, database *store.Store) {
	t.Helper()
	var cyclic bool
	if err := database.Pool.QueryRow(t.Context(), `
		with recursive edges(tail, head) as (
			select key || ':finish', key || ':start' from issues
			union all select key || ':start', parent_key || ':start' from issues where parent_key is not null
			union all select parent_key || ':finish', key || ':finish' from issues where parent_key is not null
			union all select issue_key || ':start', target_key || ':finish' from issue_links where kind = 'blocked_by'
		), reach(tail, head) as (
			select tail, head from edges
			union select r.tail, e.head from reach r join edges e on e.tail = r.head
		)
		select exists(select from reach where tail = head)
	`).Scan(&cyclic); err != nil {
		t.Fatal(err)
	}
	if cyclic {
		t.Fatal("the stored parent and blocked_by edges form a wait cycle")
	}
}
