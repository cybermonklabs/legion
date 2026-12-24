package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type keyedRefusalBase func(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest

func keyedRefusalBaseOf(entry identifierEntry) (keyedRefusalBase, bool) {
	if own, held := keyedRefusalOwnBases[entry.Method+" "+entry.Pattern]; held {
		return own, true
	}
	return keyedRefusalStepBase(entry)
}

func keyedRefusalStepBase(entry identifierEntry) (keyedRefusalBase, bool) {
	if pattern, v2 := strings.CutPrefix(entry.Pattern, "/api/v2"); v2 {
		return func(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
			return rig.step(t, entry.Method, pattern, keyedRefusalStepName(entry.Method, pattern, entry))
		}, true
	}
	pattern, v1 := strings.CutPrefix(entry.Pattern, "/api/v1")
	if !v1 {
		return nil, false
	}
	twin, held := keyedRefusalTwins[entry.Method+" "+entry.Pattern]
	if !held {
		twin = keyedRefusalTwin{method: entry.Method, pattern: pattern}
	}
	return func(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
		name := twin.name
		if name == "" {
			name = keyedRefusalStepName(twin.method, twin.pattern, entry)
		}
		request := rig.step(t, twin.method, twin.pattern, name)
		if twin.change != nil {
			request = twin.change(t, request)
		}
		return request
	}, true
}

func keyedRefusalOrdinary(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
	t.Helper()
	base, built := keyedRefusalStepBase(entry)
	if !built {
		t.Fatalf("no step of the route tour sends %s", entry.named())
	}
	return base(t, rig, entry)
}

func keyedRefusalStepName(method, pattern string, entry identifierEntry) string {
	arm, _, _ := strings.Cut(entry.Branch, "/")
	switch method + " " + pattern {
	case "POST /issues/{key}/artifacts":
		if strings.HasPrefix(arm, "multipart") {
			return "a file"
		}
	case "PATCH /asks/{id}":
		if arm == "asked_of" {
			return "a hand-on"
		}
		return "a reword"
	case "PATCH /me/marks":
		if arm == "filter" {
			return "the narrowing read"
		}
		return "named marks of several kinds"
	case "PATCH /projects/{key}":
		if arm == "proven_sessions" {
			return "its proven-sessions setting off, by a person"
		}
		if entry.Row == 1 {
			return "its gated steps, by the deployment's daemon"
		}
	case "PATCH /issues/{key}":
		if arm == "status-change" {
			return "move open descendants"
		}
		if entry.Field == "design_gates[].artifact_id" {
			return "its design gates alone"
		}
	}
	_, named, _ := strings.Cut(arm, ":")
	return named
}

type keyedRefusalTwin struct {
	method, pattern, name string
	change                func(t *testing.T, request tourRequest) tourRequest
}

func withoutState(t *testing.T, request tourRequest) tourRequest {
	t.Helper()
	return withoutBodyMember(t, request, "state")
}

func withoutBodyMember(t *testing.T, request tourRequest, name string) tourRequest {
	t.Helper()
	body := bodyMapOf(t, request.Body)
	delete(body, name)
	request.Body = body
	return request
}

var keyedRefusalTwins = map[string]keyedRefusalTwin{
	"POST /api/v1/artifacts/{id}/rebuild": {method: http.MethodPost, pattern: "/artifacts/{id}/rebuilds"},
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews": {
		method: http.MethodPost, pattern: "/artifacts/{id}/reviews", name: "guarded by the version read",
		change: func(t *testing.T, request tourRequest) tourRequest {
			body := bodyMapOf(t, request.Body)
			request.Path["number"] = fmt.Sprint(body["version"])
			return withoutBodyMember(t, request, "version")
		},
	},
	"POST /api/v1/asks/{id}/answer": {method: http.MethodPut, pattern: "/asks/{id}/state", name: "answered", change: withoutState},
	"POST /api/v1/asks/{id}/decline": {
		method: http.MethodPut, pattern: "/asks/{id}/state", name: "declined",
		change: func(t *testing.T, request tourRequest) tourRequest {
			request.Body = map[string]any{"note": bodyMapOf(t, request.Body)["reason"]}
			return request
		},
	},
	"POST /api/v1/asks/{id}/resolve": {
		method: http.MethodPut, pattern: "/asks/{id}/state", name: "resolved",
		change: func(t *testing.T, request tourRequest) tourRequest {
			body := bodyMapOf(t, request.Body)
			body["kind"] = body["state"]
			delete(body, "state")
			request.Body = body
			return request
		},
	},
	"POST /api/v1/comments/{id}/accept":               {method: http.MethodPut, pattern: "/comments/{id}/state", name: "accepted", change: withoutState},
	"POST /api/v1/comments/{id}/reject":               {method: http.MethodPut, pattern: "/comments/{id}/state", name: "rejected", change: withoutState},
	"POST /api/v1/comments/{id}/reopen":               {method: http.MethodPut, pattern: "/comments/{id}/state", name: "open", change: withoutState},
	"POST /api/v1/comments/{id}/resolve":              {method: http.MethodPut, pattern: "/comments/{id}/state", name: "resolved", change: withoutState},
	"POST /api/v1/comments/{id}/reply":                {method: http.MethodPost, pattern: "/comments/{id}/replies"},
	"POST /api/v1/messages/{id}/reply":                {method: http.MethodPost, pattern: "/messages/{id}/replies"},
	"POST /api/v1/credential-grants/{id}/revoke":      {method: http.MethodDelete, pattern: "/credential-grants/{id}"},
	"POST /api/v1/machine-logins/{id}/revoke":         {method: http.MethodDelete, pattern: "/machine-logins/{id}"},
	"POST /api/v1/signins/{id}/revoke":                {method: http.MethodDelete, pattern: "/me/signins/{id}"},
	"POST /api/v1/credential-requests/machine-lookup": {method: http.MethodPost, pattern: "/machine-login-lookups"},
	"POST /api/v1/credential-requests/{id}/approve": {
		method: http.MethodPut, pattern: "/credential-requests/{id}/state", name: "approved", change: withoutState,
	},
	"POST /api/v1/credential-requests/{id}/deny": {
		method: http.MethodPut, pattern: "/credential-requests/{id}/state", name: "denied", change: withoutState,
	},
	"POST /api/v1/credential-requests/{id}/dismiss": {
		method: http.MethodPut, pattern: "/credential-requests/{id}/state", name: "dismissed", change: withoutState,
	},
	"POST /api/v1/delivery/session-groups":       {method: http.MethodPost, pattern: "/session-groups"},
	"PATCH /api/v1/delivery/session-groups/{id}": {method: http.MethodPatch, pattern: "/session-groups/{id}"},
	"POST /api/v1/issues/{key}/claim":            {method: http.MethodPut, pattern: "/issues/{key}/claim"},
	"POST /api/v1/issues/{key}/handoffs/{phase}": {
		method: http.MethodPost, pattern: "/issues/{key}/handoffs",
		change: func(t *testing.T, request tourRequest) tourRequest {
			request.Path["phase"] = fmt.Sprint(bodyMapOf(t, request.Body)["phase"])
			return withoutBodyMember(t, request, "phase")
		},
	},
	"POST /api/v1/messages/{id}/deliveries/{attempt}/accept": {
		method: http.MethodPut, pattern: "/messages/{id}/deliveries/{attempt}/state", change: withoutState,
	},
	"POST /api/v1/results/{id}/retract": {method: http.MethodPut, pattern: "/results/{id}/state", change: withoutState},
}

