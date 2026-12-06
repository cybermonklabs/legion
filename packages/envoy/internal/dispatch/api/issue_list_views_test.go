package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// issueViewPage reads the envelope independently of the server's answer type, so a missing
// visible_projects member cannot be hidden by a constructor shared with the test.
type issueViewPage struct {
	page[model.IssueSummary]
	VisibleProjects []string `json:"visible_projects"`
}

func readIssueView(t *testing.T, handler http.Handler, target, login string) issueViewPage {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: %d %s", target, login, response.Code, response.Body.String())
	}
	return decodeBody[issueViewPage](t, response)
}

func viewIssue(t *testing.T, handler http.Handler, project, title, assignee string, labels ...string) string {
	t.Helper()
	issue := createdIssue(t, title, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": title, "assignee": assignee, "labels": labels, "force": true,
	}, "alice"))
	return issue.Key
}

func viewKeys(answer issueViewPage) []string {
	keys := make([]string, 0, len(answer.Items))
	for _, issue := range answer.Items {
		keys = append(keys, issue.Key)
	}
	slices.Sort(keys)
	return keys
}

func TestIssueListV2FiltersTheViews(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice", "bob", "carol")
	createTestProject(t, handler, "VIEWS")
	alice := viewIssue(t, handler, "VIEWS", "Alice's bug", "alice", "Bug", "Keep")
	bob := viewIssue(t, handler, "VIEWS", "Bob's feature", "bob", "Feature", "Keep")
	unassigned := viewIssue(t, handler, "VIEWS", "Nobody's issue", "alice")
	carol := viewIssue(t, handler, "VIEWS", "Carol's folded label", "carol", "Kelvin", "Keep")
	both := viewIssue(t, handler, "VIEWS", "Alice's two labels", "alice", "Bug", "Feature")
	cleared := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+unassigned, map[string]any{"assignee": nil}, "alice")
	if cleared.Code != http.StatusOK {
		t.Fatalf("clear assignee: %d %s", cleared.Code, cleared.Body.String())
	}

	for _, row := range []struct {
		name, query string
		want        []string
	}{
		{"me", "assignee=me", []string{alice, both}},
		{"canonical login", "assignee=+BoB+", []string{bob}},
		{"none", "assignee=none", []string{unassigned}},
		{"two assignees", "assignee=bob&assignee=carol", []string{bob, carol}},
		{"me and none", "assignee=me&assignee=none", []string{alice, both, unassigned}},
		{"one excluded label", "without_label=Bug", []string{bob, unassigned, carol}},
		{"two excluded labels", "without_label=bug&without_label=feature", []string{unassigned, carol}},
		{"folded excluded label", "without_label=kelvin", []string{alice, bob, unassigned, both}},
		{"label and exclusion", "label=keep&without_label=BUG", []string{bob, carol}},
		{"same label included and excluded", "label=bug&without_label=BUG", []string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			slices.Sort(row.want)
			for _, base := range []string{"/api/v2/issues?project=VIEWS&", "/api/v2/projects/VIEWS/issues?"} {
				answer := readIssueView(t, handler, base+row.query, "alice")
				if got := viewKeys(answer); !slices.Equal(got, row.want) || answer.Total != len(row.want) {
					t.Errorf("%s%s: keys %v total %d, want %v total %d", base, row.query, got, answer.Total, row.want, len(row.want))
				}
			}
		})
	}
	for _, base := range []string{"/api/v2/issues?", "/api/v2/projects/VIEWS/issues?"} {
		for _, query := range []string{"assignee=me", "assignee=bob&assignee=me", "assignee=+me+"} {
			refused := agentRequest(t, handler, http.MethodGet, base+query, nil, "agent-token")
			pinned := agentRequest(t, handler, http.MethodGet, base+"pinned=true", nil, "agent-token")
			code, _ := refusalOf(t, refused)
			pinnedCode, _ := refusalOf(t, pinned)
			if refused.Code != http.StatusForbidden || code != "OAUTH_SCOPE_REQUIRED" || refused.Code != pinned.Code || code != pinnedCode {
				t.Errorf("personless %s%s: %d %s, want pinned's %d %s", base, query, refused.Code, refused.Body.String(), pinned.Code, pinned.Body.String())
			}
		}
	}
	for _, base := range []string{"/api/v2/issues?", "/api/v2/projects/VIEWS/issues?"} {
		for _, query := range []string{"sort=bogus", "group=bogus"} {
			refused := dispatchRequest(t, handler, http.MethodGet, base+query, nil, "alice")
			code, _ := refusalOf(t, refused)
			if refused.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
				t.Errorf("%s%s: %d %s, want 400 INVALID_QUERY", base, query, refused.Code, refused.Body.String())
			}
		}
	}
}

