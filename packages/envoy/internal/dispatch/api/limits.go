package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *server) getLimits(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	WriteJSON(w, http.StatusOK, model.DispatchLimits{
		BlockUnits:           contracts.DispatchBlockUnits,
		ItemBlocks:           contracts.DispatchItemBlocks,
		AskOptions:           maxAskOptions,
		AskUnits:             contracts.DispatchEventBodyMax,
		AskQuestionUnits:     asks.InputUnits,
		ApprovalSummaryUnits: asks.InputUnits,
		EventBodyUnits:       contracts.DispatchEventBodyMax,
		RequestBytes:         maxJSONRequestBytes,
		DocumentBytes:        maxDocumentMarkdownBytes,
		HandoffBytes:         contracts.DispatchHandoffBodyMax,
	})
}
