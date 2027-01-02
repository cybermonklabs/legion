package checks

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/results/{id}/supersession", Caller: routing.Caller{Kind: routing.CallerResultSupersession}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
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
		Going:   goingapi.Declared{Row: "Explain why a result replaces another", Words: map[string]string{"id": "result", "attest_legacy_branches": "legacy branches attested", "supersedes": "replaced result"}, Lookup: map[string]string{"id": "result", "supersedes": "result"}, Content: []string{"verdict", "observed", "retracted"}, Example: "say the new load test result replaces the old one, which used stale data"},
		Handler: (&Server{Server: s}).putResultSupersessionV2, Resource: "supersession", Kind: routing.KindSingleton,
		AuthorizeStoredSuccess: (&Server{Server: s}).authorizeStoredSupersession,
		Body:                   routing.RequestBody{Kind: routing.BodyJSON, Type: core.CheckResultSupersessionInput{}},
		Shape:                  core.RouteShape{Status: http.StatusOK, Response: displaymodel.CheckResultSupersession{}},
		Scope:                  routing.ScopeProject, ProjectOf: routing.ProjectPathResult,
		IDs: &routing.IDRoute{Reason: "a check result id"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, resultMissingRefusal,
			{Condition: apicode.ResultSupersessionInvalid, Code: apicode.ResultSupersessionInput},
			{Condition: apicode.GitHubReadFailed, Code: apicode.GitHubUnreadable},
			{Condition: apicode.ResultSupersessionReviewer, Code: apicode.ResultSupersessionForbidden},
			core.ProjectNotCoveredRefusal,
			{Condition: apicode.ResultSupersessionAlreadySet, Code: apicode.ResultSupersessionConflict},
			{Condition: apicode.ResultRetractedBefore, Code: apicode.ResultRetracted},
		},
	}
})
