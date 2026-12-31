//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// BlockLinks is one page of GET /api/v2/block-links.
type BlockLinks struct {
	From  model.GraphNode   `json:"from"`
	To    model.GraphNode   `json:"to"`
	Links []model.BlockLink `json:"items"`
}

func BlockLinksRequest(t *testing.T, handler http.Handler, query url.Values) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodGet, "/api/v2/block-links?"+query.Encode(), nil, "alice")
}

func ReadBlockLinks(t *testing.T, handler http.Handler, from, to string) BlockLinks {
	t.Helper()
	target := "/api/v2/block-links?" + url.Values{"from": {from}, "to": {to}}.Encode()
	links := answered(t, handler, http.MethodGet, target, nil, "alice", http.StatusOK,
		func(read BlockLinks) bool { return read.From.Ref != "" && read.To.Ref != "" })
	links.Links = EveryRow[model.BlockLink](t, handler, target, "alice")
	return links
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
