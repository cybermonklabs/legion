package api

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// issueViewPage reads the envelope independently of the server's answer type, so a missing
// visible_projects member cannot be hidden by a constructor shared with the test.
type issueViewPage struct {
	page[issueListItemV2]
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
	return createdIssue(t, title, createIssueUnder(t, handler, project, title, "", map[string]any{"assignee": assignee, "labels": labels})).Key
}

func viewKeys(answer issueViewPage) []string {
	keys := itemKeys(answer.Items)
	slices.Sort(keys)
	return keys
}

// itemKeys is the keys of /api/v2 list items, in the order given.
func itemKeys(items []issueListItemV2) []string {
	keys := make([]string, len(items))
	for index, item := range items {
		keys[index] = item.Key
	}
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
				cached := readHierarchyFeed(t, mux, target, "alice", response.Header().Get("ETag"))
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

// issueViewIndexedOrders are the four grouped orders whose page of every project reads an index
// held in its order (groupedIssueListsV2), each with that index.
var issueViewIndexedOrders = []struct{ sort, group, index string }{
	{"rank", "project", "issues_group_project_rank_order"},
	{"-created", "project", "issues_group_project_created_order"},
	{"rank", "status", "issues_group_status_rank_order"},
	{"-created", "status", "issues_group_status_created_order"},
}

// issueViewLastEventOrders are the newest-update orders whose page walks issue_last_event
// (updatedIssueListsV2, groupedIssueListsV2's group=project).
var issueViewLastEventOrders = []struct{ sort, group string }{{"-updated", "none"}, {"-updated", "project"}}

// issueViewResolvedOrders are the orders whose page of every project walks issue_resolved's
// copies once their fill is done (issueResolvedOrders), each with its index;
// TestTheResolvedOrdersAreIssueResolvedOrders holds the two lists to each other.
var issueViewResolvedOrders = []struct{ sort, group, index string }{
	{"priority", "none", "issue_resolved_priority_order"},
	{"-priority", "none", "issue_resolved_priority_order"},
	{"priority", "priority", "issue_resolved_priority_order"},
	{"rank", "priority", "issue_resolved_priority_order"},
	{"priority", "project", "issue_resolved_project_priority_order"},
	{"priority", "status", "issue_resolved_status_priority_order"},
	{"-created", "priority", "issue_resolved_priority_created_order"},
	{"-updated", "status", "issue_resolved_status_last_event_order"},
	{"-updated", "priority", "issue_resolved_priority_last_event_order"},
}

// viewOrderRow is the fixture's independent order oracle, not decoded listing output. lastEvent
// is the largest id of the issue's events, read from events.
type viewOrderRow struct {
	key, project, status, rank string
	created, updated           time.Time
	lastEvent                  int64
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
		order = cmp.Compare(a.lastEvent, b.lastEvent)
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
	// The newest event of each issue, read straight from events, orders sort=updated.
	for index := range fixture {
		if err := database.Pool.QueryRow(ctx, `select max(id) from events where issue_key = $1`, fixture[index].key).Scan(&fixture[index].lastEvent); err != nil {
			t.Fatal(err)
		}
	}
	// joinsOverPages reads each route's pages of sort and group from handler, seven issues a page,
	// and holds them joined to the fixture's issues of that route in the order compareViewRows
	// computes, and each page's total to their count. GET /api/v2/issues's pages are read a second
	// time by position, each page after the last row of the page before (issueRowPosition), until a
	// page holds fewer than seven (the empty page after the last row, where the list fills its last
	// page), and held to the same order, each at offset 0 with the whole list's total.
	joinsOverPages := func(t *testing.T, handler http.Handler, sort, group string) {
		t.Helper()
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
			if route.project != "" {
				continue
			}
			joined, seen = []string{}, map[string]bool{}
			after := ""
			for range len(want)/7 + 2 {
				target := fmt.Sprintf("%sadvances=none&sort=%s&group=%s&limit=7", route.path, sort, group)
				if after != "" {
					target += "&after=" + url.QueryEscape(after)
				}
				answer := readIssueView(t, handler, target, "alice")
				if answer.Total != len(want) || answer.Offset != 0 {
					t.Fatalf("GET %s: total %d at offset %d, want %d at 0", target, answer.Total, answer.Offset, len(want))
				}
				for _, issue := range answer.Items {
					if seen[issue.Key] {
						t.Errorf("GET %s: duplicate issue %s", target, issue.Key)
					}
					seen[issue.Key] = true
					joined = append(joined, issue.Key)
				}
				if len(answer.Items) < 7 {
					break
				}
				after = issueRowPosition(t, answer.Items[len(answer.Items)-1], sort, group)
			}
			if !slices.Equal(joined, want) {
				t.Errorf("%s read by position joined %v, want %v", route.path, joined, want)
			}
		}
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
						joinsOverPages(t, handler, sort, group)
					})
				}
			}
			// The orders of issueResolvedOrders walk issue_resolved's copies above, the fill of the
			// copies reading done on a fresh database; with its row owed they sort the filtered
			// rows, read in the same statement as the page, and the pages joined are the same.
			if _, err := database.Pool.Exec(ctx, `update issue_resolved_values_fill set done = false`); err != nil {
				t.Fatal(err)
			}
			for _, order := range issueViewResolvedOrders {
				t.Run("copies-owed/"+order.sort+"/"+order.group, func(t *testing.T) {
					joinsOverPages(t, handler, order.sort, order.group)
				})
			}
			if _, err := database.Pool.Exec(ctx, `update issue_resolved_values_fill set done = true`); err != nil {
				t.Fatal(err)
			}
			// The fixture is a few dozen issues, whose pages the planner sorts rather than read an
			// index for, so the orders whose page walks an index of its own (issueViewIndexedOrders)
			// are read again under each plan mode through a server whose connections plan with
			// sorts off: the index is the one way to that order without a sort, so each page reads
			// it into its limit, as TestIssueListV2WalksAnIndexForGroupedOrders holds a page to on a
			// corpus where the planner chooses the index itself. Those pages joined, ties on rank
			// and creation time among them, are held to the same order.
			for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
				walking := storetest.Reopened(t, database, func(config *pgxpool.Config) {
					config.ConnConfig.RuntimeParams["plan_cache_mode"] = mode
					config.ConnConfig.RuntimeParams["enable_sort"] = "off"
				})
				handler, _, _, served := newRegisteredTestServer(t, testServerOptions{store: walking, identity: headerIdentity(database)})
				if got := served.listingSource(ctx, true); got != source {
					t.Fatalf("listing source %d under %s, want %d", got, mode, source)
				}
				for _, order := range issueViewIndexedOrders {
					t.Run(mode+"/"+order.sort+"/"+order.group, func(t *testing.T) {
						joinsOverPages(t, handler, order.sort, order.group)
					})
				}
				for _, order := range issueViewLastEventOrders {
					t.Run(mode+"/"+order.sort+"/"+order.group, func(t *testing.T) {
						joinsOverPages(t, handler, order.sort, order.group)
					})
				}
				for _, order := range issueViewResolvedOrders {
					t.Run(mode+"/"+order.sort+"/"+order.group, func(t *testing.T) {
						joinsOverPages(t, handler, order.sort, order.group)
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
	target := "/api/v2/issues?sort=-created&limit=7&offset=5000"
	tracedRead(t, handler, trace, target)
	listing := tracedListing(t, trace, target)
	plan, text := analyzePlan(t, database, listing.sql, listing.arguments...)
	requirePageWalk(t, plan, "issues_created_order")
	if t.Failed() {
		t.Logf("the creation plan:\n%s", text)
	}
}

// The first page of each grouped order whose page reads an index held in its order
// (issueViewIndexedOrders) reads that index into its limit, under the plan made for its arguments
// and under the generic plan, which Postgres may run from a connection's sixth read of the text:
// the page's limit reads the index's scan in order (crossRankPageReadsIndex), and page selection
// holds no Sort it runs (requirePageWalk). The corpus is 30,000 issues over four projects and
// every status of the lifecycle, with ties on rank and on creation time, enough that a plan that
// sorted the matching issues would cost far more than the walk. Each order's request is the
// list's own, with no filter, and the statement it sent is explained with the arguments it sent
// (explainCrossRankPage) under each plan_cache_mode.
func TestIssueListV2WalksAnIndexForGroupedOrders(t *testing.T) {
	t.Parallel()
	trace := &speedTrace{}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	const issues = 30000
	seedIndexWalkCorpus(t, handler, database, issues)
	for _, order := range issueViewIndexedOrders {
		t.Run(order.sort+"/"+order.group, func(t *testing.T) {
			target := "/api/v2/issues?sort=" + order.sort + "&group=" + order.group + "&limit=7"
			response := tracedRead(t, handler, trace, target)
			if answer := decodeBody[issueViewPage](t, response); len(answer.Items) != 7 || answer.Total != issues {
				t.Fatalf("GET %s answered %d issues of %d, want 7 of %d", target, len(answer.Items), answer.Total, issues)
			}
			sent := tracedListing(t, trace, target)
			listing := storetest.TracedStatement{SQL: sent.sql, Args: sent.arguments}
			for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
				t.Run(mode, func(t *testing.T) {
					plan, raw := explainCrossRankPage(t, database, listing, mode)
					if page := pageTerm(plan); page == nil || page.NodeType != "Limit" || page.Rows != 7 || !crossRankPageReadsIndex(*page, order.index) {
						t.Errorf("the page's limit does not read %s in order", order.index)
					}
					requirePageWalk(t, plan, order.index)
					if t.Failed() {
						t.Logf("the plan of %s under %s:\n%s", target, mode, raw)
					}
				})
			}
		})
	}
}

// seedIndexWalkCorpus seeds the corpus the pages that read an index held in their order are
// explained over (TestIssueListV2WalksAnIndexForGroupedOrders,
// TestIssueListV2SeeksItsIndexFromAPosition): issues issues over the projects WALKA to WALKD and
// every status of the lifecycle, with ties on rank and on creation time, analyzed.
func seedIndexWalkCorpus(t *testing.T, handler http.Handler, database *store.Store, issues int) {
	t.Helper()
	projects := []string{"WALKA", "WALKB", "WALKC", "WALKD"}
	createTestProject(t, handler, projects...)
	if _, err := database.Pool.Exec(context.Background(), `
		insert into issues (key, project_key, number, title, created_by, rank, status, created_at, closed_at)
		select project || '-' || number, project, number, 'Grouped issue ' || n,
		       '{"kind":"user","id":"alice"}', rank, status, created,
		       case when status = 'done' then created end
		from (
			select n, ($1::text[])[n % 4 + 1] as project, n / 4 + 1 as number,
			       ($2::text[])[(n / 4) % cardinality($2::text[]) + 1] as status,
			       (array['U', 'V', 'a'])[(n / 12) % 3 + 1] as rank,
			       '2026-01-01'::timestamptz + (n / 8) * interval '1 second' as created
			from generate_series(1, $3::int) n
		) fixture`, projects, model.IssueStatuses, issues); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(context.Background(), `analyze issues; analyze issue_resolved`); err != nil {
		t.Fatal(err)
	}
}

// tracedRead reads target as alice on a request trace counts (countedRead), once trace holds no
// statement sent before it, and fails the test unless the answer is 200.
func tracedRead(t *testing.T, handler http.Handler, trace *speedTrace, target string) *httptest.ResponseRecorder {
	t.Helper()
	trace.take()
	request := newDispatchRequest(t, http.MethodGet, target, nil, "alice")
	request = request.WithContext(context.WithValue(request.Context(), countedRead{}, true))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s", target, response.Code, response.Body.String())
	}
	return response
}

