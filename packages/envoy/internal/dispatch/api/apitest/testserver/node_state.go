//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func (r ReasoningRig) WriteState(address, state string) api.NodeStateWrittenForTest {
	r.t.Helper()
	response := apitest.WriteStateAs(r.t, r.Handler, r.Issue, address, state, "alice")
	if response.Code != http.StatusOK {
		r.t.Fatalf("write %s on %s as alice: status=%d body=%s", state, address, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[api.NodeStateWrittenForTest](r.t, response)
}

func ProposedRefs(read api.IssueProposedForTest) []string {
	addresses := make([]string, len(read.Nodes))
	for index, node := range read.Nodes {
		addresses[index] = node.Node.Ref
	}
	return addresses
}

func RequireGoneRefused(t *testing.T, name string, response *httptest.ResponseRecorder, address string) {
	t.Helper()
	apitest.RequireRefusedNaming(t, name, response, http.StatusConflict, api.CodeNodeGoneForTest, address)
}
