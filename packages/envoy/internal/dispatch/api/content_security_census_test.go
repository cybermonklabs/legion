package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
)

type contentSurface struct {
	name    string
	roots   []string
	project []string
	issue   []string
}

var contentSurfaceManifest = []contentSurface{
	{name: "conversations", roots: []string{"asks", "comments", "messages", "broadcasts", "inbox"}, project: []string{"asks"}, issue: []string{"asks", "comments", "messages"}},
	{name: "documents", roots: []string{"artifacts"}, project: []string{"artifacts"}, issue: []string{"artifacts"}},
	{name: "sessions", roots: []string{"agents", "known-sessions"}},
	{name: "events", roots: []string{"events"}, issue: []string{"events"}},
	{name: "search", roots: []string{"search", "search-results", "search-coverage", "search-records", "related-checks", "related-check-stats", "near-copy-checks", "definitions", "words"}, project: []string{"related", "related-searches", "near-copy-checks"}},
	{name: "going", roots: []string{"going", "going-actions", "going-requests", "going-runs"}},
	{name: "checks", roots: []string{"handoffs", "results"}, project: []string{"results", "spec-sources"}, issue: []string{"results", "result-carries", "checks", "handoffs", "decisions"}},
	{name: "architecture", project: []string{"architecture", "architecture-source", "architecture-sources", "architecture-sync", "architecture-syncs"}},
	{name: "project-metadata", project: []string{"access", "membership", "controller", "privacy-state", "delivery-rank", "default-assignee", "gated-steps", "default-repository", "proven-sessions", "role-holders", "role-holder-set", "role-holder-session-set", "exclusion-roster"}, issue: []string{"role-holders", "role-holder-set", "role-holder-session-set"}},
	{name: "legion", roots: []string{"legion", "delivery-rank"}, project: []string{"legion", "legion-outages"}, issue: []string{"legion"}},
	{name: "design-gates", roots: []string{"design-gate-changes"}, issue: []string{"design-gates"}},
}

var contentOwnState = []string{"state", "issues", "agents", "documents", "threads", "replies", "answers", "agreements", "reviews", "asks", "inbox", "marks", "definitions"}

func contentRouteOwners(route apiRoute) []string {
	path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	parts := strings.Split(strings.Trim(path, "/"), "/")
	switch route.Method + " " + path {
	case "GET /issues/resolve":
		return []string{"issue-access-with-content-enrichment"}
	case "GET /issues/{key}/summary":
		return []string{"documents"}
	case "POST /issues/{key}/status-change", "GET /references/questions":
		return []string{"conversations"}
	}
	if strings.Contains(path, "~test") || strings.Contains(path, "/_test") {
		return []string{"test-hooks"}
	}
	if len(parts) >= 3 && parts[0] == "agents" && (parts[2] == "stream" || parts[2] == "interrupts") {
		return []string{"live-transport"}
	}
	if path == "/projects" || path == "/projects/{key}" {
		return []string{"project-metadata"}
	}
	if len(parts) >= 2 && parts[0] == "me" && slices.Contains(contentOwnState, parts[1]) {
		return []string{"user-issue-thread-state"}
	}
	if path == "/settings/architecture-sources" {
		return []string{"architecture"}
	}
	if path == "/settings/project-default-assignees" {
		return []string{"project-metadata"}
	}
	var owners []string
	for _, surface := range contentSurfaceManifest {
		if slices.Contains(surface.roots, parts[0]) ||
			(len(parts) >= 3 && parts[0] == "projects" && slices.Contains(surface.project, parts[2])) ||
			(len(parts) >= 3 && parts[0] == "issues" && slices.Contains(surface.issue, parts[2])) {
			owners = append(owners, surface.name)
		}
	}
	if len(owners) != 0 {
		return owners
	}
	if path == "/issues" || path == "/issues/{key}" || path == "/issues/{key}/tree" || path == "/issues/{key}/map" || path == "/issues/{key}/collaborators" {
		return []string{"issue-access-with-content-enrichment"}
	}
	switch path {
	case "/access/person", "/projects/{key}/membership":
		return []string{"project-metadata"}
	case "/access/projects/{key}/repositories":
		return []string{"sibling-repositories-graph-workflow"}
	}
	if len(parts) >= 3 && parts[0] == "issues" {
		switch parts[2] {
		case "claim", "status-writes", "parent-approvals":
			return []string{"sibling-issue-access"}
		case "attestations", "pull-request-attestations", "constraints", "coverage", "lenses", "nodes", "plans", "proposed", "pull-requests", "references", "risks", "runs", "step-tasks", "steps":
			return []string{"sibling-repositories-graph-workflow"}
		case "subscribers":
			return []string{"live-transport"}
		}
	}
	if len(parts) >= 3 && parts[0] == "projects" {
		switch parts[2] {
		case "issues", "labels":
			return []string{"sibling-issue-access"}
		case "plans":
			return []string{"sibling-repositories-graph-workflow"}
		}
	}
	switch parts[0] {
	case "access", "members", "people", "users", "credential-requests", "credential-grants", "machine-logins", "machine-login-lookups", "signins", "credentials", "whoami", "me":
		return []string{"sibling-issue-access"}
	case "repositories", "covered-repositories", "github", "deploys", "priorities", "references", "reference-reads", "reference-targets", "block-links", "lenses", "lens-kinds", "nodes", "merge-window", "merge-bot", "workflow-changes", "ci-reconcile", "ci-reconcile-passes", "ci-verification", "session-moves":
		return []string{"sibling-repositories-graph-workflow"}
	case "", "openapi", "schema", "block-schema", "limits", "limit-set", "settings", "request-keys", "dashboard", "dashboard-builds", "server-processes", "source-maps", "health", "live", "ws", "markdown-file-round-trips", "markdown-round-trips", "markdown":
		return []string{"deployment-or-live-transport"}
	}
	return nil
}

