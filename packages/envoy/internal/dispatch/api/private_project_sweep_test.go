package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var sweepKinds = []string{"issues", "projects", "artifacts", "asks", "comments", "messages", "results"}

func sweepKind(pattern string) string {
	kind, _, _ := strings.Cut(strings.TrimPrefix(pattern, "/api/v1/"), "/")
	if !slices.Contains(sweepKinds, kind) {
		return ""
	}
	return kind
}

var sweepCounter atomic.Int64

func (rig *privateProjectRig) sweepMake(t *testing.T, project, kind string) []string {
	t.Helper()
	created := func(what string, response *httptest.ResponseRecorder) string {
		t.Helper()
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	record := func(what, issue string) string {
		t.Helper()
		response := rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", resultBody("k1", "pass", newHeadCommit, nil))
		if response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
		return decodeBody[recordedResult](t, response).Result.ID
	}
	fileIssue := func() string {
		t.Helper()
		return rig.issue(t, project, "A sweep issue", map[string]any{"spec": "# Spec"})
	}
	projectDocument := func() model.Artifact {
		t.Helper()
		return createProjectDocument(t, rig.handler, project, fmt.Sprintf("Design notes %d", sweepCounter.Add(1)), "# Design notes\n")
	}
	switch kind {
	case "issues":
		return []string{fileIssue()}
	case "projects":
		return []string{project}
	case "artifacts":
		issue := fileIssue()
		issueDoc := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "notes.md", "# Notes\n\nOne.\n").Artifact
		return []string{projectDocument().ID, issueDoc.ID}
	case "asks":
		issue, projectDoc := fileIssue(), projectDocument()
		anchor := map[string]string{"artifact": projectDoc.Slug, "quote": "Design"}
		return []string{
			created("ask on the issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which?"})),
			created("ask on the document", rig.asPerson(t, http.MethodPost, "/api/v1/artifacts/"+projectDoc.ID+"/asks", map[string]any{"question": "Ready?", "anchor": anchor})),
		}
	case "comments":
		issue, projectDoc := fileIssue(), projectDocument()
		anchor := map[string]string{"artifact": projectDoc.Slug, "quote": "Design"}
		return []string{
			created("comment on the issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "A remark."})),
			created("comment on the document", rig.asPerson(t, http.MethodPost, "/api/v1/artifacts/"+projectDoc.ID+"/comments", map[string]any{"body": "Use Plan.", "anchor": anchor})),
		}
	case "messages":
		issue := fileIssue()
		return []string{created("message on the issue", rig.asPerson(t, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "A note."}))}
	case "results":
		issue := fileIssue()
		uploadDocument(t, rig.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
		holder := rig.issue(t, brokerTestProject, "A holder of a check", map[string]any{"spec": "# Spec"})
		uploadDocument(t, rig.handler, "/api/v1/issues/"+holder, "verification.md", twoChecks)
		below := rig.issue(t, project, "An issue that records on the holder's check", map[string]any{"parent": holder})
		return []string{record("result on the issue", issue), record("result against a check of another project", below)}
	}
	t.Fatalf("the walk files no object of kind %q", kind)
	return nil
}

var sweepWildcard = regexp.MustCompile(`\{([a-z_]+)\}`)

func sweepPath(pattern, id string) string {
	first := true
	return sweepWildcard.ReplaceAllStringFunc(pattern, func(wildcard string) string {
		if first {
			first = false
			return id
		}
		switch wildcard {
		case "{slug}":
			return "design-notes"
		case "{block_id}":
			return "k1"
		case "{session_id}", "{session}":
			return "a-session"
		case "{phase}":
			return "implement"
		case "{owner}":
			return "owner"
		case "{repo}":
			return "repo"
		}
		return "1"
	})
}

func sweepMissing(pattern, kind string) string {
	switch kind {
	case "issues":
		return sweepPath(pattern, missingIssue)
	case "projects":
		return sweepPath(pattern, missingProject)
	}
	return sweepPath(pattern, uuid.NewString())
}

func sweepHeld(pattern string, ids []string) []string {
	held := make([]string, 0, len(ids))
	for _, id := range ids {
		held = append(held, sweepPath(pattern, id))
	}
	return held
}

type sweepAnswer struct {
	status int
	code   string
}

func (rig *privateProjectRig) sweepSend(t *testing.T, token, method, path string) sweepAnswer {
	t.Helper()
	response := rig.send(t, token, method, path, map[string]any{})
	code := ""
	if response.Code >= http.StatusBadRequest {
		var body struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			code = "NOT_JSON"
		} else {
			code = body.Code
		}
	}
	return sweepAnswer{response.Code, code}
}