var keyedRefusalOwnBases = map[string]keyedRefusalBase{
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":           keepDecisionBase,
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":             slugBase("issues", editBody),
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":           slugBase("projects", editBody),
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":          slugBase("issues", versionBody),
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":        slugBase("projects", versionBody),
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": premortemConvertBase,
	"POST /api/v1/issues/{key}/constraints":                        constraintBase,
	"POST /api/v1/issues/{key}/risks":                              riskBase,
	"POST /api/v1/issues/{key}/nodes/{id}/findings":                lensNodeBase(map[string]any{"text": "A finding the keyed test adds."}),
	"POST /api/v1/issues/{key}/nodes/{id}/pointers":                lensNodeBase(map[string]any{"kind": "has_kind", "action": "retarget", "from": "trade-off", "to": "botec"}),
	"POST /api/v1/issues/{key}/nodes/{id}/settle":                  settleBase,
	"POST /api/v1/issues/{key}/nodes/{id}/state":                   lensNodeBase(map[string]any{"state": "overtaken"}),
	"POST /api/v1/issues/{key}/status-change":                      statusChangeBase,
	"POST /api/v1/me/inbox/read":                                   inboxBase("read_through", nil),
	"POST /api/v1/me/inbox/read-by-type":                           inboxBase("read_through", []string{"comment"}),
	"POST /api/v1/me/inbox/dismiss-by-type":                        inboxBase("dismiss_through", []string{"comment"}),
	"POST /api/v1/me/inbox/dismiss":                                inboxDismissBase,
	"POST /api/v1/agents/{session_id}/stream/_test/publish":        streamPublishBase,
	"POST /api/v2/_test/agents/{session_id}/stream/publish":        streamPublishBase,
	"POST /api/v1/projects/{key}/artifacts":                        projectUploadBase,
	"POST /api/v2/projects/{key}/artifacts":                        projectUploadBase,
	"POST /api/v1/issues/{key}/results":                            screenshotResultBase,
	"POST /api/v2/issues/{key}/results":                            screenshotResultBase,
	"POST /api/v1/issues/{key}/results/dry-run":                    screenshotResultBase,
	"POST /api/v2/issues/{key}/results/dry-run":                    screenshotResultBase,
	"PATCH /api/v1/delivery/session-groups/{id}":                   groupMemberBase,
	"PATCH /api/v2/session-groups/{id}":                            groupMemberBase,
	"PUT /api/v2/projects/{key}/controller":                        controllerBase,
	"POST /api/v1/projects":                                        projectCreateBase,
	"POST /api/v2/projects":                                        projectCreateBase,
	"PATCH /api/v2/me/marks":                                       marksBase,
	"PATCH /api/v2/me/marks/{kind}/{id}":                           marksBase,
	"PATCH /api/v1/asks/{id}":                                      rewordBase,
	"PATCH /api/v2/asks/{id}":                                      rewordBase,
	"PUT /api/v2/asks/{id}/state":                                  askStateBase,
	"PUT /api/v2/issues/{key}/steps/{id}":                          acceptanceBase(false),
	"PUT /api/v2/issues/{key}/steps/{id}/commit-set":               acceptanceBase(true),
	"PUT /api/v2/settings/new-issue":                               newIssueSettingsBase,
	"DELETE /api/v2/settings/new-issue":                            newIssueSettingsBase,
}

