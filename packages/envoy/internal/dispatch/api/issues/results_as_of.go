package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func refuseResultsCommitAtCut(w http.ResponseWriter, r *http.Request) bool {
	return issuekit.RefuseAtCut(w, r, apiform.RefuseAtCut(r, "at",
		"a read of the results at a past time compares no result with a commit, because where a commit stands is a GitHub read now"))
}