// tracedListing is the one listing statement, the text that answers listed.in_page, with its
// arguments, that trace holds since tracedRead read target: none, or more than one, fails the
// test.
func tracedListing(t *testing.T, trace *speedTrace, target string) speedStatement {
	t.Helper()
	sent, _ := trace.take()
	listings := slices.DeleteFunc(sent, func(statement speedStatement) bool { return !strings.Contains(statement.sql, "listed.in_page") })
	if len(listings) != 1 {
		t.Fatalf("GET %s sent %d listing statements, want one", target, len(listings))
	}
	return listings[0]
}

// pageTerm is the node that begins plan's `page` term, the last of them where the plan holds
// more than one, and nil where it holds none.
func pageTerm(plan analyzedNode) *analyzedNode {
	var page *analyzedNode
	for _, node := range plan.everyNode() {
		if node.SubplanName == "CTE page" {
			found := node
			page = &found
		}
	}
	return page
}

// A page read after a position deep in an order an index holds reads that index from the
// position, under the plan made for its arguments and under the generic plan: each scan of the
// index in the page term reads about the page's own rows (requireSeekFromPosition), where a page
// that filtered the index by the position would read every row before it, and page selection holds
// no Sort it runs (requirePageWalk). Each order is one an index serves: rank either way across
// every project (issues_rank_order) and in one (issues_project_rank_order), creation either way
// (issues_created_order), and the four grouped orders of issueViewIndexedOrders, whose newest
// first creation reads two seeks of its index, the groups past the position's and the position's
// group past it (positionSeeks). The position is the row two thirds into the order, written from
// that row's own answer (issueRowPosition), and the page is held to the rows after it that the
// same order answers by offset, at offset 0 beside the whole list's total. The corpus is
// TestIssueListV2WalksAnIndexForGroupedOrders'.
func TestIssueListV2SeeksItsIndexFromAPosition(t *testing.T) {
	t.Parallel()
	trace := &speedTrace{}
	handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{tracer: trace})
	seedIndexWalkCorpus(t, handler, database, 30000)
	orders := []struct{ sort, group, project, index string }{
		{"rank", "none", "", "issues_rank_order"},
		{"-rank", "none", "", "issues_rank_order"},
		{"rank", "none", "WALKB", "issues_project_rank_order"},
		{"-rank", "none", "WALKB", "issues_project_rank_order"},
		{"created", "none", "", "issues_created_order"},
		{"-created", "none", "", "issues_created_order"},
	}
	for _, order := range issueViewIndexedOrders {
		orders = append(orders, struct{ sort, group, project, index string }{order.sort, order.group, "", order.index})
	}
	const limit = 7
	for _, order := range orders {
		t.Run(order.sort+"/"+order.group+"/"+order.project, func(t *testing.T) {
			list := "/api/v2/issues?sort=" + order.sort + "&group=" + order.group
			if order.project != "" {
				list += "&project=" + order.project
			}
			total := readIssueView(t, handler, list+"&limit=1", "alice").Total
			deep := total * 2 / 3
			byOffset := readIssueView(t, handler, fmt.Sprintf("%s&limit=%d&offset=%d", list, limit+1, deep), "alice")
			if len(byOffset.Items) != limit+1 {
				t.Fatalf("GET %s at offset %d answered %d issues of %d, want %d", list, deep, len(byOffset.Items), total, limit+1)
			}
			want := itemKeys(byOffset.Items[1:])
			target := fmt.Sprintf("%s&limit=%d&after=%s", list, limit, url.QueryEscape(issueRowPosition(t, byOffset.Items[0], order.sort, order.group)))
			answer := decodeBody[issueViewPage](t, tracedRead(t, handler, trace, target))
			got := itemKeys(answer.Items)
			if !slices.Equal(got, want) || answer.Total != total || answer.Offset != 0 {
				t.Fatalf("GET %s answered %v, total %d at offset %d, want %v, the rows after offset %d, total %d at offset 0",
					target, got, answer.Total, answer.Offset, want, deep, total)
			}
			sent := tracedListing(t, trace, target)
			listing := storetest.TracedStatement{SQL: sent.sql, Args: sent.arguments}
			for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
				t.Run(mode, func(t *testing.T) {
					plan, raw := explainCrossRankPage(t, database, listing, mode)
					requireSeekFromPosition(t, plan, order.index, 2*limit)
					requirePageWalk(t, plan, order.index)
					if t.Failed() {
						t.Logf("the plan of %s under %s:\n%s", target, mode, raw)
					}
				})
			}
		})
	}
}

