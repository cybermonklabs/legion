//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type BlockLink struct {
	Kind      string
	From, To  model.GraphNode
	CreatedAt time.Time
}

func LinksFromRequest(t *testing.T, handler http.Handler, from, login string) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodGet, "/api/v2/references?"+url.Values{"from": {from}, "limit": {"200"}}.Encode(), nil, login)
}

func BlockLinksTo(t *testing.T, response *httptest.ResponseRecorder, document string) []BlockLink {
	t.Helper()
	page := DecodeBody[struct {
		Items []model.GraphEdge `json:"items"`
		Total int               `json:"total"`
	}](t, response)
	if response.Code != http.StatusOK || page.Total != len(page.Items) {
		t.Fatalf("read the links from a document: status=%d, %d of %d links: %s", response.Code, len(page.Items), page.Total, response.Body.String())
	}
	links := []BlockLink{}
	for _, edge := range page.Items {
		if edge.Block != nil && edge.Node.Kind == "block" && edge.Node.Document == document {
			links = append(links, BlockLink{Kind: edge.Kind, From: *edge.Block, To: edge.Node, CreatedAt: edge.CreatedAt})
		}
	}
	return links
}

func ReadBlockLinks(t *testing.T, handler http.Handler, from, to string) []BlockLink {
	t.Helper()
	return BlockLinksTo(t, LinksFromRequest(t, handler, from, "alice"), to)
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
