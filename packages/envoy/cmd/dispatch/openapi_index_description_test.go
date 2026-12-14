package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"
)

// openAPIIndexScopes is the scope each /api/v1 route whose base held person must hold at the
// head: the root's table, as the route-table test's scopedRouteExpectations
// (internal/dispatch/api/routes_table_test.go) holds it. It is written here because that
// package's tests cannot be imported, and because the generated document must not be its own
// expectation.
var openAPIIndexScopes = map[string]string{
	"GET /api/v1/inbox":                                         "inbox",
	"GET /api/v1/me/answers":                                    "inbox",
	"GET /api/v1/me/replies":                                    "inbox",
	"GET /api/v1/me/reviews":                                    "inbox",
	"PUT /api/v1/me/threads/{id}/read":                          "inbox",
	"GET /api/v1/me/documents/{id}/read":                        "inbox",
	"PUT /api/v1/me/documents/{id}/read":                        "inbox",
	"POST /api/v1/me/inbox/read":                                "inbox",
	"POST /api/v1/me/inbox/dismiss":                             "inbox",
	"POST /api/v1/me/inbox/read-by-type":                        "inbox",
	"POST /api/v1/me/inbox/dismiss-by-type":                     "inbox",
	"GET /api/v1/me/state":                                      "inbox",
	"PUT /api/v1/me/issues/{key}/state":                         "inbox",
	"GET /api/v1/me/agents/state":                               "inbox",
	"PUT /api/v1/me/agents/{session_id}/state":                  "inbox",
	"PUT /api/v1/me/asks/{id}/snooze":                           "inbox",
	"DELETE /api/v1/me/asks/{id}/snooze":                        "inbox",
	"GET /api/v1/credential-requests":                           "inbox",
	"POST /api/v1/credential-requests/{id}/dismiss":             "inbox",
	"GET /api/v1/me/asks/waiting-count":                         "inbox",
	"GET /api/v1/projects/{key}/asks/waiting-count":             "inbox",
	"GET /api/v1/me/asks/by-session":                            "inbox",
	"POST /api/v1/asks/{id}/answer":                             "asks",
	"POST /api/v1/asks/{id}/decline":                            "asks",
	"PUT /api/v1/asks/{id}/asked-of":                            "asks",
	"POST /api/v1/asks/{id}/rewrites":                           "asks",
	"POST /api/v1/definitions":                                  "asks",
	"GET /api/v1/definitions/{id}":                              "asks",
	"GET /api/v1/me/definitions":                                "asks",
	"GET /api/v1/agents/{session_id}/messages":                  "messages",
	"POST /api/v1/agents/{session_id}/messages":                 "messages",
	"POST /api/v1/agents/{session_id}/interrupts":               "messages",
	"GET /api/v1/agents/{session_id}/stream/history":            "messages",
	"GET /api/v1/broadcasts":                                    "messages",
	"POST /api/v1/broadcasts":                                   "messages",
	"GET /api/v1/broadcasts/{id}":                               "messages",
	"GET /api/v1/agents/{session_id}/artifacts":                 "messages",
	"POST /api/v1/agents/{session_id}/stream/_test/publish":     "messages",
	"GET /api/v1/people/{login}/nodes":                          "people",
	"GET /api/v1/settings/project-default-assignees":            "people",
	"PUT /api/v1/projects/{key}/default-assignee":               "people",
	"DELETE /api/v1/projects/{key}/proven-sessions":             "people",
	"DELETE /api/v1/projects/{key}/spec-sources/{owner}/{repo}": "people",
	"POST /api/v1/artifacts/{id}/rebuild":                       "documents",
	"GET /api/v1/credential-grants":                             "credentials",
	"GET /api/v1/machine-logins":                                "credentials",
	"GET /api/v1/signins":                                       "credentials",
	"GET /api/v1/credentials/capabilities":                      "credentials",
	"GET /api/v1/me/agent-tokens":                               "credentials",
	"POST /api/v1/artifacts/{id}/reviews":                       "approve",
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":     "approve",
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":        "approve",
	"POST /api/v1/credential-requests/{id}/approve":             "approve",
	"POST /api/v1/credential-requests/{id}/deny":                "approve",
	"POST /api/v1/credential-requests/machine-lookup":           "approve",
	"POST /api/v1/credential-grants/{id}/revoke":                "approve",
	"POST /api/v1/machine-logins/{id}/revoke":                   "approve",
	"POST /api/v1/signins/{id}/revoke":                          "approve",
	"POST /api/v1/me/agent-tokens":                              "approve",
	"PATCH /api/v1/me/agent-tokens/{id}":                        "approve",
	"DELETE /api/v1/me/agent-tokens/{id}":                       "approve",
}

