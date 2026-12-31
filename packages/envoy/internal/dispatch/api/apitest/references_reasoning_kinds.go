//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
)

func ReferencesAt(t *testing.T, handler http.Handler, direction, address, login string) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodGet, "/api/v1/references?"+direction+"="+url.QueryEscape(address), nil, login)
}

func EdgeEnds(edges []model.GraphEdge) []string {
	ends := make([]string, 0, len(edges))
	for _, edge := range edges {
		end := edge.Node.Ref
		if end == "" {
			end = edge.Node.Kind + "/" + edge.Node.ID
		}
		ends = append(ends, edge.Direction+" "+edge.Kind+" "+end)
	}
	slices.Sort(ends)
	return ends
}

func GraphEdgesOf(edges []refs.Edge) []model.GraphEdge {
	graph := make([]model.GraphEdge, len(edges))
	for index, edge := range edges {
		graph[index] = edge.GraphEdge
	}
	return graph
}

func RequireNobodysAnswer(t *testing.T, name string, hidden, nobodys *httptest.ResponseRecorder, hiddenID, nobodysID string) bool {
	t.Helper()
	t.Logf("%s: hidden status=%d body=%s; nobody's status=%d body=%s", name, hidden.Code, hidden.Body.String(), nobodys.Code, nobodys.Body.String())
	held := true
	if hidden.Code != http.StatusNotFound {
		t.Errorf("%s: the hidden node answers %d %s, want 404", name, hidden.Code, hidden.Body.String())
		held = false
	}
	if hidden.Code != nobodys.Code {
		t.Errorf("%s: the hidden node answers %d and an address nobody holds %d", name, hidden.Code, nobodys.Code)
		held = false
	}
	if got, want := hidden.Header().Get("Content-Type"), nobodys.Header().Get("Content-Type"); got != want {
		t.Errorf("%s: the hidden node answers Content-Type %q and an address nobody holds %q", name, got, want)
		held = false
	}
	if !strings.Contains(nobodys.Body.String(), nobodysID) {
		t.Fatalf("%s: the answer to an address nobody holds %s does not name %s", name, nobodys.Body.String(), nobodysID)
	}
	if got, want := hidden.Body.String(), strings.ReplaceAll(nobodys.Body.String(), nobodysID, hiddenID); got != want {
		t.Errorf("%s: the hidden node answers\n%s\nand an address nobody holds, its id read as the hidden one's,\n%s", name, got, want)
		held = false
	}
	return held
}
