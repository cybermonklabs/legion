//go:build testhooks

package testserver

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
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
