package api

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type projectDefaultAssigneeRow struct {
	Project  string `json:"project"`
	Assignee string `json:"assignee"`
}

func createDefaultAssigneeProject(t *testing.T, handler http.Handler, key, name string) {
	t.Helper()
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": key, "name": name,
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project %s: status=%d body=%s", key, response.Code, response.Body.String())
	}
}

func putDefaultAssignee(t *testing.T, handler http.Handler, project string, assignee any) projectDefaultAssigneeRow {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/"+project+"/default-assignee",
		map[string]any{"assignee": assignee}, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("put default assignee %v: status=%d body=%s", assignee, response.Code, response.Body.String())
	}
	return decodeBody[projectDefaultAssigneeRow](t, response)
}

// If this test fails because it is brittle, delete it.
func TestPutProjectDefaultAssigneeSetsChangesAndRefusesClearing(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createDefaultAssigneeProject(t, handler, "CORE", "Core")

	set := putDefaultAssignee(t, handler, "CORE", " Bob ")
	if set.Project != "CORE" || set.Assignee != "bob" {
		t.Fatalf("set = %#v, want CORE/bob", set)
	}
	changed := putDefaultAssignee(t, handler, "CORE", "Alice")
	if changed.Assignee != "alice" {
		t.Fatalf("changed = %#v, want alice", changed)
	}
	cleared := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
		map[string]any{"assignee": nil}, "alice")
	if cleared.Code != http.StatusBadRequest || !strings.Contains(cleared.Body.String(), `"code":"INVALID_PROJECT"`) {
		t.Fatalf("clearing the default: status=%d body=%s, want 400 INVALID_PROJECT", cleared.Code, cleared.Body.String())
	}
	var stored string
	if err := database.Pool.QueryRow(context.Background(),
		`select default_assignee from projects where key = 'CORE'`).Scan(&stored); err != nil {
		t.Fatalf("read stored default: %v", err)
	}
	if stored != "alice" {
		t.Fatalf("stored default = %q, want alice: a refused clear stores nothing", stored)
	}
}

// If this test fails because it is brittle, delete it.
func TestPutProjectDefaultAssigneeRefusesUnknownProjectAndLogin(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createDefaultAssigneeProject(t, handler, "CORE", "Core")

	missing := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/NOPE/default-assignee",
		map[string]any{"assignee": "bob"}, "alice")
	if missing.Code != http.StatusNotFound {
		t.Fatalf("unknown project: status=%d body=%s", missing.Code, missing.Body.String())
	}
	unlisted := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
		map[string]any{"assignee": "mallory"}, "alice")
	if unlisted.Code != http.StatusBadRequest || !strings.Contains(unlisted.Body.String(), `"code":"ASSIGNEE_NOT_ALLOWED"`) {
		t.Fatalf("unlisted login: status=%d body=%s", unlisted.Code, unlisted.Body.String())
	}
	list := dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, "alice")
	defaults := decodeBody[[]projectDefaultAssigneeRow](t, list)
	if len(defaults) != 1 || defaults[0].Project != "CORE" || defaults[0].Assignee != "alice" {
		t.Fatalf("a refused put stored something: %#v, want CORE still defaulting to the person who created it", defaults)
	}
}

func TestPutProjectDefaultAssigneeRefusesABodyWithoutAssignee(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	createDefaultAssigneeProject(t, handler, "CORE", "Core")
	putDefaultAssignee(t, handler, "CORE", "bob")

	absent := dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
		map[string]any{}, "alice")
	if absent.Code != http.StatusBadRequest {
		t.Fatalf("a body without assignee: status=%d body=%s, want 400", absent.Code, absent.Body.String())
	}
	list := dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, "alice")
	defaults := decodeBody[[]projectDefaultAssigneeRow](t, list)
	if len(defaults) != 1 || defaults[0].Project != "CORE" || defaults[0].Assignee != "bob" {
		t.Fatalf("a refused put changed the stored default: %#v, want CORE/bob", defaults)
	}
}

// If this test fails because it is brittle, delete it.
func TestListProjectDefaultAssigneesOrdersByProjectKey(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)

	empty := dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, "alice")
	if empty.Code != http.StatusOK || strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Fatalf("list with no project: status=%d body=%s", empty.Code, empty.Body.String())
	}

	createDefaultAssigneeProject(t, handler, "OPS", "Ops")
	createDefaultAssigneeProject(t, handler, "CORE", "Core")
	createDefaultAssigneeProject(t, handler, "WEB", "Web")
	putDefaultAssignee(t, handler, "OPS", "bob")

	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("list defaults: status=%d body=%s", response.Code, response.Body.String())
	}
	defaults := decodeBody[[]projectDefaultAssigneeRow](t, response)
	want := []projectDefaultAssigneeRow{{"CORE", "alice"}, {"OPS", "bob"}, {"WEB", "alice"}}
	if !slices.Equal(defaults, want) {
		t.Fatalf("defaults = %#v, want %#v", defaults, want)
	}
}

