// read_only_token_mounted_test.go walks the server register mounts, with every kind of read-only
// token, and holds each row, GET /ws/live and GET /ws/doc/{room} to the answer its read class
// gives (read_only_token_test.go holds the helpers and the walk of each row's own chain).
package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// documentProcessOf is the host name documents names its process by (docs.ProcessHeader), read
// off an answer the document service writes itself, with no layer of the API's in front of it. It
// fails the test when the service names none, since an answer that names none could then not be
// told from one that names it.
func documentProcessOf(t *testing.T, documents docs.API) string {
	t.Helper()
	served, ok := documents.(http.Handler)
	if !ok {
		t.Fatalf("the document service %T serves no socket", documents)
	}
	answer := httptest.NewRecorder()
	served.ServeHTTP(answer, httptest.NewRequest(http.MethodGet, "/ws/doc/00000000-0000-0000-0000-000000000001", nil))
	process := answer.Header().Get(docs.ProcessHeader)
	if process == "" {
		t.Fatalf("the document service's own answer (%d %s) names no process in %s", answer.Code, strings.TrimSpace(answer.Body.String()), docs.ProcessHeader)
	}
	return process
}

// TestTheMountedServerAnswersEachReadOnlyTokenByItsClass walks the server register mounted, test
// hooks in, with every kind of read-only token. Caller-introspection routes skip the read-class
// and cut refusals. Elsewhere, non-reads answer 403 READ_ONLY_TOKEN and reads other than
// GET /api/v1/whoami, GET /api/v2/me, the reads of several records and rows of kind answers answer
// a cut token 403 AS_OF_TOKEN_NOT_SERVED naming the cut. A route that passes the limited-token gate gives
// its handler's own answer of its probe path, neither limited-token refusal nor a 401, since the
// token resolved (or its scopes' OAUTH_SCOPE_REQUIRED, for a token that does not hold them).
// GET /ws/live answers the cut token 403 AS_OF_TOKEN_NOT_SERVED naming the cut and every other
// token 403 READ_ONLY_TOKEN. GET /api/v1/whoami and GET /api/v2/me answer every token
// 200 with the cut it carries, null for none. GET /ws/doc/{room} answers each token the broker
// issued as GET /ws/live does, the token with a cut 403 AS_OF_TOKEN_NOT_SERVED naming the cut and
// GET /ws/doc/{room}, and each personal token 401 DOC_SOCKET_CREDENTIAL_REFUSED, since the
// document socket looks no personal token up; each of those answers names the process the
// document service names (documentProcessOf). A row is counted once its assertions have run, and
// each token's count is held to the rows the registered server mounts, as the walk of
// TestEveryRowAnswersEachReadOnlyTokenByItsClass is.
//
// Control: the document socket's gate run with liveSocketRoute in place of its own name
// (documentSocketRoute) refuses the token with a cut naming GET /ws/live, and the row fails on
// the message.
func TestTheMountedServerAnswersEachReadOnlyTokenByItsClass(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	caller := newBrokerCaller(t)
	tokens := readOnlyWalkTokens(t, rig, caller)
	table := readOnlyTable()
	mounted := len(rig.served.routeIndex) + len(rig.served.routeIndexV2)
	process := documentProcessOf(t, rig.deps.Docs)

	for _, token := range tokens {
		var tally readOnlyTally
		for _, route := range table {
			name := route.Method + " " + route.Pattern
			response := rig.serve(token.probe(t, caller, route))
			want := readOnlyAnswer(route, token)
			switch want {
			case "":
				if refusal := gateRefusalOf(response); response.Code == http.StatusUnauthorized ||
					refusal.Code == contracts.DispatchReadOnlyToken || refusal.Code == contracts.DispatchAsOfTokenNotServed {
					t.Errorf("%s: %s is a read and answered %d %s, want its handler's own answer", token.name, name, response.Code, response.Body.String())
				}
			case readWalkScopeCode:
				if refusal := gateRefusalOf(response); response.Code != http.StatusForbidden || refusal.Code != readWalkScopeCode {
					t.Errorf("%s: %s answered %d %s, want its scopes' 403 %s", token.name, name, response.Code, response.Body.String(), readWalkScopeCode)
				}
			default:
				if why := notTheGatesRefusal(response, want, token.cut); why != "" {
					t.Errorf("%s: %s %s, want 403 %s", token.name, name, why, want)
				}
			}
			if name == introspectionDocument && response.Code != http.StatusOK {
				t.Errorf("%s: %s answered %d %s, want 200", token.name, name, response.Code, response.Body.String())
			}
			if name == asOfCallerRow || name == asOfCallerV2Row {
				wantCut := "null"
				if token.cut != "" {
					wantCut = `"` + token.cut + `"`
				}
				var answer struct {
					Cut json.RawMessage `json:"cut"`
				}
				if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != http.StatusOK || string(answer.Cut) != wantCut {
					t.Errorf("%s: %s answered %d %s, want 200 with the cut %s", token.name, name, response.Code, response.Body.String(), wantCut)
				}
			}
			tally.count(want)
		}

		live := rig.serve(token.presenting(t, caller, http.MethodGet, liveSocketPattern, nil))
		liveWant := liveSocketAnswer(token)
		if why := notTheGatesRefusal(live, liveWant, token.cut); why != "" {
			t.Errorf("%s: GET %s %s, want 403 %s", token.name, liveSocketPattern, why, liveWant)
		}
		room := "/ws/doc/00000000-0000-0000-0000-000000000001"
		document := rig.serve(token.presenting(t, caller, http.MethodGet, room, nil))
		var documentWant string
		switch {
		case token.personal && token.credential.Holds(model.ScopePerson):
			documentWant = "404 for the missing room"
			if document.Code != http.StatusNotFound {
				t.Errorf("%s: GET %s answered %d %s, want %s once the token is admitted read-only", token.name, room, document.Code, strings.TrimSpace(document.Body.String()), documentWant)
			}
		case token.personal:
			documentWant = "401 UNAUTHORIZED"
			if refusal := gateRefusalOf(document); document.Code != http.StatusUnauthorized || refusal.Code != "UNAUTHORIZED" {
				t.Errorf("%s: GET %s answered %d %s, want %s for a token without person", token.name, room, document.Code, strings.TrimSpace(document.Body.String()), documentWant)
			}
		default:
			documentWant = "403 " + liveWant
			if why := notTheGatesRefusal(document, liveWant, token.cut); why != "" {
				t.Errorf("%s: GET %s %s, want 403 %s, as GET %s answers it", token.name, room, why, liveWant, liveSocketPattern)
			}
			// A cut's refusal names the route that refused it, written out here so a refusal that
			// named the live socket fails.
			want := "this token reads Dispatch as of " + cutText(token.credential.Cut) + "; GET /ws/doc/{room} holds no past answer"
			if refused := gateRefusalOf(document).Error; token.cut != "" && refused != want {
				t.Errorf("%s: GET %s refused the token with the message %q, want %q", token.name, room, refused, want)
			}
		}
		if named := document.Header().Get(docs.ProcessHeader); named != process {
			t.Errorf("%s: GET %s names the process %q in %s, want %q, the one the document service names", token.name, room, named, docs.ProcessHeader, process)
		}

		if tally.walked == 0 || tally.walked != mounted {
			t.Fatalf("%s: walked %d rows, want every one of the %d the server mounts", token.name, tally.walked, mounted)
		}
		t.Logf("%s: walked %d of the mounted table's %d rows (test hooks in): %d refused %s, %d refused %s, %d refused by their scopes, %d answered by their handler; GET %s refused %s, GET /ws/doc/{room} %s",
			token.name, tally.walked, mounted, tally.readOnly, contracts.DispatchReadOnlyToken,
			tally.cut, contracts.DispatchAsOfTokenNotServed, tally.scopes, tally.served, liveSocketPattern, liveWant, documentWant)
	}
	t.Logf("walked the mounted table's %d rows, GET %s and GET /ws/doc/{room} with each of %d read-only tokens", mounted, liveSocketPattern, len(tokens))
}
