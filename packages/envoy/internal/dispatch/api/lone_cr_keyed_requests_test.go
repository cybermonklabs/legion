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

// keyedRefusalBase makes afresh the objects an entry's route writes, and answers the route's
// ordinary request for the entry's branch, before the entry's field is placed in it.
type keyedRefusalBase func(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest

// keyedRefusalBaseOf is the base of entry's request: a request of the route's own where its route
// takes one, and else the route tour's step of the route, or of the /api/v2 route that takes the
// same write (keyedRefusalTwins). It answers false for a route this test builds no request for.
func keyedRefusalBaseOf(entry identifierEntry) (keyedRefusalBase, bool) {
	if own, held := keyedRefusalOwnBases[entry.Method+" "+entry.Pattern]; held {
		return own, true
	}
	return keyedRefusalStepBase(entry)
}

// keyedRefusalStepBase is the base of entry's request that a step of the route tour sends.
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

// keyedRefusalOrdinary is the base keyedRefusalStepBase builds for entry, for an own base whose
// special case entry is not.
func keyedRefusalOrdinary(t *testing.T, rig *keyedRefusalRig, entry identifierEntry) tourRequest {
	t.Helper()
	base, built := keyedRefusalStepBase(entry)
	if !built {
		t.Fatalf("no step of the route tour sends %s", entry.named())
	}
	return base(t, rig, entry)
}

// keyedRefusalStepName is the name of the route tour's step of method and version-free pattern
// that sends entry's branch: the step of the union arm the branch names (state:answered,
// kind:issue), or the step of a route whose steps write different members.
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
		// A default assignee is the person's to set, so a session writes the gated steps.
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

// keyedRefusalTwin is the /api/v2 route whose tour step sends a /api/v1 route's write, under its
// own pattern or body: the step of method and version-free pattern named name (or the one
// keyedRefusalStepName names), changed to the /api/v1 route's path and body.
type keyedRefusalTwin struct {
	method, pattern, name string
	change                func(t *testing.T, request tourRequest) tourRequest
}

// withoutState is a union arm's request as the /api/v1 route of that arm takes it: with no state.
func withoutState(t *testing.T, request tourRequest) tourRequest {
	t.Helper()
	return withoutBodyMember(t, request, "state")
}

// withoutBodyMember is request with its JSON body's member name taken out.
func withoutBodyMember(t *testing.T, request tourRequest, name string) tourRequest {
	t.Helper()
	body := bodyMapOf(t, request.Body)
	delete(body, name)
	request.Body = body
	return request
}

// keyedRefusalTwins are the /api/v1 routes whose write a /api/v2 route of another pattern takes.
// A /api/v1 route absent here takes the step of the /api/v2 route of its own method and pattern.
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

// keyedRefusalOwnBases are the bases of the routes no step of the route tour sends as an entry
// needs: the /api/v1 routes /api/v2 has none of, and the branches of a toured route whose request
// its step does not make (a multipart project upload, a result naming a screenshot, a session a
// group holds, the daemon's controller, a session's project, reword or agent mark).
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

// newIssueSettingsBase is a write of the deployment's new-issue settings, which the route tour
// takes no step of, under alice's sign-in: a label and a session for PUT, and an empty body for
// DELETE, whose actor is optional.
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

// keyedRefusalOwner makes the object request writes the session's own: the author of the post or
// the ask it corrects, the session of the result it retracts, the holder of the claim it releases,
// a follower or subscriber it removes. A session that names itself in a request of row 1 or row 3
// writes only its own, so its value, lone CR and all, is stored as a warning-build process stored
// it, before the request is sent.
type keyedRefusalOwner func(t *testing.T, rig *keyedRefusalRig, request tourRequest, session string)

// keyedRefusalOwners are the routes whose object a session must own to write it, by method and
// pattern.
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

// storedAs is the owner that runs statement with the request's path value param and the session.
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

// subscribes tells the tour's listener that session follows the topics under base.
func (rig *keyedRefusalRig) subscribes(session, base string) {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	rig.listener.interests[session] = []string{base + ".>"}
}

// acceptanceBase is a step route's request for entry's branch: on row 2, a person's, the
// acceptance of a pull request that alice, the assignee of a new issue, records
// (requireStepWriter), which on the commits route names the head it accepts of a run she made
// first; on any other row the route tour's step, the daemon's write.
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

// slugBase is a write to a document of an issue's or a project's own, which the path names by its
// owner's key and its slug.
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

// lens invokes a lens of kind on issue's spec, as alice.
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

// lensNodeBase is a write of body to a trade-off lens of a new issue's spec, as alice.
func lensNodeBase(body map[string]any) keyedRefusalBase {
	return func(t *testing.T, rig *keyedRefusalRig, _ identifierEntry) tourRequest {
		t.Helper()
		issue := rig.issue(t)
		lens := rig.lens(t, issue, "trade-off")
		return tourRequest{Path: map[string]string{"key": issue.Key, "id": lens.Address}, Body: maps.Clone(body), As: tourPerson("alice")}
	}
}

// settleBase is a settle of a trade-off lens of a new issue's spec that alice proposed, the one
// state a node is settled from. A caller with no person scope settles only a proposal of the
// author its credential proves, which the shared agent token proves for nobody, so row 1 sends
// alice's personal token that holds no scope, which proves her.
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

// inboxBase is a write of the Inbox through now named mark, narrowed to types where any are named.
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

// streamPublishBase is a frame replayed to a session of its own: the hook takes a session uuid.
func streamPublishBase(*testing.T, *keyedRefusalRig, identifierEntry) tourRequest {
	return tourRequest{
		Path: map[string]string{"session_id": uuid.NewString()}, Query: url.Values{"as": {"replay"}},
		Body: map[string]any{"v": 1, "events": []any{}}, As: tourPerson("alice"),
	}
}

// projectCreateBase is the route tour's project create, naming the person the project's unowned
// work lands on where the shared agent token, which acts for no person, creates it.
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

// marksBase is the route tour's mark write, its agent mark on the broker token's own session where
// that token writes it: a broker token acting for a session of its own marks no other session.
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

// rewordBase is the route tour's reword of an ask. A personal token's reword names its session in
// the body as well (rewordAsk resolves the body's actor first), so a `?session` sent by that token
// is paired with a body session, which placed writes as the query's value without its CR.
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

// askStateBase is the route tour's state write of an ask. On an unchanged branch the ask already
// stands in that state by alice's own same write, so the request is the equal write that changes
// nothing (putAskStateV2's no-op answer).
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
			// The ordinary request clears the controller, which only the project's daemon or a
			// credential holding the person scope may do (putProjectController), so the actor's
			// session is named under alice's personal token rather than the shared agent token.
			request.As = tourBearer(rig.approveToken)
		}
		return request
	}
	n := rig.sequence.Add(1)
	body := map[string]any{"session": fmt.Sprintf("session-keyed-controller-%d", n), "revision": n}
	if entry.Field == "status_session" {
		// A null session leaves status_session alone to name the controller.
		body["session"], body["status_session"] = nil, fmt.Sprintf("session-keyed-status-controller-%d", n)
	}
	return tourRequest{
		Path: map[string]string{"key": brokerTestProject},
		Body: body,
		As:   tourCaller{Token: keyedRefusalDaemonToken, Broker: rig.daemon},
	}
}

