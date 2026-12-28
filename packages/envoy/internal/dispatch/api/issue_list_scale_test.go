//go:build issuescale

package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func signedRoleReader(t *testing.T, db *store.Store) cookieRequest {
	t.Helper()
	ctx := t.Context()
	sessions := peoplestore.NewPgSessionStore(db.Pool)
	login := identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions}
	broker := events.NewBroker()
	service := docs.New(docs.Deps{Store: db, Events: broker, Identity: login, Settle: time.Hour})
	testcleanup.Add(t, func() { _ = service.Shutdown(ctx) })
	requests := storetest.Request(t, db)
	deps, err := NewDeps(DepsInput{
		Store: requests, System: db, Identity: login, AgentTokens: sharedAgentTokens(t, "agent-token"),
		Docs: service, Events: broker,
	})
	if err != nil {
		t.Fatal(err)
	}
	handler := http.NewServeMux()
	testcleanup.Add(t, Register(handler, ctx, deps).Wait)
	gen, err := sessions.EnsureSession(ctx, "alice@d.example")
	if err != nil {
		t.Fatal(err)
	}
	seedPeople(t, db, "alice@d.example")
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie("alice@d.example", gen, testSigningKey, true))
	if err != nil {
		t.Fatal(err)
	}
	return func(method, target string, body any) *httptest.ResponseRecorder {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		if body == nil {
			raw = nil
		}
		req := httptest.NewRequest(method, target, bytes.NewReader(raw))
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		req.AddCookie(cookie)
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		return res
	}
}

