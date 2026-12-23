package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestARefusedCallerIsNeitherReadOnlyNorApproveOnly holds the one read of the caller the two token
// gates share (resolvedCredential) to a caller that resolved. A decision that carries a refusal
// (resolvedCaller.err) gives neither gate a credential, though the actor beside it holds one; the
// same decision with no refusal gives each gate its credential; and a request no layer decided
// gives neither. Every layer that carries a refusal today carries the zero actor beside it
// (brokerTokenActor, optionalActor), so no request through the server can tell the error check
// from its absence, and this reads the decision on the context directly.
// If this test fails because it is brittle, delete it.
func TestARefusedCallerIsNeitherReadOnlyNorApproveOnly(t *testing.T) {
	t.Parallel()
	readOnly := &model.Credential{ReadOnly: true}
	approveOnly := &model.Credential{ApproveOnly: true}
	refusal := errorf(apicode.BrokerTokenNotActive, "the secrets broker does not hold this access token as live")
	carrying := func(caller resolvedCaller) *http.Request {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
		return request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, caller))
	}

	if got := readOnlyCredential(carrying(resolvedCaller{actor: model.Actor{Credential: readOnly}, err: refusal}).Context()); got != nil {
		t.Errorf("readOnlyCredential of a refused caller holding a read-only credential = %+v; want nil", got)
	}
	if approveOnlyRequest(carrying(resolvedCaller{actor: model.Actor{Credential: approveOnly}, err: refusal})) {
		t.Error("approveOnlyRequest of a refused caller holding an approve-only credential = true; want false")
	}

	if got := readOnlyCredential(carrying(resolvedCaller{actor: model.Actor{Credential: readOnly}}).Context()); got != readOnly {
		t.Errorf("readOnlyCredential of a resolved read-only caller = %+v; want its credential", got)
	}
	if !approveOnlyRequest(carrying(resolvedCaller{actor: model.Actor{Credential: approveOnly}})) {
		t.Error("approveOnlyRequest of a resolved approve-only caller = false; want true")
	}

	undecided := httptest.NewRequest(http.MethodGet, "/api/v1/whoami", nil)
	if got := readOnlyCredential(undecided.Context()); got != nil {
		t.Errorf("readOnlyCredential of a request no layer decided = %+v; want nil", got)
	}
	if approveOnlyRequest(undecided) {
		t.Error("approveOnlyRequest of a request no layer decided = true; want false")
	}
}

