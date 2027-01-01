//go:build testhooks

package documents

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
)

type createStagedInput struct {
	On *bool `json:"on" nullable:"false" required:"true"`
}

func (s *Server) setCreateStaged(w http.ResponseWriter, r *http.Request) {
	var input createStagedInput
	if err := core.DecodeJSONTestHook(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.On == nil {
		core.WriteError(w, r, apicode.InvalidBody, "want {on: true or false}")
		return
	}
	pmdoc.SetCreateStagedForTest(*input.On)
	w.WriteHeader(http.StatusNoContent)
}
