package platform

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *Server) getLimits(w http.ResponseWriter, r *http.Request) {
	routing.WriteJSON(w, http.StatusOK, dispatchLimits())
}

func (s *Server) getLimitSet(w http.ResponseWriter, r *http.Request) {
	routing.WriteJSON(w, http.StatusOK, s.LimitSet())
}

// LimitSet is the bounds that this server holds a write to.
func (s *Server) LimitSet() model.DispatchLimitSet {
	return model.DispatchLimitSet{
		DispatchLimits: dispatchLimits(),
		FileBytes:      files.MaxObjectSize,
		FileTooLarge:   core.UploadTooLarge(s.Deps.LargeFileStorage).Message,
	}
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