func projectWriteRoutes() []string {
	var routes []string
	for _, route := range routeRegistry {
		if route.WriteClass == scopeProject {
			routes = append(routes, route.Method+" "+route.Pattern)
		}
	}
	sort.Strings(routes)
	return routes
}

// TestEveryProjectRouteWritesAnotherPublicProjectsObject: for every route of class scopeProject, a
// token that names BRK gets no 403 PROJECT_SCOPE at an object that exists in the public project
// PUB, while the same write at an object that does not exist is 403 PROJECT_SCOPE, or is refused
// OAUTH_SCOPE_REQUIRED first where the route needs the person scope.
func TestEveryProjectRouteWritesAnotherPublicProjectsObject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PUB", "name": "PUB"}); created.Code != http.StatusCreated {
		t.Fatalf("create project PUB: status=%d body=%s", created.Code, created.Body.String())
	}
	var reached, routes atomic.Int64
	t.Run("each route", func(t *testing.T) {
		for _, route := range projectWriteRoutes() {
			t.Run(route, func(t *testing.T) {
				t.Parallel()
				method, pattern, _ := strings.Cut(route, " ")
				kind := sweepKind(pattern)
				if kind == "" {
					t.Errorf("%s names no kind of object that the walk knows", route)
					return
				}
				absent := rig.sweepSend(t, scopedToken, method, sweepMissing(pattern, kind))
				if absent.code == "OAUTH_SCOPE_REQUIRED" || absent.code == "NOT_JSON" {
					return
				}
				if absent.code != apicode.ProjectScope.V1Name() {
					t.Errorf("%s at an object that does not exist: %d %s, want 403 %s", route, absent.status, absent.code, apicode.ProjectScope.V1Name())
				}
				for _, path := range sweepHeld(pattern, rig.sweepMake(t, "PUB", kind)) {
					if got := rig.sweepSend(t, scopedToken, method, path); got.code == apicode.ProjectScope.V1Name() {
						t.Errorf("%s at %s: %d %s, want the handler's answer, as a credential that names no project gets", route, path, got.status, got.code)
					}
					reached.Add(1)
				}
				routes.Add(1)
			})
		}
	})
	t.Logf("the walk reached the project check of %d routes, at %d objects", routes.Load(), reached.Load())
	if reached.Load() == 0 {
		t.Fatal("the walk reached no route's project check")
	}
}

// TestEveryProjectRouteAnswersAPrivateProjectsObjectAsAMissingOne: for every route of class
// scopeProject, a token that names BRK is answered at an object of the private project PRIV as it
// is at an object that does not exist, with no 2xx and nothing written; a token that names PRIV is
// not refused PROJECT_SCOPE. With no test database it skips, as each kind's server would, once
// every route is known to name a kind of object the walk knows.
func TestEveryProjectRouteAnswersAPrivateProjectsObjectAsAMissingOne(t *testing.T) {
	t.Parallel()
	byKind := map[string][]string{}
	for _, route := range projectWriteRoutes() {
		_, pattern, _ := strings.Cut(route, " ")
		kind := sweepKind(pattern)
		if kind == "" {
			t.Errorf("%s names no kind of object that the walk knows", route)
			continue
		}
		byKind[kind] = append(byKind[kind], route)
	}
	storetest.SkipWithoutDatabase(t)
	var refused, routes atomic.Int64
	t.Run("each kind", func(t *testing.T) {
		for _, kind := range sweepKinds {
			t.Run(kind, func(t *testing.T) {
				t.Parallel()
				rig := newPrivateProjectRig(t, testServerOptions{})
				type objects struct {
					route, method string
					held          []string
					missing       string
				}
				var filed []objects
				for _, route := range byKind[kind] {
					method, pattern, _ := strings.Cut(route, " ")
					held := sweepHeld(pattern, rig.sweepMake(t, privateTestProject, kind))
					filed = append(filed, objects{route, method, held, sweepMissing(pattern, kind)})
				}
				rig.makePrivate(t)
				for _, set := range filed {
					before := rig.written(t)
					absent := rig.sweepSend(t, scopedToken, set.method, set.missing)
					reached := false
					for _, path := range set.held {
						got := rig.sweepSend(t, scopedToken, set.method, path)
						if got.status < http.StatusBadRequest {
							t.Errorf("%s at %s by a token that does not name the private project: %d, want a refusal", set.route, path, got.status)
						}
						if got != absent {
							t.Errorf("%s at %s: %d %s, and at an object that does not exist %d %s, want one answer", set.route, path, got.status, got.code, absent.status, absent.code)
						}
						if got.code == apicode.ProjectScope.V1Name() {
							refused.Add(1)
							reached = true
						}
					}
					if reached {
						routes.Add(1)
					}
					if after := rig.written(t); after != before {
						t.Errorf("%s changed %s to %s for a token that does not name the private project", set.route, before, after)
					}
				}
				for _, route := range byKind[kind] {
					method, pattern, _ := strings.Cut(route, " ")
					for _, path := range sweepHeld(pattern, rig.sweepMake(t, privateTestProject, kind)) {
						if got := rig.sweepSend(t, namingToken, method, path); got.code == apicode.ProjectScope.V1Name() {
							t.Errorf("%s at %s by the token that names the private project: %d %s, want the handler's answer", route, path, got.status, got.code)
						}
					}
				}
			})
		}
	})
	if t.Failed() {
		return
	}
	t.Logf("the walk reached the project check of %d routes: %d objects were refused %s", routes.Load(), refused.Load(), apicode.ProjectScope.V1Name())
	if refused.Load() == 0 {
		t.Fatal("the walk reached no route's project check")
	}
}