func newIssueSettingsBase(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
	t.Helper()
	if entry.Method == http.MethodDelete {
		return tourRequest{Body: map[string]any{}, As: tourPerson("alice")}
	}
	n := rig.sequence.Add(1)
	return tourRequest{
		Body: map[string]any{"label": fmt.Sprintf("Keyed new-issue label %d", n), "session": fmt.Sprintf("session-keyed-new-issue-%d", n)},
		As:   tourPerson("alice"),
	}
}

type keyedRefusalOwner func(t *testing.T, rig *keyedRefusalRig, request tourRequest, session string)

var keyedRefusalOwners = map[string]keyedRefusalOwner{
	"PATCH /api/v1/comments/{id}":       storedAs(`update comments set author = jsonb_build_object('kind', 'session', 'id', $2::text) where id = $1::uuid`, "id"),
	"PATCH /api/v2/comments/{id}":       storedAs(`update comments set author = jsonb_build_object('kind', 'session', 'id', $2::text) where id = $1::uuid`, "id"),
	"DELETE /api/v2/comments/{id}":      storedAs(`update comments set author = jsonb_build_object('kind', 'session', 'id', $2::text) where id = $1::uuid`, "id"),
	"PUT /api/v2/comments/{id}/body":    storedAs(`update comments set author = jsonb_build_object('kind', 'session', 'id', $2::text) where id = $1::uuid`, "id"),
	"PATCH /api/v1/messages/{id}":       storedAs(`update messages set author = jsonb_build_object('kind', 'session', 'id', $2::text) where id = $1::uuid`, "id"),
	"PATCH /api/v2/messages/{id}":       storedAs(`update messages set author = jsonb_build_object('kind', 'session', 'id', $2::text) where id = $1::uuid`, "id"),
	"DELETE /api/v2/messages/{id}":      storedAs(`update messages set author = jsonb_build_object('kind', 'session', 'id', $2::text) where id = $1::uuid`, "id"),
	"PATCH /api/v1/asks/{id}":           storedAs(`update asks set author = jsonb_build_object('kind', 'session', 'id', $2::text) where id = $1::uuid`, "id"),
	"PATCH /api/v2/asks/{id}":           storedAs(`update asks set author = jsonb_build_object('kind', 'session', 'id', $2::text) where id = $1::uuid`, "id"),
	"POST /api/v1/results/{id}/retract": storedAs(`update check_results set session = $2 where id = $1::uuid`, "id"),
	"PUT /api/v2/results/{id}/state":    storedAs(`update check_results set session = $2 where id = $1::uuid`, "id"),
	"DELETE /api/v2/issues/{key}/claim": storedAs(
		`update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`, "key"),
	"DELETE /api/v1/asks/{id}/followers/{session_id}": storedAs(`
		insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)
		on conflict (ask_id, session_id) do update set session_id = excluded.session_id`, "id"),
	"DELETE /api/v2/asks/{id}/followers/{session_id}": storedAs(`
		insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)
		on conflict (ask_id, session_id) do update set session_id = excluded.session_id`, "id"),
	"DELETE /api/v2/issues/{key}/subscribers/{session_id}": func(_ *testing.T, rig *keyedRefusalRig, request tourRequest, session string) {
		rig.subscribes(session, issueSubscriberBase(request.Path["key"]))
	},
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": func(t *testing.T, rig *keyedRefusalRig, request tourRequest, session string) {
		t.Helper()
		var project, slug string
		if err := rig.database.Pool.QueryRow(t.Context(), `select project_key, slug from artifacts where id = $1`, request.Path["id"]).Scan(&project, &slug); err != nil {
			t.Fatalf("read the document %s: %v", request.Path["id"], err)
		}
		rig.subscribes(session, documentSubscriberBase(project, slug))
	},
}

