//go:build e2e && testhooks

package main

import (
	"net/http"
	"strings"
	"testing"
)

type unreadableSeed int

const (
	unreadableComment unreadableSeed = iota
	unreadableSuggestion
	unreadableResolved
	unreadableMessage
	unreadableResult
	unreadablePrivateCheck
	unreadableAsk
)

type unreadableRoute struct {
	label, method, pattern string
	arm                    string
	seed                   unreadableSeed
	body                   map[string]any
	actor                  bool
	personScope            bool
	ifMatch                bool
	refused                string
	delegation             bool
	approve                bool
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

func unreadableTesterInventory(t *testing.T) {
	t.Helper()
	required, err := unreadableRequiredRouteInventory([]string{"ask"})
	if err != nil {
		t.Fatal(err)
	}
	actual := map[string][]unreadableRouteVariant{}
	for _, route := range unreadableRoutes {
		arm, _ := route.body["state"].(string)
		switch {
		case route.pattern == "/api/v1/asks/{id}/resolve":
			arm, _ = route.body["kind"].(string)
		case route.method == http.MethodPatch && route.pattern == "/api/v2/asks/{id}":
			arm = "question"
			if _, handedOn := route.body["asked_of"]; handedOn {
				arm = "asked_of"
			}
		}
		var kind string
		switch route.seed {
		case unreadableComment, unreadableSuggestion, unreadableResolved:
			kind = "comment"
		case unreadableMessage:
			kind = "message"
		case unreadableResult, unreadablePrivateCheck:
			kind = "result"
		case unreadableAsk:
			kind = "ask"
		default:
			t.Fatalf("%s has unsupported seed kind %d", route.label, route.seed)
		}
		name := route.method + " " + route.pattern
		actual[name] = append(actual[name], unreadableRouteVariant{arm: arm, rowKind: kind})
	}
	if err := unreadableCheckRouteInventory(actual, required); err != nil {
		t.Fatal(err)
	}
}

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

func unreadableScopeRefusal(project string) string {
	return "this request's credential names project " + project + ", and this write resolves to no project that it may write: the target does not exist, " +
		"or the person the credential acts for is not on its project's list, which the project's owner can change"
}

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

var unreadableRoutes = []unreadableRoute{
	{label: "v1-comment-edit", method: http.MethodPatch, pattern: "/api/v1/comments/{id}", seed: unreadableComment,
		body: map[string]any{"body": "The proof's edit of the comment."}, actor: true, refused: `{"body":7}`},
	{label: "v2-comment-edit", method: http.MethodPatch, pattern: "/api/v2/comments/{id}", seed: unreadableComment,
		body: map[string]any{"body": "The proof's edit of the comment.", "words_revision": nil}, actor: true, refused: `{"body":7}`},
	{label: "v2-comment-body", method: http.MethodPut, pattern: "/api/v2/comments/{id}/body", seed: unreadableComment,
		body: map[string]any{"body": "The proof's body of the comment."}, actor: true, ifMatch: true, refused: `{"body":7}`},
	{label: "v1-comment-delete", method: http.MethodDelete, pattern: "/api/v1/comments/{id}", seed: unreadableComment, actor: true,
		refused: `{"actor":7}`},
	{label: "v2-comment-delete", method: http.MethodDelete, pattern: "/api/v2/comments/{id}", seed: unreadableComment, actor: true,
		refused: `{"actor":7}`},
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
	{label: "v1-message-edit", method: http.MethodPatch, pattern: "/api/v1/messages/{id}", seed: unreadableMessage,
		body: map[string]any{"body": "The proof's edit of the message."}, actor: true, refused: `{"body":7}`},
	{label: "v2-message-edit", method: http.MethodPatch, pattern: "/api/v2/messages/{id}", seed: unreadableMessage,
		body: map[string]any{"body": "The proof's edit of the message."}, actor: true, refused: `{"body":7}`},
	{label: "v1-message-delete", method: http.MethodDelete, pattern: "/api/v1/messages/{id}", seed: unreadableMessage, actor: true,
		refused: `{"actor":7}`},
	{label: "v2-message-delete", method: http.MethodDelete, pattern: "/api/v2/messages/{id}", seed: unreadableMessage, actor: true,
		refused: `{"actor":7}`},
	{label: "v1-result-retract", method: http.MethodPost, pattern: "/api/v1/results/{id}/retract", seed: unreadableResult,
		body: map[string]any{"reason": "The proof retracts the result."}, actor: true, refused: `{"reason":7}`},
	{label: "v2-result-retracted", method: http.MethodPut, pattern: "/api/v2/results/{id}/state", arm: "retracted", seed: unreadableResult,
		body: map[string]any{"state": "retracted", "reason": "The proof retracts the result."}, actor: true, refused: unreadableNoState},
	{label: "v1-result-retract-private-check", method: http.MethodPost, pattern: "/api/v1/results/{id}/retract", seed: unreadablePrivateCheck,
		body: map[string]any{"reason": "The proof retracts the result."}, actor: true, refused: `{"reason":7}`},
	{label: "v2-result-retracted-private-check", method: http.MethodPut, pattern: "/api/v2/results/{id}/state", arm: "retracted",
		seed: unreadablePrivateCheck, body: map[string]any{"state": "retracted", "reason": "The proof retracts the result."}, actor: true,
		refused: unreadableNoState},
	{label: "v1-ask-edit", method: http.MethodPatch, pattern: "/api/v1/asks/{id}", seed: unreadableAsk,
		body: map[string]any{"question": "Does the proof's reworded ask stay hidden?"}, actor: true, refused: `{"question":7}`},
	{label: "v2-ask-edit", method: http.MethodPatch, pattern: "/api/v2/asks/{id}", arm: "question", seed: unreadableAsk,
		body: map[string]any{"question": "Does the proof's reworded ask stay hidden?"}, actor: true, refused: `{"question":7}`},
	{label: "v1-ask-asked-of", method: http.MethodPut, pattern: "/api/v1/asks/{id}/asked-of", seed: unreadableAsk,
		body: map[string]any{"asked_of": e2ePerson}, personScope: true, refused: `{"asked_of":7}`},
	{label: "v2-ask-asked-of", method: http.MethodPatch, pattern: "/api/v2/asks/{id}", arm: "asked_of", seed: unreadableAsk,
		body: map[string]any{"asked_of": e2ePerson}, refused: `{"asked_of":7}`},
	{label: "v1-ask-resolve", method: http.MethodPost, pattern: "/api/v1/asks/{id}/resolve", seed: unreadableAsk,
		body: map[string]any{"kind": "resolved", "reason": "The proof settles the ask."}, actor: true, refused: `{"kind":7,"reason":7}`},
	{label: "v1-ask-retract", method: http.MethodPost, pattern: "/api/v1/asks/{id}/resolve", arm: "retracted", seed: unreadableAsk,
		body: map[string]any{"kind": "retracted", "reason": "The proof withdraws the ask."}, actor: true, refused: `{"kind":7,"reason":7}`},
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

func (route unreadableRoute) keepsKeys() bool {
	return route.version() == "v2" || route.method == http.MethodPost || route.method == http.MethodPatch
}

func unreadableKeptKey(route unreadableRoute, by string) string {
	return "ur-kept-" + route.label + "-" + by
}

func unreadableKeptBodies(t *testing.T, route unreadableRoute, kept, personal unreadableCaller) (same, other string) {
	t.Helper()
	same, other = route.bodyFor(t, kept), route.bodyFor(t, personal)
	if other == same {
		other = route.otherBodyFor(t, personal)
	}
	return same, other
}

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

func (route unreadableRoute) needsPerson() bool {
	return route.personScope || (route.version() == "v2" && (route.arm == "asked_of" || route.arm == "answered" || route.arm == "declined"))
}

var unreadableRefusedBodies = []struct {
	label string
	body  map[string]any
}{
	{"v1-result-retract", map[string]any{"reason": "   "}},
	{"v1-comment-edit", map[string]any{"body": unreadableAskBlock}},
	{"v1-message-edit", map[string]any{"body": unreadableAskBlock}},
}

func unreadableRefusedKey(route unreadableRoute) string {
	return "ur-kept400-" + route.label
}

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
