package issues

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
)

func refuseResultsCommitAtCut(w http.ResponseWriter, r *http.Request) bool {
	return core.RefuseAtCut(w, r, apiform.RefuseAtCut(r, "at",
		"a read of the results at a past time compares no result with a commit, because where a commit stands is a GitHub read now"))
}
