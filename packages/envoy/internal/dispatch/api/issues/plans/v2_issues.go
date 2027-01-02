package plans

import (
	"net/http"
	"slices"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

var stepMissingRefusal = apicode.Refusal{Condition: apicode.StepMissing, Code: apicode.StepNotFound}

const stepRecordText = "attempt its place from 1 among the issue's runs of the same task, step and kind that the caller sees, " + stepMembersText

const stepMembersText = "rating and " +
	"rating_reason a retro's alone, experiment and variant the experiment a draw put the issue in and the " +
	"variant it drew there, start_commit, end_commit and fix_check the commits the run's task's head was at " +
	"when it started and when it ended and the block id of the CI check a fix run fixes, and repo and " +
	"pull_request the pull request the run worked on, its repository as owner/name and its number, each null " +
	"where the run holds none"

const hiddenRunText = "A run that an agent of a private project recorded is left out for a caller who cannot see that " +
	"project, and attempt counts the runs that are left. "

const continuedRunText = "A run of the older form that an import carried on as a taken run keeps its id, task, step, kind, generation and " +
	"attempt. Once the taken run has ended or is retired, it has that run's end: ended_at, result, report, " +
	"end_commit, rating and rating_reason, and its agent, session, model, start_commit, repo and pull_request where it names them. "

const stepEventText = "A closed issue takes a write too, and a write that sets a field appends one step.recorded, " +
	"carrying the record as this route answers it, but for attempt, which each read of the event counts for its own " +
	"reader, and changed, the fields that write set; a write that sets no field appends none. The event is published on notifications.dispatch.record.<PROJECT>.<KEY>.step.recorded, " +
	"with issue_key and project in the event: no issue owns it, so no issue event list holds it and the write never " +
	"moves the issue's sequence. It is quiet and notifies nobody."

const planEventText = "A closed issue takes a write too. But while the issue's own team holds its plan task, a task-form " +
	"write needs an active Legion issue. A write that sets a field appends one plan.recorded, " +
	"carrying the stored plan and changed, the fields that write set. A write at the version the " +
	"plan holds that fills missing attesters or block identities sets version and tasks. A write that sets no " +
	"field, or one sent again, appends none. A task's fixes_defect names a defect report UUID recorded on the issue. " +
	"An optional cancellations array gives each removed task's id and reason. A cancellation or transfer write that " +
	"selects a new plan version saves its answer as that version's receipt. Dispatch checks the writer's current plan " +
	"authority before it reads that receipt: a writer that no longer holds that authority is refused before Dispatch " +
	"compares the bodies. After that check, the same write sent again answers its first plan record. When a task-form " +
	"write for that plan id and version reaches the receipt, Dispatch compares its decoded body, actor aside, not its " +
	"bytes. A different body is 400 PLAN_INPUT. " +
	"The event is published on " +
	"notifications.dispatch.record.<PROJECT>.<KEY>.plan.recorded, with issue_key and project in the event: no issue " +
	"owns it, so no issue event list holds it and it does not move the issue's sequence. The event is quiet: its " +
	"notify flag is false. The outbox still uses it to wake the issue and the issues that depend on it. The same " +
	"write can also append events that an issue owns. For example, a message.created can tell the current " +
	"architect that a cancelled task's pull request is still open. Such an event moves that issue's sequence."

// planSourceDefaultText says, for both plan routes, how putIssuePlanFrom answers a task-form write
// with source default once the issue's newest plan has source owner.
const planSourceDefaultText = "A task-form write with source default writes nothing if the issue's newest plan has source " +
	"owner and the same or a later generation, unless the write passes over that plan. It passes over an owner plan of " +
	"tasks whose plan_group is owner or unset when the proven daemon of the issue's project writes plan_group default, " +
	"with passes_over_version set to that plan's version and generation set to that plan's generation, while the issue " +
	"has no task attempt and no recorded step. The default plan it writes then becomes the issue's newest plan. " +
	"Otherwise, if no earlier step answers, it answers 200 with that plan, under the " +
	"plan's own id, or 400 PLAN_INPUT if it names transfers. This check comes before Dispatch validates the plan record " +
	"that it would store. "

// planInputText says, for both plan routes, what plan validation (workflowstore.PlanWrite) refuses
// of the id and of a null, and which body is 400 INVALID_JSON. encoding/json decodes a null as an
// absent value.
const planInputText = "The id must be a UUID: plan validation refuses any other id with 400 PLAN_INPUT. A body that " +
	"does not decode, such as one with a string in generation, is 400 INVALID_JSON. A null decodes as an absent " +
	"value, so plan validation refuses a null source with 400 PLAN_INPUT. "

var (
	stepInputInvalidRefusal   = apicode.Refusal{Condition: apicode.StepInputInvalid, Code: apicode.StepInput}
	stepOfAnotherIssueRefusal = apicode.Refusal{Condition: apicode.StepOfAnotherIssue, Code: apicode.StepOtherIssue}
	stepWriterRefusal         = apicode.Refusal{Condition: apicode.StepWriterNotTheDaemon, Code: apicode.StepWriter}
)

func stepWriteRefusals() []apicode.Refusal {
	return []apicode.Refusal{
		core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, stepMissingRefusal, stepInputInvalidRefusal,
		stepOfAnotherIssueRefusal, stepWriterRefusal,
	}
}

func attestationWriteRefusals() []apicode.Refusal {
	return []apicode.Refusal{core.UndeclaredKeyRefusal, core.OwnerBusyRefusal, documentkit.IssueMissingRefusal, stepInputInvalidRefusal, stepWriterRefusal}
}

type issueStepsV2Query struct {
	core.PageQuery `dispatch:"private"`
}

type issueStepTasksV2Query struct {
	core.PageQuery `dispatch:"private"`
}

func (s *Server) readIssueStepTasksV2(w http.ResponseWriter, r *http.Request, includeClaimPlan bool) (model.IssueSteps, bool) {
	key := r.PathValue("key")
	if !s.RequireIssueV2(w, r, key) {
		return model.IssueSteps{}, false
	}
	read, err := s.readIssueSteps(r.Context(), key, includeClaimPlan)
	if err != nil {
		s.WriteHandlerError(w, r, core.IssueNotFoundOf(err, key))
		return model.IssueSteps{}, false
	}
	return read, true
}

func (s *Server) listIssueStepsV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[issueStepsV2Query](r)
	var shape core.ReadShape
	shape.Page(query.PageQuery)
	core.NoteReadShape(r.Context(), shape)
	read, ok := s.readIssueStepTasksV2(w, r, false)
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusOK, core.PageOf(StepRecordsOf(read.Tasks), query.PageQuery))
}