func storedAs(statement, param string) keyedRefusalOwner {
	return func(t *testing.T, rig *keyedRefusalRig, request tourRequest, session string) {
		t.Helper()
		tag, err := rig.database.Pool.Exec(t.Context(), statement, request.Path[param], session)
		if err != nil {
			t.Fatalf("make %s %s the session's own: %v", param, request.Path[param], err)
		}
		if tag.RowsAffected() == 0 {
			t.Fatalf("no row of %s %s was made the session's own", param, request.Path[param])
		}
	}
}

func (rig *keyedRefusalRig) subscribes(session, base string) {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	rig.listener.interests[session] = []string{base + ".>"}
}

func acceptanceBase(commits bool) keyedRefusalBase {
	return func(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
		t.Helper()
		if entry.Row != 2 {
			return keyedRefusalOrdinary(t, rig, entry)
		}
		issue := rig.issue(t)
		id := uuid.NewString()
		request := tourRequest{Path: map[string]string{"key": issue.Key, "id": id}, Body: acceptanceBody(), As: tourPerson("alice")}
		if !commits {
			return request
		}
		made := dispatchRequest(t, rig.handler, http.MethodPut, "/api/v1/issues/"+issue.Key+"/steps/"+id, acceptanceBody(), "alice")
		if made.Code != http.StatusOK {
			t.Fatalf("alice's acceptance of %s: %d %s", issue.Key, made.Code, made.Body.String())
		}
		request.Body = map[string]any{"end_commit": hexOf("e")}
		return request
	}
}

func keepDecisionBase(t *testing.T, rig *keyedRefusalRig, _ identifierEntry) tourRequest {
	t.Helper()
	issue := rig.issue(t)
	block, sum := rig.decision(t, issue)
	var document string
	if err := rig.database.Pool.QueryRow(t.Context(), `select id::text from artifacts where issue_key = $1 and name = 'choices.md'`, issue.Key).Scan(&document); err != nil {
		t.Fatalf("read the document of %s's decision: %v", issue.Key, err)
	}
	return tourRequest{Path: map[string]string{"id": document, "block_id": block}, Body: map[string]any{"text_sha256": sum}, As: tourPerson("alice")}
}

func editBody() map[string]any {
	return map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line the keyed test adds."}}}
}

func versionBody() map[string]any {
	return map[string]any{"summary": "The version the keyed test names."}
}

func slugBase(owner string, body func() map[string]any) keyedRefusalBase {
	return func(t *testing.T, rig *keyedRefusalRig, _ identifierEntry) tourRequest {
		t.Helper()
		var key, slug string
		if owner == "issues" {
			key = rig.issue(t).Key
			slug = rig.issueDocument(t, key, "keyed-notes.md", "# Notes\n\nWhat the keyed test saw.\n").Slug
		} else {
			key = rig.project(t)
			document := createProjectDocument(t, rig.handler, key, "keyed-notes.md", "# Notes\n\nWhat the keyed test saw.\n")
			awaitSettled(t, rig.database, document.ID)
			slug = document.Slug
		}
		return tourRequest{Path: map[string]string{"key": key, "slug": slug}, Body: body(), As: tourPerson("alice")}
	}
}

func premortemConvertBase(t *testing.T, rig *keyedRefusalRig, _ identifierEntry) tourRequest {
	t.Helper()
	issue := rig.issue(t)
	capture := readPremortemCapture(t)
	document := uploadDocument(t, rig.handler, "/api/v1/issues/"+issue.Key, "keyed-premortem.md", capture.Document.Markdown)
	entries := make([]map[string]any, 0, len(capture.Risks))
	for _, risk := range capture.Risks {
		entries = append(entries, map[string]any{"risk": risk.Index, "checks": []string{}, "reason": fmt.Sprintf("Risk %d has no check.", risk.Index)})
	}
	return tourRequest{
		Path: map[string]string{"key": issue.Key, "slug": document.Artifact.Slug},
		Body: map[string]any{"prevented_by": entries}, As: tourPerson("alice"),
	}
}

