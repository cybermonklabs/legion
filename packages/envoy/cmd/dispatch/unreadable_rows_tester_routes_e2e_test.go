//go:build e2e

package main

// The routes of the proof: each request's route, the row it takes and the body it sends, what it
// answers for an id no row holds, and the keys and bodies of its kept and refused requests.

import (
	"net/http"
	"strings"
	"testing"
)

// unreadableSeed is the row a route takes, written by the owner before the project turns private.
type unreadableSeed int

const (
	unreadableComment unreadableSeed = iota
	unreadableSuggestion
	// unreadableResolved is a resolved thread, the one a reopen takes.
	unreadableResolved
	unreadableMessage
	unreadableResult
	// unreadablePrivateCheck is a result recorded on a public child issue against its private
	// parent's check.
	unreadablePrivateCheck
	unreadableAsk
)

// unreadableRoute is one request of the proof: a body its handler takes from a caller that may
// write the row, so that only whether the row exists and may be read tells two requests apart.
type unreadableRoute struct {
	label, method, pattern string
	// arm names the body's kind where one route takes several: a state, or a PATCH's write.
	arm  string
	seed unreadableSeed
	body map[string]any
	// actor is a body that takes actor, where a credential that proves no session names its own.
	actor bool
	// personScope is a /api/v1 route that declares the person scope. A project-scoped token holds
	// none, and the scope gate runs outside the project check (server.go's routeLayers), so it
	// answers that token 403 OAUTH_SCOPE_REQUIRED for a missing id and for a row alike.
	personScope bool
	// ifMatch is the body PUT, held to the ETag its editor read.
	ifMatch bool
	// refused is a body the route's decoder refuses: a state no arm declares on a /api/v2 state
	// route, and elsewhere a member of the wrong JSON type, which the /api/v2 decoder and the
	// /api/v1 handler's decode both refuse.
	refused string
	// delegation is a route the delegation policy admits (delegationAdmits): a delegated token
	// passes the limited-token gate there and is answered at the project gate.
	delegation bool
	// approve is a route the limited-token gate lets an approve-only token through: an ask's
	// answer, whose /api/v1 declaration states ApproveOnly, and the /api/v2 state route that
	// answers it (approveList, applyApprovePolicy), which refuses that token any state but its
	// ApproveState later.
	approve bool
}

func (route unreadableRoute) name() string {
	name := route.method + " " + route.pattern
	if route.arm != "" {
		name += " " + route.arm
	}
	if route.seed == unreadablePrivateCheck {
		name += " (its check's issue private)"
	}
	return name
}

func (route unreadableRoute) version() string {
	if strings.HasPrefix(route.pattern, "/api/v2/") {
		return "v2"
	}
	return "v1"
}

func (route unreadableRoute) path(id string) string {
	return strings.Replace(route.pattern, "{id}", id, 1)
}

// missingAnswer is the status and code the route answers caller for an id no row holds: each
// version's own missing row, and 403 PROJECT_SCOPE for a token that names a project.
func (route unreadableRoute) missingAnswer(caller unreadableCaller) (int, string) {
	switch {
	case caller.delegated:
		return http.StatusForbidden, "DELEGATION_ONLY_TOKEN"
	case caller.scoped && route.personScope:
		return http.StatusForbidden, "OAUTH_SCOPE_REQUIRED"
	case caller.scoped:
		return http.StatusForbidden, "PROJECT_SCOPE"
	}
	v1 := route.version() == "v1"
	switch route.seed {
	case unreadableResult, unreadablePrivateCheck:
		return http.StatusNotFound, "RESULT_NOT_FOUND"
	case unreadableMessage:
		if !v1 {
			return http.StatusNotFound, "MESSAGE_NOT_FOUND"
		}
	case unreadableAsk:
		if !v1 {
			return http.StatusNotFound, "ASK_NOT_FOUND"
		}
	default:
		if !v1 {
			return http.StatusNotFound, "COMMENT_NOT_FOUND"
		}
	}
	return http.StatusNotFound, "NOT_FOUND"
}

// missingMessage is the error message the route answers caller for an id no row holds, where the
// proof holds the message too: a token naming a project, outside the scope gate's refusal.
func (route unreadableRoute) missingMessage(caller unreadableCaller) string {
	switch {
	case caller.delegated && route.delegation:
		return unreadableDelegationOutside
	case caller.delegated:
		return unreadableDelegationRoute
	case caller.scoped && !route.personScope:
		return unreadableScopeRefusal(caller.project)
	}
	return ""
}

