//go:build testhooks

package testserver

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
)

func (w *AsOfThreadWorld) CommentMentionsNow(t *testing.T, version, comment string) []string {
	t.Helper()
	if version == "v1" {
		read := "/api/v1/issues/" + w.Issue + "/comments"
		return apitest.MentionTargetsOf(t, read, apitest.ReadDecoded[[]apitest.ListedCommentMentions](t, w.Handler, read), comment)
	}
	read := "/api/v2/issues/" + w.Issue + "/comments?limit=200"
	return apitest.MentionTargetsOf(t, read, apitest.ReadDecoded[struct {
		Items []apitest.ListedCommentMentions `json:"items"`
	}](t, w.Handler, read).Items, comment)
}

func (w *AsOfThreadWorld) CommentMentionsAt(t *testing.T, read, comment string, cut asof.Cut) []string {
	t.Helper()
	response := apitest.DispatchRequest(t, w.Handler, http.MethodGet, WithAsOf(t, read, cut), nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as of %s: status=%d body=%s", read, cut, response.Code, response.Body.String())
	}
	if named := response.Header().Get(contracts.DispatchAsOfHeader); named != cut.String() {
		t.Fatalf("GET %s as of %s: %s is %q: the route answered the present", read, cut, contracts.DispatchAsOfHeader, named)
	}
	return apitest.MentionTargetsOf(t, read, apitest.DecodeBody[[]apitest.ListedCommentMentions](t, response), comment)
}
