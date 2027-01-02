package legion

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var projectPlansWindowRefusal = apicode.Refusal{Condition: apicode.ProjectPlansWindowInvalid, Code: apicode.InvalidQuery}

var _ = core.DeclareRow(func(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/projects/{key}/plans", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath, OnRequestPool: true,
		OwnerRules: []ownerrule.Rule{store.OwnerReadsProjectRuns},
		Read:       s.DeclaredRead("GET /api/v1/projects/{key}/plans"),
		Description: "The finished issues of the project, those whose status is done and whose closed_at is set, " +
			"newest close first, their close within from and to on closed_at, RFC3339, from inclusive and to exclusive " +
			"(400 INVALID_QUERY when from is not before to): each {issue, title, closed_at, plan, plans, ratings, " +
			"started_at, ended_at, duration_seconds, failed_steps, attempts, failures, experiment, variant, " +
			"set_model_steps, fixes}. plan is the plan of the " +
			"issue's newest run as the Legion daemon wrote it {id, issue, generation, source, artifact_id, version, " +
			"tasks: [{id, steps, needs}]}, " +
			"needs null where the write recorded none, and the plan null for an issue " +
			"with none; plans is every plan selection the issue's runs recorded, in the shape of plan, newest first: " +
			"each version of the newest run's plan as that version was written, then those of each older run, [] " +
			"for none, and a needed issue the caller may not see is left out of each, as of plan; ratings is the " +
			"rating of its retros, in the order they ran, {rating, reason, step_id, ended_at}. A run is a step record " +
			"or an attempt of a task, and an attempt that both record is one run; started_at is the earliest start " +
			"of its runs, ended_at the latest end and duration_seconds the whole seconds between them, each null where " +
			"no run holds one, and duration_seconds null too where that end is before that start, a time " +
			"Dispatch cannot count; failed_steps counts its step records of kind step that failed; attempts counts " +
			"its runs; failures counts its runs of kind step that failed, a step record whose result is failed or " +
			"a task attempt whose report Dispatch decided as fail, so it counts what failed_steps counts and the " +
			"failed task attempts beside it; and fixes counts its runs that name a fix_check, the runs that fixed a " +
			"failed CI check; experiment and " +
			"variant are the experiment a draw put the issue in and the variant it drew there, as the step records " +
			"of its newest run name them, each null where they name none. planned_or_rated=true keeps only an " +
			"issue with a plan or at least one rating, and total then counts those alone. It writes nothing, and a " +
			"read-only token may call it. limit 1 to 200 (default 50) and offset. 404 " +
			"PROJECT_NOT_FOUND for a project that does not exist. With Dispatch-Trees: 1, text_tree and role_prompt_tree stand beside a " +
			"plan task's text and role_prompt.",
		Handler:  (&Server{Server: s}).listProjectPlansV2,
		Resource: "plans", Kind: routing.KindCollection, TimeFields: []string{"closed_at"},
		Query:    projectPlansV2Query{},
		Shape:    core.RouteShape{Status: http.StatusOK, Response: core.Page[FinishedIssueRead]{}},
		Refusals: core.ListRefusals(core.ProjectMissingRefusal, projectPlansWindowRefusal),
	}
})
