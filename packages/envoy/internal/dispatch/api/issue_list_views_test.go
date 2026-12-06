package api

import (
	"context"
	"fmt"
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
	joined := []string{}
	for offset := 0; offset <= len(want); offset++ {
		answer := readIssueView(t, handler, fmt.Sprintf("/api/v2/issues?limit=1&offset=%d", offset), "bob")
		if answer.Total != len(want) || !slices.Equal(answer.VisibleProjects, []string{"AA", "BB"}) {
			t.Errorf("page %d: total %d visible_projects %v, want %d [AA BB]", offset, answer.Total, answer.VisibleProjects, len(want))
		}
		joined = append(joined, viewKeys(answer)...)
	}
	slices.Sort(joined)
	if !slices.Equal(joined, want) {
		t.Errorf("joined pages = %v, want %v", joined, want)
	}
	for _, query := range []string{"project=CC", "project=CC&priority=none", "project=CC&route_status=unknown"} {
		answer := readIssueView(t, handler, "/api/v2/issues?"+query, "bob")
		if len(answer.Items) != 0 || answer.Total != 0 || !slices.Equal(answer.VisibleProjects, []string{"AA", "BB"}) {
			t.Errorf("hidden project with %s = %+v, want empty and [AA BB]", query, answer)
		}
	}
	for _, target := range []string{"/api/v2/issues?limit=1", "/api/v2/issues?limit=1&offset=6", "/api/v2/projects/AA/issues?limit=1"} {
		answer := readIssueView(t, handler, target, "alice")
		if !slices.Equal(answer.VisibleProjects, []string{"AA", "BB", "CC"}) {
			t.Errorf("all-project reader %s visible_projects = %v, want sorted [AA BB CC], not null", target, answer.VisibleProjects)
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
