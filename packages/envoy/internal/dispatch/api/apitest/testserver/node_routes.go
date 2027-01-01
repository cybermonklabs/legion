//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues"
)

// ConstraintsOf reads the constraints out of the answer of routes.Constraints.
func ConstraintsOf(t *testing.T, routes apitest.NodeRoutes, issue string, response *httptest.ResponseRecorder) []issues.ConstraintReadForTest {
	t.Helper()
	if routes.Version == "v2" {
		return wholePageOf[issues.ConstraintReadForTest](t, response)
	}
	requireListed(t, response)
	read := apitest.DecodeBody[issues.IssueConstraintsForTest](t, response)
	if read.Issue != issue {
		t.Fatalf("the constraints of %s name the issue %q", issue, read.Issue)
	}
	return read.Constraints
}

// ProposedOf reads the proposed nodes out of the answer of routes.Proposed.
func ProposedOf(t *testing.T, routes apitest.NodeRoutes, issue string, response *httptest.ResponseRecorder) []issues.ProposedNodeForTest {
	t.Helper()
	if routes.Version == "v2" {
		return wholePageOf[issues.ProposedNodeForTest](t, response)
	}
	requireListed(t, response)
	read := apitest.DecodeBody[issues.IssueProposedForTest](t, response)
	if read.Issue != issue {
		t.Fatalf("the proposed nodes of %s name the issue %q", issue, read.Issue)
	}
	return read.Nodes
}

func requireListed(t *testing.T, response *httptest.ResponseRecorder) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("the list answers status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

func wholePageOf[T any](t *testing.T, response *httptest.ResponseRecorder) []T {
	t.Helper()
	requireListed(t, response)
	page := apitest.DecodeBody[core.PageForTest[T]](t, response)
	if page.Items == nil || page.Total != len(page.Items) || page.Limit != page.Total || page.Offset != 0 {
		t.Fatalf("the list with no limit answers %d items, total %d, limit %d and offset %d, want the whole list: %s",
			len(page.Items), page.Total, page.Limit, page.Offset, response.Body.String())
	}
	return page.Items
}
