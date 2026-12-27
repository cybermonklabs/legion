package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
