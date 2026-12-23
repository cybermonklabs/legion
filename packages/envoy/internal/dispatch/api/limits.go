package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) getLimits(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, dispatchLimits())
}

func (s *server) getLimitSet(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, model.DispatchLimitSet{
		DispatchLimits: dispatchLimits(),
		FileBytes:      files.MaxObjectSize,
		FileTooLarge:   uploadTooLarge(s.deps.LargeFileStorage).message,
	})
}

func dispatchLimits() model.DispatchLimits {
	return model.DispatchLimits{
		BlockUnits:           contracts.DispatchBlockUnits,
		ItemBlocks:           contracts.DispatchItemBlocks,
		AskOptions:           maxAskOptions,
		AskUnits:             contracts.DispatchEventBodyMax,
		AskQuestionUnits:     maxAskInputUnits,
		ApprovalSummaryUnits: maxAskInputUnits,
		EventBodyUnits:       contracts.DispatchEventBodyMax,
		RequestBytes:         maxJSONRequestBytes,
		DocumentBytes:        maxDocumentMarkdownBytes,
		HandoffBytes:         contracts.DispatchHandoffBodyMax,
	}
}