func constraintBase(t *testing.T, rig *keyedRefusalRig, _ identifierEntry) tourRequest {
	t.Helper()
	return tourRequest{
		Path: map[string]string{"key": rig.issue(t).Key},
		Body: map[string]any{"standard": "RFC 9110", "reference": "section 9.2.2"}, As: tourPerson("alice"),
	}
}

func (rig *keyedRefusalRig) lens(t *testing.T, issue tourIssue, kind string) lensInvoked {
	t.Helper()
	invoked := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/lenses", map[string]any{
		"on": "dispatch://" + issue.Key + "/spec", "kind": kind,
	}, "alice")
	if invoked.Code != http.StatusCreated {
		t.Fatalf("invoke a %s lens on %s: %d %s", kind, issue.Key, invoked.Code, invoked.Body.String())
	}
	return decodeBody[lensInvoked](t, invoked)
}

func riskBase(t *testing.T, rig *keyedRefusalRig, _ identifierEntry) tourRequest {
	t.Helper()
	issue := rig.issue(t)
	premortem := rig.lens(t, issue, "pre-mortem")
	return tourRequest{
		Path: map[string]string{"key": issue.Key},
		Body: map[string]any{
			"lens": premortem.Address, "heading": "The migration locks the table.",
			"early_warning": "Writes queue.", "prevention": "Build the index concurrently.",
		},
		As: tourPerson("alice"),
	}
}

func lensNodeBase(body map[string]any) keyedRefusalBase {
	return func(t *testing.T, rig *keyedRefusalRig, _ identifierEntry) tourRequest {
		t.Helper()
		issue := rig.issue(t)
		lens := rig.lens(t, issue, "trade-off")
		return tourRequest{Path: map[string]string{"key": issue.Key, "id": lens.Address}, Body: maps.Clone(body), As: tourPerson("alice")}
	}
}

func settleBase(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
	t.Helper()
	request := lensNodeBase(map[string]any{})(t, rig, entry)
	proposed := dispatchRequest(t, rig.handler, http.MethodPost,
		"/api/v1/issues/"+request.Path["key"]+nodePath(request.Path["id"], "state"), map[string]any{"state": "proposed"}, "alice")
	if proposed.Code != http.StatusOK {
		t.Fatalf("propose the lens %s: %d %s", request.Path["id"], proposed.Code, proposed.Body.String())
	}
	if entry.Row == 1 {
		request.As = tourBearer(rig.scopelessToken)
	}
	return request
}

func statusChangeBase(t *testing.T, rig *keyedRefusalRig, _ identifierEntry) tourRequest {
	t.Helper()
	return tourRequest{Path: map[string]string{"key": rig.issue(t).Key}, Body: map[string]any{"status": "in_progress"}, As: tourPerson("alice")}
}

func inboxBase(mark string, types []string) keyedRefusalBase {
	return func(t *testing.T, rig *keyedRefusalRig, _ identifierEntry) tourRequest {
		t.Helper()
		rig.comment(t, rig.issue(t))
		body := map[string]any{mark: time.Now().UTC().Format(time.RFC3339Nano)}
		if types != nil {
			body["type"] = slices.Clone(types)
		}
		return tourRequest{Body: body, As: tourPerson("alice")}
	}
}

func inboxDismissBase(t *testing.T, rig *keyedRefusalRig, _ identifierEntry) tourRequest {
	t.Helper()
	row := inboxDismissReplyPrefix + rig.comment(t, rig.issue(t))
	return tourRequest{Body: dismissBody(t, rig.database, "alice", []string{row}), As: tourPerson("alice")}
}

func streamPublishBase(*testing.T, *keyedRefusalRig, identifierEntry) tourRequest {
	return tourRequest{
		Path: map[string]string{"session_id": uuid.NewString()}, Query: url.Values{"as": {"replay"}},
		Body: map[string]any{"v": 1, "events": []any{}}, As: tourPerson("alice"),
	}
}

func projectCreateBase(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
	t.Helper()
	request := keyedRefusalOrdinary(t, rig, entry)
	if entry.Row == 1 {
		body := bodyMapOf(t, request.Body)
		body["default_assignee"] = "alice"
		request.Body = body
	}
	return request
}

func marksBase(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
	t.Helper()
	request := keyedRefusalOrdinary(t, rig, entry)
	if !strings.HasSuffix(entry.Branch, "broker-own-session") {
		return request
	}
	if request.Path["kind"] == "agent" {
		request.Path["id"] = brokerTestSession
	}
	if request.Body == nil {
		return request
	}
	body := bodyMapOf(t, request.Body)
	items, _ := body["items"].([]any)
	for _, item := range items {
		if mark, _ := item.(map[string]any); mark["kind"] == "agent" {
			mark["id"] = brokerTestSession
		}
	}
	request.Body = body
	return request
}

