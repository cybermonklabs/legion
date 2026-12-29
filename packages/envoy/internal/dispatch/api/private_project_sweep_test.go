package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

var sweepKinds = []string{"issues", "projects", "artifacts", "asks", "comments", "messages", "results"}

// sweepKind is the kind of the object that pattern names, empty where it names none that a sweep
// can make.
func sweepKind(pattern string) string {
	_, versioned, _ := strings.Cut(strings.TrimPrefix(pattern, "/api/"), "/")
	kind, object, _ := strings.Cut(versioned, "/")
	if !slices.Contains(sweepKinds, kind) || !strings.HasPrefix(object, "{") {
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

const sweepNotJSON = "NOT_JSON"

// ofARoute tells a route's own refusal from the mux's 404 of a path it does not serve, which is
// one answer at every object too.
func (answer sweepAnswer) ofARoute() bool { return answer.code != "" && answer.code != sweepNotJSON }

func (rig *privateProjectRig) sweepSend(t *testing.T, token, method, path string) sweepAnswer {
	t.Helper()
	response := rig.send(t, token, method, path, map[string]any{})
	code := ""
	if response.Code >= http.StatusBadRequest {
		var body struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
			code = sweepNotJSON
		} else {
			code = body.Code
		}
	}
	return sweepAnswer{response.Code, code}
}

func writesAProject(route apiRoute) bool {
	return route.Method != http.MethodGet && (route.Scope == scopeProject || route.Scope == scopeProjectInBody)
}

func projectWriteRoutes() []apiRoute {
	var routes []apiRoute
	for _, route := range composedTable(true) {
		if writesAProject(route) {
			routes = append(routes, route)
		}
	}
	slices.SortFunc(routes, func(a, b apiRoute) int { return strings.Compare(composedName(a), composedName(b)) })
	return routes
}

const (
	publicSweep  = "TestEveryProjectRouteWritesAnotherPublicProjectsObject"
	privateSweep = "TestEveryProjectRouteAnswersAPrivateProjectsObjectAsAMissingOne"
)

var sweepLeftOut = []struct {
	sweeps []string
	reason string
	routes []string
}{
	{
		sweeps: []string{publicSweep, privateSweep},
		reason: "its body names the project and its path no object; " +
			"TestAPrivateProjectsObjectAnswersAsAMissingObjectToAnotherProjectsToken sends it a private project",
		routes: []string{"POST /api/v1/issues", "POST /api/v2/going-requests", "POST /api/v2/issues"},
	},
	{
		sweeps: []string{publicSweep, privateSweep},
		reason: "its body names the issues and its path no object; " +
			"TestDeliveryRankOrderAnswersAnUnreadableIssueAsAMissingOne sends it a private project's issue",
		routes: []string{"POST /api/v1/delivery-rank", "POST /api/v2/delivery-rank"},
	},
	{
		sweeps: []string{publicSweep, privateSweep},
		reason: "it is a test hook, which the sweep's server does not mount",
		routes: []string{
			"DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
			"DELETE /api/v1/artifacts/{id}/_test/socket-pauses/{point}",
			"DELETE /api/v1/artifacts/{id}/_test/write-pauses/{point}",
			"DELETE /api/v2/_test/artifacts/{id}/live-write-pauses/{point}",
			"DELETE /api/v2/_test/artifacts/{id}/socket-pauses/{point}",
			"DELETE /api/v2/_test/artifacts/{id}/write-pauses/{point}",
			"POST /api/v1/artifacts/{id}/_test/block-cut",
			"POST /api/v1/artifacts/{id}/_test/delete-mark",
			"POST /api/v1/artifacts/{id}/_test/emptied-task",
			"POST /api/v1/artifacts/{id}/_test/hold-persistence",
			"POST /api/v1/artifacts/{id}/_test/newer-content",
			"POST /api/v1/artifacts/{id}/_test/outside-schema",
			"POST /api/v1/artifacts/{id}/_test/stored-version",
			"POST /api/v2/_test/artifacts/{id}/block-cut",
			"POST /api/v2/_test/artifacts/{id}/delete-mark",
			"POST /api/v2/_test/artifacts/{id}/emptied-task",
			"POST /api/v2/_test/artifacts/{id}/hold-persistence",
			"POST /api/v2/_test/artifacts/{id}/newer-content",
			"POST /api/v2/_test/artifacts/{id}/outside-schema",
			"POST /api/v2/_test/artifacts/{id}/stored-version",
			"PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point}",
			"PUT /api/v1/artifacts/{id}/_test/socket-pauses/{point}",
			"PUT /api/v1/artifacts/{id}/_test/write-pauses/{point}",
			"PUT /api/v2/_test/artifacts/{id}/live-write-pauses/{point}",
			"PUT /api/v2/_test/artifacts/{id}/socket-pauses/{point}",
			"PUT /api/v2/_test/artifacts/{id}/write-pauses/{point}",
		},
	},
	{
		sweeps: []string{publicSweep},
		reason: "it admits a project's daemon alone, and refuses the sweep's token before the project check; " +
			"TestANoticeRouteRequiresAProvenDaemon sends it the daemon of another project",
		routes: []string{"POST /api/v2/issues/{key}/notice-comments"},
	},
	{
		sweeps: []string{publicSweep},
		reason: "it needs the person scope, which the sweep's token does not hold, and refuses that token before the project check",
		routes: []string{
			"DELETE /api/v1/artifacts/{id}",
			"DELETE /api/v1/projects/{key}/access/persons/{email}",
			"DELETE /api/v2/artifacts/{id}",
			"DELETE /api/v2/projects/{key}/access/persons/{email}",
			"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep",
			"POST /api/v1/artifacts/{id}/rebuild",
			"POST /api/v1/artifacts/{id}/reviews",
			"POST /api/v1/artifacts/{id}/versions/{number}/reviews",
			"POST /api/v1/asks/{id}/answer",
			"POST /api/v1/asks/{id}/decline",
			"POST /api/v1/asks/{id}/instructed-rewrites",
			"POST /api/v1/asks/{id}/rewrites",
			"POST /api/v2/artifacts/{id}/rebuilds",
			"POST /api/v2/artifacts/{id}/reviews",
			"POST /api/v2/asks/{id}/instructed-rewrites",
			"POST /api/v2/asks/{id}/rewrites",
			"PUT /api/v1/asks/{id}/asked-of",
			"PUT /api/v1/projects/{key}/access",
			"PUT /api/v1/projects/{key}/access/persons/{email}",
			"PUT /api/v2/issues/{key}/decisions/{block_id}/state",
			"PUT /api/v2/projects/{key}/access",
			"PUT /api/v2/projects/{key}/access/persons/{email}",
		},
	},
}

// sweepVisits holds the sweep of t to every composed project write but those that sweepLeftOut
// leaves out of it, whose reasons it answers by route. A listed route that the sweep does reach is
// then no route of its class, and fails it.
func sweepVisits(t *testing.T) (*visits, map[string]string) {
	t.Helper()
	composed := map[string]bool{}
	for _, route := range projectWriteRoutes() {
		composed[composedName(route)] = true
	}
	leftOut := map[string]string{}
	for _, entry := range sweepLeftOut {
		for _, name := range entry.routes {
			if !composed[name] {
				t.Errorf("sweepLeftOut names %s, which is no composed write of a project", name)
			}
			if slices.Contains(entry.sweeps, t.Name()) {
				leftOut[name] = entry.reason
			}
		}
	}
	return visitsOf(t, true, func(route apiRoute) bool {
		return writesAProject(route) && leftOut[composedName(route)] == ""
	}), leftOut
}

// A route that admits the project's own daemon alone refuses another project's credential even
// where the project is public, and states no OwnProjectOnly.
func servesItsOwnProjectAlone(route apiRoute) bool {
	return route.OwnProjectOnly || route.Caller.Kind == callerProjectDaemon
}

// If this test fails because it is brittle, delete it.
func TestEveryProjectRouteWritesAnotherPublicProjectsObject(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	if created := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PUB", "name": "PUB"}); created.Code != http.StatusCreated {
		t.Fatalf("create project PUB: status=%d body=%s", created.Code, created.Body.String())
	}
	visits, leftOut := sweepVisits(t)
	var reached, routes atomic.Int64
	testcleanup.Add(t, func() {
		t.Logf("the walk reached the project check of %d routes, at %d objects", routes.Load(), reached.Load())
		if reached.Load() == 0 {
			t.Error("the walk reached no route's project check")
		}
	})
	// Each route is a direct child of the test: under a serial subtest, the routes' wait for a
	// parallel slot is charged to the test as its own time.
	for _, served := range projectWriteRoutes() {
		route, method, pattern := composedName(served), served.Method, served.Pattern
		t.Run("each route/"+route, func(t *testing.T) {
			t.Parallel()
			if reason := leftOut[route]; reason != "" {
				t.Logf("left out: %s", reason)
			}
			kind := sweepKind(pattern)
			if kind == "" {
				return
			}
			absent := rig.sweepSend(t, scopedToken, method, sweepMissing(pattern, kind))
			if !answersCode(absent.code, apicode.ProjectScope) {
				if leftOut[route] == "" {
					t.Errorf("%s at an object that does not exist: %d %s, want 403 %s, or the reason it is left out in sweepLeftOut",
						route, absent.status, absent.code, apicode.ProjectScope.V1Name())
				}
				return
			}
			for _, path := range sweepHeld(pattern, rig.sweepMake(t, "PUB", kind)) {
				if got := rig.sweepSend(t, scopedToken, method, path); answersCode(got.code, apicode.ProjectScope) != servesItsOwnProjectAlone(served) {
					t.Errorf("%s at %s: %d %s; refused %s = %v, want %v", route, path, got.status, got.code,
						apicode.ProjectScope.Name(), !servesItsOwnProjectAlone(served), servesItsOwnProjectAlone(served))
				}
				reached.Add(1)
			}
			visits.add(served)
			routes.Add(1)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestEveryProjectRouteAnswersAPrivateProjectsObjectAsAMissingOne(t *testing.T) {
	t.Parallel()
	byKind := map[string][]apiRoute{}
	for _, route := range projectWriteRoutes() {
		if kind := sweepKind(route.Pattern); kind != "" {
			byKind[kind] = append(byKind[kind], route)
		}
	}
	storetest.SkipWithoutDatabase(t)
	visits, leftOut := sweepVisits(t)
	var refused, routes atomic.Int64
	testcleanup.Add(t, func() {
		if t.Failed() {
			return
		}
		t.Logf("the walk reached the project check of %d routes: %d objects were refused %s", routes.Load(), refused.Load(), apicode.ProjectScope.V1Name())
		if refused.Load() == 0 {
			t.Error("the walk reached no route's project check")
		}
	})
	for _, kind := range sweepKinds {
		t.Run("each kind/"+kind, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateProjectRig(t, testServerOptions{})
			type objects struct {
				route   apiRoute
				held    []string
				missing string
			}
			var filed []objects
			for _, route := range byKind[kind] {
				missing := sweepMissing(route.Pattern, kind)
				if leftOut[composedName(route)] != "" {
					if rig.sweepSend(t, scopedToken, route.Method, missing).ofARoute() {
						visits.add(route)
					}
					continue
				}
				held := sweepHeld(route.Pattern, rig.sweepMake(t, privateTestProject, kind))
				filed = append(filed, objects{route, held, missing})
			}
			rig.makePrivate(t)
			for _, set := range filed {
				name, method := composedName(set.route), set.route.Method
				before := rig.written(t)
				absent := rig.sweepSend(t, scopedToken, method, set.missing)
				reached := false
				for _, path := range set.held {
					got := rig.sweepSend(t, scopedToken, method, path)
					if got.status < http.StatusBadRequest {
						t.Errorf("%s at %s by a token that does not name the private project: %d, want a refusal", name, path, got.status)
					}
					if got != absent {
						t.Errorf("%s at %s: %d %s, and at an object that does not exist %d %s, want one answer", name, path, got.status, got.code, absent.status, absent.code)
					}
					if answersCode(got.code, apicode.ProjectScope) {
						refused.Add(1)
						reached = true
					}
				}
				if reached {
					routes.Add(1)
				}
				if absent.ofARoute() {
					visits.add(set.route)
				}
				if after := rig.written(t); after != before {
					t.Errorf("%s changed %s to %s for a token that does not name the private project", name, before, after)
				}
			}
			for _, set := range filed {
				for _, path := range sweepHeld(set.route.Pattern, rig.sweepMake(t, privateTestProject, kind)) {
					if got := rig.sweepSend(t, namingToken, set.route.Method, path); answersCode(got.code, apicode.ProjectScope) {
						t.Errorf("%s at %s by the token that names the private project: %d %s, want the handler's answer", composedName(set.route), path, got.status, got.code)
					}
				}
			}
		})
	}
}

func foreignKeys[T any](issues []T, key func(T) string) []string {
	keys := make([]string, 0, len(issues))
	for _, issue := range issues {
		keys = append(keys, key(issue))
	}
	return keys
}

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