// seekFromPositionBuffers is the most shared buffers, hit and read together, that one scan of the
// order's index in the page term may read (requireSeekFromPosition): the index's descent and a
// heap page for each of the at most 2*limit rows the row bound lets the scan read, with room to
// spare. A seek from the position read 4 to 6 of them over seedIndexWalkCorpus, and 4 to 11 at
// 221,230 issues, on a scratch PostgreSQL 18 under both plan modes. It catches the scan the row
// bound cannot see: one that starts at a boundary of its range, the first or the last entry of the
// project its equality holds, and walks to the position inside its Index Cond, which rejects the
// entries before the position without counting them as rows or as rows its filter removed. A
// one-project rank page that held its project in its row comparison beside the equality was such
// a scan: 7 rows over 57 buffers at 30,000 issues, and over 406 at 221,230.
const seekFromPositionBuffers = 24

// requireSeekFromPosition holds the plan of a page read after a position deep in its order to a
// seek of index: the `page` term reads index, and each scan of index there runs once, reads at
// most bound rows, the rows its filter threw away among them, and reads at most
// seekFromPositionBuffers shared buffers, so the page read the index from the position rather than
// walking the entries before it, whether it filtered them by the position or its index condition
// rejected them. The plan is one run with BUFFERS (explainCrossRankPage); a scan that reports no
// buffer read at all is no plan of that kind, and fails.
func requireSeekFromPosition(t *testing.T, plan analyzedNode, index string, bound float64) {
	t.Helper()
	page := pageTerm(plan)
	if page == nil {
		t.Fatal("the plan computes no page term")
	}
	read := false
	for _, node := range page.everyNode() {
		if node.RelationName != "issues" || node.IndexName != index || node.Loops == 0 {
			continue
		}
		read = true
		if node.Loops > 1 || node.Rows+node.RemovedByFilter > bound {
			t.Errorf("%s in the page term ran %.0f times, reading %.0f rows and throwing %.0f away, want one run of at most %.0f rows: it reads the rows before the position",
				node.name(), node.Loops, node.Rows, node.RemovedByFilter, bound)
		}
		switch buffers := node.SharedHitBlocks + node.SharedReadBlocks; {
		case buffers == 0:
			t.Errorf("%s in the page term reports no shared buffer: the plan was not explained with BUFFERS", node.name())
		case buffers > seekFromPositionBuffers:
			t.Errorf("%s in the page term read %.0f shared buffers for %.0f rows, want at most %d: it walks its index from a boundary to the position",
				node.name(), buffers, node.Rows, seekFromPositionBuffers)
		}
	}
	if !read {
		t.Errorf("the page term reads no scan of %s", index)
	}
}