type pageOfStepTask struct {
	core.Page[model.StepTask]
	ClaimTasks []model.StepTask `json:"claim_tasks,omitempty" nullable:"false" description:"The current ordinary claim outline on the first page, on issues without a Legion plan."`
}

func (s *Server) listIssueStepTasksV2(w http.ResponseWriter, r *http.Request) {
	query := core.V2Query[issueStepTasksV2Query](r).PageQuery
	read, ok := s.readIssueStepTasksV2(w, r, query.Offset == 0)
	if !ok {
		return
	}
	routing.WriteJSON(w, http.StatusOK, pageOfStepTask{
		Page:       core.PageOf(read.Tasks, query),
		ClaimTasks: read.ClaimTasks,
	})
}

func (s *Server) putIssueStepV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[stepWriteInput](r)
	s.putIssueStepFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		held := body
		held.StepRun = stepHeld(body.StepRun, stored)
		if body.StartOrdinal != nil {
			held.StartOrdinal = stored.StartOrdinal
		}
		return apiform.ChangesNothing(body, held, apiform.NoSetterRecorded, "")
	})
}

func stepHeld(sent report.StepRun, stored workflowstore.StepRead) report.StepRun {
	held := sent
	held.StepIdentity = identityHeld(sent.StepIdentity, stored)
	held.Session = heldText(sent.Session, stored.Session)
	held.Model = heldText(sent.Model, stored.Model)
	held.SetModel = heldText(sent.SetModel, stored.SetModel)
	held.Profile = heldText(sent.Profile, stored.Profile)
	held.Result = heldText(sent.Result, stored.Result)
	held.Report = heldText(sent.Report, stored.Report)
	if sent.StartedAt != nil {
		held.StartedAt = stored.StartedAt
	}
	if sent.EndedAt != nil {
		held.EndedAt = stored.EndedAt
	}
	if sent.ReturnedTo != nil {
		held.ReturnedTo = stored.ReturnedTo
	}
	if sent.Answers != nil {
		held.Answers = nil
		if stored.Answers != nil {
			answers := make([]report.StepAnswerInput, len(*stored.Answers))
			for index, answer := range *stored.Answers {
				answers[index] = report.StepAnswerInput(answer)
			}
			held.Answers = &answers
		}
	}
	if core.Deref(sent.Repo) != "" || sent.PullRequest != nil {
		held.Repo, held.PullRequest = nil, nil
		if stored.PullRequest != nil {
			held.Repo, held.PullRequest = &stored.PullRequest.Repo, &stored.PullRequest.Number
		}
	}
	return held
}