// openAPIHandlerScopes are the routes with no route scope whose handler checks one resource
// scope, which each one's description names where its base named the person scope.
var openAPIHandlerScopes = map[string]string{
	"PATCH /api/v1/artifacts/{id}":                           "documents",
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}": "subscribers",
	"PATCH /api/v1/asks/{id}":                                "asks",
	"DELETE /api/v1/asks/{id}/followers/{session_id}":        "asks",
	"PUT /api/v1/asks/{id}/followers/{session_id}":           "asks",
	"POST /api/v1/asks/{id}/resolve":                         "asks",
	"DELETE /api/v1/comments/{id}":                           "comments",
	"PATCH /api/v1/comments/{id}":                            "comments",
	"POST /api/v1/comments/{id}/accept":                      "comments",
	"DELETE /api/v1/comments/{id}/followers/{session_id}":    "comments",
	"PUT /api/v1/comments/{id}/followers/{session_id}":       "comments",
	"POST /api/v1/comments/{id}/reject":                      "comments",
	"POST /api/v1/comments/{id}/reopen":                      "comments",
	"GET /api/v1/issues":                                     "inbox",
	"POST /api/v1/issues/{key}/asks":                         "asks",
	"DELETE /api/v1/issues/{key}/claim":                      "claims",
	"POST /api/v1/issues/{key}/claim":                        "claims",
	"DELETE /api/v1/issues/{key}/subscribers/{session_id}":   "subscribers",
	"DELETE /api/v1/messages/{id}":                           "messages",
	"PATCH /api/v1/messages/{id}":                            "messages",
	"GET /api/v1/messages/{id}/blocks":                       "messages",
	"GET /api/v1/messages/{id}/history":                      "messages",
	"GET /api/v1/projects":                                   "people",
	"PUT /api/v1/projects/{key}/spec-sources/{owner}/{repo}": "people",
}

// openAPIDescriptionRewrite is one listed change of a route's description: from appears once
// in the base description and is replaced by to.
type openAPIDescriptionRewrite struct{ from, to string }

