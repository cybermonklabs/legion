package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		Method: http.MethodPut, Pattern: "/results/{id}/supersession", Caller: callerRule{Kind: CallerResultSupersession}, Versions: onlyV2,
		Sight: sightPath,
		Description: "Explain why the result {id} replaces the earlier result named in supersedes. Use at least three words and " +
			"twelve letters or digits in reason. Give both measurement contexts with the branch recorded with each result " +
			"and each environment. The measurements must be unretracted and match in check, check words, subject, program, " +
			"commit, repository and recorded run branch. The earlier result must have been inserted first. " +
			"A signed-in person or a session proved by its credential can review another author. Newly recorded later results " +
			"need a verified author. Only a signed-in person can review a pre-existing result with no proved recorder. " +
			"If an older measurement has no recorded run branch, an independent signed-in person can explicitly attest " +
			"to it with attest_legacy_branches. Dispatch stores the attestation with that person's identity and the branches " +
			"they provided. Dispatch derives no run branch from the commit. Newly recorded measurements need their own run branch. " +
			"Dispatch resolves the exact branch in the measurement's repository and checks that the branch head carries the commit. " +
			"A project-scoped credential must cover the check and both recording issues. " +
			"Both results stay readable. For branch code checks the link makes the earlier result stop counting at that branch " +
			"while the later result still counts. Recording the explanation appends result.superseded so Legion can refresh " +
			"a waiting close check. An identical request by the same reviewer returns the existing explanation.",
		Handler: s.putResultSupersessionV2, Resource: "supersession", Kind: kindSingleton,
		Body:  requestBody{Kind: bodyJSON, Type: checkResultSupersessionInput{}},
		Shape: routeShape{Status: http.StatusOK, Response: displaymodel.CheckResultSupersession{}},
		Scope: scopeProject, ProjectOf: projectPathResult,
		IDs: &idRoute{Reason: "a check result id"},
		Refusals: []apicode.Refusal{
			ownerBusyRefusal, undeclaredKeyRefusal, resultMissingRefusal,
			{Condition: apicode.ResultSupersessionInvalid, Code: apicode.ResultSupersessionInput},
			{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable},
			{Condition: apicode.ResultSupersessionReviewer, Code: apicode.ResultSupersessionForbidden},
			{Condition: apicode.ResultSupersessionAlreadySet, Code: apicode.ResultSupersessionConflict},
			{Condition: apicode.ResultRetractedBefore, Code: apicode.ResultRetracted},
		},
	}
})
