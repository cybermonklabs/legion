package results

import (
	"net/http"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/checkkit"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/documentkit"
)

// record writes (readResultRequest, checkResultInput.refusal, refuseMissingNegativeControl), with
func checkResultRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(core.DocumentRefusals([]apicode.Refusal{
		core.UndeclaredKeyRefusal, documentkit.IssueMissingRefusal, core.GitHubReadFailedRefusal, resultInputInvalidRefusal,
		{Condition: apicode.ResultCountsContradict, Code: apicode.ResultContradicts},
		{Condition: apicode.CheckMissing, Code: apicode.UnknownCheck},
		{Condition: apicode.ReferencedBlockIndexOwed, Code: apicode.BlockIndexOwed},
		{Condition: apicode.CheckRefAmbiguous, Code: apicode.CheckAmbiguous},
		{Condition: apicode.ResultOfCICheck, Code: apicode.CheckProvedByCI},
		{Condition: apicode.ResultCommitUnheld, Code: apicode.ResultCommitUnknown},
		{Condition: apicode.ResultPassWithoutNegativeControl, Code: apicode.NegativeControlRequired},
	}...), more...)
}

var (
	resultInputInvalidRefusal = apicode.Refusal{Condition: apicode.ResultInputInvalid, Code: apicode.ResultInput}
)

func (s *Server) recordIssueResultV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := core.V2Body[checkkit.CheckResultInput](r)
	if s.RefuseResultRole(w, r, core.V2BodyBytes(r), input.Actor, "issue") {
		return
	}
	s.recordCheckResultFrom(w, r, checkkit.ResultWrite{CheckResultInput: input})
}

func (s *Server) dryRunIssueResultV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	input := core.V2Body[checkkit.CheckResultInput](r)
	if s.RefuseResultRole(w, r, core.V2BodyBytes(r), input.Actor, "issue") {
		return
	}
	s.dryRunCheckResultFrom(w, r, checkkit.ResultWrite{CheckResultInput: input})
}