func rewordBase(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
	t.Helper()
	request := keyedRefusalOrdinary(t, rig, entry)
	if entry.Field == "?session" && strings.HasPrefix(entry.Branch, "reword/") && strings.HasSuffix(entry.Branch, "person-token") {
		body := bodyMapOf(t, request.Body)
		body["actor"] = sessionActorOf("")
		request.Body = body
	}
	return request
}

func askStateBase(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
	t.Helper()
	request := keyedRefusalOrdinary(t, rig, entry)
	if !strings.Contains(entry.Branch, "/unchanged/") {
		return request
	}
	first := cloneTourRequest(t, request)
	first.As = tourPerson("alice")
	if written := rig.send(t, rig.route(t, entry.Method, entry.Pattern), first, ""); written.Code != http.StatusOK {
		t.Fatalf("put ask %s in the state first: %d %s", request.Path["id"], written.Code, written.Body.String())
	}
	return request
}

func projectUploadBase(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
	t.Helper()
	if !strings.HasPrefix(entry.Branch, "multipart") {
		return keyedRefusalOrdinary(t, rig, entry)
	}
	return tourRequest{
		Path: map[string]string{"key": rig.project(t)},
		Body: tourUpload{
			Fields: map[string]string{"name": "keyed-design.txt"}, Filename: "keyed-design.txt", ContentType: "text/plain",
			Content: []byte("A design the keyed test uploads.\n"),
		},
		As: tourPerson("alice"),
	}
}

func screenshotResultBase(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
	t.Helper()
	if entry.Field != "screenshots[]" {
		return keyedRefusalOrdinary(t, rig, entry)
	}
	issue := rig.issue(t)
	rig.issueDocument(t, issue.Key, "verification.md", tourChecks)
	shot := "dispatch://" + issue.Key + "/artifact/" + uploadImage(t, rig.handler, issue.Key, "shot.png", "pixels").Artifact.Slug
	return tourRequest{
		Path: map[string]string{"key": issue.Key},
		Body: resultBody("k1", "pass", headCommit, map[string]any{"screenshots": []string{shot}}), As: tourPerson("alice"),
	}
}

func groupMemberBase(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
	t.Helper()
	if entry.Field != "remove[]" {
		return keyedRefusalOrdinary(t, rig, entry)
	}
	n := rig.sequence.Add(1)
	member := fmt.Sprintf("session-keyed-member-%d", n)
	created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/delivery/session-groups", map[string]any{
		"name": fmt.Sprintf("keyed group %d", n), "sessions": []string{member, fmt.Sprintf("session-keyed-stays-%d", n)},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create a session group: %d %s", created.Code, created.Body.String())
	}
	group := decodeBody[struct {
		ID string `json:"id"`
	}](t, created)
	return tourRequest{Path: map[string]string{"id": group.ID}, Body: map[string]any{"remove": []string{member}}, As: tourPerson("alice")}
}

func controllerBase(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
	t.Helper()
	if entry.Branch != "daemon" {
		request := keyedRefusalOrdinary(t, rig, entry)
		if entry.Row == 1 {
			request.As = tourBearer(rig.approveToken)
		}
		return request
	}
	n := rig.sequence.Add(1)
	body := map[string]any{"session": fmt.Sprintf("session-keyed-controller-%d", n), "revision": n}
	if entry.Field == "status_session" {
		body["session"], body["status_session"] = nil, fmt.Sprintf("session-keyed-status-controller-%d", n)
	}
	return tourRequest{
		Path: map[string]string{"key": brokerTestProject},
		Body: body,
		As:   tourCaller{Token: keyedRefusalDaemonToken, Broker: rig.daemon},
	}
}

func (rig *keyedRefusalRig) cleanValueOf(entry identifierEntry, request tourRequest) string {
	if strings.HasSuffix(entry.Branch, "broker-own-session") {
		return brokerTestSession
	}
	if strings.HasSuffix(entry.Branch, "no-person-own-session") {
		return keyedRefusalDaemonSession
	}
	if entry.Branch == "own-session" {
		return request.Path["session_id"]
	}
	if held := heldValueOf(entry.Field, request); held != "" {
		return held
	}
	n := rig.sequence.Add(1)
	switch entry.Field {
	case "labels[]", "labels_add[]":
		return fmt.Sprintf("Keyed label %d", n)
	case "external_links[].url":
		return fmt.Sprintf("https://example.com/keyed/%d", n)
	case "url":
		return fmt.Sprintf("https://deploys.example/keyed/%d", n)
	case "config_fingerprint":
		return fmt.Sprintf("configuration-%d", n)
	case "pinned_items[]", "items[].pinned_items[]":
		return fmt.Sprintf("SIDE%06d-MARKER", n)
	case "name", "form:name", "?name":
		return fmt.Sprintf("keyed-notes-%d.md", n)
	case "actor.id", "form:actor", "?actor":
		if entry.Row == 1 {
			if entry.Pattern == "/api/v1/agents/{session_id}/artifacts" {
				return fmt.Sprintf("keyed-upload-actor-%d", n)
			}
			return tourSession
		}
	}
	return fmt.Sprintf("sidea%05dsideb%05d", n, n)
}

