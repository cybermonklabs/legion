package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) getLimits(w http.ResponseWriter, r *http.Request) {
	routing.WriteJSON(w, http.StatusOK, dispatchLimits())
}

func (s *server) getLimitSet(w http.ResponseWriter, r *http.Request) {
	routing.WriteJSON(w, http.StatusOK, model.DispatchLimitSet{
		DispatchLimits: dispatchLimits(),
		FileBytes:      files.MaxObjectSize,
		FileTooLarge:   core.UploadTooLarge(s.Deps.LargeFileStorage).Message,
	})
}

func dispatchLimits() model.DispatchLimits {
	return model.DispatchLimits{
		BlockUnits:           contracts.DispatchBlockUnits,
		ItemBlocks:           contracts.DispatchItemBlocks,
		AskOptions:           core.MaxAskOptions,
		AskUnits:             contracts.DispatchEventBodyMax,
		AskQuestionUnits:     core.MaxAskInputUnits,
		ApprovalSummaryUnits: core.MaxAskInputUnits,
		EventBodyUnits:       contracts.DispatchEventBodyMax,
		RequestBytes:         core.MaxJSONRequestBytes,
		DocumentBytes:        core.MaxDocumentMarkdownBytes,
		HandoffBytes:         contracts.DispatchHandoffBodyMax,
	}
}