// unreadableScopeRefusal is the project gate's refusal of a write that resolves to no project, to
// a token naming project (outsideProjectScopeError).
func unreadableScopeRefusal(project string) string {
	return "this request's credential names project " + project + ", and this write resolves to no project"
}

// bodyFor is the route's body as caller sends it: a personal token proves no session, so it names
// the acting session wherever the body takes one.
func (route unreadableRoute) bodyFor(t *testing.T, caller unreadableCaller) string {
	t.Helper()
	fields := map[string]any{}
	for name, value := range route.body {
		fields[name] = value
	}
	if caller.namesActor && route.actor {
		fields["actor"] = map[string]string{"kind": "session", "id": e2eSession}
	}
	if len(fields) == 0 {
		return ""
	}
	return unreadableJSON(t, fields)
}

// unreadableRoutes are the /api/v1 write routes whose workers a /api/v2 route shares, each beside
// its /api/v2 twins.
var unreadableRoutes = []unreadableRoute{
	// The comment edit (editCommentAs).
	{label: "v1-comment-edit", method: http.MethodPatch, pattern: "/api/v1/comments/{id}", seed: unreadableComment,
		body: map[string]any{"body": "The proof's edit of the comment."}, actor: true, refused: `{"body":7}`},
	{label: "v2-comment-edit", method: http.MethodPatch, pattern: "/api/v2/comments/{id}", seed: unreadableComment,
		body: map[string]any{"body": "The proof's edit of the comment."}, actor: true, refused: `{"body":7}`},
	{label: "v2-comment-body", method: http.MethodPut, pattern: "/api/v2/comments/{id}/body", seed: unreadableComment,
		body: map[string]any{"body": "The proof's body of the comment."}, actor: true, ifMatch: true, refused: `{"body":7}`},
	// The comment delete (deleteCommentAs).
	{label: "v1-comment-delete", method: http.MethodDelete, pattern: "/api/v1/comments/{id}", seed: unreadableComment, actor: true,
		refused: `{"actor":7}`},
	{label: "v2-comment-delete", method: http.MethodDelete, pattern: "/api/v2/comments/{id}", seed: unreadableComment, actor: true,
		refused: `{"actor":7}`},
	// The resolve, accept and reject (commentActionAs) and the reopen (reopenCommentAs). The
	// delegation admits a thread's resolution: the /api/v1 resolve and its /api/v2 state route.
	{label: "v1-comment-resolve", method: http.MethodPost, pattern: "/api/v1/comments/{id}/resolve", seed: unreadableComment, actor: true,
		refused: `{"actor":7}`, delegation: true},
	{label: "v2-comment-resolved", method: http.MethodPut, pattern: "/api/v2/comments/{id}/state", arm: "resolved",
		seed: unreadableComment, body: map[string]any{"state": "resolved"}, actor: true, refused: unreadableNoState, delegation: true},
	{label: "v1-comment-accept", method: http.MethodPost, pattern: "/api/v1/comments/{id}/accept", seed: unreadableSuggestion, actor: true,
		refused: `{"actor":7}`},
	{label: "v2-comment-accepted", method: http.MethodPut, pattern: "/api/v2/comments/{id}/state", arm: "accepted",
		seed: unreadableSuggestion, body: map[string]any{"state": "accepted"}, actor: true, refused: unreadableNoState, delegation: true},
	{label: "v1-comment-reject", method: http.MethodPost, pattern: "/api/v1/comments/{id}/reject", seed: unreadableSuggestion, actor: true,
		refused: `{"actor":7}`},
	{label: "v2-comment-rejected", method: http.MethodPut, pattern: "/api/v2/comments/{id}/state", arm: "rejected",
		seed: unreadableSuggestion, body: map[string]any{"state": "rejected"}, actor: true, refused: unreadableNoState, delegation: true},
	{label: "v1-comment-reopen", method: http.MethodPost, pattern: "/api/v1/comments/{id}/reopen", seed: unreadableResolved, actor: true,
		refused: `{"actor":7}`},
	{label: "v2-comment-open", method: http.MethodPut, pattern: "/api/v2/comments/{id}/state", arm: "open",
		seed: unreadableResolved, body: map[string]any{"state": "open"}, actor: true, refused: unreadableNoState, delegation: true},
	// The message edit and delete (editMessageAs, deleteMessageAs).
	{label: "v1-message-edit", method: http.MethodPatch, pattern: "/api/v1/messages/{id}", seed: unreadableMessage,
		body: map[string]any{"body": "The proof's edit of the message."}, actor: true, refused: `{"body":7}`},
	{label: "v2-message-edit", method: http.MethodPatch, pattern: "/api/v2/messages/{id}", seed: unreadableMessage,
		body: map[string]any{"body": "The proof's edit of the message."}, actor: true, refused: `{"body":7}`},
	{label: "v1-message-delete", method: http.MethodDelete, pattern: "/api/v1/messages/{id}", seed: unreadableMessage, actor: true,
		refused: `{"actor":7}`},
	{label: "v2-message-delete", method: http.MethodDelete, pattern: "/api/v2/messages/{id}", seed: unreadableMessage, actor: true,
		refused: `{"actor":7}`},
	// The retraction (retractCheckResultAs), of a result of the private issue and of a result of a
	// public child recorded against the private issue's check.
	{label: "v1-result-retract", method: http.MethodPost, pattern: "/api/v1/results/{id}/retract", seed: unreadableResult,
		body: map[string]any{"reason": "The proof retracts the result."}, actor: true, refused: `{"reason":7}`},
	{label: "v2-result-retracted", method: http.MethodPut, pattern: "/api/v2/results/{id}/state", arm: "retracted", seed: unreadableResult,
		body: map[string]any{"state": "retracted", "reason": "The proof retracts the result."}, actor: true, refused: unreadableNoState},
	{label: "v1-result-retract-private-check", method: http.MethodPost, pattern: "/api/v1/results/{id}/retract", seed: unreadablePrivateCheck,
		body: map[string]any{"reason": "The proof retracts the result."}, actor: true, refused: `{"reason":7}`},
	{label: "v2-result-retracted-private-check", method: http.MethodPut, pattern: "/api/v2/results/{id}/state", arm: "retracted",
		seed: unreadablePrivateCheck, body: map[string]any{"state": "retracted", "reason": "The proof retracts the result."}, actor: true,
		refused: unreadableNoState},
	// The reword (rewordAsk) and the hand-on (handAskOn).
	{label: "v1-ask-edit", method: http.MethodPatch, pattern: "/api/v1/asks/{id}", seed: unreadableAsk,
		body: map[string]any{"question": "Does the proof's reworded ask stay hidden?"}, actor: true, refused: `{"question":7}`},
	{label: "v2-ask-edit", method: http.MethodPatch, pattern: "/api/v2/asks/{id}", arm: "question", seed: unreadableAsk,
		body: map[string]any{"question": "Does the proof's reworded ask stay hidden?"}, actor: true, refused: `{"question":7}`},
	{label: "v1-ask-asked-of", method: http.MethodPut, pattern: "/api/v1/asks/{id}/asked-of", seed: unreadableAsk,
		body: map[string]any{"asked_of": e2ePerson}, personScope: true, refused: `{"asked_of":7}`},
	{label: "v2-ask-asked-of", method: http.MethodPatch, pattern: "/api/v2/asks/{id}", arm: "asked_of", seed: unreadableAsk,
		body: map[string]any{"asked_of": e2ePerson}, refused: `{"asked_of":7}`},
	// The close (recordResolution), the answer (recordAnswer) and the decline (recordDecline).
	{label: "v1-ask-resolve", method: http.MethodPost, pattern: "/api/v1/asks/{id}/resolve", seed: unreadableAsk,
		body: map[string]any{"kind": "resolved", "reason": "The proof settles the ask."}, actor: true, refused: `{"kind":7,"reason":7}`},
	{label: "v2-ask-resolved", method: http.MethodPut, pattern: "/api/v2/asks/{id}/state", arm: "resolved", seed: unreadableAsk,
		body: map[string]any{"state": "resolved", "reason": "The proof settles the ask."}, actor: true, refused: unreadableNoState, approve: true},
	{label: "v2-ask-retracted", method: http.MethodPut, pattern: "/api/v2/asks/{id}/state", arm: "retracted", seed: unreadableAsk,
		body: map[string]any{"state": "retracted", "reason": "The proof withdraws the ask."}, actor: true, refused: unreadableNoState, approve: true},
	{label: "v1-ask-answer", method: http.MethodPost, pattern: "/api/v1/asks/{id}/answer", seed: unreadableAsk,
		body: map[string]any{"selected": []string{"Yes"}, "expected_edited_at": nil}, actor: true, personScope: true,
		refused: `{"selected":7,"expected_edited_at":null}`, approve: true},
	{label: "v2-ask-answered", method: http.MethodPut, pattern: "/api/v2/asks/{id}/state", arm: "answered", seed: unreadableAsk,
		body: map[string]any{"state": "answered", "selected": []string{"Yes"}, "expected_edited_at": nil}, actor: true, refused: unreadableNoState,
		approve: true},
	{label: "v1-ask-decline", method: http.MethodPost, pattern: "/api/v1/asks/{id}/decline", seed: unreadableAsk,
		body: map[string]any{"note": "The proof declines the ask."}, actor: true, personScope: true, refused: `{"note":7}`},
	{label: "v2-ask-declined", method: http.MethodPut, pattern: "/api/v2/asks/{id}/state", arm: "declined", seed: unreadableAsk,
		body: map[string]any{"state": "declined", "reason": "The proof declines the ask."}, actor: true, refused: unreadableNoState, approve: true},
}

