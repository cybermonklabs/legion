package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// agentTokenType is a personal token as an answer carries it.
var agentTokenType = reflect.TypeFor[model.AgentToken]()

// tokenExpiryLogin is the person whose tokens TestEveryAgentTokenAnswerCarriesItsExpiry mints and
// reads.
const tokenExpiryLogin = "alice"

// tokenAnswer is one answer a call of a route gets: what the failure calls it, the answer, and the
// id of each token the answer must hold among its items. A mint's own answer holds the one token it
// made, whose id is not known before it, so it names none and must hold exactly one item.
type tokenAnswer struct {
	what     string
	response *httptest.ResponseRecorder
	holds    []string
}

// agentTokenCalls is how TestEveryAgentTokenAnswerCarriesItsExpiry calls each route whose answer
// holds model.AgentToken (routesAnsweringAgentTokens), by "<method> <pattern>" as the table mounts
// it. A route that comes to answer one - Inbox's read of the tokens that expire soon among them -
// fails the test until it has a call here.
var agentTokenCalls = map[string]func(t *testing.T, handler http.Handler, pattern string) []tokenAnswer{
	"GET /api/v1/me/agent-tokens":        listBothTokens,
	"GET /api/v2/me/agent-tokens":        listBothTokens,
	"POST /api/v1/me/agent-tokens":       mintBothTokens,
	"POST /api/v2/me/agent-tokens":       mintBothTokens,
	"PATCH /api/v1/me/agent-tokens/{id}": patchTheWritingToken,
	"PATCH /api/v2/me/agent-tokens/{id}": patchTheWritingToken,
}

// TestEveryAgentTokenAnswerCarriesItsExpiry holds R1's "each token list of /api/v1 and /api/v2"
// over every route whose answer holds a personal token, found by the Go type its declaration says
// it answers (routesAnsweringAgentTokens): the lists, the mints and the scope patches of both
// versions. Each route is called for a token that writes and a read-only one (scopes [read]), and
// each token item of each answer must carry expires_at, null or not, so that a client reads when
// the token stops working from the answer itself.
//
// The scope patch answers the token that writes alone: no token changes to or from read only, so a
// patch of the read-only one is refused 400 TOKEN_SCOPES_INPUT and its answer holds no token
// (TestAnExistingTokenCannotBeChangedToRead).
func TestEveryAgentTokenAnswerCarriesItsExpiry(t *testing.T) {
	t.Parallel()
	answering := routesAnsweringAgentTokens()
	var uncalled, gone []string
	for name := range answering {
		if _, called := agentTokenCalls[name]; !called {
			uncalled = append(uncalled, name)
		}
	}
	for name := range agentTokenCalls {
		if _, answers := answering[name]; !answers {
			gone = append(gone, name)
		}
	}
	slices.Sort(uncalled)
	slices.Sort(gone)
	if len(uncalled) > 0 {
		t.Errorf("a route whose answer holds model.AgentToken has no call in agentTokenCalls, so no row reads its expiry:\n\t%s",
			strings.Join(uncalled, "\n\t"))
	}
	if len(gone) > 0 {
		t.Errorf("agentTokenCalls calls a route the table does not mount with an answer holding model.AgentToken:\n\t%s\n"+
			"Delete its call, or follow the route.", strings.Join(gone, "\n\t"))
	}

	handler := newTestHandler(t)
	for _, name := range slices.Sorted(maps.Keys(answering)) {
		call, called := agentTokenCalls[name]
		if !called {
			continue
		}
		route := answering[name]
		t.Run(name, func(t *testing.T) {
			for _, answer := range call(t, handler, route.Pattern) {
				holdTokenAnswer(t, route, answer)
			}
		})
	}
}

