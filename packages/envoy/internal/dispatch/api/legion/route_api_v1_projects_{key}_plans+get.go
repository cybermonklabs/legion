package legion

import (
	"fmt"
	"net/http"

	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var _ = core.DeclareRoute(core.RouteDecl{
	Method:  http.MethodGet,
	Pattern: "/api/v1/projects/{key}/plans",
	Caller:  routing.Caller{Kind: routing.CallerSignedIn},
	Sight:   routing.SightPath, FullMembersOnly: true,
	OwnerRules:  []ownerrule.Rule{store.OwnerReadsProjectRuns},
	Description: fmt.Sprintf("Each finished issue of the project, one whose status is done and whose closed_at is set, newest close first, its close within [since, until) where ?since= and ?until= (RFC 3339) name either bound: {project, issues: [{issue, title, closed_at, plan, plans, ratings, started_at, ended_at, duration_seconds, failed_steps, attempts, failures, experiment, variant, set_model_steps, fixes}]}. ?planned_or_rated=true keeps only an issue with a plan or at least one rating, and false, or an absent or blank one, keeps every issue. ?limit= (1 to %d) answers at most that many, the newest close first of the issues the window and planned_or_rated keep, and an absent or blank one bounds nothing; the read keeps and bounds them in its statement, so it answers no row of an issue it does not list. With a limit the answer also carries total, every issue the window and planned_or_rated keep, those the limit leaves out among them, and finished_total, every finished issue of the window; without one the answer carries neither. plan is the plan of the issue's newest run as the Legion daemon wrote it {id, issue, generation, source, artifact_id, version, tasks: [{id, steps, needs}]}, each task's needs null where the write recorded none, and plan null for an issue with none; plans is every plan selection the issue's runs recorded, in the shape of plan, newest first: each version of the newest run's plan as that version was written, then those of each older run, [] for none, and a needed issue the caller may not see is left out of each, as of plan; ratings is the rating of each of its retros, in the order they ran, {rating, reason, step_id, ended_at}. A run is a step record or an attempt of a task, and an attempt that both record is one run; started_at is the earliest start of its runs, ended_at the latest end and duration_seconds the whole seconds between them, each null where no run holds one, and duration_seconds null too where that end is before that start, a time Dispatch cannot count; failed_steps counts its step records of kind step that failed; attempts counts its runs; failures counts its runs of kind step that failed, a step record whose result is failed or a task attempt whose report Dispatch decided as fail, so it counts what failed_steps counts and the failed task attempts beside it; and fixes counts its runs that name a fix_check, the runs that fixed a failed CI check; experiment and variant are the experiment a draw put the issue in and the variant it drew there, as the step records of its newest run name them, each null where they name none. set_model_steps {on, off, unknown} counts its step records that name an agent, each record in one count. on counts those that name a set model, know their counts and name no other model. off counts those that name a set model, know their counts and name another model. unknown counts every other one. It writes nothing. 404 PROJECT_NOT_FOUND for a project Dispatch does not hold, 400 INVALID_QUERY for a bound that is no RFC 3339 time or a since not before its until, a planned_or_rated other than true or false, or a limit that is neither blank nor a whole number from 1 to %d.", projectPlansLimitMax, projectPlansLimitMax),
	Handler: func(s *core.Server, arg0 http.ResponseWriter, arg1 *http.Request) {
		(&Server{Server: s}).listProjectPlans(arg0, arg1)
	},
	Successor: core.SuccessorIs(http.MethodGet, "/projects/{key}/plans"),
	Read:      routing.Read{Writes: routing.ReadWritesNothing, AsOf: routing.AsOfNoHistory},
	Shape: core.RouteShape{
		Status: http.StatusOK, Response: ProjectPlansRead{}, Params: apiaccess.ProjectPlansQuery{},
	},
})
