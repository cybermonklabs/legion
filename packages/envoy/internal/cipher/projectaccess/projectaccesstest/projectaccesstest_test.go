package projectaccesstest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	currentMembershipRoute  = "/api/internal/projects/%s/membership"
	releasedMembershipRoute = "/api/v2/projects/%s/membership"
	olderMembershipRoute    = "/api/v1/projects/%s/membership"
	oldestMembershipRoute   = "/api/v1/access/projects/%s"
)

func fixtureRequest(t *testing.T, server *Server, method, path, bearer string) (int, map[string]any) {
	t.Helper()
	request, err := http.NewRequestWithContext(testwait.Context(t), method, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+bearer)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	var answer map[string]any
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, answer
}

func TestNewServerRefusesReleasedProjectRoute(t *testing.T) {
	t.Parallel()
	server := NewServer(t, map[string]Row{"PRIV": {Visibility: "public"}}, nil)
	for _, read := range []struct {
		route        string
		projectsDown bool
		status       int
		code         string
		projectCalls int
	}{
		{releasedMembershipRoute, false, http.StatusNotFound, "NOT_FOUND", 0},
		{currentMembershipRoute, false, http.StatusOK, "", 1},
		{releasedMembershipRoute, true, http.StatusNotFound, "NOT_FOUND", 1},
		{olderMembershipRoute, true, http.StatusNotFound, "NOT_FOUND", 1},
		{oldestMembershipRoute, true, http.StatusNotFound, "NOT_FOUND", 1},
		{currentMembershipRoute, true, http.StatusServiceUnavailable, "", 2},
	} {
		server.SetProjectsDown(read.projectsDown)
		path := fmt.Sprintf(read.route, "PRIV")
		status, answer := fixtureRequest(t, server, http.MethodGet, path, server.Token)
		code, _ := answer["code"].(string)
		if status != read.status || code != read.code {
			t.Fatalf("GET %s with projects down %t = %d %v, want %d %s", path, read.projectsDown, status, answer, read.status, read.code)
		}
		if calls := server.ProjectCalls(); calls != read.projectCalls {
			t.Fatalf("GET %s counted %d project calls, want %d", path, calls, read.projectCalls)
		}
	}
	if calls := server.Calls(); calls != 6 {
		t.Fatalf("the six requests counted %d calls, want 6", calls)
	}
}

func TestReleasedServerAnswersEachProjectRouteAlike(t *testing.T) {
	t.Parallel()
	const person = "Bob+tag@Example.com"
	server := NewReleasedServer(t, map[string]Row{
		"PRIV":       {Visibility: "private", Owner: "owner@example.com", Listed: []string{person}},
		"":           {Visibility: "public"},
		"PRIV/child": {Visibility: "public"},
	}, map[string]string{person: "full"})
	query := "?person=" + url.QueryEscape(person)
	for _, c := range []struct {
		name, method, key, bearer string
		set                       func()
		status                    int
		code                      string
		visible                   any
	}{
		{"a listed member", http.MethodGet, "PRIV", server.Token, nil, http.StatusOK, "", true},
		{"the row and the member kind once they change", http.MethodGet, "PRIV", server.Token, func() {
			server.SetRow("PRIV", Row{Visibility: "public", Owner: "owner@example.com", SlackChannels: []string{"C123"}})
			server.SetMemberKind(person, "restricted")
		}, http.StatusOK, "", false},
		{"another bearer", http.MethodGet, "PRIV", "wrong-bearer", nil, http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED", nil},
		{"another method", http.MethodPost, "PRIV", server.Token, nil, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED", nil},
		{"a project the stand-in does not hold", http.MethodGet, "GONE", server.Token, nil, http.StatusNotFound, "PROJECT_NOT_FOUND", nil},
		{"an empty key", http.MethodGet, "", server.Token, nil, http.StatusNotFound, "PROJECT_NOT_FOUND", nil},
		{"a key with a slash", http.MethodGet, "PRIV/child", server.Token, nil, http.StatusNotFound, "PROJECT_NOT_FOUND", nil},
		{"the project routes down", http.MethodGet, "PRIV", server.Token, func() { server.SetProjectsDown(true) }, http.StatusServiceUnavailable, "", nil},
	} {
		if c.set != nil {
			c.set()
		}
		before := server.ProjectCalls()
		status, answer := fixtureRequest(t, server, c.method, fmt.Sprintf(currentMembershipRoute, c.key)+query, c.bearer)
		code, _ := answer["code"].(string)
		if status != c.status || code != c.code || answer["visible"] != c.visible {
			t.Fatalf("%s on the current route = %d %v, want %d, code %q and visible %v", c.name, status, answer, c.status, c.code, c.visible)
		}
		for _, route := range []string{releasedMembershipRoute, olderMembershipRoute, oldestMembershipRoute} {
			oldStatus, oldAnswer := fixtureRequest(t, server, c.method, fmt.Sprintf(route, c.key)+query, c.bearer)
			if oldStatus != status || !reflect.DeepEqual(oldAnswer, answer) {
				t.Errorf("%s on %s = %d %v, want the current route's %d %v", c.name, route, oldStatus, oldAnswer, status, answer)
			}
		}
		if counted := server.ProjectCalls() - before; counted != 4 {
			t.Errorf("%s counted %d project calls for the four routes, want 4", c.name, counted)
		}
	}
}

func TestTheRepositoriesAreAtTheirReleasedAddressOnAReleasedServerAlone(t *testing.T) {
	t.Parallel()
	const current, released = "/api/internal/projects/PRIV/repositories", "/api/v2/access/projects/PRIV/repositories"
	rows := map[string]Row{"PRIV": {Visibility: "private", Resolved: []string{"example/widgets"}}}
	want := map[string]any{"project": "PRIV", "repositories": []any{"example/widgets"}}
	for _, read := range []struct {
		name   string
		server *Server
		path   string
		status int
	}{
		{"the current server", NewServer(t, rows, nil), current, http.StatusOK},
		{"the current server", NewServer(t, rows, nil), released, http.StatusNotFound},
		{"the released server", NewReleasedServer(t, rows, nil), current, http.StatusOK},
		{"the released server", NewReleasedServer(t, rows, nil), released, http.StatusOK},
	} {
		status, answer := fixtureRequest(t, read.server, http.MethodGet, read.path, read.server.Token)
		if status != read.status || status == http.StatusOK && !reflect.DeepEqual(answer, want) {
			t.Errorf("%s at GET %s = %d %v, want %d", read.name, read.path, status, answer, read.status)
		}
	}
}
