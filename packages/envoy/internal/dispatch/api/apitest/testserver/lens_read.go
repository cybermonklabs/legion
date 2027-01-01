//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/graph"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
)

func (r ReasoningRig) LensesResponse(on, login string) *httptest.ResponseRecorder {
	r.t.Helper()
	return apitest.DispatchRequest(r.t, r.Handler, http.MethodGet, "/api/v1/lenses?on="+url.QueryEscape(on), nil, login)
}

func (r ReasoningRig) Lenses(on, login string) graph.NodeLensesForTest {
	r.t.Helper()
	response := r.LensesResponse(on, login)
	if response.Code != http.StatusOK {
		r.t.Fatalf("read the lenses on %s as %s: status=%d body=%s", on, login, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[graph.NodeLensesForTest](r.t, response)
}

func (r ReasoningRig) InvokeChain(on string, n int, stacked bool) []issues.LensInvokedForTest {
	r.t.Helper()
	chain := make([]issues.LensInvokedForTest, 0, n)
	for index := range n {
		at, extra := on, map[string]any(nil)
		if index > 0 {
			previous := chain[index-1].Address
			extra = map[string]any{"triggered_by": previous}
			if stacked {
				at = previous
			}
		}
		chain = append(chain, r.Invoke(at, "botec", "alice", extra))
	}
	return chain
}

func ReadAddresses(lenses []graph.LensReadForTest) []string {
	addresses := make([]string, len(lenses))
	for index, lens := range lenses {
		addresses[index] = lens.Address
	}
	return addresses
}

func LensNamed(t *testing.T, lenses []graph.LensReadForTest, address string) graph.LensReadForTest {
	t.Helper()
	for _, lens := range lenses {
		if lens.Address == address {
			return lens
		}
	}
	t.Fatalf("no lens of %v is %s", ReadAddresses(lenses), address)
	return graph.LensReadForTest{}
}

func LensKindWords(t *testing.T, rig ReasoningRig, id string) string {
	t.Helper()
	node, found, err := graphstore.ReadNode[graphstore.LensKindAttributes](context.Background(), rig.Database.Pool, graphstore.KindLensKind, id)
	if err != nil || !found {
		t.Fatalf("read the lens_kind %s: found %t, %v", id, found, err)
	}
	words := node.Attributes.(graphstore.LensKindAttributes).Words
	if words == "" {
		t.Fatalf("the lens_kind %s carries no words: %+v", id, node.Attributes)
	}
	return words
}
