package api

import (
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
)

func contentRouteFixture(t *testing.T, tour *routeTour, route apiRoute) (tourRequest, int, bool) {
	t.Helper()
	if route.Method != http.MethodGet {
		if setup := compatibilityExtraSetup(route); setup != nil {
			return setup(t, tour), route.Shape.Status, true
		}
	}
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
		if route.Version == apiV1 && route.Pattern == "/api/v1/asks/{id}" && step.Name == "a hand-on" {
			continue
		}
		request := compatibilityStepSetup(t, step)(t, tour)
		if route.Version == apiV1 {
			request = contentLegacyAdapt(t, tour, route, request)
		}
		if route.Method == http.MethodDelete && pattern == "/messages/{id}" {
			settledMessageDelivery(t, tour.database, request.Path["id"], 1)
		}
		for _, wildcard := range patternWildcards(route.Pattern) {
			if request.Path[wildcard] == "" {
				return tourRequest{}, 0, false
			}
		}
		status := step.Status
		if route.Version == apiV1 && !slices.ContainsFunc(route.Shape.Also, func(answer routeAnswer) bool { return answer.Status == status }) {
			status = route.Shape.Status
		}
		return request, status, true
	}
	return tourRequest{}, 0, false
}

func contentLegacyAdapt(t *testing.T, tour *routeTour, route apiRoute, request tourRequest) tourRequest {
	t.Helper()
	request.Path = maps.Clone(request.Path)
	request.Query = maps.Clone(request.Query)
	for name, values := range request.Query {
		request.Query[name] = slices.Clone(values)
	}
	if request.Path == nil {
		request.Path = map[string]string{}
	}
	if request.Query == nil {
		request.Query = url.Values{}
	}
	if route.Method != http.MethodGet && (route.Method != route.Successor.Method || strings.TrimPrefix(route.Pattern, "/api/v1") != route.Successor.Pattern) {
		if _, upload := request.Body.(tourUpload); !upload {
			request = compatibilityLegacyRequest(t, route, request)
		}
	}
	for successorName, binding := range route.Successor.Path {
		if strings.HasPrefix(binding, "{") && strings.HasSuffix(binding, "}") {
			name := strings.Trim(binding, "{}")
			if slices.Contains(patternWildcards(route.Pattern), name) {
				request.Path[name] = request.Path[successorName]
			} else {
				request.Query.Set(name, request.Path[successorName])
			}
		}
	}
	path := strings.TrimPrefix(route.Pattern, "/api/v1")
	switch path {
	case "/artifacts/{id}/changes":
		request.Query.Set("from", request.Query.Get("version_from"))
		request.Query.Set("to", request.Query.Get("version_to"))
		request.Query.Del("version_from")
		request.Query.Del("version_to")
	}
	if strings.HasSuffix(route.Pattern, "/reply") && request.As.Token == "" {
		request.As = tourBearer("agent-token")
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
		if route.Method == http.MethodPatch {
			request.Body = map[string]any{"pinned": true}
		}
		return ok(http.StatusOK)
	}
	if route.Method == http.MethodGet && path == "/going-runs/{id}/plan" {
		request = compatibilityCommandRun(false)(t, tour)
		request.Body = nil
		return ok(http.StatusOK)
	}
	if route.Method == http.MethodGet && path == "/related-check-stats" {
		issue := tour.issue(t)
		project := tour.projectOf(t, issue)
		seedExec(t, tour.database, "record the authorized related-check statistic", `
			insert into related_checks (project_key, source_kind, source_issue_key,
				actor_kind, actor_id, outcome, search, terms, keyword_ms, total_ms, related_count)
			values ($1, 'issue', $2, 'user', 'alice', 'found', 'keywords_only', array['tour'], 1, 2, 1)`,
			project, issue.Key)
		request.Query = url.Values{"project": {project}, "source_kind": {"issue"}}
		return ok(http.StatusOK)
	}
	if route.Version != apiV1 {
		return tourRequest{}, 0, false
	}
	switch {
	case path == "/asks/open":
		id := tour.document(t)
		tour.documentAsk(t, id)
		var project string
		if err := tour.database.Pool.QueryRow(t.Context(), `select project_key from artifacts where id = $1::uuid`, id).Scan(&project); err != nil {
			t.Fatal(err)
		}
		request.Query = url.Values{"project": {project}}
		return ok(http.StatusOK)
	case path == "/issues/resolve":
		request.Query = url.Values{"ref": {tour.issue(t).Key}}
		return ok(http.StatusOK)
	case path == "/issues/{key}/summary":
		request.Path["key"] = tour.issue(t).Key
		return ok(http.StatusOK)
	case path == "/references/questions":
		document := tour.issueDocument(t, tour.issue(t).Key, "question-map.md", ":::ask{#route-question}\nWhich way does the tour go?\n:::\n")
		request.Query = url.Values{"kind": {"artifact"}, "id": {document.ID}}
		return ok(http.StatusOK)
	case route.Method == http.MethodGet && (strings.HasPrefix(path, "/issues/{key}/artifacts/{slug}") || strings.HasPrefix(path, "/projects/{key}/artifacts/{slug}")):
		var id string
		if strings.HasPrefix(path, "/issues/") {
			issue := tour.issue(t)
			id, request.Path["key"] = issue.Document, issue.Key
		} else {
			id = tour.document(t)
			var project string
			if err := tour.database.Pool.QueryRow(t.Context(), `select project_key from artifacts where id = $1::uuid`, id).Scan(&project); err != nil {
				t.Fatal(err)
			}
			request.Path["key"] = project
		}
		request.Path["slug"], request.Path["number"] = tour.slugOf(t, id), fmt.Sprint(tour.latestVersion(t, id))
		return ok(http.StatusOK)
	case strings.HasPrefix(path, "/agents/{session_id}/artifacts/{slug}"):
		session := "session-content-files-" + uuid.NewString()[:8]
		file := tour.agentFile(t, session)
		request.Path = map[string]string{"session_id": session, "slug": file.Slug, "number": "1"}
		return ok(http.StatusOK)
	case path == "/me/documents/{id}/read" && route.Method == http.MethodGet:
		id := tour.document(t)
		requireTaken(t, "record the authorized document read", dispatchRequest(t, tour.handler, http.MethodPut,
			"/api/v1/me/documents/"+id+"/read", map[string]any{"version": 1}, "alice"), http.StatusOK)
		request.Path["id"] = id
		return ok(http.StatusOK)
	case path == "/me/agreements":
		routes := tour.served.routes()
		index := slices.IndexFunc(routes, func(route apiRoute) bool {
			return route.Method == http.MethodPut && route.Pattern == "/api/v1/asks/{id}/agreement"
		})
		if index < 0 {
			t.Fatal("the answer agreement route is not mounted")
		}
		agreementRoute := routes[index]
		agreement := compatibilityExtraSetup(agreementRoute)(t, tour)
		requireTaken(t, "record the authorized answer agreement", tour.send(t, agreementRoute, agreement, ""), http.StatusOK)
		request.Query = url.Values{"ask": {agreement.Path["id"]}}
		return ok(http.StatusOK)
	case path == "/me/reviews":
		issue := tour.issue(t)
		requireTaken(t, "record the authorized document review", dispatchRequest(t, tour.handler, http.MethodPost,
			"/api/v2/artifacts/"+issue.Document+"/reviews", map[string]any{"state": "approved"}, "alice"), http.StatusCreated)
		project, _, _ := strings.Cut(issue.Key, "-")
		request.Query = url.Values{"project": {project}}
		return ok(http.StatusOK)
	case route.Method == http.MethodPost && strings.HasPrefix(path, "/comments/{id}/") && slices.Contains([]string{"accept", "reject", "resolve", "reopen"}, strings.TrimPrefix(path, "/comments/{id}/")):
		action := strings.TrimPrefix(path, "/comments/{id}/")
		issue := tour.issue(t)
		switch action {
		case "accept":
			request.Path["id"] = tour.suggestion(t, issue, true)
		case "reject":
			request.Path["id"] = tour.suggestion(t, issue, false)
		case "reopen":
			request.Path["id"] = tour.resolvedComment(t, issue)
		default:
			request.Path["id"] = tour.comment(t, issue)
		}
		request.Body = map[string]any{}
		return ok(http.StatusOK)
	case route.Method == http.MethodPost && slices.Contains([]string{"/asks/{id}/answer", "/asks/{id}/decline", "/asks/{id}/resolve"}, path):
		request.Path["id"] = tour.ask(t, tour.issue(t))
		switch path {
		case "/asks/{id}/answer":
			request.Body = map[string]any{"text": "Yes.", "expected_edited_at": nil}
		case "/asks/{id}/decline":
			request.Body = map[string]any{"note": "Decide it yourself."}
		default:
			request.Body = map[string]any{"kind": "resolved", "reason": "Settled on the issue."}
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
	case path == "/me/asks/{id}/snooze" && route.Method == http.MethodPut:
		request.Path["id"] = tour.ask(t, tour.issue(t))
		request.Body = map[string]any{"snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339Nano)}
		return ok(http.StatusOK)
	case strings.HasPrefix(path, "/me/inbox/"):
		body := map[string]any{}
		if strings.Contains(path, "read") {
			body["read_through"] = time.Now().UTC().Format(time.RFC3339Nano)
		} else {
			body["dismiss_through"] = time.Now().UTC().Format(time.RFC3339Nano)
		}
		request.Body = body
		return ok(http.StatusOK)
	case path == "/asks/{id}/asked-of":
		request.Path["id"], request.Body = tour.ask(t, tour.issue(t)), map[string]any{"asked_of": "bob"}
		return ok(http.StatusOK)
	case strings.HasPrefix(path, "/projects/{key}/") && slices.Contains([]string{"default-assignee", "default-repository", "gated-steps", "proven-sessions"}, strings.TrimPrefix(path, "/projects/{key}/")):
		request.Path["key"] = tour.project(t)
		switch strings.TrimPrefix(path, "/projects/{key}/") {
		case "default-assignee":
			request.Body = map[string]any{"assignee": "alice"}
		case "default-repository":
			request.Body = map[string]any{"repo": "acme/widgets"}
		case "gated-steps":
			request.Body = map[string]any{"steps": []string{"spec"}}
		}
		return ok(http.StatusOK)
	case route.Method == http.MethodPost && strings.HasSuffix(path, "/architecture-source/sync") || route.Method == http.MethodPost && strings.HasSuffix(path, "/architecture-sources/sync") || route.Method == http.MethodPost && strings.HasSuffix(path, "/architecture-sources/{owner}/{repo}/sync"):
		project, repo := tour.architectureSource(t)
		owner, name, _ := strings.Cut(repo, "/")
		request.Path = map[string]string{"key": project, "owner": owner, "repo": name}
		base := "/repos/" + repo
		tour.github.answer(http.MethodGet, base, compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{"default_branch": "main"}))
		tour.github.answer(http.MethodGet, base+"/commits/main", func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/vnd.github.sha")
			_, _ = w.Write([]byte(shaOne))
		})
		tour.github.answer(http.MethodGet, base+"/git/trees/"+shaOne+":.dispatch",
			compatibilityLegacyGitHubJSON(http.StatusOK, map[string]any{"sha": shaArch, "truncated": false, "tree": []any{}}))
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
