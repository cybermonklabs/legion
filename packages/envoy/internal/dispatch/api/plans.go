package api

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// The plan each run of an issue ran from, which a Legion daemon writes (isIssueDaemon: the
// daemon of the issue's project, or the daemon of another project whose broker token proves it)
// when the run's work starts and again at each later version of the owner's plan that Legion takes
// (PUT /api/v1/issues/{key}/plans/{id}, and PUT /api/v2/issues/{key}/plans/{id}), and the read of a
// project's finished issues (GET /api/v1/projects/{key}/plans, and GET
// /api/v2/projects/{key}/plans): each with its plan, the rating each retro gave it with the reason,
// the time from the first start of its step records to the last end, its count of failed steps,
// its count of fixes, and the experiment and the variant the step records of its newest run name,
// null where they name none. The read also counts each issue's step records that name an agent
// against their set model. Both live in internal/dispatch/workflowstore, the one writer of the
// nodes and tuples that hold the plans and the step records.
//
// The write is the daemon's alone, as a step record's is (403 STEP_WRITER), and reads the issue with
// no open check. A write that sets a field appends one plan.recorded in the write's own
// transaction, carrying the plan as the route answers it and the fields that write set
// (model.PlanRecordedEventPayload); a write that sets none appends none. Like step.recorded
// (steps.go) it is a row no issue owns, published on the record family alone, so it never moves
// the issue's last_seq, and it is quiet. The read writes nothing, reads the project, then
// its finished issues in one statement, which keeps those with a plan or a rating and bounds their
// number itself when the query asks, and is a read of the read class (routeDecl.Read at /api/v1,
// routeRow.Read at /api/v2), which a read-only credential may call.
//
// The refusals of a plan write, beside the step write's STEP_WRITER, the package's own decode
// error and 404 ISSUE_NOT_FOUND, are each the code contracts gives it, which the Legion daemon
// reads to end a row on: apicode.PlanInput, a plan value outside its form, or a plan that does not
// name its generation, its source and its tasks, the message naming the field
// (workflowstore.ErrPlanInput); and apicode.PlanOtherIssue, an id whose plan is the plan of another
// issue.

// planRecordInput is the body PUT /api/v1/issues/{key}/plans/{id} and its /api/v2 route take: the
// writer, the run the plan is of, its source, the owner's document and version for the source
// owner, and its tasks.
type planRecordInput struct {
	Actor      *model.Actor    `json:"actor"`
	Generation *int64          `json:"generation" required:"true"`
	Source     *string         `json:"source" enum:"default,owner" required:"true"`
	ArtifactID *string         `json:"artifact_id"`
	Version    *int            `json:"version"`
	Tasks      []planTaskInput `json:"tasks" required:"true"`
}

// planTaskInput is one task of a written plan: its id, its steps in order, each a role or
// `role:key` or such steps joined by `+` (`tester+reviewer`, workflowstore.JoinedSteps), and the
// tasks of the plan it needs, each by its id, [] for a task that needs none. A write with no needs,
// a daemon's of the release before, records the task's needs as not recorded, as does a write a
// Dispatch of the release before took, since it ignores the member.
//
// So needs is an exception to the rule that a member whose loss changes what a request does ships
// as a new route (docs/site/src/content/docs/dispatch/server/processes.md, "Two builds at once",
// "Request bodies", names it): a Dispatch of the release before drops it, and a later write at the
// same version cannot put it back (workflowstore.PutPlan). It ships as a member because the loss
// changes only what the steps read shows, never what Legion runs: the daemon, the one writer of
// this route, reads no need back from Dispatch. And the release that adds it deploys Dispatch
// before the daemon (docs/rollbacks/sections/rolling-back-the-release-that-records-each-tasks-needs.md,
// "Rolling back the release that records each task's needs"), so a daemon that writes needs reaches
// a Dispatch that drops them only when that order is not kept, and then each such plan reads its
// needs as not recorded.
//
// attesters is each step of the plan whose attested inputs hold the task, {task, place}, the
// attesting task and the step's place in it, [] where the plan requires no attestation of the task.
// A write with no attesters records them as not recorded, which Dispatch's check of a Legion pull
// request refuses rather than read as none required, so its loss on a Dispatch of the release
// before fails closed. block_id is the task's block identity, which the attestation read matches
// each verdict's block IDs against (workflowstore.IssueAttestations); a Dispatch of the release
// before drops it, under the same deploy order. A write at the version and document the plan holds
// fills the attesters or block ID of a task that holds none (workflowstore.PutPlan), so a daemon
// that writes them for a plan it took before records them without a new version.
//
// It has the fields of workflowstore.PlanTask and model.PlanTask, so a task converts between the
// three, and a field added to one of them alone fails the build rather than being dropped on the
// way.
type planTaskInput struct {
	ID        string                `json:"id" required:"true"`
	BlockID   string                `json:"block_id,omitempty"`
	Steps     []string              `json:"steps,omitempty"`
	Owner     string                `json:"owner,omitempty"`
	PartOf    string                `json:"part_of,omitempty"`
	Issue     string                `json:"issue,omitempty"`
	View      string                `json:"view,omitempty"`
	Needs     *[]string             `json:"needs"`
	Attesters *[]model.PlanAttester `json:"attesters"`
}