func contentSecurityRoute(route apiRoute) bool {
	owners := contentRouteOwners(route)
	return len(owners) == 1 && !strings.HasPrefix(owners[0], "sibling-") && owners[0] != "test-hooks" && owners[0] != "live-transport" && owners[0] != "deployment-or-live-transport"
}

func contentCensusSend(f *sightFixture, route apiRoute, call sightCall, login, body string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(route.Method, call.target, strings.NewReader(body))
	request.Header.Set("X-Dispatch-User", login)
	if route.Method != http.MethodGet {
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
	}
	response := httptest.NewRecorder()
	f.rig.handler.ServeHTTP(response, request)
	response.Header().Del(contracts.IdempotencyKeyHeader)
	return response
}

// The two lists repeat the project that the caller asked for, whether or not it exists (sightKnownLeaks).
func contentHeldMarkers(markers []string, route apiRoute, call sightCall, body string) []string {
<<<<<<< 05a4f6ee
	return heldMarkers(markers, call, withoutEchoedProjects(route, call, body))
}

func withoutEchoedProjects(route apiRoute, call sightCall, body string) string {
	if route.Method != http.MethodGet || !strings.HasSuffix(route.Pattern, "/related-check-stats") {
		return body
||||||| d853902591c6066fe414bd7f2036c97f2a665487
	if route.Method == http.MethodGet && strings.HasSuffix(route.Pattern, "/related-check-stats") {
		target, err := url.Parse(call.target)
		if err == nil {
			var answer map[string]json.RawMessage
			var projects []string
			if json.Unmarshal([]byte(body), &answer) == nil && json.Unmarshal(answer["project"], &projects) == nil &&
				slices.Equal(projects, target.Query()["project"]) {
				delete(answer, "project")
				if encoded, err := json.Marshal(answer); err == nil {
					body = string(encoded)
				}
			}
		}
=======
	if route.Method == http.MethodGet && (strings.HasSuffix(route.Pattern, "/related-check-stats") || route.Pattern == "/api/v1/near-copy-checks") {
		target, err := url.Parse(call.target)
		if err == nil {
			var answer map[string]json.RawMessage
			var projects []string
			if json.Unmarshal([]byte(body), &answer) == nil {
				if json.Unmarshal(answer["project"], &projects) != nil {
					projects = make([]string, 1)
					err = json.Unmarshal(answer["project"], &projects[0])
				}
				if err == nil && slices.Equal(projects, target.Query()["project"]) {
					delete(answer, "project")
					if encoded, err := json.Marshal(answer); err == nil {
						body = string(encoded)
					}
				}
			}
		}
>>>>>>> origin/legion/i19-e812
	}
	target, err := url.Parse(call.target)
	if err != nil {
		return body
	}
	var answer map[string]json.RawMessage
	var projects []string
	if json.Unmarshal([]byte(body), &answer) != nil || json.Unmarshal(answer["project"], &projects) != nil ||
		!slices.Equal(projects, target.Query()["project"]) {
		return body
	}
	delete(answer, "project")
	encoded, err := json.Marshal(answer)
	if err != nil {
		return body
	}
	return string(encoded)
}

func contentCensusSameAnswer(t *testing.T, route apiRoute, held, absent sightCall, hidden, missing *httptest.ResponseRecorder) {
	t.Helper()
	if hidden.Code != missing.Code || sightNormalized(hidden.Body.String(), held) != sightNormalized(missing.Body.String(), absent) ||
		!sightSameHeaders(hidden.Header(), held, missing.Header(), absent) {
		t.Errorf("%s %s hidden %s: %d %s; missing %s: %d %s", route.Method, route.Pattern,
			held.target, hidden.Code, hidden.Body, absent.target, missing.Code, missing.Body)
	}
}

func contentPathHeld(route apiRoute, call sightCall) bool {
	if call.short {
		return false
	}
	_, pathBound := sightStatements[route.ProjectOf]
	return pathBound
}

func contentAuthorizedControl(t *testing.T, tour *routeTour, f *sightFixture, route apiRoute) bool {
	t.Helper()
	name := route.Method + " " + route.Pattern
	if request, status, found := contentRouteFixture(t, tour, route); found {
		if strings.Contains(route.Pattern, "/messages/{id}/deliveries/{attempt}/") {
			settledMessageDelivery(t, tour.database, request.Path["id"], 1)
			seedExec(t, tour.database, "leave the settled attempt for the session to accept",
				`update message_deliveries set state = 'sent', error = null where message_id = $1::uuid and attempt = 1`, request.Path["id"])
		}
		if request.As.Cookie != nil {
			restore := compatibilityCommandSignIn(tour)
			defer restore()
		}
		response := tour.send(t, route, request, "")
		if response.Code != status {
			t.Errorf("authorized same-route control %s: %d %s, want %d", name, response.Code, response.Body, status)
			return false
		}
		if status >= http.StatusOK && status < http.StatusBadRequest {
			if route.Method == http.MethodGet {
				path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
				switch path {
				case "/me/agreements", "/me/reviews":
					var page struct {
						Rows []json.RawMessage `json:"rows"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil || len(page.Rows) == 0 {
						t.Errorf("authorized control %s has no seeded history row: %s", name, response.Body)
						return false
					}
				case "/references/questions":
					var questions referenceQuestions
					if err := json.Unmarshal(response.Body.Bytes(), &questions); err != nil || questions.Document != request.Query.Get("id") || len(questions.Questions) == 0 {
						t.Errorf("authorized control %s has no seeded question map: %s", name, response.Body)
						return false
					}
				case "/related-check-stats":
					var stats struct {
						Total int `json:"total"`
					}
					if err := json.Unmarshal(response.Body.Bytes(), &stats); err != nil || stats.Total == 0 {
						t.Errorf("authorized control %s has no seeded related check: %s", name, response.Body)
						return false
					}
				}
			}
			return true
		}
		if route.Method == http.MethodPost && strings.HasSuffix(route.Pattern, "/restores") && status == http.StatusConflict {
			if gateRefusalOf(response).Code != "RESTORE_NOT_AVAILABLE" {
				t.Errorf("restore control %s: %s, want RESTORE_NOT_AVAILABLE", name, response.Body)
				return false
			}
			readRoute := apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: strings.TrimSuffix(route.Pattern, "/restores")}}
			read := tour.send(t, readRoute, tourRequest{Path: request.Path, As: request.As}, "")
			if read.Code != http.StatusOK || !strings.Contains(read.Body.String(), request.Path["id"]) {
				t.Errorf("restore control does not read its same visible document: %d %s", read.Code, read.Body)
				return false
			}
			return true
		}
		return false
	}
	if route.Method != http.MethodGet {
		return false
	}
	emptyCalls := f.calls(route, f.empty)
	for index, call := range f.calls(route, f.hidden) {
		control := contentCensusSend(f, route, call, sightControl, "")
		if control.Code < http.StatusOK || control.Code >= http.StatusBadRequest {
			continue
		}
		if len(contentHeldMarkers(f.hiddenMarkers(), route, call, control.Body.String())) > 0 {
			return true
		}
		if len(call.sent) == 0 {
			outsider := contentCensusSend(f, route, call, sightOutsider, "")
			if control.Code != outsider.Code || control.Body.String() != outsider.Body.String() {
				return true
			}
			continue
		}
		if index < len(emptyCalls) {
			empty := contentCensusSend(f, route, emptyCalls[index], sightControl, "")
			if control.Code != empty.Code || f.asEmpty(control.Body.String()) != empty.Body.String() {
				return true
			}
		}
	}
	return false
}

func TestEveryContentRouteHasAnOwnerAndBehavioralCase(t *testing.T) {
	tour := newRouteTour(t)
	f := sightFixtureOn(t, sightTourRig(tour), func(f *sightFixture) { seedHiddenReads(t, tour, f) })
	nameHiddenNearCopy(t, f)
	f.empty = seedEmptyProject(t, f.rig)
	f.emptyValues = relationshipDeliveryEmptyValues(f)
	relationshipSightGraphValues(t, f, f.empty, f.emptyValues)
	awaitBackgroundWrites(t, f.rig.served)
	var owned []apiRoute
	surfaceHits := map[string]int{}
	for _, route := range f.rig.served.routes() {
		if route.Version == apiV1 && route.Successor.Pattern != "" {
			successor := apiRoute{routeRow: routeRow{Method: route.Successor.Method, Pattern: "/api/v2" + route.Successor.Pattern}}
			if contentSecurityRoute(successor) && !contentSecurityRoute(route) {
				t.Errorf("%s is assigned outside content but its mounted successor consumes allocated content", route.Method+" "+route.Pattern)
			}
		}
		name := route.Method + " " + route.Pattern
		owners := contentRouteOwners(route)
		if len(owners) != 1 {
			t.Errorf("%s has owners %v, want exactly one fixed allocation", name, owners)
			continue
		}
		surfaceHits[owners[0]]++
		if contentSecurityRoute(route) {
			owned = append(owned, route)
		}
	}
	for _, expected := range []string{"conversations", "documents", "sessions", "events", "search", "going", "checks", "architecture", "project-metadata", "legion", "design-gates", "user-issue-thread-state"} {
		if surfaceHits[expected] == 0 {
			t.Errorf("fixed content allocation %s matched no mounted route", expected)
		}
	}
	for _, login := range []string{sightOutsider, sightControl, sightRestricted} {
		response := dispatchRequest(t, tour.handler, http.MethodGet, "/api/v2/me", nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("warm the content census identity %s: %d %s", login, response.Code, response.Body)
		}
	}
	awaitBackgroundWrites(t, f.rig.served)
	awaitRelayAndOutboxIdle(t, f.rig.database)
	beforeWrites := databaseFingerprint(t, f.rig.database)
	for _, route := range owned {
		name := route.Method + " " + route.Pattern
		owner := contentRouteOwners(route)[0]
		if route.Sight == sightUnset || route.Sight == sightUntilPrivate {
			t.Errorf("%s (%s) has no enforced viewer boundary", name, owner)
		}
		if route.Method == http.MethodGet {
			if _, present := readRowDrives[name]; !present {
				if _, present := getWriteDrives[name]; !present {
					t.Errorf("%s has no mounted read fixture", name)
				}
			}
		}
		if route.Method != http.MethodGet {
			for _, call := range f.calls(route, f.hidden) {
				if !contentPathHeld(route, call) {
					continue
				}
				absent := f.missingCall(route, call)
				for _, body := range []string{routeProbeBody(route), "", "{"} {
					hidden := contentCensusSend(f, route, call, sightOutsider, body)
					missing := contentCensusSend(f, route, absent, sightOutsider, body)
					for _, marker := range contentHeldMarkers(f.hiddenMarkers(), route, call, hidden.Body.String()) {
						t.Errorf("%s exposes hidden marker %q: %d %s", name, marker, hidden.Code, hidden.Body)
					}
					contentCensusSameAnswer(t, route, call, absent, hidden, missing)
					if (body == "" || body == "{") && hidden.Code != http.StatusNotFound {
						t.Errorf("%s hidden target with body %q: %d %s, want missing before decoding or key claim", name, body, hidden.Code, hidden.Body)
					}
				}
			}
		}
	}
	awaitBackgroundWrites(t, f.rig.served)
	awaitRelayAndOutboxIdle(t, f.rig.database)
	assertUnchanged(t, "hidden content path writes", beforeWrites, databaseFingerprint(t, f.rig.database))

	for _, route := range owned {
		name := route.Method + " " + route.Pattern
		owner := contentRouteOwners(route)[0]
		t.Run(name, func(t *testing.T) {
			if route.Method == http.MethodGet {
				for _, call := range f.calls(route, f.hidden) {
					hidden := contentCensusSend(f, route, call, sightOutsider, "")
					scanned, scanCall, err := relationshipOwnMarkScan(route, call, hidden.Code, hidden.Body.Bytes(), f.hiddenSession)
					if err != nil {
						t.Errorf("%s own-mark scan: %v: %d %s", name, err, hidden.Code, hidden.Body)
					}
					for _, marker := range contentHeldMarkers(f.hiddenMarkers(), route, scanCall, f.withoutAddressCitedInVisibleText(scanned)) {
						t.Errorf("%s exposes hidden marker %q: %d %s", name, marker, hidden.Code, hidden.Body)
					}
					if contentPathHeld(route, call) {
						absent := f.missingCall(route, call)
						missing := contentCensusSend(f, route, absent, sightOutsider, "")
						contentCensusSameAnswer(t, route, call, absent, hidden, missing)
					}
				}
			}
			if !contentAuthorizedControl(t, tour, f, route) {
				t.Errorf("%s (%s) lacks a successful authorized behavioral control", name, owner)
			}
		})
	}
}