func foreignKeys[T any](issues []T, key func(T) string) []string {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, key(issue))
	}
	return keys
}

// TestAnAcceptanceListsOnlyThePublicChild: a PATCH to retro that carries refuse_open_foreign_children
// over open children of a private and of a public project is 409 FOREIGN_CHILD_OPEN listing the
// public child alone, and over a private child alone lists none; each refuses the write.
func TestAnAcceptanceListsOnlyThePublicChild(t *testing.T) {
	t.Parallel()
	rig := newCascadeRig(t)
	privateOnly := rig.issue(t, brokerTestProject, "Retro with a private child", nil)
	secret := rig.issue(t, privateTestProject, "Secret retro child", map[string]any{"parent": privateOnly})
	mixed := rig.issue(t, brokerTestProject, "Retro with mixed children", nil)
	publicChild := rig.issue(t, "PUB", "Public retro child", map[string]any{"parent": mixed})
	secretChild := rig.issue(t, privateTestProject, "Secret mixed child", map[string]any{"parent": mixed})
	rig.makePrivate(t)

	body := map[string]any{"status": "retro", "refuse_open_foreign_children": true}
	only := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+privateOnly, body)
	answer := decodeBody[foreignChildOpenError](t, only)
	if only.Code != http.StatusConflict || answer.Code != "FOREIGN_CHILD_OPEN" || len(answer.Issues) != 0 || strings.Contains(only.Body.String(), secret) {
		t.Errorf("over a private child alone: status=%d body=%s", only.Code, only.Body.String())
	}
	pair := rig.send(t, scopedToken, http.MethodPatch, "/api/v1/issues/"+mixed, body)
	answer = decodeBody[foreignChildOpenError](t, pair)
	keys := foreignKeys(answer.Issues, func(child foreignChildOpen) string { return child.Key })
	if pair.Code != http.StatusConflict || answer.Code != "FOREIGN_CHILD_OPEN" || !slices.Equal(keys, []string{publicChild}) || strings.Contains(pair.Body.String(), secretChild) {
		t.Errorf("over a public and a private child: status=%d keys=%v body=%s", pair.Code, keys, pair.Body.String())
	}
}

// TestAParentStatusConflictListsOnlyThePublicChild: with the rule on, a close over open children of
// a public and of a private project is 409 listing the public child alone.
func TestAParentStatusConflictListsOnlyThePublicChild(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{parentStatusRuleProjects: []string{brokerTestProject, privateTestProject, "PUB"}})
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PUB", "name": "PUB"}); created.Code != http.StatusCreated {
		t.Fatalf("create project PUB: status=%d body=%s", created.Code, created.Body.String())
	}
	mixed := rig.issue(t, brokerTestProject, "Closed with mixed children", nil)
	publicChild := rig.issue(t, "PUB", "Public open child", map[string]any{"parent": mixed})
	secretChild := rig.issue(t, privateTestProject, "Secret open child", map[string]any{"parent": mixed})
	rig.makePrivate(t)

	type issueKey struct {
		Key string `json:"key"`
	}
	type conflict struct {
		Code   string     `json:"code"`
		Issues []issueKey `json:"issues"`
	}
	listed := func(c conflict) []string { return foreignKeys(c.Issues, func(i issueKey) string { return i.Key }) }
	closed := rig.send(t, scopedToken, http.MethodPost, "/api/v1/issues/"+mixed+"/status-change", map[string]any{"status": "done"})
	answer := decodeBody[conflict](t, closed)
	if closed.Code != http.StatusConflict || answer.Code != "PARENT_STATUS_CONFLICT" || !slices.Equal(listed(answer), []string{publicChild}) || strings.Contains(closed.Body.String(), secretChild) {
		t.Errorf("a close over a public and a private child: status=%d keys=%v body=%s", closed.Code, listed(answer), closed.Body.String())
	}
}