// routesAnsweringAgentTokens is every route the table mounts, test hooks included, whose success
// answer, or another answer it declares (routeShape.Also), holds model.AgentToken, by
// "<method> <pattern>".
func routesAnsweringAgentTokens() map[string]apiRoute {
	answering := map[string]apiRoute{}
	for _, route := range (&server{deps: Deps{TestHooksEnabled: true}}).routes() {
		bodies := []any{route.Shape.Response}
		for _, also := range route.Shape.Also {
			bodies = append(bodies, also.Body)
		}
		if slices.ContainsFunc(bodies, func(body any) bool { return body != nil && holdsAgentToken(reflect.TypeOf(body)) }) {
			answering[route.Method+" "+route.Pattern] = route
		}
	}
	return answering
}

// holdsAgentToken reports whether a value of ty can hold a model.AgentToken as encoding/json writes
// it: ty is one, or holds one in a member of a struct, through pointers, slices, arrays and maps.
// It is holdsReplyBlock's walk (reply_quote_answers_test.go) for another type.
func holdsAgentToken(ty reflect.Type) bool {
	seen := map[reflect.Type]bool{}
	var holds func(ty reflect.Type) bool
	holds = func(ty reflect.Type) bool {
		for ty.Kind() == reflect.Pointer || ty.Kind() == reflect.Slice || ty.Kind() == reflect.Array || ty.Kind() == reflect.Map {
			ty = ty.Elem()
		}
		if ty == agentTokenType {
			return true
		}
		if ty.Kind() != reflect.Struct || seen[ty] {
			return false
		}
		seen[ty] = true
		for index := range ty.NumField() {
			if field := ty.Field(index); field.Tag.Get("json") != "-" && holds(field.Type) {
				return true
			}
		}
		return false
	}
	return holds(ty)
}

// holdTokenAnswer fails t for an answer of route that is not the one its route declares at its
// status, that holds no item of a token it must hold, or whose token item has no expires_at.
func holdTokenAnswer(t *testing.T, route apiRoute, answer tokenAnswer) {
	t.Helper()
	declared := declaredAnswerType(route.Shape, answer.response.Code)
	if declared == nil || !holdsAgentToken(declared) {
		t.Errorf("%s: answered %d %s, which is no answer holding a token", answer.what, answer.response.Code, answer.response.Body.String())
		return
	}
	var body any
	if err := json.Unmarshal(answer.response.Body.Bytes(), &body); err != nil {
		t.Errorf("%s: the answer %s is no JSON: %v", answer.what, answer.response.Body.String(), err)
		return
	}
	items := agentTokenItems(body, declared)
	if answer.holds == nil && len(items) != 1 {
		t.Errorf("%s: the answer holds %d token items, want the one the mint made: %s", answer.what, len(items), answer.response.Body.String())
	}
	for _, id := range answer.holds {
		if !slices.ContainsFunc(items, func(item map[string]any) bool { return item["id"] == id }) {
			t.Errorf("%s: the answer holds no item of the token %s: %s", answer.what, id, answer.response.Body.String())
		}
	}
	for _, item := range items {
		if _, carried := item["expires_at"]; !carried {
			t.Errorf("%s: the item of the token %v (name %v, scopes %v) has no expires_at", answer.what, item["id"], item["name"], item["scopes"])
		}
	}
}

// declaredAnswerType is the Go type route's shape says it answers at status, and nil for a status
// it declares no body at.
func declaredAnswerType(shape routeShape, status int) reflect.Type {
	if status == shape.Status {
		return reflect.TypeOf(shape.Response)
	}
	for _, also := range shape.Also {
		if also.Status == status {
			return reflect.TypeOf(also.Body)
		}
	}
	return nil
}

