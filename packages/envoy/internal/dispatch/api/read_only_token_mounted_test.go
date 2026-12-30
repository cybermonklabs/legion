package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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

func TestTheMountedServerAnswersEachReadOnlyTokenByItsClass(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{testHooks: true})
	caller := newBrokerCaller(t)
	tokens := readOnlyWalkTokens(t, rig, caller)
	table := readOnlyTable()
	process := documentProcessOf(t, rig.deps.Docs)

	// Each token walks the table in a parallel subtest of its own. A read-only token writes no
	// state on any row (readOnlyAnswer refuses every row that would), so no walk's answers depend
	// on another's, and each walk is a chain of round trips that waits far more than it computes.
	for _, token := range tokens {
		t.Run(token.name, func(t *testing.T) {
			t.Parallel()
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
				case readWalkRuleRefusal:
					if why := notTheCallerRulesRefusal(response, route); why != "" {
						t.Errorf("%s: %s %s, want its caller rule's 403 %s with no challenge",
							token.name, name, why, callerRuleRefusalCode(route.Caller))
					}
				case readWalkNoSession:
					if refusal := gateRefusalOf(response); response.Code != http.StatusBadRequest || refusal.Code != apicode.ActorKind.Name() {
						t.Errorf("%s: %s answered %d %s, want 400 %s", token.name, name, response.Code, response.Body.String(), apicode.ActorKind)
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
				if why := notTheGatesRefusal(document, liveWant, token.cut); why != "" {
					t.Errorf("%s: GET %s %s, want 403 %s, as GET %s answers it", token.name, room, why, liveWant, liveSocketPattern)
				}
			}
			if named := document.Header().Get(docs.ProcessHeader); named != process {
				t.Errorf("%s: GET %s names the process %q in %s, want %q, the one the document service names", token.name, room, named, docs.ProcessHeader, process)
			}
			if tally.walked == 0 {
				t.Fatalf("%s: walked no row", token.name)
			}
		})
	}
}
