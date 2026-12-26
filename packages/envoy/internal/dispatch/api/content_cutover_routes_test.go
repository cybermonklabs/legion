package api

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

func contentRouteFixture(t *testing.T, tour *routeTour, route apiRoute) (tourRequest, int, bool) {
	t.Helper()
	if request, status, found := contentLegacyFixture(t, tour, route); found {
		return request, status, true
	}
	pattern := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	method := route.Method
	if route.Version == apiV1 && !route.columns && route.Successor.Pattern != "" {
		pattern, method = route.Successor.Pattern, route.Successor.Method
	}
	steps := tourSteps()
	for _, step := range steps {
		if step.Method != method || step.Pattern != pattern || step.Status < 200 || step.Status >= 300 {
			continue
		}
		if pattern == "/comments/{id}/state" || pattern == "/asks/{id}/state" || pattern == "/me/marks/{kind}/{id}" {
			continue
		}
		request := compatibilityStepSetup(t, step)(t, tour)
		if route.Version == apiV1 {
			request = contentLegacyAdapt(t, tour, route, request)
		}
		for _, wildcard := range patternWildcards(route.Pattern) {
			if request.Path[wildcard] == "" {
				return tourRequest{}, 0, false
			}
		}
		return request, step.Status, true
	}
	return tourRequest{}, 0, false
}

func contentLegacyAdapt(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) tourRequest {
	t.Helper()
	request.Path = maps.Clone(request.Path)
	if request.Path == nil { request.Path = map[string]string{} }
	for successorName, binding := range route.Successor.Path {
		if strings.HasPrefix(binding, "{") && strings.HasSuffix(binding, "}") {
			request.Path[strings.TrimSuffix(strings.TrimPrefix(binding, "{"), "}")] = request.Path[successorName]
		}
	}
	if strings.HasSuffix(route.Pattern, "/reply") && request.As.Token == "" { request.As = tourBearer("agent-token") }
	if strings.Contains(route.Pattern, "/handoffs/{phase}") {
		if body, ok := request.Body.(map[string]any); ok {
			body = maps.Clone(body)
			request.Path["phase"], _ = body["phase"].(string)
			delete(body, "phase")
			request.Body = body
		}
	}
	if strings.Contains(route.Pattern, "/artifacts/{slug}/") {
		id := request.Path["id"]
		var issue, project, slug string
		if err := tour.database.Pool.QueryRow(t.Context(), `select coalesce(issue_key, ''), coalesce(project_key, ''), slug from artifacts where id = $1::uuid`, id).Scan(&issue, &project, &slug); err != nil { t.Fatal(err) }
		request.Path["slug"] = slug
		if strings.Contains(route.Pattern, "/projects/") { request.Path["key"] = project } else { request.Path["key"] = issue }
	}
	return request
}