func heldValueOf(field string, request tourRequest) string {
	upload, multipartBody := request.Body.(tourUpload)
	if multipartBody {
		switch field {
		case "name", "form:name", "?name":
			return upload.Fields["name"]
		}
		return ""
	}
	body := map[string]any{}
	if encoded, err := json.Marshal(request.Body); err == nil {
		_ = json.Unmarshal(encoded, &body)
	}
	text := func(value any) string {
		held, _ := value.(string)
		return held
	}
	switch field {
	case "actor.id":
		actor, _ := body["actor"].(map[string]any)
		return text(actor["id"])
	case "path:session_id":
		return request.Path["session_id"]
	case "name", "fix_check", "turn_id", "session", "status_session":
		return text(body[field])
	case "design_gates[].artifact_id":
		gates, _ := body["design_gates"].([]any)
		if len(gates) > 0 {
			gate, _ := gates[0].(map[string]any)
			return text(gate["artifact_id"])
		}
	case "screenshots[]", "sessions[]", "remove[]":
		list, _ := body[strings.TrimSuffix(field, "[]")].([]any)
		if len(list) > 0 {
			return text(list[0])
		}
	}
	return ""
}

func (rig *keyedRefusalRig) callerOf(entry identifierEntry, own tourCaller) tourCaller {
	switch {
	case strings.HasSuffix(entry.Branch, "broker-own-session"), strings.HasSuffix(entry.Branch, "broker-other-session"):
		if rig.createsCredential(entry) {
			return tourCaller{Token: keyedRefusalApproveOnlyToken, Broker: rig.broker}
		}
		return tourCaller{Token: keyedRefusalBrokerToken, Broker: rig.broker}
	case strings.HasSuffix(entry.Branch, "no-person-own-session"), strings.HasSuffix(entry.Branch, "no-person-other-session"):
		return tourCaller{Token: keyedRefusalDaemonToken, Broker: rig.daemon}
	case strings.HasSuffix(entry.Branch, "no-person-token"):
		return tourBearer(rig.settingsOnlyToken)
	case strings.HasSuffix(entry.Branch, "person-token"):
		return tourBearer(rig.approveToken)
	case entry.Row == 1 && own.Token == "" && rig.needsSettings(entry):
		return tourBearer(rig.settingsToken)
	case entry.Row == 1 && own.Token == "":
		return tourBearer("agent-token")
	}
	return own
}

func (rig *keyedRefusalRig) createsCredential(entry identifierEntry) bool {
	route := rig.mounted[entry.Method+" "+entry.Pattern]
	arm, _, _ := strings.Cut(entry.Branch, "/")
	state, isState := strings.CutPrefix(arm, "state:")
	return route.CreatesCredential || (isState && slices.Contains(route.CreatesCredentialStates, state))
}

func (rig *keyedRefusalRig) needsSettings(entry identifierEntry) bool {
	route := rig.mounted[entry.Method+" "+entry.Pattern]
	return slices.Contains(route.OAuthScopes, model.ScopeSettings) || route.OAuthAlternative == controllerRule
}

func (rig *keyedRefusalRig) controllerSeeded(t *testing.T, entry identifierEntry, request tourRequest) tourRequest {
	t.Helper()
	project := request.Path["key"]
	session := brokerTestSession
	daemon := strings.HasSuffix(entry.Branch, "no-person-own-session") || strings.HasSuffix(entry.Branch, "no-person-other-session")
	switch {
	case project == "":
		return request
	case daemon:
		session = keyedRefusalDaemonSession
	case !strings.HasPrefix(entry.Branch, "broker-") && !strings.Contains(entry.Branch, "/broker-"):
		return request
	}
	seedExec(t, rig.database, "name "+session+" "+project+"'s controller", `insert into project_controllers
		(project_key, session, written_at, publication_revision, published_session) values ($1, $2, now(), 1, $2)
		on conflict (project_key) do update set session = excluded.session, published_session = excluded.published_session`,
		project, session)
	if daemon {
		token := keyedRefusalDaemonToken + "-" + project
		answer := liveDaemonToken(rig.daemon.jkt)
		answer.Projects = []string{project}
		rig.brokerTokens.Says(token, answer)
		request.As = tourCaller{Token: token, Broker: rig.daemon}
	}
	return request
}

