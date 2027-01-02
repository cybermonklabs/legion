//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func (s *Server) quiesceDocuments(w http.ResponseWriter, r *http.Request) {
	s.RunTestHookEverywhere(w, r, core.TestHookCall{Hook: core.HookQuiesceDocuments})
}
