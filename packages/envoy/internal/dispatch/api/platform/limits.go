package platform

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	askroutes "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/files"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/usecases/asking"
)

// LimitSetText says what each member of LimitSet bounds, for the description of a route that answers it.
const LimitSetText = "block_units, how " +
	"long one block of a body may be; item_blocks, how many blocks a body may hold; ask_options and " +
	"ask_units, how many options an ask may have and how long its question and options are together; " +
	"ask_question_units, how long a new ask's question may be; approval_summary_units, how long an " +
	"approval request's summary may be, both in UTF-16 code units; " +
	"event_body_units, how long a body an event carries whole may be; request_bytes, document_bytes and " +
	"handoff_bytes, the bytes a request, a document and a handoff body may hold; and file_bytes, the largest " +
	"file an upload may hold, with file_too_large, the words this server refuses a larger upload with, " +
	"which name the deployment's place for larger files where it has one"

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