func identityHeld(sent report.StepIdentity, stored workflowstore.StepRead) report.StepIdentity {
	held := sent
	held.Task = heldText(sent.Task, stored.Task)
	held.Kind = heldText(sent.Kind, stored.Kind)
	held.Role = heldText(sent.Role, stored.Role)
	held.Type = heldText(sent.Type, stored.Type)
	held.Agent = heldText(sent.Agent, stored.Agent)
	if sent.Step != nil {
		held.Step = &stored.Place
	}
	if sent.Generation != nil {
		held.Generation = &stored.Generation
	}
	return held
}

func heldText(member *string, value string) *string {
	if member == nil || *member == "" {
		return member
	}
	return &value
}

func (s *Server) putIssueStepRatingV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[stepRatingInput](r)
	body.RatingReason = core.LineFeedsOf(body.RatingReason)
	s.putIssueStepRatingFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		return apiform.ChangesNothing(body, ratingHeld(body, stored), apiform.NoSetterRecorded, "")
	})
}

func ratingHeld(sent stepRatingInput, stored workflowstore.StepRead) stepRatingInput {
	held := sent
	held.StepRun = stepHeld(sent.StepRun, stored)
	held.Rating, held.RatingReason = nil, nil
	if stored.Rating != nil {
		reason := lineending.ToLF(stored.Rating.Reason)
		held.Rating, held.RatingReason = &stored.Rating.Rating, &reason
	}
	return held
}

func (s *Server) putIssueStepExperimentV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body := core.V2Body[stepExperimentInput](r)
	s.putIssueStepExperimentFrom(w, r, body, apicode.StepNotFound, func(stored workflowstore.StepRead) bool {
		return apiform.ChangesNothing(body, experimentHeld(body, stored), apiform.NoSetterRecorded, "")
	})
}

func experimentHeld(sent stepExperimentInput, stored workflowstore.StepRead) stepExperimentInput {
	held := sent
	held.StepRun = stepHeld(sent.StepRun, stored)
	held.Experiment, held.Variant = nil, nil
	if stored.Experiment != nil {
		held.Experiment, held.Variant = &stored.Experiment.Experiment, &stored.Experiment.Variant
	}
	return held
}

func commitsHeld(sent stepCommitsInput, stored workflowstore.StepRead) stepCommitsInput {
	held := sent
	held.StepIdentity = identityHeld(sent.StepIdentity, stored)
	held.StartCommit = heldText(sent.StartCommit, stored.StartCommit)
	held.EndCommit = heldText(sent.EndCommit, stored.EndCommit)
	held.FixCheck = heldText(sent.FixCheck, stored.FixCheck)
	return held
}

func (s *Server) putIssuePlanV2(w http.ResponseWriter, r *http.Request) {
	if !s.RequireIssueV2(w, r, r.PathValue("key")) {
		return
	}
	body, err := s.readDocumentTasks(r.Context(), r.PathValue("key"), core.V2Body[core.PlanRecordInput](r))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.putIssuePlanFrom(w, r, body, func(stored workflowstore.Plan) bool {
		if stored.Document != nil && stored.TaskForm() && slices.ContainsFunc(stored.Tasks, func(task workflowstore.PlanTask) bool {
			return task.Text == ""
		}) {
			return false
		}
		return apiform.ChangesNothing(body, core.PlanHeld(body, stored), apiform.NoSetterRecorded, "")
	})
}
