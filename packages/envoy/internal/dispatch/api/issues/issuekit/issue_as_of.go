package issuekit

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

func RefuseThreadPageAtCut(w http.ResponseWriter, r *http.Request) bool {
	return core.RefuseAtCut(w, r, apiform.RefuseThreadPageAtCut(r))
}