func contentLegacyFixture(t *testing.T, tour *routeTour, route apiRoute) (tourRequest, int, bool) {
	t.Helper()
	path := strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/v1"), "/api/v2")
	alice := tourPerson("alice")
	request := tourRequest{As: alice, Path: map[string]string{}}
	ok := func(status int) (tourRequest, int, bool) { return request, status, true }
	if route.Method == http.MethodPost && path == "/artifacts/{id}/restores" {
		request.Path["id"] = tour.issue(t).Document
		return ok(http.StatusConflict)
	}
	if route.Method == http.MethodPut && path == "/comments/{id}/state" {
		request.Path["id"], request.Body = tour.comment(t, tour.issue(t)), map[string]any{"state": "resolved"}
		return ok(http.StatusOK)
	}
	if route.Method == http.MethodPut && path == "/asks/{id}/state" {
		request.Path["id"], request.Body = tour.ask(t, tour.issue(t)), map[string]any{"state": "answered", "text": "Yes.", "expected_edited_at": nil}
		return ok(http.StatusOK)
	}
	if path == "/me/marks/{kind}/{id}" {
		issue := tour.issue(t)
		request.Path["kind"], request.Path["id"] = "issue", issue.Key
		if route.Method == http.MethodPatch { request.Body = map[string]any{"pinned": true} }
		return ok(http.StatusOK)
	}
	if route.Version != apiV1 { return tourRequest{}, 0, false }
	switch {
	case route.Method == http.MethodPost && strings.HasPrefix(path, "/comments/{id}/") && slices.Contains([]string{"accept", "reject", "resolve", "reopen"}, strings.TrimPrefix(path, "/comments/{id}/")):
		action := strings.TrimPrefix(path, "/comments/{id}/")
		issue := tour.issue(t)
		switch action {
		case "accept": request.Path["id"] = tour.suggestion(t, issue, true)
		case "reject": request.Path["id"] = tour.suggestion(t, issue, false)
		case "reopen": request.Path["id"] = tour.resolvedComment(t, issue)
		default: request.Path["id"] = tour.comment(t, issue)
		}
		request.Body = map[string]any{}
		return ok(http.StatusOK)
	case route.Method == http.MethodPost && slices.Contains([]string{"/asks/{id}/answer", "/asks/{id}/decline", "/asks/{id}/resolve"}, path):
		request.Path["id"] = tour.ask(t, tour.issue(t))
		switch path {
		case "/asks/{id}/answer": request.Body = map[string]any{"text": "Yes.", "expected_edited_at": nil}
		case "/asks/{id}/decline": request.Body = map[string]any{"note": "Decide it yourself."}
		default: request.Body = map[string]any{"kind": "resolved", "reason": "Settled on the issue."}
		}
		return ok(http.StatusOK)
	case path == "/me/issues/{key}/state":
		request.Path["key"], request.Body = tour.issue(t).Key, map[string]any{"pinned": true}
		return ok(http.StatusOK)
	case path == "/me/agents/{session_id}/state":
		request.Path["session_id"], request.Body = tourRecipient, map[string]any{"pinned": true}
		return ok(http.StatusOK)
	case path == "/me/documents/{id}/read" && route.Method == http.MethodPut:
		request.Path["id"], request.Body = tour.issue(t).Document, map[string]any{"version": 1}
		return ok(http.StatusOK)
	case path == "/me/threads/{id}/read":
		request.Path["id"], request.Body = tour.comment(t, tour.issue(t)), map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}
		return ok(http.StatusNoContent)
	case strings.HasPrefix(path, "/me/asks/{id}/snooze"):
		request.Path["id"] = tour.ask(t, tour.issue(t))
		if route.Method == http.MethodPut { request.Body = map[string]any{"snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}; return ok(http.StatusOK) }
		return ok(http.StatusNoContent)
	case strings.HasPrefix(path, "/me/inbox/"):
		body := map[string]any{}
		if strings.Contains(path, "read") { body["read_through"] = time.Now().UTC().Format(time.RFC3339Nano) } else { body["dismiss_through"] = time.Now().UTC().Format(time.RFC3339Nano) }
		if strings.HasSuffix(path, "-by-type") { body["type"] = []string{"comment", "message"} }
		request.Body = body
		return ok(http.StatusOK)
	case path == "/asks/{id}/asked-of":
		request.Path["id"], request.Body = tour.ask(t, tour.issue(t)), map[string]any{"asked_of": "bob"}
		return ok(http.StatusOK)
	case path == "/asks/{id}/agreement":
		id := tour.ask(t, tour.issue(t))
		answer := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{"text": "Yes.", "expected_edited_at": nil}, "alice")
		if answer.Code != http.StatusOK { t.Fatalf("seed answer agreement: %d %s", answer.Code, answer.Body) }
		events := answerEventIDsOf(t, tour.database, id)
		if len(events) == 0 { t.Fatal("answered fixture has no answer event") }
		request.Path["id"], request.Body = id, map[string]any{"answer_event_id": events[len(events)-1], "agreed": true}
		return ok(http.StatusOK)
	case strings.HasPrefix(path, "/projects/{key}/") && slices.Contains([]string{"default-assignee", "default-repository", "gated-steps", "proven-sessions"}, strings.TrimPrefix(path, "/projects/{key}/")):
		request.Path["key"] = tour.project(t)
		switch strings.TrimPrefix(path, "/projects/{key}/") {
		case "default-assignee": request.Body = map[string]any{"assignee": "alice"}
		case "default-repository": request.Body = map[string]any{"repo": "acme/widgets"}
		case "gated-steps": request.Body = map[string]any{"steps": []string{"spec"}}
		}
		return ok(http.StatusOK)
	case strings.Contains(path, "/spec-sources/{owner}/{repo}"):
		project, repo := tour.architectureSource(t)
		owner, name, _ := strings.Cut(repo, "/")
		request.Path = map[string]string{"key": project, "owner": owner, "repo": name}
		request.Body = map[string]any{"branch": "main"}
		if route.Method == http.MethodDelete {
			saved := dispatchRequest(t, tour.handler, http.MethodPut, "/api/v1/projects/"+project+"/spec-sources/"+repo, request.Body, "alice")
			if saved.Code != http.StatusOK { t.Fatalf("seed spec source: %d %s", saved.Code, saved.Body) }
			request.Body = nil
			return ok(http.StatusNoContent)
		}
		return ok(http.StatusOK)
	case route.Method == http.MethodPost && strings.HasSuffix(path, "/architecture-source/sync") || route.Method == http.MethodPost && strings.HasSuffix(path, "/architecture-sources/sync") || route.Method == http.MethodPost && strings.HasSuffix(path, "/architecture-sources/{owner}/{repo}/sync"):
		project, repo := tour.architectureSource(t)
		owner, name, _ := strings.Cut(repo, "/")
		request.Path = map[string]string{"key": project, "owner": owner, "repo": name}
		return ok(http.StatusOK)
	case path == "/results/{id}/retract":
		request.Path["id"], request.Body = tour.result(t, tour.issue(t)), map[string]any{"reason": "Recorded against the wrong commit."}
		return ok(http.StatusCreated)
	case path == "/messages/{id}/deliveries/{attempt}/accept":
		request.Path = map[string]string{"id": tour.directMessage(t), "attempt": "1"}
		request.Body, request.As = map[string]any{"actor": map[string]any{"kind": "session", "id": tourRecipient}}, tourBearer("agent-token")
		return ok(http.StatusOK)
	case path == "/issues/{key}/design-gates":
		issue := tour.issue(t)
		request.Path["key"], request.Body = issue.Key, map[string]any{"gates": []map[string]string{{"step": "spec", "artifact_id": issue.Document}}}
		return ok(http.StatusOK)
	}
	return tourRequest{}, 0, false
}

