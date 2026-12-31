package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
)

func (s *Server) getLimits(w http.ResponseWriter, r *http.Request) {
	core.WriteJSON(w, http.StatusOK, dispatchLimits())
}

func (s *Server) getLimitSet(w http.ResponseWriter, r *http.Request) {
	core.WriteJSON(w, http.StatusOK, model.DispatchLimitSet{
		DispatchLimits: dispatchLimits(),
		FileBytes:      files.MaxObjectSize,
		FileTooLarge:   core.UploadTooLarge(s.Deps.LargeFileStorage).Message,
	})
}

func dispatchLimits() model.DispatchLimits {
	return model.DispatchLimits{
		BlockUnits:           contracts.DispatchBlockUnits,
		ItemBlocks:           contracts.DispatchItemBlocks,
		AskOptions:           askroutes.MaxOptions,
		AskUnits:             contracts.DispatchEventBodyMax,
		AskQuestionUnits:     asking.MaxQuestionUnits,
		ApprovalSummaryUnits: asking.MaxQuestionUnits,
		EventBodyUnits:       contracts.DispatchEventBodyMax,
		RequestBytes:         core.MaxJSONRequestBytes,
		DocumentBytes:        core.MaxDocumentMarkdownBytes,
		HandoffBytes:         contracts.DispatchHandoffBodyMax,
	}
}
