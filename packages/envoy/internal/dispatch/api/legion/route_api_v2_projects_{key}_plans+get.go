package legion

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

var projectPlansWindowRefusal = apicode.Refusal{Condition: apicode.ProjectPlansWindowInvalid, Code: apicode.InvalidQuery}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/plans", Caller: core.CallerRule{Kind: core.CallerSignedInForAPI}, Versions: core.OnlyV2ForAPI,
		Sight: core.SightPathForAPI,
		Read:  s.DeclaredRead("GET /api/v1/projects/{key}/plans"),
		Description: "The finished issues of the project, those whose status is done and whose closed_at is set, " +
			"newest close first, their close within from and to on closed_at, RFC3339, from inclusive and to exclusive " +
			"(400 INVALID_QUERY when from is not before to): each {issue, title, closed_at, plan, ratings, " +
			"started_at, ended_at, duration_seconds, failed_steps, experiment, variant, set_model_steps, fixes}. plan is " +
			"the plan of the " +
			"issue's newest run as the Legion daemon wrote it {id, issue, generation, source, artifact_id, version, " +
			"tasks: [{id, steps, needs}]}, " +
			"needs null where the write recorded none, and the plan null for an issue " +
			"with none; ratings is the rating of its retros, in the " +
			"order they ran, {rating, reason, step_id, ended_at}; started_at is the earliest start of its step " +
			"records, ended_at the latest end and duration_seconds the whole seconds between them, each null where " +
			"no record holds one, and duration_seconds null too where that end is before that start, a time " +
			"Dispatch cannot count; failed_steps counts its step records of kind step that failed, and fixes its step " +
			"records that name a fix_check, the runs that fixed a failed CI check; experiment and " +
			"variant are the experiment a draw put the issue in and the variant it drew there, as the step records " +
			"of its newest run name them, each null where they name none. planned_or_rated=true keeps only an " +
			"issue with a plan or at least one rating, and total then counts those alone. It writes nothing, and a " +
			"read-only token may call it. limit 1 to 200 (default 50) and offset. 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist.",
		Handler:  (&Server{Server: s}).listProjectPlansV2,
		Resource: "plans", Kind: core.KindCollectionForAPI, TimeFields: []string{"closed_at"},
		Query:       projectPlansV2Query{},
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.Page[model.FinishedIssue]{}},
		Refusals:    core.ListRefusals(core.ProjectMissingRefusal, projectPlansWindowRefusal),
		RefusalForm: core.RefusalProblem,
	}
})