// openAPIDescriptionRewrites are the routes whose description changes by more than naming one
// scope in place of the person scope; each change is listed whole.
var openAPIDescriptionRewrites = map[string][]openAPIDescriptionRewrite{
	"POST /api/v1/artifacts/{id}/edits": {
		{
			from: "A batch that is not a person's own (one whose credential does not hold the person scope: an " +
				"agent's session, a pod's service account, the deployment's shared token) whose result drops " +
				"the block of an answered ask, or retypes it, is 409 ANSWERED_ASK_KEPT, quoting each such " +
				"ask's question and naming its node and its block's address, and writes nothing; a person's " +
				"own, at a browser or through a token of theirs that holds the person scope, is taken.",
			to: "A batch whose credential does not hold the documents scope (an agent's session, a pod's " +
				"service account, the deployment's shared token) whose result drops the block of an answered " +
				"ask, or retypes it, is 409 ANSWERED_ASK_KEPT, quoting each such ask's question and naming " +
				"its node and its block's address, and writes nothing; a browser or a token holding the " +
				"documents scope is taken.",
		},
	},
	"POST /api/v1/deploys": {
		{
			from: "This field records audit attribution and does not grant person scope.",
			to:   "This field records audit attribution and grants no scope.",
		},
	},
	"POST /api/v1/issues": {
		{
			from: "With DISPATCH_ISSUE_CREATE_SCOPE on, issue creation needs person or issue-create on the " +
				"authenticated credential, and issue-create without person on a credential that names one " +
				"project creates only in that project. Holding neither scope, or issue-create without person " +
				"on a credential that names another project, is 403 ISSUE_CREATE_SCOPE_REQUIRED naming " +
				"issue-create, before any issue, parent link, graph node or event is written.",
			to: "With DISPATCH_ISSUE_CREATE_SCOPE on, issue creation needs the issue-create scope on the " +
				"authenticated credential, and a credential whose creation grant is bound to one project " +
				"creates only in that project. A missing scope, or a creation grant bound to another " +
				"project, is 403 ISSUE_CREATE_SCOPE_REQUIRED naming issue-create, before any issue, parent " +
				"link, graph node or event is written.",
		},
	},
	"POST /api/v1/issues/{key}/nodes/{id}/settle": {
		{
			from: "A person settles any proposal - a browser's cookie, or a token holding the person scope, " +
				"whose settle is written as the person it acts for - and any other caller only a proposal " +
				"whose recorded author (its made_by;",
			to: "A credential holding the documents scope settles any proposal - a browser's cookie, or a " +
				"token granted documents, whose settle is written as the person it acts for - and any other " +
				"caller only a proposal whose recorded author (its made_by;",
		},
	},
	"POST /api/v1/issues/{key}/nodes/{id}/state": {
		{
			from: "A move of a lens, a finding, a risk or a constraint into gone is a person's alone - a " +
				"browser's cookie, or a token holding the person scope - since it takes what the caller may " +
				"not see:",
			to: "A move of a lens, a finding, a risk or a constraint into gone needs the documents scope - a " +
				"browser's cookie, or a token granted documents - since it takes what the caller may not see:",
		},
		{
			from: "a person makes it on any node, and any other caller only on a node whose recorded author, " +
				"its made_by, is the author its credential proves, by the one author rule the settle reads;",
			to: "a credential holding the documents scope makes it on any node, and any other caller only on " +
				"a node whose recorded author, its made_by, is the author its credential proves, by the one " +
				"author rule the settle reads;",
		},
	},
	"POST /api/v1/me/agent-tokens": {
		{
			from: "scopes is the set the new token holds, defaulting to the caller's own scopes except p0 and " +
				"issue-create. A browser's default remains person and approve. A token holds p0 or " +
				"issue-create only where the body names it, and either can be held alone.",
			to: "scopes is the set the new token holds, defaulting to the caller's own scopes intersected " +
				"with the ten resource scopes, approve and issue-create (never p0). A token holds p0 only " +
				"where the body names it, and p0 or issue-create may be held alone.",
		},
		{
			from: "read alone or beside person.",
			to:   "read alone or beside resource scopes.",
		},
		{
			from: "An unknown scope, approve without person, or read beside approve, p0 or issue-create is 400 " +
				"TOKEN_SCOPES_INPUT.",
			to: "An unknown scope, or read beside approve, p0 or issue-create, is 400 TOKEN_SCOPES_INPUT.",
		},
	},
	"GET /api/v1/messages/{id}": {
		{
			from: "A credential with person scope can read a direct conversation.",
			to:   "A credential with the messages scope can read a direct conversation.",
		},
	},
	"GET /api/v1/whoami": {
		{
			from: "person acts as the person on every route the dashboard reaches, approve settles what a " +
				"person settles, and p0 makes work P0: it sets an issue's own priority 0, and it lets a move " +
				"under a parent, a clear of an issue's own priority and a new issue with no priority make an " +
				"issue P0 by the priority it takes from an issue above it, though the parent's architect " +
				"files such a new issue without it (a person at a browser holds all three, a personal token " +
				"holds p0 only where its maker gave it, a Dispatch sign-in's broker-issued token holds it " +
				"only where its person ticked it, and no other broker-issued token, shared token or " +
				"service-account token holds it);",
			to: "inbox, asks, messages, people, subscribers, documents, comments, credentials, claims and " +
				"results each open their resource's routes and checks, approve settles what a person " +
				"settles, issue-create creates an issue while DISPATCH_ISSUE_CREATE_SCOPE is on, and p0 " +
				"makes work P0: it sets an issue's own priority 0, and it lets a move under a parent, a " +
				"clear of an issue's own priority and a new issue with no priority make an issue P0 by the " +
				"priority it takes from an issue above it, though the parent's architect files such a new " +
				"issue without it (a person at a browser holds every one of them, a personal token holds p0 " +
				"only where its maker gave it, a Dispatch sign-in's broker-issued token holds it only where " +
				"its person ticked it, and no other broker-issued token, shared token or service-account " +
				"token holds it);",
		},
		{
			from: "A browser session returns [\"person\", \"approve\", \"p0\", \"issue-create\"].",
			to:   "A browser session returns the ten resource scopes, then approve, p0 and issue-create.",
		},
		{
			from: "A confirmed box sign-in returns [\"person\", \"approve\"], in that order. An ordinary broker " +
				"token acting for a person without approve returns [\"person\"]. A Dispatch sign-in token " +
				"returns the scopes its person approved, in sorted order. The possible arrays are [\"p0\", " +
				"\"person\"], [\"person\"], [\"p0\"], and [].",
			to: "A confirmed box sign-in returns the ten resource scopes, approve and issue-create, in that " +
				"order. An ordinary broker token acting for a person without approve returns the ten " +
				"resource scopes and issue-create; one narrowed to reading returns the ten resource scopes " +
				"and read. A Dispatch sign-in token returns the ten resource scopes and issue-create where " +
				"its person approved person, issue-create where they approved only that word, and [\"p0\"] " +
				"where they approved p0 alone; an approved p0 is added after either set, and no approval " +
				"returns [].",
		},
	},
}