// This is intentionally issue-only, not dispatch-seed's document and event
// corpus. Run in the disposable PostgreSQL job with -tags issuescale. Never
// connect the test to a supplied database: storetest clones the migrated DB.
func TestIssueListScale(t *testing.T) {
	if os.Getenv("DISPATCH_SCALE_DSN") == "" {
		t.Skip("requires the isolated scale job")
	}
	handler, db, _ := newTestServer(t, testServerOptions{})
	seedPeople(t, db, "alice")
	ctx := t.Context()
	const size = 221230
	projects := make([]string, 24)
	for i := range projects {
		projects[i] = fmt.Sprintf("QA%02d", i)
	}
	createTestProject(t, handler, projects...)
	// Two normally inserted rows exercise both direct and inherited priority.
	// The transaction below is the disposable rank_across_projects_scale_test
	// setup, not part of the measured reads or any request write.
	insert := `insert into issues
			(key,project_key,number,title,created_by,status,priority,rank,parent_key,created_at,updated_at)
			select p || '-' || n, p, n, 'Task ' || g, '{"kind":"user","id":"alice"}',
			case when g%3=0 then 'todo' else 'triage' end,
			case when g%7<>0 then g%4 end, lpad(((g*7919)%1000003)::text,7,'0'),
			case when g between 2 and 5051 then 'QA00-1' end,
			timestamptz '2026-01-01'+g*interval '1 second',
			timestamptz '2026-01-01'+((g*733)%1000003)*interval '1 second'
			from generate_series($1::integer,$2::integer) g
			cross join lateral (select ($3::text[])[1+(g-1)%24] as p, (g-1)/24+1 as n) k`
	if _, err := db.Pool.Exec(ctx, insert, 1, 7, projects); err != nil {
		t.Fatal(err)
	}
	check := func(n int) {
		t.Helper()
		var normal bool
		var matched int
		err := db.Pool.QueryRow(ctx, `select current_setting('session_replication_role')='origin',
			count(*) from issues i join issue_resolved r on r.issue_key=i.key
			where (r.rank,r.updated_at,r.created_at,r.status,r.project_key) =
				(i.rank,i.updated_at,i.created_at,i.status,i.project_key)
			and r.priority is not distinct from coalesce(i.priority,case when i.parent_key is not null then 1 end)
			and r.repo is null and not r.repo_too_deep`).Scan(&normal, &matched)
		if err != nil || !normal || matched != n {
			t.Fatalf("normal triggers %t, projection %d/%d: %v", normal, matched, n, err)
		}
		t.Logf("origin triggers active; %d/%d projection matches", matched, n)
	}
	check(7)
	tx, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		`select set_config('statement_timeout','0',true)`,
		`set local session_replication_role = replica`,
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(ctx, insert, 8, size, projects); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into issue_resolved (issue_key,repo_too_deep,priority,priority_source,
		rank,created_at,updated_at,project_key,status)
		select key,false,coalesce(priority,case when parent_key is not null then 1 end),
		case when priority is not null then key else parent_key end,
		rank,created_at,updated_at,project_key,status from issues
		on conflict(issue_key) do nothing`); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	check(size)
	var count, projectCount, children int
	if err := db.Pool.QueryRow(ctx, `select count(*),count(distinct project_key),count(*) filter(where parent_key='QA00-1') from issues`).Scan(&count, &projectCount, &children); err != nil || count != size || projectCount != 24 || children != 5050 {
		t.Fatalf("seed %d issues %d projects %d children: %v", count, projectCount, children, err)
	}
	t.Logf("loaded %d issues %d projects %d children", count, projectCount, children)
	if _, err := db.FillIssueOrder(ctx); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"issues", "issue_resolved"} {
		if err := testdb.ExecSetupMaintenance(ctx, db.Pool, "analyze "+table); err != nil {
			t.Fatal(err)
		}
	}
	request := signedRoleReader(t, db)
	for _, priority := range []int{2, 1} {
		reply := request(http.MethodPatch, "/api/v1/issues/QA00-1", map[string]any{"priority": priority})
		if reply.Code != 200 {
			t.Fatalf("request role update: %d %.300s", reply.Code, reply.Body.String())
		}
		var inherited int
		if err := db.Pool.QueryRow(ctx, `select priority from issue_resolved where issue_key='QA06-1'`).Scan(&inherited); err != nil || inherited != priority {
			t.Fatalf("inherited priority %d != %d: %v", inherited, priority, err)
		}
	}
	check(size)
	read := func(path string, expected int) (int, string) {
		t.Helper()
		r := request(http.MethodGet, path, nil)
		var body struct {
			Items []struct {
				Key string `json:"key"`
			} `json:"items"`
			Total int     `json:"total"`
			Next  *string `json:"next_cursor"`
		}
		if r.Code != 200 || json.Unmarshal(r.Body.Bytes(), &body) != nil || body.Total != expected || len(body.Items) == 0 {
			t.Fatalf("%s status %d count %d rows %d: %.400s", path, r.Code, body.Total, len(body.Items), r.Body.String())
		}
		next := ""
		if body.Next != nil {
			next = url.QueryEscape(*body.Next)
		}
		return len(body.Items), next
	}
	for _, scope := range []struct {
		query string
		count int
	}{{"", size}, {"&roots=true", size - children}, {"&ancestor=QA00-1", children}} {
		for _, group := range []string{"none", "project", "status", "priority"} {
			for _, sort := range []string{"rank", "priority", "-created", "-updated"} {
				query := "/api/v2/issues?open=true&sort=" + sort + "&group=" + group + scope.query
				for _, index := range []int{0, scope.count/100 - 1, scope.count / 100} {
					if index*100 >= scope.count {
						continue
					}
					path := query + "&limit=100"
					if index > 0 {
						_, cursor := read(query+"&limit=1&offset="+strconv.Itoa(index*100-1), scope.count)
						if cursor == "" {
							t.Fatalf("missing cursor for %s at %d", query, index)
						}
						path += "&cursor=" + cursor
					}
					var times [50]time.Duration
					for i := range times {
						before := time.Now()
						rows, next := read(path, scope.count)
						times[i] = time.Since(before)
						if rows != min(100, scope.count-index*100) || (next != "") != (index*100+rows < scope.count) {
							t.Fatalf("page %d of %s returned %d with next=%t", index, query, rows, next != "")
						}
					}
					slices.Sort(times[:])
					t.Logf("%s page %d samples=50 p95=%v", query, index, times[47])
					if times[47] > 300*time.Millisecond {
						t.Errorf("%s page %d: p95 %v exceeds 300ms", query, index, times[47])
					}
				}
			}
		}
	}
}