// agentTokenItems is every JSON object of value, an answer decoded as any, that stands where its
// declared type ty holds a personal token: model.AgentToken, or a struct that embeds it with no
// member name, as createAgentTokenResponse does, whose members are then the token's own.
func agentTokenItems(value any, ty reflect.Type) []map[string]any {
	var items []map[string]any
	var walk func(value any, ty reflect.Type)
	walk = func(value any, ty reflect.Type) {
		for ty.Kind() == reflect.Pointer {
			ty = ty.Elem()
		}
		switch ty.Kind() {
		case reflect.Slice, reflect.Array:
			list, _ := value.([]any)
			for _, item := range list {
				walk(item, ty.Elem())
			}
		case reflect.Map:
			members, _ := value.(map[string]any)
			for _, member := range members {
				walk(member, ty.Elem())
			}
		case reflect.Struct:
			object, isObject := value.(map[string]any)
			switch {
			case !isObject:
			case isAgentTokenObject(ty):
				items = append(items, object)
			default:
				collectDeclaredMembers(ty, func(name string, field reflect.Type) { walk(object[name], field) })
			}
		}
	}
	walk(value, ty)
	return items
}

// isAgentTokenObject reports whether a JSON object of the struct type ty is a personal token's:
// ty is model.AgentToken, or embeds a struct that is one with no member name.
func isAgentTokenObject(ty reflect.Type) bool {
	if ty == agentTokenType {
		return true
	}
	for index := range ty.NumField() {
		field := ty.Field(index)
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		embedded := field.Type
		for embedded.Kind() == reflect.Pointer {
			embedded = embedded.Elem()
		}
		if field.Anonymous && name == "" && embedded.Kind() == reflect.Struct && isAgentTokenObject(embedded) {
			return true
		}
	}
	return false
}

// mintTheTwoTokens mints tokenExpiryLogin a token that writes, holding person, and a read-only one,
// holding read, through the route a person mints one on, and answers their ids.
func mintTheTwoTokens(t *testing.T, handler http.Handler) (writing, readOnly string) {
	t.Helper()
	return mintPersonalToken(t, handler, tokenExpiryLogin, "writing", []string{model.ScopePerson}).ID,
		mintPersonalToken(t, handler, tokenExpiryLogin, "read-only", []string{model.ScopeRead}).ID
}

// listBothTokens mints the two tokens and lists the person's tokens at pattern, whose answer must
// hold both.
func listBothTokens(t *testing.T, handler http.Handler, pattern string) []tokenAnswer {
	t.Helper()
	writing, readOnly := mintTheTwoTokens(t, handler)
	return []tokenAnswer{{
		what:     "the list after the mint of a token that writes and a read-only one",
		response: dispatchRequest(t, handler, http.MethodGet, pattern, nil, tokenExpiryLogin),
		holds:    []string{writing, readOnly},
	}}
}

// mintBothTokens mints a token that writes and a read-only one at pattern, each answer holding the
// token it made.
func mintBothTokens(t *testing.T, handler http.Handler, pattern string) []tokenAnswer {
	t.Helper()
	return []tokenAnswer{{
		what: "the mint of a token that writes",
		response: dispatchRequest(t, handler, http.MethodPost, pattern,
			map[string]any{"name": "writing", "scopes": []string{model.ScopePerson}}, tokenExpiryLogin),
	}, {
		what: "the mint of a read-only token",
		response: dispatchRequest(t, handler, http.MethodPost, pattern,
			map[string]any{"name": "read-only", "scopes": []string{model.ScopeRead}}, tokenExpiryLogin),
	}}
}

// patchTheWritingToken mints a token that writes and gives it person and approve at pattern, whose
// answer must hold it. No read-only token is minted: its patch is refused and answers no token
// (TestEveryAgentTokenAnswerCarriesItsExpiry).
func patchTheWritingToken(t *testing.T, handler http.Handler, pattern string) []tokenAnswer {
	t.Helper()
	writing := mintPersonalToken(t, handler, tokenExpiryLogin, "writing", []string{model.ScopePerson}).ID
	return []tokenAnswer{{
		what: "the scope patch of a token that writes",
		response: dispatchRequest(t, handler, http.MethodPatch, strings.Replace(pattern, "{id}", writing, 1),
			map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}, tokenExpiryLogin),
		holds: []string{writing},
	}}
}
