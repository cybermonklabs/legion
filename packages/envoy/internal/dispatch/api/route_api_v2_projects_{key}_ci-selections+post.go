package api

import (
	"fmt"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/citarget"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPost, Pattern: "/projects/{key}/ci-selections", Auth: authAny, Versions: onlyV2,
		ActionsReport: true,
		Description: "Store one complete snapshot of the targets a CI run reached and their explicit complement. " + actionsReportDescription +
			"Only ci.yaml's selection-report job may send the snapshot, and GitHub must identify its producer as the targets job of the same run, attempt and head. " +
			"Tested_tree must be the tree the run tested; base must be a 40-hex commit. A pull request report omits comparison_head or leaves it empty; a merge group report names a 40-hex comparison_head. " +
			"Only a merge bot staging push can name its members, in admission order, by pull request number and exact head. " +
			fmt.Sprintf("A snapshot past %d at one commit is refused whole with 400 CAP_EXCEEDED and permanently marks that commit over the selection bound. ", citarget.MaxSelectionReports) +
			"Answers 201 with the stored snapshot id.",
		Handler: s.recordCISelection, Resource: "ci-selections", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: ciSelectionReportBody{}},
		Shape: routeShape{Status: http.StatusCreated, Response: ciReportStored{}},
		Scope: scopeProject, ProjectOf: projectPathProject,
		Refusals: ciReportRefusals(
			apicode.Refusal{Condition: apicode.CIReportWrongTestedTree, Code: apicode.CommitNotTheRuns},
			apicode.Refusal{Condition: apicode.CIReportWrongJob, Code: apicode.CheckNotThisJobs},
		),
	}
})