// issueRowPosition is issue's position in the order of sort and group of GET /api/v2/issues, as
// a client writes it from the answer's own row: the row's value of each field the route declares
// for that order (issueListPositions), comma-joined, the project the key's own prefix, the
// priority the resolved one or none, each time as the answer writes it, and the last event id in
// decimal, 0 where the row answers null.
func issueRowPosition(t *testing.T, issue issueListItemV2, sort, group string) string {
	t.Helper()
	field := strings.TrimPrefix(sort, "-")
	at := slices.IndexFunc(issueListPositions, func(position orderPosition) bool {
		return position.Sort == field && position.Group == group
	})
	if at < 0 {
		t.Fatalf("GET /api/v2/issues declares no position of sort=%s group=%s", sort, group)
	}
	var values []string
	for _, name := range strings.Split(issueListPositions[at].Field, ",") {
		switch name {
		case "project":
			project, _, _ := strings.Cut(issue.Key, "-")
			values = append(values, project)
		case "status":
			values = append(values, issue.Status)
		case "priority":
			priority := "none"
			if issue.ResolvedPriority != nil {
				priority = strconv.Itoa(*issue.ResolvedPriority)
			}
			values = append(values, priority)
		case "rank":
			values = append(values, issue.Rank)
		case "created_at":
			values = append(values, issue.CreatedAt.Format(time.RFC3339Nano))
		case "last_event_id":
			var id int64
			if issue.LastEventID != nil {
				id = *issue.LastEventID
			}
			values = append(values, strconv.FormatInt(id, 10))
		case "key":
			values = append(values, issue.Key)
		default:
			t.Fatalf("the position of sort=%s group=%s names %s, a field no row answers", sort, group, name)
		}
	}
	return strings.Join(values, ",")
}