// cleanValueOf is the clean value of entry's field in request: the broker's or the daemon's own
// session for a branch whose act names it, the value the route's ordinary request already holds
// there, or one of the rig's own: for an actor of row 1, the session the tour's fixtures write as.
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

// heldValueOf is the value field holds in request's ordinary form, where the route's own request
// names one the route needs: the session it writes as, the path's session, a name, a check, a
// turn, a gate's document, a screenshot, a group's session.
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

// callerOf is the credential entry's branch sends its field under: the broker's token acting for
// its own session, whether the body names that session or another (its approve-only token on a
// route a box sign-in with approve may not call, since it creates or approves a credential), the
// Legion daemon's token admitted as the project's controller, alice's personal token holding
// person and approve, her token holding settings alone, on row 1 the bearer token the route's
// request chose or else the shared agent token a body names its session under, and the route's
// own otherwise.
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

// createsCredential is whether entry's route, or the state its branch writes, creates or approves
// a credential (apiRoute.CreatesCredential, CreatesCredentialStates).
func (rig *keyedRefusalRig) createsCredential(entry identifierEntry) bool {
	route := rig.mounted[entry.Method+" "+entry.Pattern]
	arm, _, _ := strings.Cut(entry.Branch, "/")
	state, isState := strings.CutPrefix(arm, "state:")
	return route.CreatesCredential || (isState && slices.Contains(route.CreatesCredentialStates, state))
}

// needsSettings is whether entry's route holds its writer to the settings scope, which a broker
// token holds nowhere: such a route admits that token only as its project's controller.
func (rig *keyedRefusalRig) needsSettings(entry identifierEntry) bool {
	route := rig.mounted[entry.Method+" "+entry.Pattern]
	return slices.Contains(route.OAuthScopes, model.ScopeSettings) || route.OAuthAlternative == controllerRule
}

// controllerSeeded names the broker token's own session, or the daemon token's on a branch of a
// credential that proves a session and holds no person scope, the controller of the project the
// request's path names, so the controller rule admits that token on a settings write. A daemon
// branch's request then presents a daemon token bound to that project alone, since a
// project-bound token's caller project must be the project the rule admits it on
// (projectControllerMatches).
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

// sessionActorOf is a body's actor naming the session id.
func sessionActorOf(id string) map[string]any {
	return map[string]any{"kind": "session", "id": id}
}

// actorText is the JSON of a body's actor naming the session id, as a multipart field or a query
// value carries it.
func actorText(t *testing.T, id string) string {
	t.Helper()
	encoded, err := json.Marshal(sessionActorOf(id))
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// placed is made with value in entry's field, under the credential entry's branch sends it.
func (rig *keyedRefusalRig) placed(t *testing.T, entry identifierEntry, made tourRequest, value string) tourRequest {
	t.Helper()
	request := cloneTourRequest(t, made)
	request.As = rig.callerOf(entry, request.As)
	return placeField(t, entry, request, value)
}

// placeField is request, a copy of its own, with value in entry's field.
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
		// The act names its session in the query. A route that also reads a body session takes
		// the one the query names once a CR before or after it is trimmed (actSessionFromBody);
		// every other route's body names none. A personal token's close of another session's
		// ask reaches the act only as a body session (askCloser), so it names the trimmed value,
		// or a session of its own where the trim leaves none.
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
		// The tour's recipient is live, so the broadcast has a session to reach either way.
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

// firstItem is the first member of body's items.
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

// bodyMapOf is a JSON body as a map of its members, a copy the caller may change.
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

// cloneTourRequest is request with its path, query, header and body copies of their own.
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
