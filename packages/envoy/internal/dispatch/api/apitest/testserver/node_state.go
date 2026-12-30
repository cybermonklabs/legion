//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
)

func (r ReasoningRig) WriteState(address, state string) issues.NodeStateWrittenForTest {
	r.t.Helper()
	response := apitest.WriteStateAs(r.t, r.Handler, r.Issue, address, state, "alice")
	if response.Code != http.StatusOK {
		r.t.Fatalf("write %s on %s as alice: status=%d body=%s", state, address, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[issues.NodeStateWrittenForTest](r.t, response)
}

func ProposedRefs(read issues.IssueProposedForTest) []string {
	addresses := make([]string, len(read.Nodes))
	for index, node := range read.Nodes {
		addresses[index] = node.Node.Ref
	}
	return addresses
}

func RequireGoneRefused(t *testing.T, name string, response *httptest.ResponseRecorder, address string) {
	t.Helper()
	apitest.RequireRefusedNaming(t, name, response, http.StatusConflict, issues.CodeNodeGoneForTest, address)
}
