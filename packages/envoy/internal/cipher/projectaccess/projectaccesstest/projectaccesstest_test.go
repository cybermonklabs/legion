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
	currentMembershipRoute  = "/api/v1/projects/%s/membership"
	releasedMembershipRoute = "/api/v1/access/projects/%s"
)

var membershipRoutes = []string{currentMembershipRoute, releasedMembershipRoute}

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
	if calls := server.Calls(); calls != 4 {
		t.Fatalf("the four requests counted %d calls, want 4", calls)
	}
}

func TestReleasedProjectRoutesShareMutableState(t *testing.T) {
	t.Parallel()
	const person = "Bob+tag@Example.com"
	server := NewReleasedServer(t, map[string]Row{
		"PRIV": {Visibility: "private", Owner: "owner@example.com"},
	}, map[string]string{person: "full"})
	want := map[string]any{
		"project": "PRIV", "visibility": "private", "owner": "owner@example.com",
		"person": person, "member_kind": "full", "visible": false, "slack_channels": []any{},
	}
	check := func() {
		t.Helper()
		for _, route := range membershipRoutes {
			path := fmt.Sprintf(route, "PRIV") + "?person=" + url.QueryEscape(person)
			status, answer := fixtureRequest(t, server, http.MethodGet, path, server.Token)
			if status != http.StatusOK || !reflect.DeepEqual(answer, want) {
				t.Fatalf("GET %s = %d %v, want 200 %v", path, status, answer, want)
			}
		}
	}
	check()
	server.SetRow("PRIV", Row{Visibility: "public", Owner: "owner@example.com", SlackChannels: []string{"C123"}})
	want["visibility"], want["visible"], want["slack_channels"] = "public", true, []any{"C123"}
	check()
	server.SetMemberKind(person, "restricted")
	want["member_kind"], want["visible"] = "restricted", false
	check()
	server.SetRow("PRIV", Row{Visibility: "private", Owner: "owner@example.com", Listed: []string{person}, OmitSlackChannels: true})
	want["visibility"], want["visible"] = "private", true
	delete(want, "slack_channels")
	check()
}

func TestReleasedProjectRoutesKeepRefusalsAndOutageAccounting(t *testing.T) {
	t.Parallel()
	server := NewReleasedServer(t, map[string]Row{
		"PRIV":       {Visibility: "public"},
		"":           {Visibility: "public"},
		"PRIV/child": {Visibility: "public"},
	}, map[string]string{"person@example.com": "full"})
	refusals := []struct {
		key, method, bearer string
		status              int
		code                string
	}{
		{"PRIV", http.MethodGet, "wrong-bearer", http.StatusForbidden, "ACCESS_ACCOUNT_REQUIRED"},
		{"PRIV", http.MethodPost, server.Token, http.StatusMethodNotAllowed, "METHOD_NOT_ALLOWED"},
		{"GONE", http.MethodGet, server.Token, http.StatusNotFound, "PROJECT_NOT_FOUND"},
		{"", http.MethodGet, server.Token, http.StatusNotFound, "PROJECT_NOT_FOUND"},
		{"PRIV/child", http.MethodGet, server.Token, http.StatusNotFound, "PROJECT_NOT_FOUND"},
	}
	for _, route := range membershipRoutes {
		for _, refusal := range refusals {
			path := fmt.Sprintf(route, refusal.key)
			status, answer := fixtureRequest(t, server, refusal.method, path, refusal.bearer)
			if status != refusal.status || answer["code"] != refusal.code {
				t.Fatalf("%s %s = %d %v, want %d %s", refusal.method, path, status, answer, refusal.status, refusal.code)
			}
		}
	}
	projectCalls := len(membershipRoutes) * len(refusals)
	if calls := server.ProjectCalls(); calls != projectCalls {
		t.Fatalf("the refused project requests counted %d project calls, want %d", calls, projectCalls)
	}
	server.SetProjectsDown(true)
	for _, route := range membershipRoutes {
		path := fmt.Sprintf(route, "PRIV")
		if status, answer := fixtureRequest(t, server, http.MethodGet, path, server.Token); status != http.StatusServiceUnavailable {
			t.Fatalf("GET %s while projects are down = %d %v, want 503", path, status, answer)
		}
	}
	const personPath = "/api/v1/access/person?person=person%40example.com"
	if status, answer := fixtureRequest(t, server, http.MethodGet, personPath, server.Token); status != http.StatusOK || answer["member_kind"] != "full" {
		t.Fatalf("the person read while projects are down = %d %v, want 200 and member kind full", status, answer)
	}
	server.SetDown(true)
	if status, answer := fixtureRequest(t, server, http.MethodGet, personPath, server.Token); status != http.StatusServiceUnavailable {
		t.Fatalf("the person read while the server is down = %d %v, want 503", status, answer)
	}
	server.SetDown(false)
	server.SetProjectsDown(false)
	for _, route := range membershipRoutes {
		path := fmt.Sprintf(route, "PRIV")
		if status, answer := fixtureRequest(t, server, http.MethodGet, path, server.Token); status != http.StatusOK || answer["visible"] != true {
			t.Fatalf("GET %s after recovery = %d %v, want 200 and visible", path, status, answer)
		}
	}
	projectCalls += 2 * len(membershipRoutes)
	if calls := server.ProjectCalls(); calls != projectCalls {
		t.Fatalf("project calls after outage and recovery = %d, want %d", calls, projectCalls)
	}
	if calls := server.Calls(); calls != projectCalls+2 {
		t.Fatalf("all calls after the two person reads = %d, want %d", calls, projectCalls+2)
	}
}