// putIssuePlan writes the plan of one run of an issue and answers it as it stands after the
// write. A higher version replaces the plan fact. A write of the same version, source and
// document can fill missing block IDs or attesters without replacing the other fields of the
// fact (workflowstore.PutPlan).
func (s *server) putIssuePlan(w http.ResponseWriter, r *http.Request) {
	var input planRecordInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.putIssuePlanFrom(w, r, input, nil)
}

// putIssuePlanFrom is the write both versions make of the plan of one run of an issue, input its
// body: the writer held to the issue's daemon's session (requireIssueDaemon), then the write,
// answering the plan. unchanged is /api/v2's no-op rule (dispatch://INFRA-4071/spec R8), asked of
// the plan the issue already holds under the id, read on the pool before the write: where it
// answers true, the plan is answered as it stands and nothing is written. /api/v1 passes nil, and
// writes.
func (s *server) putIssuePlanFrom(w http.ResponseWriter, r *http.Request, input planRecordInput, unchanged func(workflowstore.Plan) bool) {
	actor, key, ok := s.requireIssueDaemon(w, r, input.Actor, "a plan")
	if !ok {
		return
	}
	if unchanged != nil {
		if id, err := uuid.Parse(r.PathValue("id")); err == nil {
			held, found, err := workflowstore.PlanOfIssue(r.Context(), s.deps.Store.Pool, key, id.String())
			if err != nil {
				s.writeHandlerError(w, r, err)
				return
			}
			if found && unchanged(held) {
				WriteJSON(w, http.StatusOK, planRecord(held))
				return
			}
		}
	}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	project, ok := s.lockRecordedIssue(w, r, tx, key)
	if !ok {
		return
	}
	// A body with no tasks stays nil, which the store refuses as a list left out (tasks is
	// required), apart from an empty list, which it refuses as a plan with no task.
	var tasks []workflowstore.PlanTask
	if input.Tasks != nil {
		tasks = make([]workflowstore.PlanTask, len(input.Tasks))
		for index, task := range input.Tasks {
			tasks[index] = workflowstore.PlanTask(task)
		}
	}
	written, set, err := workflowstore.PutPlan(r.Context(), tx, workflowstore.PlanWrite{
		ID: r.PathValue("id"), Issue: key, Project: &project, Source: input.Source,
		Generation: input.Generation, Document: input.document(), Tasks: tasks,
	}, actor, time.Now())
	switch {
	case errors.Is(err, workflowstore.ErrPlanInput):
		writeError(w, r, apicode.PlanInput, err.Error())
		return
	case errors.Is(err, workflowstore.ErrPlanOtherIssue):
		writeError(w, r, apicode.PlanOtherIssue, err.Error())
		return
	case err != nil:
		s.writeHandlerError(w, r, err)
		return
	}
	record := planRecord(written)
	s.commitRecordWrite(w, r, tx, actor, set, model.PlanRecordedEventType, func(changed []string) any {
		return model.PlanRecordedEventPayload{PlanRecord: record, Changed: changed}
	}, record)
}

// document is the owner's document input states as the store's one value: each half the body
// leaves out, or sends null, "" or 0, is "" or 0, which states nothing. The store refuses a half an
// owner's plan leaves out, and a half a default plan names, naming it, after it has checked the
// plan's generation and source.
func (input planRecordInput) document() workflowstore.PlanDocument {
	var document workflowstore.PlanDocument
	if input.ArtifactID != nil {
		document.ArtifactID = *input.ArtifactID
	}
	if input.Version != nil {
		document.Version = *input.Version
	}
	return document
}

// listProjectPlans is the finished issues of one project, newest close first:
// GET /api/v1/projects/{key}/plans, their close bounded by ?since= and ?until=, those with a plan
// or a rating alone with ?planned_or_rated=true, and at most ?limit= of them, with the two counts
// the limit's answer carries.
func (s *server) listProjectPlans(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	query := r.URL.Query()
	window, err := parsePlansWindow(query)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, err.Error())
		return
	}
	filter, err := parsePlansFilter(query)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	if _, err := s.loadProject(r.Context(), s.deps.Store.Pool, key); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	finished, err := projectFinishedIssues(r.Context(), s.deps.Store.Pool, key, window, filter)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	read := model.ProjectPlans{Project: key, Issues: finished.Issues}
	if filter.Limit > 0 {
		read.Total, read.FinishedTotal = &finished.Total, &finished.FinishedTotal
	}
	WriteJSON(w, http.StatusOK, read)
}

// finishedIssuesRead is what projectFinishedIssues answers: the issues it lists, as both versions
// answer them, and the two counts of workflowstore.PlansRead.
type finishedIssuesRead struct {
	Issues               []model.FinishedIssue
	Total, FinishedTotal int
}

