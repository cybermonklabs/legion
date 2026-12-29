package api

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = declareRow(func(s *server) routeRow {
	return routeRow{
		OwnerRules: []store.OwnerRule{store.OwnerWalksIssueTree, store.OwnerReadsRepositoryReferences, store.OwnerFindsCopiedProjects, store.OwnerFillsCopiedSources},
		Method:     http.MethodPost, Pattern: "/issues/{key}/result-carries", Caller: callerRule{Kind: callerSignedIn},
		Sight:       sightPath,
		Description: resultCarryDescription + " Answers 201 with the stored result and its line. A closed issue only takes a carry of an after_merge or default_branch check (409 ISSUE_CLOSED). A check reworded at each attempt gives 409 CHECK_CONTENDED, with nothing recorded.",
		Handler:     s.recordResultCarry,
		Resource:    "result-carries", Kind: kindCollection, Key: "{id}",
		Body:  requestBody{Kind: bodyJSON, Type: carryCheckResultInput{}},
		Shape: routeShape{Status: http.StatusCreated, Response: checkResultRecorded{}},
		Scope: scopeProject, ProjectOf: projectPathIssue,
		Refusals: carryResultRefusals(issueClosedRefusal, apicode.Refusal{Condition: apicode.CheckReworded, Code: apicode.CheckContended}),
	}
})