func TestIssueListV2HidesProjectsTheReaderMayNotSee(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice", "bob")
	// Project keys need at least two characters; these are the plan's A, B and C.
	createTestProject(t, handler, "CC", "BB", "AA")
	want := []string{}
	for _, project := range []string{"AA", "BB", "CC"} {
		for index := range 2 {
			key := viewIssue(t, handler, project, fmt.Sprintf("%s visible issue %d", project, index), "bob")
			if project != "CC" {
				want = append(want, key)
			}
		}
	}
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, _, err := access.SetVisibility(context.Background(), tx, deps.Events, "CC", model.ProjectPrivate, model.Actor{Kind: "user", ID: "alice"}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	slices.Sort(want)
	for _, sort := range issueViewSorts {
		for _, group := range issueViewGroups {
			query := "sort=" + sort + "&group=" + group
			t.Run(query, func(t *testing.T) {
				joined := []string{}
				for offset := 0; offset <= len(want); offset++ {
					answer := readIssueView(t, handler, fmt.Sprintf("/api/v2/issues?%s&limit=1&offset=%d", query, offset), "bob")
					if answer.Total != len(want) || !slices.Equal(answer.VisibleProjects, []string{"AA", "BB"}) {
						t.Errorf("page %d: total %d visible_projects %v, want %d [AA BB]", offset, answer.Total, answer.VisibleProjects, len(want))
					}
					joined = append(joined, viewKeys(answer)...)
				}
				slices.Sort(joined)
				if !slices.Equal(joined, want) {
					t.Errorf("joined pages = %v, want %v", joined, want)
				}
				for _, filter := range []string{"project=CC", "project=CC&priority=none", "project=CC&route_status=unknown"} {
					answer := readIssueView(t, handler, "/api/v2/issues?"+query+"&"+filter, "bob")
					if len(answer.Items) != 0 || answer.Total != 0 || !slices.Equal(answer.VisibleProjects, []string{"AA", "BB"}) {
						t.Errorf("hidden project with %s = %+v, want empty and [AA BB]", filter, answer)
					}
				}
				for _, target := range []string{"/api/v2/issues?limit=1&", "/api/v2/issues?limit=1&offset=6&", "/api/v2/projects/AA/issues?limit=1&"} {
					answer := readIssueView(t, handler, target+query, "alice")
					if !slices.Equal(answer.VisibleProjects, []string{"AA", "BB", "CC"}) {
						t.Errorf("all-project reader %s visible_projects = %v, want sorted [AA BB CC], not null", target, answer.VisibleProjects)
					}
				}
			})
		}
	}
	for _, project := range []string{"CC", "MISSING"} {
		refused := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/"+project+"/issues", nil, "bob")
		code, _ := refusalOf(t, refused)
		if refused.Code != http.StatusNotFound || code != "PROJECT_NOT_FOUND" {
			t.Errorf("unreadable %s: %d %s, want 404 PROJECT_NOT_FOUND", project, refused.Code, refused.Body.String())
		}
	}
	personless := agentRequest(t, handler, http.MethodGet, "/api/v2/issues", nil, "agent-token")
	if personless.Code != http.StatusOK || !slices.Equal(decodeBody[issueViewPage](t, personless).VisibleProjects, []string{"AA", "BB"}) {
		t.Errorf("personless reader: %d %s, want public projects [AA BB]", personless.Code, personless.Body.String())
	}
}

func TestTheVisibilityTestHookMakesAProjectPrivate(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "CC", "AA")
	hidden := viewIssue(t, handler, "CC", "Private after the hook", "alice")
	viewIssue(t, handler, "AA", "Still public", "alice")
	if answer := readIssueView(t, handler, "/api/v2/issues", "bob"); answer.Total != 2 {
		t.Fatalf("before hook: %+v, want two public issues", answer)
	}
	events := func() int {
		t.Helper()
		var count int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where project_key = 'CC' and type = 'project.access_changed'`).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	before := events()
	changed := dispatchRequest(t, handler, http.MethodPost, "/api/v2/_test/projects/CC/visibility", map[string]string{"visibility": "private"}, "alice")
	if changed.Code != http.StatusOK {
		t.Fatalf("visibility hook: %d %s, want 200", changed.Code, changed.Body.String())
	}
	var visibility, change string
	if err := database.Pool.QueryRow(context.Background(), `select visibility from projects where key = 'CC'`).Scan(&visibility); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(context.Background(), `select payload->>'change' from events where project_key = 'CC' and type = 'project.access_changed' order by id desc limit 1`).Scan(&change); err != nil {
		t.Fatal(err)
	}
	if visibility != model.ProjectPrivate || events() != before+1 || change != model.AccessVisibilityChanged {
		t.Errorf("hook wrote visibility %s, events %d (before %d), change %s", visibility, events(), before, change)
	}
	answer := readIssueView(t, handler, "/api/v2/issues", "bob")
	if slices.Contains(viewKeys(answer), hidden) || answer.Total != 1 || !slices.Equal(answer.VisibleProjects, []string{"AA"}) {
		t.Errorf("after hook: %+v, want only AA", answer)
	}
	invalid := dispatchRequest(t, handler, http.MethodPost, "/api/v2/_test/projects/CC/visibility", map[string]string{"visibility": "secret"}, "alice")
	if invalid.Code != http.StatusBadRequest || events() != before+1 {
		t.Errorf("invalid visibility: %d %s; events %d, want 400 and no write", invalid.Code, invalid.Body.String(), events())
	}
	public := dispatchRequest(t, handler, http.MethodPost, "/api/v2/_test/projects/CC/visibility", map[string]string{"visibility": "public"}, "alice")
	if public.Code != http.StatusOK || readIssueView(t, handler, "/api/v2/issues", "bob").Total != 2 {
		t.Errorf("restore public: %d %s", public.Code, public.Body.String())
	}
	without, _, _ := newTestServer(t, testServerOptions{})
	createTestProject(t, without, "CC")
	missing := dispatchRequest(t, without, http.MethodPost, "/api/v2/_test/projects/CC/visibility", map[string]string{"visibility": "private"}, "alice")
	if missing.Code != http.StatusNotFound {
		t.Errorf("hook off: %d %s, want 404", missing.Code, missing.Body.String())
	}
}

func TestServerTimingIsSetOnlyWithTestHooks(t *testing.T) {
	t.Parallel()
	const delay = 150 * time.Millisecond
	for _, enabled := range []bool{true, false} {
		handler, _, _, served := newRegisteredTestServer(t, testServerOptions{testHooks: enabled})
		createTestProject(t, handler, "TIMED")
		// The existing per-server route-handler seam plants the delay inside the measured
		// interval without a process-wide mutable hook.
		mux := http.NewServeMux()
		for _, route := range served.routes() {
			if route.Method != http.MethodGet || (route.Pattern != "/api/v2/issues" && route.Pattern != "/api/v2/projects/{key}/issues") {
				continue
			}
			original := route.Handler
			route.Handler = func(w http.ResponseWriter, r *http.Request) {
				time.Sleep(delay)
				original(w, r)
			}
			mux.HandleFunc(route.Method+" "+route.Pattern, served.routeHandler(route))
		}
		for _, target := range []string{"/api/v2/issues", "/api/v2/projects/TIMED/issues", "/api/v2/issues?updated_from=2030-01-01T00:00:00Z&updated_to=2020-01-01T00:00:00Z", "/api/v2/projects/MISSING/issues"} {
			response := dispatchRequest(t, mux, http.MethodGet, target, nil, "alice")
			assertIssueServerTiming(t, response, enabled, delay)
			if response.Code == http.StatusOK {
				request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
				request.Header.Set("If-None-Match", response.Header().Get("ETag"))
				cached := httptest.NewRecorder()
				mux.ServeHTTP(cached, request)
				if cached.Code != http.StatusNotModified || cached.Body.Len() != 0 {
					t.Errorf("conditional read %s: %d %s, want empty 304", target, cached.Code, cached.Body.String())
				}
				assertIssueServerTiming(t, cached, enabled, delay)
			}
		}
		// Decoder and authority refusals must carry the header too, even though neither
		// reaches the delayed handler.
		assertIssueServerTiming(t, dispatchRequest(t, mux, http.MethodGet, "/api/v2/issues?unknown=true", nil, "alice"), enabled, 0)
		assertIssueServerTiming(t, agentRequest(t, mux, http.MethodGet, "/api/v2/issues?pinned=true", nil, "agent-token"), enabled, 0)
	}
}

func assertIssueServerTiming(t *testing.T, response *httptest.ResponseRecorder, enabled bool, delay time.Duration) {
	t.Helper()
	values := response.Result().Header.Values("Server-Timing")
	if !enabled {
		if len(values) != 0 {
			t.Errorf("hooks off: Server-Timing %v, want no header", values)
		}
		return
	}
	if len(values) != 1 || !strings.HasPrefix(values[0], "app;dur=") {
		t.Errorf("hooks on: Server-Timing %v, want one app;dur=<ms>", values)
		return
	}
	milliseconds, err := strconv.ParseFloat(strings.TrimPrefix(values[0], "app;dur="), 64)
	if err != nil || milliseconds < float64(delay)/float64(time.Millisecond) {
		t.Errorf("Server-Timing %q = %v ms (%v), want at least %s", values[0], milliseconds, err, delay)
	}
}

var issueViewSorts = []string{"status", "-status", "rank", "-rank", "priority", "-priority", "updated", "-updated", "created", "-created"}
var issueViewGroups = []string{"none", "project", "status", "priority"}

// viewOrderRow is the fixture's independent order oracle, not decoded listing output.
type viewOrderRow struct {
	key, project, status, rank string
	created, updated           time.Time
	priority                   int // 4 means no resolved priority, after P0 through P3.
}

func compareViewRows(a, b viewOrderRow, sort, group string) int {
	status := func(value string) int { return slices.Index(model.IssueStatuses, value) }
	switch group {
	case "project":
		if order := cmp.Compare(a.project, b.project); order != 0 {
			return order
		}
	case "status":
		if order := cmp.Compare(status(a.status), status(b.status)); order != 0 {
			return order
		}
	case "priority":
		if order := cmp.Compare(a.priority, b.priority); order != 0 {
			return order
		}
	}
	field := strings.TrimPrefix(sort, "-")
	order := 0
	switch field {
	case "status":
		order = cmp.Compare(status(a.status), status(b.status))
	case "priority":
		order = cmp.Compare(a.priority, b.priority)
	case "updated":
		order = a.updated.Compare(b.updated)
	case "created":
		order = a.created.Compare(b.created)
	}
	if order == 0 && (field == "rank" || field == "status" || field == "priority") {
		order = cmp.Compare(a.rank, b.rank)
		if order == 0 {
			order = a.created.Compare(b.created)
		}
	}
	if order == 0 {
		order = cmp.Compare(a.key, b.key)
	}
	if strings.HasPrefix(sort, "-") {
		return -order
	}
	return order
}

func TestIssueListV2SortsAndGroupsJoinOverPages(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice", "bob")
	createTestProject(t, handler, "AA", "BB", "CC")
	ctx := context.Background()
	start := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	fixture := make([]viewOrderRow, 0, 42)
	parents := map[string]string{}
	filteredKeys := map[string]bool{}
	for index := range 42 {
		project := []string{"AA", "BB", "CC"}[index%3]
		assignee := []string{"alice", "bob"}[index%2]
		labels := []string{"Keep"}
		if index%5 == 0 {
			labels = append(labels, "Drop")
		}
		key := viewIssue(t, handler, project, fmt.Sprintf("Order collision %d", index), assignee, labels...)
		if index%2 == 0 {
			if _, err := database.Pool.Exec(ctx, `insert into user_issue_state (login, issue_key, pinned) values ('alice', $1, true)`, key); err != nil {
				t.Fatal(err)
			}
			filteredKeys[key] = index%5 != 0
		}
		// Each project's first issue has P0. Every fifth later issue inherits it,
		// while other rows include every own priority and no priority.
		var own *int
		var parent *string
		resolved := index % 5
		if index < 3 {
			resolved = 0
			parents[project] = key
		} else if index%5 == 0 {
			parentKey := parents[project]
			parent, resolved = &parentKey, 0
		}
		if parent == nil && resolved < 4 {
			value := resolved
			own = &value
		}
		row := viewOrderRow{
			key: key, project: project, status: model.IssueStatuses[index%len(model.IssueStatuses)],
			rank:    []string{"A", "Z", "a", "z"}[(index/3)%4],
			created: start.Add(time.Duration(index%3) * time.Second),
			updated: start.Add(time.Duration(index%4) * time.Minute), priority: resolved,
		}
		if _, err := database.Pool.Exec(ctx, `update issues set status = $2, rank = $3,
			created_at = $4, updated_at = $5, priority = $6, parent_key = $7,
			closed_at = case when $2 = 'done' then $5::timestamptz else null end where key = $1`,
			key, row.status, row.rank, row.created, row.updated, own, parent); err != nil {
			t.Fatal(err)
		}
		fixture = append(fixture, row)
	}
	for _, source := range []issueListingSource{listingWalk, listingStored, listingResolved} {
		t.Run(fmt.Sprintf("source-%d", source), func(t *testing.T) {
			if _, err := database.Pool.Exec(ctx, `update priority_members_fill set done = $1`, source != listingWalk); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update issue_resolved_fill set done = $1`, source == listingResolved); err != nil {
				t.Fatal(err)
			}
			handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: database, identity: headerIdentity(database)})
			if got := served.listingSource(ctx, true); got != source {
				t.Fatalf("listing source %d, want %d", got, source)
			}
			for _, sort := range issueViewSorts {
				for _, group := range issueViewGroups {
					t.Run(sort+"/"+group, func(t *testing.T) {
						ordered := slices.Clone(fixture)
						slices.SortFunc(ordered, func(a, b viewOrderRow) int { return compareViewRows(a, b, sort, group) })
						for _, route := range []struct {
							path, project string
							filtered      bool
						}{
							{"/api/v2/issues?", "", false}, {"/api/v2/projects/AA/issues?", "AA", false},
							{"/api/v2/issues?pinned=true&assignee=me&label=keep&without_label=drop&", "", true},
							{"/api/v2/projects/AA/issues?pinned=true&assignee=me&label=keep&without_label=drop&", "AA", true},
						} {
							want := []string{}
							for _, row := range ordered {
								if (route.project == "" || route.project == row.project) && (!route.filtered || filteredKeys[row.key]) {
									want = append(want, row.key)
								}
							}
							joined := []string{}
							seen := map[string]bool{}
							for offset := 0; offset <= len(want); offset += 7 {
								answer := readIssueView(t, handler, fmt.Sprintf("%sadvances=none&sort=%s&group=%s&limit=7&offset=%d", route.path, sort, group, offset), "alice")
								if answer.Total != len(want) {
									t.Fatalf("%s total %d, want %d", route.path, answer.Total, len(want))
								}
								for _, issue := range answer.Items {
									if seen[issue.Key] {
										t.Errorf("duplicate issue %s", issue.Key)
									}
									seen[issue.Key] = true
									joined = append(joined, issue.Key)
								}
							}
							if !slices.Equal(joined, want) {
								t.Errorf("%s joined %v, want %v", route.path, joined, want)
							}
						}
					})
				}
			}
		})
	}
}