// openAPIFallbackScopes are the routes whose base declares no route scope and whose
// personal-token fallback reads one resource scope; the route index comparison permits each
// one's description to name that scope and no other.
var openAPIFallbackScopes = map[string]string{
	"DELETE /api/v1/artifacts/{id}":        "documents",
	"DELETE /api/v2/artifacts/{id}":        "documents",
	"POST /api/v1/artifacts/{id}/restores": "documents",
	"POST /api/v2/artifacts/{id}/restores": "documents",
}

const openAPIPersonalToken = "a personal token"

// openAPIFallbackScopeNamed reports whether head is base with exactly the listed route's
// ` holding the <scope> scope` inserted after one `a personal token`.
func openAPIFallbackScopeNamed(method, path, base, head string) bool {
	scope, listed := openAPIFallbackScopes[method+" "+path]
	if !listed {
		return false
	}
	inserted := " holding the " + scope + " scope"
	for from := 0; ; {
		found := strings.Index(base[from:], openAPIPersonalToken)
		if found == -1 {
			return false
		}
		at := from + found + len(openAPIPersonalToken)
		if base[:at]+inserted+base[at:] == head {
			return true
		}
		from = at
	}
}

// openAPIDescriptionChanged reports whether head is base changed only by its route's listed
// substitution: the listed rewrites, the person scope named as the route's mapped scope, or the
// listed fallback insertion.
func openAPIDescriptionChanged(method, path, base, head string) bool {
	key := method + " " + path
	if rewrites, listed := openAPIDescriptionRewrites[key]; listed {
		for _, rewrite := range rewrites {
			if strings.Count(base, rewrite.from) != 1 {
				return false
			}
			base = strings.Replace(base, rewrite.from, rewrite.to, 1)
		}
		return base == head
	}
	scope, mapped := openAPIIndexScopes[key]
	if !mapped {
		scope, mapped = openAPIHandlerScopes[key]
	}
	if mapped && strings.Contains(base, "person scope") {
		return strings.ReplaceAll(base, "person scope", scope+" scope") == head
	}
	return openAPIFallbackScopeNamed(method, path, base, head)
}

// compareRouteIndexes returns the first difference between the head's and the base's
// GET /api/v1 route index that no listed expectation approves. A route openAPIIndexScopes lists
// must hold exactly its entry, whatever the base holds, so the comparison still reads a base
// that already carries the mapping; a route whose base holds person must be listed. A changed
// description must pass openAPIDescriptionChanged, and every other field, unknown metadata
// included, must equal the base's.
func compareRouteIndexes(head, base []byte) error {
	current, err := decodeRouteIndex(head)
	if err != nil {
		return fmt.Errorf("head: %w", err)
	}
	before, err := decodeRouteIndex(base)
	if err != nil {
		return fmt.Errorf("base: %w", err)
	}
	routes, currentOK := current["routes"].([]any)
	oldRoutes, baseOK := before["routes"].([]any)
	if !currentOK || !baseOK || len(routes) == 0 || len(routes) != len(oldRoutes) {
		return fmt.Errorf("head and base list %d and %d routes, want equal nonempty inventories", len(routes), len(oldRoutes))
	}
	for index, raw := range routes {
		route, routeOK := raw.(map[string]any)
		old, oldOK := oldRoutes[index].(map[string]any)
		if !routeOK || !oldOK {
			return fmt.Errorf("route %d is not an object at the head or the base", index)
		}
		method, _ := route["method"].(string)
		path, _ := route["path"].(string)
		if method == "" || path == "" || method != old["method"] || path != old["path"] {
			return fmt.Errorf("route %d differs in method or path: %v %v at the head, %v %v at the base",
				index, route["method"], route["path"], old["method"], old["path"])
		}
		key := method + " " + path
		got, err := routeIndexScopes(route)
		if err != nil {
			return fmt.Errorf("head %s: %w", key, err)
		}
		was, err := routeIndexScopes(old)
		if err != nil {
			return fmt.Errorf("base %s: %w", key, err)
		}
		want, listed := openAPIIndexScopes[key]
		if !listed && slices.Contains(was, "person") {
			return fmt.Errorf("%s: base scopes %q hold person, and openAPIIndexScopes does not list it", key, was)
		}
		if listed {
			if !slices.Equal(got, []string{want}) {
				return fmt.Errorf("%s: head scopes %q, want [%q]", key, got, want)
			}
			route["scopes"] = old["scopes"]
		}
		if !reflect.DeepEqual(route["description"], old["description"]) {
			description, _ := old["description"].(string)
			headDescription, _ := route["description"].(string)
			if !openAPIDescriptionChanged(method, path, description, headDescription) {
				return fmt.Errorf("%s: description changed by more than its listed substitution", key)
			}
			route["description"] = old["description"]
		}
	}
	if !reflect.DeepEqual(current, before) {
		return fmt.Errorf("head and base differ beyond the listed scopes and descriptions\nhead: %#v\nbase: %#v", current, before)
	}
	return nil
}

