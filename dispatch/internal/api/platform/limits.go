package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	askroutes "github.com/cybermonklabs/legion/dispatch/internal/asks/routes"
	"github.com/cybermonklabs/legion/dispatch/internal/files"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/usecases/asking"
	"github.com/cybermonklabs/legion/internal/contracts"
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