// keepsKeys is whether the route keeps an Idempotency-Key's answer (keyedMethod): every POST and
// PATCH, and every /api/v2 route.
func (route unreadableRoute) keepsKeys() bool {
	return route.version() == "v2" || route.method == http.MethodPost || route.method == http.MethodPatch
}

// unreadableKeptKey is the key that by, e2ePerson's personal token or browser, used on route's
// kept row while the project was public, and that the personal token repeats.
func unreadableKeptKey(route unreadableRoute, by string) string {
	return "ur-kept-" + route.label + "-" + by
}

// unreadableKeptBodies are the bodies the personal token repeats under a key kept caller used on
// route: same, the body caller kept there (bodyFor), and other, one it did not keep: the personal
// token's own where it differs, which is the browser's case on a route that takes an actor, and
// otherwise otherBodyFor.
func unreadableKeptBodies(t *testing.T, route unreadableRoute, kept, personal unreadableCaller) (same, other string) {
	t.Helper()
	same, other = route.bodyFor(t, kept), route.bodyFor(t, personal)
	if other == same {
		other = route.otherBodyFor(t, personal)
	}
	return same, other
}

// unreadableRouteIndex is the index in unreadableRoutes of the route labelled label, and the route.
func unreadableRouteIndex(t *testing.T, label string) (int, unreadableRoute) {
	t.Helper()
	for index, route := range unreadableRoutes {
		if route.label == label {
			return index, route
		}
	}
	t.Fatalf("no route is labelled %s", label)
	return 0, unreadableRoute{}
}