func decodeRouteIndex(answer []byte) (map[string]any, error) {
	var body map[string]any
	decoder := json.NewDecoder(bytes.NewReader(answer))
	decoder.UseNumber()
	if err := decoder.Decode(&body); err != nil || body == nil {
		return nil, fmt.Errorf("decode route index object: %v", err)
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, fmt.Errorf("trailing JSON or bytes in route index: %v", err)
	}
	return body, nil
}

func routeIndexScopes(route map[string]any) ([]string, error) {
	raw, present := route["scopes"]
	if !present {
		return nil, nil
	}
	words, ok := raw.([]any)
	if !ok {
		return nil, fmt.Errorf("scopes is not an array: %v", raw)
	}
	scopes := make([]string, len(words))
	for index, word := range words {
		if scopes[index], ok = word.(string); !ok {
			return nil, fmt.Errorf("scope %d is not a string: %v", index, word)
		}
	}
	return scopes, nil
}

func TestTheRouteIndexAdmitsOnlyTheListedFallbackScopeInADescription(t *testing.T) {
	t.Parallel()
	const base = "Delete a document. A session names itself in actor where its credential proves none; " +
		"a person's own credential - a browser cookie, or a personal token - is that person and names nothing."
	named := func(scope string) string {
		return strings.Replace(base, openAPIPersonalToken, openAPIPersonalToken+" holding the "+scope+" scope", 1)
	}
	for _, row := range []struct {
		name, method, path, head string
		want                     bool
	}{
		{"the listed scope on the v1 delete", "DELETE", "/api/v1/artifacts/{id}", named("documents"), true},
		{"the listed scope on the v2 delete", "DELETE", "/api/v2/artifacts/{id}", named("documents"), true},
		{"the listed scope on the v1 restore", "POST", "/api/v1/artifacts/{id}/restores", named("documents"), true},
		{"the listed scope on the v2 restore", "POST", "/api/v2/artifacts/{id}/restores", named("documents"), true},
		{"the right words on a route not in the list", "PATCH", "/api/v1/artifacts/{id}", named("documents"), false},
		{"a wrong scope on the document delete", "DELETE", "/api/v1/artifacts/{id}", named("comments"), false},
		{"the scope and another edit", "DELETE", "/api/v1/artifacts/{id}", named("documents") + " It needs nothing else.", false},
		{"another edit alone", "DELETE", "/api/v1/artifacts/{id}", strings.Replace(base, "names nothing", "names no one", 1), false},
		{"the scope inserted elsewhere", "DELETE", "/api/v1/artifacts/{id}", strings.Replace(base, "a browser cookie", "a browser cookie holding the documents scope", 1), false},
		{"no change", "DELETE", "/api/v1/artifacts/{id}", base, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := openAPIFallbackScopeNamed(row.method, row.path, base, row.head); got != row.want {
				t.Fatalf("openAPIFallbackScopeNamed(%s %s) = %t, want %t", row.method, row.path, got, row.want)
			}
		})
	}
}

