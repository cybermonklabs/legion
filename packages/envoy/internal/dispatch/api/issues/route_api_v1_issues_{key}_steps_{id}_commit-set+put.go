package issues

import (
	"net/http"

	"github.com/sjawhar/envoy/dispatchops/earlierwork"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodPut, Pattern: "/issues/{key}/steps/{id}/commit-set", Caller: routing.Caller{Kind: routing.CallerStepWriter, Record: "a step record"}, Versions: routing.OnlyV1,
		Sight: routing.SightPath, FullMembersOnly: true,
		Description: earlierwork.StepCommitsText(apicode.NULCharacter.V1Name()),
		Handler:     (&Server{Server: s}).putIssueStepCommits,
		GoingExempt: goingWriteLegionRecord,
		Resource:    "commit-set", Kind: routing.KindSingleton,
		Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: earlierwork.StepCommitsInput{}},
		Shape: core.RouteShape{Status: http.StatusOK, Response: model.StepRecord{}},
		Scope: routing.ScopeProject, ProjectOf: routing.ProjectPathIssue,
		IDs: &routing.IDRoute{Reason: "a step record id: the uuid the Legion daemon derives for one run of one step"},
		Refusals: []apicode.Refusal{
			core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, stepInputInvalidRefusal, stepWriterRefusal,
			{Condition: apicode.StepMissing, Code: apicode.StepNotFound},
			{Condition: apicode.StepOfAnotherIssue, Code: apicode.StepOtherIssue},
		},
	}
})
