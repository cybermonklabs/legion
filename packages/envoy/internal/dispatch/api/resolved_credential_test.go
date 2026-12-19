package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
// route's caller gate that holds a limited credential to less than its route to the caller the gate
// admitted (admittedCredential): sent a request whose caller a layer outside the gate decided
// (resolvedCallerKey), a limited one, and which carries no caller the gate admitted, each answers
// the server's own fault, 500, and runs nothing behind it, never the refusal or the admission that
// decided caller would earn. The as_of gate of a row that admits no credential, where no caller
// gate runs, still reads the caller decided before it, and serves a read-only token at its cut.
func TestALayerBehindTheCallerGateAnswers500ToARequestThatNeverPassedIt(t *testing.T) {
	t.Parallel()
	served := &server{deps: Deps{Logger: slog.New(slog.DiscardHandler)}}
	cut := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	decided := func(credential *model.Credential, method, target string) *http.Request {
		request := httptest.NewRequest(method, target, nil)
		return request.WithContext(context.WithValue(request.Context(), resolvedCallerKey{}, resolvedCaller{actor: model.Actor{Credential: credential}}))
	}
	decodedState := func(request *http.Request, state string) *http.Request {
		return withDecodedV2(request, &v2Request{bodyRead: true, members: map[string]json.RawMessage{"state": json.RawMessage(`"` + state + `"`)}})
	}
	approveOnly := &model.Credential{ApproveOnly: true, Scopes: []string{model.ScopePerson, model.ScopeApprove}}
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