func sessionActorOf(id string) map[string]any {
	return map[string]any{"kind": "session", "id": id}
}

func actorText(t *testing.T, id string) string {
	t.Helper()
	encoded, err := json.Marshal(sessionActorOf(id))
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func (rig *keyedRefusalRig) placed(t *testing.T, entry identifierEntry, made tourRequest, value string) tourRequest {
	t.Helper()
	request := cloneTourRequest(t, made)
	request.As = rig.callerOf(entry, request.As)
	return placeField(t, entry, request, value)
}

func placeField(t *testing.T, entry identifierEntry, request tourRequest, value string) tourRequest {
	t.Helper()
	if upload, multipartBody := request.Body.(tourUpload); multipartBody {
		switch entry.Field {
		case "form:actor":
			upload.Fields["actor"] = actorText(t, value)
		case "?actor":
			request.Query.Set("actor", actorText(t, value))
		case "name", "form:name":
			upload.Fields["name"] = value
		case "?name":
			request.Query.Set("name", value)
		default:
			t.Fatalf("%s names a field no multipart body of this test takes", entry.named())
		}
		request.Body = upload
		return request
	}
	body := bodyMapOf(t, request.Body)
	switch entry.Field {
	case "actor.id":
		body["actor"] = sessionActorOf(value)
		if entry.Branch == "own-session" {
			request.Path["session_id"] = value
		}
	case "?session":
		request.Query.Set("session", value)
		if actor, named := body["actor"].(map[string]any); named {
			actor["id"] = strings.Trim(value, "\r")
		} else if strings.Contains(entry.Branch, "other-session-ask/") && strings.HasSuffix(entry.Branch, "person-token") {
			closer := strings.Trim(value, "\r")
			if closer == "" {
				closer = "keyed-closing-session"
			}
			body["actor"] = sessionActorOf(closer)
		}
	case "items[].actor.id":
		firstItem(t, body)["actor"] = sessionActorOf(value)
	case "items[].pinned_items[]":
		firstItem(t, body)["pinned_items"] = []string{value}
	case "path:session_id":
		request.Path["session_id"] = value
	case "labels[]":
		body["labels"] = []string{value}
		delete(body, "labels_add")
	case "labels_add[]":
		body["labels_add"] = []string{value}
		delete(body, "labels")
	case "session_ids[]":
		body["session_ids"] = []string{tourRecipient, value}
	case "sessions[]", "add[]", "remove[]", "screenshots[]", "pinned_items[]":
		body[strings.TrimSuffix(entry.Field, "[]")] = []string{value}
	case "external_links[].url":
		body["external_links"] = []map[string]string{{"url": value}}
	case "design_gates[].artifact_id":
		body["design_gates"] = []map[string]string{{"step": "spec", "artifact_id": value}}
	case "name", "fix_check", "turn_id", "url", "config_fingerprint", "session", "status_session", "label":
		body[entry.Field] = value
	default:
		t.Fatalf("%s names a field this test does not place", entry.named())
	}
	if request.Body != nil || len(body) > 0 {
		request.Body = body
	}
	return request
}

func firstItem(t *testing.T, body map[string]any) map[string]any {
	t.Helper()
	items, _ := body["items"].([]any)
	if len(items) == 0 {
		t.Fatalf("the body %v holds no items", body)
	}
	item, ok := items[0].(map[string]any)
	if !ok {
		t.Fatalf("the body's first item %v is no object", items[0])
	}
	return item
}

func bodyMapOf(t *testing.T, body any) map[string]any {
	t.Helper()
	members := map[string]any{}
	if body == nil {
		return members
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode a body: %v", err)
	}
	if err := json.Unmarshal(encoded, &members); err != nil {
		t.Fatalf("the body %s is no JSON object: %v", encoded, err)
	}
	return members
}

func cloneTourRequest(t *testing.T, request tourRequest) tourRequest {
	t.Helper()
	request.Path = maps.Clone(request.Path)
	if request.Path == nil {
		request.Path = map[string]string{}
	}
	query := url.Values{}
	for name, values := range request.Query {
		query[name] = slices.Clone(values)
	}
	request.Query = query
	request.Header = request.Header.Clone()
	switch body := request.Body.(type) {
	case nil:
	case tourUpload:
		body.Fields = maps.Clone(body.Fields)
		if body.Fields == nil {
			body.Fields = map[string]string{}
		}
		request.Body = body
	default:
		request.Body = bodyMapOf(t, body)
	}
	return request
}