// projectFinishedIssues is each finished issue of project whose close is within window and that
// filter keeps, newest close first, at most filter.Limit of them where it is above 0, as both
// versions list it: its plan, the rating of each of its retros, the span of its step records, its
// count of failed steps, and the experiment and the variant its newest run's records name
// (workflowstore.ProjectPlans). Beside the issues it counts Total, every issue the window and
// filter.PlannedOrRated keep, those the limit leaves out among them, and FinishedTotal, every
// finished issue of the window.
func projectFinishedIssues(ctx context.Context, q store.Queryer, project string, window workflowstore.Window, filter workflowstore.PlansFilter) (finishedIssuesRead, error) {
	finished, err := workflowstore.ProjectPlans(ctx, q, project, window, filter)
	if err != nil {
		return finishedIssuesRead{}, err
	}
	read := finishedIssuesRead{
		Issues:        make([]model.FinishedIssue, len(finished.Issues)),
		Total:         finished.Total,
		FinishedTotal: finished.FinishedTotal,
	}
	for index, issue := range finished.Issues {
		listed := model.FinishedIssue{
			Issue: issue.Issue, Title: issue.Title, ClosedAt: issue.ClosedAt,
			Ratings:   make([]model.PlanRating, len(issue.Ratings)),
			StartedAt: issue.StartedAt, EndedAt: issue.EndedAt, FailedSteps: issue.FailedSteps,
			SetModelSteps: model.SetModelSteps(issue.SetModelSteps),
			Fixes:         issue.Fixes,
		}
		if issue.Plan != nil {
			plan := planRecord(*issue.Plan)
			listed.Plan = &plan
		}
		if issue.Experiment != nil {
			drawn := *issue.Experiment
			listed.Experiment, listed.Variant = &drawn.Experiment, &drawn.Variant
		}
		for place, rating := range issue.Ratings {
			listed.Ratings[place] = model.PlanRating(rating)
		}
		// The span is known only where the latest end is not before the earliest start: a run whose
		// start Dispatch never got that ended before a later run started, whose end has not landed,
		// holds no time to count.
		if issue.StartedAt != nil && issue.EndedAt != nil && !issue.EndedAt.Before(*issue.StartedAt) {
			seconds := int64(issue.EndedAt.Sub(*issue.StartedAt) / time.Second)
			listed.DurationSeconds = &seconds
		}
		read.Issues[index] = listed
	}
	return read, nil
}

// projectPlansLimitMax is the most issues one plans read answers with ?limit=.
const projectPlansLimitMax = 100

// parsePlansWindow is the plans read's [since, until) window on the close (parseWindow); the read
// rounds each bound up to the microsecond it compares.
func parsePlansWindow(query url.Values) (workflowstore.Window, error) {
	since, until, err := parseWindow(windowBound{name: "since", text: query.Get("since")}, windowBound{name: "until", text: query.Get("until")})
	return workflowstore.Window{Since: since, Until: until}, err
}

// parsePlansFilter is the plans read's ?planned_or_rated= and ?limit=. planned_or_rated=true keeps
// only an issue with a plan or a rating, as ?open=true keeps the open issues of GET /api/v1/issues,
// and false, or an absent or blank one, keeps every issue; it is read as url.Values.Get reads it,
// the first value as it stands (parseQueryBool), and any other value is 400 INVALID_QUERY, as the
// /api/v2 read refuses it. A limit is 1 to projectPlansLimitMax (parseEventLimit's 400
// INVALID_QUERY otherwise), and an absent or blank one bounds nothing.
func parsePlansFilter(query url.Values) (workflowstore.PlansFilter, error) {
	plannedOrRated, present, valid := parseQueryBool(query, "planned_or_rated", false, true)
	if present && !valid {
		return workflowstore.PlansFilter{}, errorf(apicode.InvalidQuery, "planned_or_rated must be true or false")
	}
	filter := workflowstore.PlansFilter{PlannedOrRated: plannedOrRated}
	if raw := query.Get("limit"); strings.TrimSpace(raw) != "" {
		limit, err := parseEventLimit(raw, projectPlansLimitMax)
		if err != nil {
			return workflowstore.PlansFilter{}, err
		}
		filter.Limit = limit
	}
	return filter, nil
}

// planRecord is a plan as the routes answer it: the owner's document and version are null for a
// plan of the source default, which has neither, and its tasks are never null.
func planRecord(plan workflowstore.Plan) model.PlanRecord {
	record := model.PlanRecord{
		ID: plan.ID, Issue: plan.Issue, Generation: plan.Generation, Source: plan.Source,
		Tasks: make([]model.PlanTask, len(plan.Tasks)),
	}
	if plan.Document != nil {
		document := *plan.Document
		record.ArtifactID, record.Version = &document.ArtifactID, &document.Version
	}
	for index, task := range plan.Tasks {
		record.Tasks[index] = model.PlanTask(task)
	}
	return record
}
