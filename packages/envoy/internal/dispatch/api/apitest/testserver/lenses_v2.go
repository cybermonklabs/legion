//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"net/url"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (r ReasoningRig) LensesV2Response(query url.Values, login string) *httptest.ResponseRecorder {
	r.T.Helper()
	target := "/api/v2/lenses"
	if encoded := query.Encode(); encoded != "" {
		target += "?" + encoded
	}
	return apitest.DispatchRequest(r.T, r.Handler, http.MethodGet, target, nil, login)
}

func (r ReasoningRig) LensesV2(query url.Values, login string) api.NodeLensesForTest {
	r.T.Helper()
	response := r.LensesV2Response(query, login)
	if response.Code != http.StatusOK {
		r.T.Fatalf("GET /api/v2/lenses?%s as %s: status=%d body=%s", query.Encode(), login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[api.NodeLensesForTest](r.T, response)
}