func TestTheRouteIndexComparisonAdmitsOnlyTheListedChanges(t *testing.T) {
	t.Parallel()
	const (
		inbox       = "Open asks, ordered by the priority of their issue."
		claimBase   = "Release an issue's claim. A personal token needs the person scope."
		deploysBase = "Record a deploy. This field records audit attribution and does not grant person scope."
	)
	type route = map[string]any
	base := func() []route {
		return []route{
			{"method": "GET", "path": "/api/v1/inbox", "auth": "any", "description": inbox, "scopes": []any{"person"}},
			{"method": "DELETE", "path": "/api/v1/issues/{key}/claim", "auth": "any", "description": claimBase},
			{"method": "POST", "path": "/api/v1/deploys", "auth": "bearer", "description": deploysBase},
			{"method": "GET", "path": "/api/v1/projects/{key}", "auth": "any", "description": "Read a project."},
		}
	}
	// mapped applies the listed changes: the head's scopes and descriptions for these routes.
	mapped := func(routes []route) {
		routes[0]["scopes"] = []any{"inbox"}
		routes[1]["description"] = strings.Replace(claimBase, "person scope", "claims scope", 1)
		routes[2]["description"] = "Record a deploy. This field records audit attribution and grants no scope."
	}
	head := func(edit func([]route)) []route {
		routes := base()
		mapped(routes)
		if edit != nil {
			edit(routes)
		}
		return routes
	}
	index := func(routes []route) []byte {
		t.Helper()
		body, err := json.Marshal(map[string]any{"version": "v1", "routes": routes})
		if err != nil {
			t.Fatal(err)
		}
		return body
	}
	for _, row := range []struct {
		name   string
		edit   func([]route)
		before func([]route)
		admit  bool
	}{
		{"the listed scopes and descriptions", nil, nil, true},
		{"a base that already carries them, as every base after this change does", nil, mapped, true},
		{"a listed route's other scope against a base that already carries the mapping", func(routes []route) {
			routes[0]["scopes"] = []any{"asks"}
		}, mapped, false},
		{"an unlisted route whose base holds person", func(routes []route) {
			routes[3]["scopes"] = []any{"people"}
		}, func(routes []route) { routes[3]["scopes"] = []any{"person"} }, false},
		{"an unlisted route holding person at the base and the head", func(routes []route) {
			routes[3]["scopes"] = []any{"person"}
		}, func(routes []route) { routes[3]["scopes"] = []any{"person"} }, false},
		{"an unrelated description edit on a route whose base held person", func(routes []route) {
			routes[0]["description"] = strings.Replace(inbox, "ordered by", "sorted by", 1)
		}, nil, false},
		{"a route whose base held person with its scope removed", func(routes []route) { delete(routes[0], "scopes") }, nil, false},
		{"that route with an empty scope list", func(routes []route) { routes[0]["scopes"] = []any{} }, nil, false},
		{"that route still holding person beside its scope", func(routes []route) { routes[0]["scopes"] = []any{"inbox", "person"} }, nil, false},
		{"that route holding another scope", func(routes []route) { routes[0]["scopes"] = []any{"asks"} }, nil, false},
		{"a handler check's description naming another scope", func(routes []route) {
			routes[1]["description"] = strings.Replace(claimBase, "person scope", "comments scope", 1)
		}, nil, false},
		{"a handler check's scope named with another edit", func(routes []route) {
			routes[1]["description"] = strings.Replace(claimBase, "person scope", "claims scope", 1) + " It needs nothing else."
		}, nil, false},
		{"a listed rewrite with another edit", func(routes []route) {
			routes[2]["description"] = "Record a deploy now. This field records audit attribution and grants no scope."
		}, nil, false},
		{"a scope on a route whose base held none", func(routes []route) { routes[3]["scopes"] = []any{"people"} }, nil, false},
		{"a description edit on a route with no listed substitution", func(routes []route) {
			routes[3]["description"] = "Read one project."
		}, nil, false},
		{"an authentication class change", func(routes []route) { routes[3]["auth"] = "bearer" }, nil, false},
		{"a method change", func(routes []route) { routes[3]["method"] = "PUT" }, nil, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			before := base()
			if row.before != nil {
				row.before(before)
			}
			err := compareRouteIndexes(index(head(row.edit)), index(before))
			if (err == nil) != row.admit {
				t.Fatalf("compareRouteIndexes = %v, want admitted %t", err, row.admit)
			}
		})
	}
}