func TestIssueListV2WalksAnIndexForCreation(t *testing.T) {
	t.Parallel()
	trace := &speedTrace{}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	createTestProject(t, handler, "CREATION")
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank, created_at)
		select 'CREATION-' || n, 'CREATION', n, 'Creation issue ' || n,
		       '{"kind":"user","id":"alice"}', 'U',
		       '2026-01-01'::timestamptz + (n / 3) * interval '1 second'
		from generate_series(1, 30000) n`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(context.Background(), `analyze issues; analyze issue_resolved`); err != nil {
		t.Fatal(err)
	}
	trace.take()
	request := newDispatchRequest(t, http.MethodGet, "/api/v2/issues?sort=-created&limit=7&offset=5000", nil, "alice")
	request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("creation page: %d %s", response.Code, response.Body.String())
	}
	sent, _ := trace.take()
	listings := slices.DeleteFunc(sent, func(statement speedStatement) bool { return !strings.Contains(statement.sql, "listed.in_page") })
	if len(listings) != 1 {
		t.Fatalf("creation page sent %d listing statements, want one", len(listings))
	}
	_, text := analyzePlan(t, database, listings[0].sql, listings[0].arguments...)
	var plans []struct {
		Plan creationPlanNode `json:"Plan"`
	}
	if err := json.Unmarshal([]byte(text), &plans); err != nil || len(plans) != 1 {
		t.Fatalf("decode the creation plan (%v):\n%s", err, text)
	}
	requireCreationPageWalk(t, plans[0].Plan)
	if t.Failed() {
		t.Logf("the creation plan:\n%s", text)
	}
}

// creationPlanNode is what TestIssueListV2WalksAnIndexForCreation reads of one node of an
// `EXPLAIN (ANALYZE, FORMAT JSON)` plan: the index it reads, the `with` term it scans or whose
// subplan it begins, its sort keys, and a one-time filter that proves its input empty.
type creationPlanNode struct {
	NodeType      string             `json:"Node Type"`
	SubplanName   string             `json:"Subplan Name"`
	IndexName     string             `json:"Index Name"`
	CTEName       string             `json:"CTE Name"`
	OneTimeFilter string             `json:"One-Time Filter"`
	SortKey       []string           `json:"Sort Key"`
	Plans         []creationPlanNode `json:"Plans"`
}

// term is the `with` term whose subplan node begins, if it begins one.
func (node creationPlanNode) term() (string, bool) {
	return strings.CutPrefix(node.SubplanName, "CTE ")
}

// within visits node and every node below it, stopping at the subplan of another term, whose
// nodes are that term's own.
func (node creationPlanNode) within(visit func(creationPlanNode)) {
	visit(node)
	for _, child := range node.Plans {
		if _, begins := child.term(); !begins {
			child.within(visit)
		}
	}
}

// reads reports whether node, or a node within it, scans one of the terms in terms.
func (node creationPlanNode) reads(terms map[string]bool) bool {
	found := false
	node.within(func(below creationPlanNode) { found = found || terms[below.CTEName] })
	return found
}

// provablyEmpty reports whether the planner proved that node answers no row: every input below it
// ends at a Result whose one-time filter is false, as for a term a request gates off.
func (node creationPlanNode) provablyEmpty() bool {
	if node.NodeType == "Result" && node.OneTimeFilter == "false" {
		return true
	}
	if len(node.Plans) == 0 {
		return false
	}
	for _, child := range node.Plans {
		if !child.provablyEmpty() {
			return false
		}
	}
	return true
}

// requireCreationPageWalk holds the plan of a creation page to dispatch://INFRA-8202/comment/74e209c1-2fb3-4674-a4d1-1c598b704aba:
// page selection, the `page` term and every term it reads, reads issues_created_order and holds no
// Sort. A Sort after page selection is allowed only where its input comes from the selected page:
// it reads the page or a term that does (the page's rows or rows attached to them), or the planner
// proved its input empty. No count bounds the rows attached.
func requireCreationPageWalk(t *testing.T, root creationPlanNode) {
	t.Helper()
	terms := map[string]creationPlanNode{}
	var collect func(creationPlanNode)
	collect = func(node creationPlanNode) {
		if name, begins := node.term(); begins {
			terms[name] = node
		}
		for _, child := range node.Plans {
			collect(child)
		}
	}
	collect(root)
	if _, ok := terms["page"]; !ok {
		t.Fatal("the creation plan computes no page term")
	}
	selection := map[string]bool{"page": true}
	queue := []string{"page"}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		terms[name].within(func(node creationPlanNode) {
			if _, known := terms[node.CTEName]; known && !selection[node.CTEName] {
				selection[node.CTEName] = true
				queue = append(queue, node.CTEName)
			}
		})
	}
	fromPage := map[string]bool{"page": true}
	for grew := true; grew; {
		grew = false
		for name, node := range terms {
			if !fromPage[name] && node.reads(fromPage) {
				fromPage[name], grew = true, true
			}
		}
	}
	index := false
	for name := range selection {
		terms[name].within(func(node creationPlanNode) {
			index = index || node.IndexName == "issues_created_order"
		})
	}
	if !index {
		t.Errorf("page selection (terms %v) does not read issues_created_order", slices.Sorted(maps.Keys(selection)))
	}
	var check func(node creationPlanNode, term string)
	check = func(node creationPlanNode, term string) {
		if name, begins := node.term(); begins {
			term = name
		}
		if strings.HasSuffix(node.NodeType, "Sort") {
			switch {
			case selection[term]:
				t.Errorf("page selection sorts by %v in term %s, want the order of issues_created_order", node.SortKey, term)
			case !node.reads(fromPage) && !node.provablyEmpty():
				t.Errorf("a sort by %v in term %q reads neither the selected page nor rows attached to it (terms from the page: %v)",
					node.SortKey, term, slices.Sorted(maps.Keys(fromPage)))
			}
		}
		for _, child := range node.Plans {
			check(child, term)
		}
	}
	check(root, "")
}
