package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
)

func TestARouteRefusesAGroupAsItsApprover(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	group := record.GroupPrefix + "approvers@example.com"
	for _, c := range []struct {
		method, path string
		body         any
	}{
		{http.MethodGet, "/v1/pending?approver=" + url.QueryEscape(group), nil},
		{http.MethodGet, "/v1/grants?approver=" + url.QueryEscape(group), nil},
		{http.MethodPost, "/v1/grants/00000000-0000-4000-8000-000000000000/revoke-by-approver", map[string]any{"approver": " Group:Approvers@Example.com "}},
		{http.MethodPost, "/v1/credential-requests/" + strings.Repeat("0", 64) + "/dismiss", map[string]any{"approver": " Group:Approvers@Example.com "}},
	} {
		status, body := ts.ui(t, c.method, c.path, c.body)
		if status != http.StatusBadRequest || decode[wireError](t, body).Code != "APPROVER_IS_GROUP" {
			t.Errorf("%s %s = %d %s, want 400 APPROVER_IS_GROUP", c.method, c.path, status, body)
		}
	}
}