// GET /api/v2/issues refuses a position that is not one of the order the request names, naming
// after and the order's own fields, a field again where the order sorts by it twice, and one beside
// an offset other than 0 or beside route_status, naming both. Each is refused before a read.
func TestIssueListV2RefusesAPositionItCannotRead(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	seedPeople(t, database, "alice")
	createTestProject(t, handler, "AA")
	const at = "2026-01-02T03:04:05.123456Z"
	for _, row := range []struct {
		name, query, code string
		names             []string
	}{
		{"a time that is no time", "sort=created&after=yesterday,AA-1", "POSITION_INVALID", []string{"after", "created_at,key"}},
		{"a field fewer than the order's", "after=backlog,U,AA-1", "POSITION_INVALID", []string{"after", "status,rank,created_at,key"}},
		{"a field more than the order's", "sort=updated&after=7,AA-1,AA-2", "POSITION_INVALID", []string{"after", "last_event_id,key"}},
		{"an event id that is no id", "sort=-updated&after=-1,AA-1", "POSITION_INVALID", []string{"after", "last_event_id,key"}},
		{"an event id written with a sign", "sort=-updated&after=%2B7,AA-1", "POSITION_INVALID", []string{"after", "last_event_id,key"}},
		{"a status the lifecycle does not hold", "group=status&sort=status&after=shipped,shipped,U," + at + ",AA-1", "POSITION_INVALID", []string{"after", "status,status,rank,created_at,key"}},
		{"a priority of no level", "sort=-priority&group=project&after=AA,4,U," + at + ",AA-1", "POSITION_INVALID", []string{"after", "project,priority,rank,created_at,key"}},
		{"a project that is no project key", "group=project&sort=rank&after=lower,U," + at + ",AA-1", "POSITION_INVALID", []string{"after", "project,rank,created_at,key"}},
		{"an empty key", "sort=created&after=" + at + ",", "POSITION_INVALID", []string{"after", "created_at,key"}},
		{"an offset beside it", "sort=created&offset=7&after=" + at + ",AA-1", "INVALID_QUERY", []string{"after", "offset"}},
		{"route_status beside it", "sort=created&route_status=live&after=" + at + ",AA-1", "INVALID_QUERY", []string{"after", "route_status"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			target := "/api/v2/issues?" + row.query
			response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			code, text := refusalOf(t, response)
			if response.Code != http.StatusBadRequest || code != row.code {
				t.Fatalf("GET %s: %d %s, want 400 %s", target, response.Code, response.Body.String(), row.code)
			}
			for _, name := range row.names {
				if !strings.Contains(text, name) {
					t.Errorf("GET %s refused %q, which does not name %s", target, text, name)
				}
			}
		})
	}
	// The project's list shares the filters and takes no position.
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/projects/AA/issues?sort=created&after="+at+",AA-1", nil, "alice")
	if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "QUERY_KEY_UNKNOWN" {
		t.Errorf("GET /api/v2/projects/AA/issues with after: %d %s, want 400 QUERY_KEY_UNKNOWN", response.Code, response.Body.String())
	}
}

