package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/ci-targets", Auth: authAny, Versions: onlyV2,
		ActionsReport: true,
		Description: "Store one invocation's Bazel target observations. " + actionsReportDescription +
			"The body names commit, unit, configuration (empty for plain), invocation, records and summaries. " +
			"The commit uses " + commitid.Words + ". " +
			"Only a merge bot staging push can name its members, in admission order, by pull request number and exact head. " +
			"A contradiction of an earlier batch of the same invocation is 400 RESULT_CONTRADICTS. " +
			fmt.Sprintf("A batch that would exceed %d rows for one target at one commit is refused whole with 400 CAP_EXCEEDED and permanently marks each of its targets over the bound. ", citarget.MaxTargetRows) +
			"Answers 201 with the stored report id.",
		Handler: s.recordCITargets, Resource: "ci-targets", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: ciTargetReportBody{}},
		Shape: routeShape{Status: http.StatusCreated, Response: ciReportStored{}},
		Scope: scopeProject, ProjectOf: projectPathProject,
		Refusals: ciReportRefusals(apicode.Refusal{Condition: apicode.CIReportContradicts, Code: apicode.ResultContradicts}),
	}
})