// TestALayerBehindTheCallerGateAnswers500ToARequestThatNeverPassedIt holds each layer behind the
// route's caller gate that reads a limited credential, to hold it to less than its route (among
// them a delegation-only token's write, gateDelegatedWrite, and a person's pod's token's decision,
// refusePersonPodDecision) or to admit a CI job's results token alone (callerResultsToken's late
// part, refusingGate), that admits a credential that holds person past the step writer's late part
// (gateDaemonWriter) or a
// project's own daemon alone (gateProjectDaemon), or that decides on the project or the service a
// broker token names (withinProjectScope, writeNeedsASignedInPerson, holdToSight's write branch),
// or that builds a command-bar run's grant (gateRunGrant), names a document's writer
// (withDocumentWriter) or reads the visibility of a session's conversations
// (conversationVisibility), to the caller the gate admitted (admittedCredential,
// brokerCredentialActor, delegatedCaller, admittedCaller):
// sent a request whose caller a layer outside the gate decided (resolvedCallerKey), and which
// carries no caller the gate admitted, each answers the server's own fault, 500, and runs nothing
// behind it, never the refusal or the admission that decided caller would earn. The as_of gate of
// a row that admits no credential, where no caller gate runs, still reads the caller decided
// before it, and serves a read-only token at its cut.
func TestALayerBehindTheCallerGateAnswers500ToARequestThatNeverPassedIt(t *testing.T) {
	t.Parallel()
	served := &server{deps: Deps{Logger: slog.New(slog.DiscardHandler)}}
	cut := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	decidedAs := func(actor model.Actor, method, target string) *http.Request {
		request := httptest.NewRequest(method, target, nil)
		return request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: actor}))
	}
	decided := func(credential *model.Credential, method, target string) *http.Request {
		return decidedAs(model.Actor{Credential: credential}, method, target)
	}
	// presented is a request decided as a broker token's caller, which presents its token under
	// DPoP, as the project and sign-in checks read one (brokerCredentialActor).
	presented := func(actor model.Actor, method, target string) *http.Request {
		request := decidedAs(actor, method, target)
		request.Header.Set("Authorization", "DPoP presented")
		return request
	}
	namedToken := model.Actor{Kind: "session", ID: "s-job", Owner: new("alice@example.com"), Project: new("ACME"), Proven: true,
		Credential: &model.Credential{Session: "s-job", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"ACME"}}}
	machineToken := model.Actor{Kind: "session", ID: "s-machine", Service: new("example/machine"), Proven: true,
		Credential: &model.Credential{Session: "s-machine", ProjectScope: ciphertoken.ProjectScopePerson}}
	decodedState := func(request *http.Request, state string) *http.Request {
		return withDecodedV2(request, &v2Request{bodyRead: true, members: map[string]json.RawMessage{"state": json.RawMessage(`"` + state + `"`)}})
	}
	approveOnly := &model.Credential{ApproveOnly: true, Scopes: []string{model.ScopePerson, model.ScopeApprove}}
	personalCaller := model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{Scopes: []string{model.ScopePerson}, TokenID: "t"}}
	readOnlyAtCut := &model.Credential{ReadOnly: true, Cut: cut}
	read := readEntry{Writes: readWritesNothing, AsOf: asOfAnswers}
	layers := []struct {
		why     string
		layer   func(next http.HandlerFunc) http.HandlerFunc
		request func() *http.Request
	}{
		{"the approve-only state gate, for an approve-only token sending a state the list does not name",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.gateApproveOnlyStates(apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/v2/widgets/{id}/state"}, ApproveStates: []string{"answered"}}, next)
			},
			func() *http.Request {
				return decodedState(decided(approveOnly, http.MethodPut, "/api/v2/widgets/w1/state"), "declined")
			}},
		{"the approve-only ask check, for an approve-only token's keyed answer of an ask no id names",
			func(next http.HandlerFunc) http.HandlerFunc {
				return withAPIVersion(apiV2, served.gateApproveOnlyAskAnswer(apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/v2/asks/{id}/state"}, Version: apiV2, ApproveApprovalAsks: true}, next))
			},
			func() *http.Request {
				request := decided(approveOnly, http.MethodPut, "/api/v2/asks/not-an-ask/state")
				request.SetPathValue("id", "not-an-ask")
				request.Header.Set(contracts.IdempotencyKeyHeader, "fix-two-key")
				return request
			}},
		{"the credential creation state gate, for a box sign-in sending a state that approves a credential",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.gateCredentialCreationStates(apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/v2/widgets/{id}/state", CreatesCredentialStates: []string{"approved"}}}, next)
			},
			func() *http.Request {
				return decodedState(decided(&model.Credential{SignInApprove: true}, http.MethodPut, "/api/v2/widgets/w1/state"), "approved")
			}},
		{"the as_of gate of a row a caller gate holds, for a read-only token that carries a cut",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.asOfGate(apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v1/widgets", Caller: callerRule{Kind: callerSignedIn}, Read: read}}, next)
			},
			func() *http.Request { return decided(readOnlyAtCut, http.MethodGet, "/api/v1/widgets") }},
		{"the step writer's late part, for a personal token that holds person",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.gateCallerRuleLate(apiRoute{routeRow: routeRow{Method: http.MethodPut, Pattern: "/api/v1/issues/{key}/steps/{id}",
					Caller: callerRule{Kind: callerStepWriter, Record: "a step record"}}}, next)
			},
			func() *http.Request {
				request := decidedAs(model.Actor{Owner: new("alice@example.com"), Credential: &model.Credential{Scopes: []string{model.ScopePerson}, TokenID: "t"}},
					http.MethodPut, "/api/v1/issues/ACME-1/steps/s1")
				request.SetPathValue("key", "ACME-1")
				return request
			}},
		{"the project daemon's late part, for the project's daemon on its own broker token",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.gateCallerRuleLate(apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v2/projects/{key}/legion-outages",
					Caller: callerRule{Kind: callerProjectDaemon}}}, next)
			},
			func() *http.Request {
				daemon := model.Actor{Kind: "session", ID: legionDaemonSessionPrefix + "ACME", Project: new("ACME"), Proven: true,
					Credential: &model.Credential{Session: legionDaemonSessionPrefix + "ACME", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"ACME"}, Scopes: []string{model.ScopeLegionStatus}}}
				request := presented(daemon, http.MethodPost, "/api/v2/projects/ACME/legion-outages")
				request.SetPathValue("key", "ACME")
				return request
			}},
		{"the results token's late part, for a CI job's results token writing a result",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.gateCallerRuleLate(apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v1/projects/{key}/results", Caller: callerRule{Kind: callerResultsToken}}}, next)
			},
			func() *http.Request {
				results := &model.Credential{ResultsOnly: true, CI: &oauthwire.Run{Repository: "example-org/example-repo", CheckRun: 1}}
				return decided(results, http.MethodPost, "/api/v1/projects/ACME/results")
			}},
		{"the project check of a write the deployment owns, for a broker token that names one project",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.withinProjectScope(apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v1/widgets", Caller: callerRule{Kind: callerSignedIn}, Scope: scopeDeployment}}, next)
			},
			func() *http.Request { return presented(namedToken, http.MethodPost, "/api/v1/widgets") }},
		{"the project check of a write whose path names a project, for a broker token that names one project",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.withinProjectScope(apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v1/projects/{key}",
					Caller: callerRule{Kind: callerSignedIn}, Scope: scopeProject, ProjectOf: projectPathProject}}, next)
			},
			func() *http.Request { return presented(namedToken, http.MethodPost, "/api/v1/projects/ACME") }},
		{"the project check of a write whose path names no project, for a broker token that names one project",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.withinProjectScope(apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v1/widgets",
					Caller: callerRule{Kind: callerSignedIn}, Scope: scopeProject}}, next)
			},
			func() *http.Request { return presented(namedToken, http.MethodPost, "/api/v1/widgets") }},
		{"the project check of a write the deployment owns, with no admitted caller and no DPoP presentation",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.withinProjectScope(apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v1/widgets",
					Caller: callerRule{Kind: callerSignedIn}, Scope: scopeDeployment}}, next)
			},
			func() *http.Request { return decided(nil, http.MethodPost, "/api/v1/widgets") }},
		{"the session check of a write, for a broker token that proves a session",
			func(next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if !served.refusesSessionOtherThanProved(w, r, http.MethodPost, "/api/v1/agents/{session_id}/artifacts", "s-job") {
						next(w, r)
					}
				}
			},
			func() *http.Request { return presented(namedToken, http.MethodPost, "/api/v1/agents/s-job/artifacts") }},
		{"the caller principal read, for a broker token that names one project",
			func(next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if _, err := served.callerPrincipal(r); err != nil {
						served.writeHandlerError(w, r, err)
						return
					}
					next(w, r)
				}
			},
			func() *http.Request { return presented(namedToken, http.MethodPost, "/api/v1/widgets") }},
		{"the sign-in check of a write, for a machine's broker token that names a service and no person",
			func(next http.HandlerFunc) http.HandlerFunc { return served.writeNeedsASignedInPerson(next) },
			func() *http.Request { return presented(machineToken, http.MethodPost, "/api/v1/widgets") }},
		{"the sight gate of a project's write, for a broker token that names one project",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.holdToSight(apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v1/widgets", Caller: callerRule{Kind: callerSignedIn},
					Scope: scopeProject, Sight: sightFiltered}}, next)
			},
			func() *http.Request { return presented(namedToken, http.MethodPost, "/api/v1/widgets") }},
		{"the delegated write's gate, for a delegation-only token",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.gateDelegatedWrite(apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v1/comments/{id}/resolve",
					Caller: callerRule{Kind: callerSignedIn}}, Delegation: delegationResolve}, nil, next)
			},
			func() *http.Request {
				return decided(&model.Credential{Delegated: true}, http.MethodPost, "/api/v1/comments/c1/resolve")
			}},
		{"the check of a person's decision, for a token the secrets broker minted for a person's pod",
			func(next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if !served.refusePersonPodDecision(w, r, "an answer") {
						next(w, r)
					}
				}
			},
			func() *http.Request {
				return decided(&model.Credential{PersonPod: true, Scopes: []string{model.ScopePerson}}, http.MethodPost, "/api/v1/asks/a1/answer")
			}},
		{"the document writer's read, for a personal token's document upload",
			func(next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if r, ok := served.withDocumentWriter(w, r); ok {
						next(w, r)
					}
				}
			},
			func() *http.Request {
				return decidedAs(personalCaller, http.MethodPost, "/api/v1/agents/s-1/artifacts")
			}},
		{"the command-bar run's grant gate, for a personal token that holds person",
			func(next http.HandlerFunc) http.HandlerFunc {
				return served.gateCallerRuleLate(apiRoute{routeRow: routeRow{Method: http.MethodPost, Pattern: "/api/v2/going-runs",
					Caller: callerRule{Kind: callerPersonalCredential}}}, next)
			},
			func() *http.Request { return decidedAs(personalCaller, http.MethodPost, "/api/v2/going-runs") }},
		{"the visibility of a session's conversations, for a personal token that holds person",
			func(next http.HandlerFunc) http.HandlerFunc {
				return func(w http.ResponseWriter, r *http.Request) {
					if _, err := conversationVisibility(r.Context(), nil); err != nil {
						served.writeHandlerError(w, r, err)
						return
					}
					next(w, r)
				}
			},
			func() *http.Request { return decidedAs(personalCaller, http.MethodGet, "/api/v2/agents/s-1/messages") }},
	}
	for _, layer := range layers {
		t.Run(layer.why, func(t *testing.T) {
			t.Parallel()
			ran := 0
			response := httptest.NewRecorder()
			layer.layer(func(http.ResponseWriter, *http.Request) { ran++ })(response, layer.request())
			if response.Code != http.StatusInternalServerError || ran != 0 {
				t.Fatalf("answered %d %s and ran what is behind it %d times, want 500 and nothing run", response.Code, response.Body.String(), ran)
			}
		})
	}
	t.Run("an admitted non-broker caller names no project or proved session and needs no broker sign-in", func(t *testing.T) {
		t.Parallel()
		request := httptest.NewRequest(http.MethodPost, "/api/v1/widgets", nil)
		request = request.WithContext(context.WithValue(request.Context(), admittedCallerKey{}, resolvedCaller{
			actor: model.Actor{Kind: "user", ID: "alice"},
			human: true,
		}))
		for _, read := range []func(*http.Request) (string, bool, error){served.callerProject, served.callerSession, served.signInRequired} {
			if value, found, err := read(request); value != "" || found || err != nil {
				t.Errorf("an admitted non-broker caller answered %q, %t, %v; want empty, false, nil", value, found, err)
			}
		}
		if principal, err := served.callerPrincipal(request); principal != "" || err != nil {
			t.Errorf("an admitted non-broker caller's principal is %q, %v; want empty, nil", principal, err)
		}
	})
	t.Run("the as_of gate of a row that admits no credential, for a read-only token that carries a cut", func(t *testing.T) {
		t.Parallel()
		ran, atCut := 0, false
		gate := served.asOfGate(apiRoute{routeRow: routeRow{Method: http.MethodGet, Pattern: "/api/v1/widgets", Caller: callerRule{Kind: callerNone}, Read: read}},
			func(_ http.ResponseWriter, r *http.Request) {
				ran++
				_, atCut = asof.CutFrom(r.Context())
			})
		response := httptest.NewRecorder()
		gate(response, decided(readOnlyAtCut, http.MethodGet, "/api/v1/widgets"))
		if ran != 1 || !atCut {
			t.Fatalf("ran the row %d times, at a cut %t (%d %s), want once at the token's cut", ran, atCut, response.Code, response.Body.String())
		}
	})
}