// term is the `with` term whose subplan node begins, if it begins one.
func (node analyzedNode) term() (string, bool) {
	return strings.CutPrefix(node.SubplanName, "CTE ")
}

// within visits node and every node below it, stopping at the subplan of another term, whose
// nodes are that term's own.
func (node analyzedNode) within(visit func(analyzedNode)) {
	visit(node)
	for _, child := range node.Plans {
		if _, begins := child.term(); !begins {
			child.within(visit)
		}
	}
}

// reads reports whether node, or a node within it, scans one of the terms in terms.
func (node analyzedNode) reads(terms map[string]bool) bool {
	found := false
	node.within(func(below analyzedNode) { found = found || terms[below.CTEName] })
	return found
}

// provablyEmpty reports whether the planner proved that node answers no row: every input below it
// ends at a Result whose one-time filter is false, as for a term a request gates off.
func (node analyzedNode) provablyEmpty() bool {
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

// requirePageWalk holds the plan of a page read from index to the ordered paging contract: page
// selection, the `page` term and every term it reads, reads index and holds no Sort. A Sort after
// page selection is allowed only where its input comes from the selected page: it reads the page
// or a term that does (the page's rows or rows attached to them), or the planner proved its input
// empty. No count bounds the rows attached. A Sort the plan never ran sorts no row, and is held to
// neither rule: the generic plan keeps the terms of every filter, those a request gates off with
// their Sorts among them, and never runs a gated one, where the plan made for the arguments drops
// them.
func requirePageWalk(t *testing.T, root analyzedNode, index string) {
	t.Helper()
	terms := map[string]analyzedNode{}
	var collect func(analyzedNode)
	collect = func(node analyzedNode) {
		if name, begins := node.term(); begins {
			terms[name] = node
		}
		for _, child := range node.Plans {
			collect(child)
		}
	}
	collect(root)
	if _, ok := terms["page"]; !ok {
		t.Fatal("the plan computes no page term")
	}
	selection := map[string]bool{"page": true}
	queue := []string{"page"}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		terms[name].within(func(node analyzedNode) {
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
	read := false
	for name := range selection {
		terms[name].within(func(node analyzedNode) {
			read = read || node.IndexName == index
		})
	}
	if !read {
		t.Errorf("page selection (terms %v) does not read %s", slices.Sorted(maps.Keys(selection)), index)
	}
	var check func(node analyzedNode, term string)
	check = func(node analyzedNode, term string) {
		if name, begins := node.term(); begins {
			term = name
		}
		if strings.HasSuffix(node.NodeType, "Sort") && node.Loops > 0 {
			switch {
			case selection[term]:
				t.Errorf("page selection sorts by %v in term %s, want the order of %s", node.SortKey, term, index)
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

// A board order whose key compares in byte order keeps that collation and its direction in every
// field it gives the list's orders, position seeks and grouped leaves: a term reads its direction
// from its last word, so `i.key collate "C" desc` is a descending key in byte order, not an
// ascending key in the database's collation.
func TestRankOrderFieldsKeepACollatedKeyAndItsDirection(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		clause string
		want   []issueOrderField
	}{
		{`i.rank asc, i.created_at asc, i.key asc`, []issueOrderField{
			{name: "rank", expression: "i.rank"}, {name: "created_at", expression: "i.created_at"}, {name: "key", expression: "i.key"},
		}},
		{`i.rank desc, i.created_at desc, i.key collate "C" desc`, []issueOrderField{
			{name: "rank", expression: "i.rank", descending: true},
			{name: "created_at", expression: "i.created_at", descending: true},
			{name: "key", expression: `i.key collate "C"`, descending: true},
		}},
		{`i.rank asc, i.created_at asc, i.key collate "C" asc`, []issueOrderField{
			{name: "rank", expression: "i.rank"}, {name: "created_at", expression: "i.created_at"}, {name: "key", expression: `i.key collate "C"`},
		}},
	} {
		if got := rankOrderFields(test.clause); !slices.Equal(got, test.want) {
			t.Errorf("rankOrderFields(%q) = %+v, want %+v", test.clause, got, test.want)
		}
	}
}
