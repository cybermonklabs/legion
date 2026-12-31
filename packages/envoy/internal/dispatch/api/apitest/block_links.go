//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func BlockLinksRequest(t *testing.T, handler http.Handler, query url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodGet, "/api/v1/block-links?"+query.Encode(), nil, "alice")
}

func ReadBlockLinks(t *testing.T, handler http.Handler, from, to string) model.BlockLinks {
	t.Helper()
	response := BlockLinksRequest(t, handler, url.Values{"from": {from}, "to": {to}})
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/block-links from %s to %s: status=%d body=%s", from, to, response.Code, response.Body.String())
	}
	return DecodeBody[model.BlockLinks](t, response)
}

func IssueDocumentUpload(t testing.TB, handler http.Handler, key, name, markdown string) *httptest.ResponseRecorder {
	t.Helper()
	owner := "/api/v1/issues/" + key + "/artifacts"
	fields := map[string]string{"name": name}
	if base := UploadBaseNamed(t, handler, owner, name); base != nil {
		fields["precondition"] = EncodeUploadBase(t, base)
	}
	return MultipartRequest(t, handler, owner, fields, name, "text/markdown", []byte(markdown), "alice")
}
