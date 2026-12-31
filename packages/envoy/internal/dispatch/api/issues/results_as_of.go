package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func refuseResultsCommitAtCut(w http.ResponseWriter, r *http.Request) bool {
	return core.RefuseAtCut(w, r, apiform.RefuseAtCut(r, "at", core.ResultsCommitAtCutReason))
}
