package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
	askroutes "github.com/sjawhar/envoy/internal/dispatch/asks/routes"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/usecases/asking"
)

func (s *server) getLimits(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, dispatchLimits())
}

func (s *server) getLimitSet(w http.ResponseWriter, r *http.Request) {
	WriteJSON(w, http.StatusOK, model.DispatchLimitSet{
		DispatchLimits: dispatchLimits(),
		FileBytes:      files.MaxObjectSize,
		FileTooLarge:   uploadTooLarge(s.deps.LargeFileStorage).Message,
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
		RequestBytes:         maxJSONRequestBytes,
		DocumentBytes:        maxDocumentMarkdownBytes,
		HandoffBytes:         contracts.DispatchHandoffBodyMax,
	}
}
