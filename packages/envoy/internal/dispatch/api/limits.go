package api

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

func (s *server) getLimits(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, model.DispatchLimits{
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
	})
}