func TestProjectDefaultAssigneeReadNeedsPersonAndWriteNeedsSettings(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createDefaultAssigneeProject(t, handler, "CORE", "Core")

	listed := agentRequest(t, handler, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, "agent-token")
	if listed.Code != http.StatusForbidden || !strings.Contains(listed.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token lists defaults: status=%d body=%s, want 403 %s", listed.Code, listed.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}
	put := agentRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
		map[string]any{"assignee": "bob", "actor": sessionActor()}, "agent-token")
	if put.Code != http.StatusForbidden || !strings.Contains(put.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
		t.Fatalf("the shared token sets a default: status=%d body=%s, want 403 %s", put.Code, put.Body.String(), apicode.OAuthScopeRequired.V1Name())
	}

	token := personalTokenHolding(t, database, model.ScopePerson)
	if refused := agentRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
		map[string]any{"assignee": "bob"}, token); refused.Code != http.StatusForbidden ||
		refused.Header().Get("WWW-Authenticate") != insufficientScopeChallenge(model.ScopeSettings) {
		t.Fatalf("a person-scoped token sets a default: status=%d body=%s, want 403 naming settings", refused.Code, refused.Body.String())
	}
	writer := personalTokenHolding(t, database, model.ScopePerson, model.ScopeSettings)
	if own := agentRequest(t, handler, http.MethodPut, "/api/v1/projects/CORE/default-assignee",
		map[string]any{"assignee": "bob"}, writer); own.Code != http.StatusOK {
		t.Fatalf("a person's own token holding settings sets a default: status=%d body=%s", own.Code, own.Body.String())
	}
	read := agentRequest(t, handler, http.MethodGet, "/api/v1/settings/project-default-assignees", nil, token)
	if read.Code != http.StatusOK {
		t.Fatalf("a person's own token lists defaults: status=%d body=%s", read.Code, read.Body.String())
	}
	if rows := decodeBody[[]projectDefaultAssigneeRow](t, read); len(rows) != 1 || rows[0].Project != "CORE" ||
		rows[0].Assignee != "bob" {
		t.Fatalf("a person's own token read %#v, want CORE defaulting to bob", rows)
	}
}

func TestPutProjectDefaultAssigneeAppendsAQuietEvent(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createDefaultAssigneeProject(t, handler, "CORE", "Core")
	putDefaultAssignee(t, handler, "CORE", "bob")

	var project, assignee string
	var notify bool
	if err := database.Pool.QueryRow(context.Background(), `
		select coalesce(project_key, ''), payload->>'assignee', notify from events
		where type = 'settings.project_default_assignee.updated' order by id desc limit 1
	`).Scan(&project, &assignee, &notify); err != nil {
		t.Fatalf("read default assignee event: %v", err)
	}
	if project != "CORE" || assignee != "bob" || notify {
		t.Fatalf("event = project %q assignee %q notify %t, want CORE/bob and quiet", project, assignee, notify)
	}
}

func TestPutProjectDefaultAssigneeNamesTheMovedLogins(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createDefaultAssigneeProject(t, handler, "CORE", "Core")

	namedLogins := func(t *testing.T) []string {
		t.Helper()
		var logins []string
		if err := database.Pool.QueryRow(context.Background(), `
			select payload->'thread_logins' from events
			where type = 'settings.project_default_assignee.updated' order by id desc limit 1
		`).Scan(&logins); err != nil {
			t.Fatalf("read the event's thread_logins: %v", err)
		}
		return logins
	}

	putDefaultAssignee(t, handler, "CORE", "bob")
	if want := []string{"alice", "bob"}; !slices.Equal(namedLogins(t), want) {
		t.Fatalf("the move's thread_logins = %#v, want %#v", namedLogins(t), want)
	}
	putDefaultAssignee(t, handler, "CORE", "bob")
	if want := []string{"bob"}; !slices.Equal(namedLogins(t), want) {
		t.Fatalf("a write naming the person already named has thread_logins %#v, want %#v",
			namedLogins(t), want)
	}
}