// otherBodyFor is a body caller may send on route that differs from bodyFor's: the acting session
// another one where the body names the caller's, and otherwise the ask handed on to the owner, who
// has signed in, instead of e2ePerson.
func (route unreadableRoute) otherBodyFor(t *testing.T, caller unreadableCaller) string {
	t.Helper()
	fields := map[string]any{}
	for name, value := range route.body {
		fields[name] = value
	}
	switch {
	case caller.namesActor && route.actor:
		fields["actor"] = map[string]string{"kind": "session", "id": unreadableOtherSession}
	case fields["asked_of"] != nil:
		fields["asked_of"] = unreadableOwner
	default:
		t.Fatalf("route %s takes no body of the %s's that the proof can vary", route.label, caller.name)
	}
	return unreadableJSON(t, fields)
}

// needsPerson is whether the route refuses a credential that holds no person scope before it reads
// any row: the /api/v1 routes that declare the scope (gateRouteScopes), and the /api/v2 hand-on,
// answer and decline, which the authority gate holds to it (gateV2Authorities).
func (route unreadableRoute) needsPerson() bool {
	return route.personScope || (route.version() == "v2" && (route.arm == "asked_of" || route.arm == "answered" || route.arm == "declined"))
}

// unreadableRefusedBodies are the three /api/v1 writes whose worker refuses the body before it
// reads the row: a blank retraction reason (retractionReasonRefusal), and an edit of a comment and
// of a message whose body holds an ask block (blockBoundError). Each is sent by the personal token,
// whose body names its session (bodyFor).
var unreadableRefusedBodies = []struct {
	label string
	body  map[string]any
}{
	{"v1-result-retract", map[string]any{"reason": "   "}},
	{"v1-comment-edit", map[string]any{"body": unreadableAskBlock}},
	{"v1-message-edit", map[string]any{"body": unreadableAskBlock}},
}

// unreadableRefusedKey is the key under which the personal token sent route's refused body while
// unreadableKept was public; the id no row holds took it with "-missing" after it.
func unreadableRefusedKey(route unreadableRoute) string {
	return "ur-kept400-" + route.label
}

// unreadableRouteNamed is the route of unreadableRoutes labelled label.
func unreadableRouteNamed(t *testing.T, label string) unreadableRoute {
	t.Helper()
	for _, route := range unreadableRoutes {
		if route.label == label {
			return route
		}
	}
	t.Fatalf("no route is labelled %s", label)
	return unreadableRoute{}
}
