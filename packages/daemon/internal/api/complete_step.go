package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// CompleteStepRequest is the owner's report of a step that is its own: a step whose key is owner,
// or the retro of a task whose retro is the owner's. Step is the step's place in the task, from 1,
// and 0 for the retro. Task and Run name the run the report answers by the whole identity the
// owner-step notice of that run names (record.NoticeStep): the task, and the count of starts that
// began the run, 0 for a run the upgrade opened with no count (record.Store.OpenUncountedStep),
// while Step gives its kind and its place; a stopped task can be replaced by a task of another id
// at the same place, so Run alone does not name the run. Step, Task and Run are required, and Step
// and Run are pointers so a report naming 0 is told from one naming none. The other members are
// what a worker's completion of that place reports (HandoffCompleteRequest), under the same names
// and rules: the verdict and the commit of the place's role (stepReportRefusal), the handoff
// record of a phase that ends with one, returnTo with a fail, and the rating of the plan on the
// retro. PlanRating, PlanReason and ReturnTo are pointers for the reason they are on the
// completion.
type CompleteStepRequest struct {
	GrantID        string  `json:"grantId"`
	Issue          string  `json:"issue"`
	Step           *int    `json:"step"`
	Task           string  `json:"task"`
	Run            *int64  `json:"run"`
	Summary        string  `json:"summary"`
	Verdict        string  `json:"verdict,omitempty"`
	Commit         string  `json:"commit,omitempty"`
	HandoffID      string  `json:"handoffId,omitempty"`
	HandoffVersion int     `json:"handoffVersion,omitempty"`
	ReturnTo       *int    `json:"returnTo,omitempty"`
	PlanRating     *int    `json:"planRating,omitempty"`
	PlanReason     *string `json:"planReason,omitempty"`
}

// CompleteStepResponse confirms the fact committed.
type CompleteStepResponse struct{}

// completion is the request as the completion route's rules read it, so the owner's report is held
// to the rules of a worker's completion by the same functions (returnToRefusal, planRatingOf,
// handoffRecord).
func (req CompleteStepRequest) completion() HandoffCompleteRequest {
	return HandoffCompleteRequest{GrantID: req.GrantID, Summary: req.Summary, Verdict: req.Verdict, Commit: req.Commit,
		HandoffID: req.HandoffID, HandoffVersion: req.HandoffVersion, PlanRating: req.PlanRating, PlanReason: req.PlanReason, ReturnTo: req.ReturnTo}
}

// present is a pointer member of a request as requireFailureFields reads it: blank where the
// request names none.
func present[T any](member *T) string {
	if member == nil {
		return ""
	}
	return "named"
}

// ownerPlace is where the owner's report of one place finds its issue, read in one read-only
// transaction: the issue, its plan's running task and steps (no plan rows where stored is false,
// whose task is the default steps' task, plan.DefaultTask), the role of the place reported
// (record.PlaceWorker: the step's own role at a step, at the retro the role of the task's last step
// of the type implementation, or the implementer where the owner does that retro, and none for a
// step the task does not hold; the role acceptance for the default steps' acceptance of a run with
// no plan rows) and that role's phases row, the issue's pull request row (nil while none is
// recorded), and run, the count of starts of the place the report names under the task it names
// (record.Store.StepStarts), where that run stands. Of an issue out of the workflow it also reads
// the newest retro after its close, open or ended (record.Store.NewestRetroAfterClose, nil for
// none), and the task of the run that owes it, read from that run's plan rows (retroTask), so the
// owner's report of that retro is judged on the run that owes it, not on the issue's current
// generation (ownersRetroReport).
type ownerPlace struct {
	issue record.Issue
	// treeGeneration is the generation of issue's tree, its root's, which a re-admission raises
	// while a child keeps its own.
	treeGeneration uint64
	stored         bool
	task           record.PlanTask
	steps          []record.PlanStep
	role           claim.Role
	row            record.PhaseRow
	pr             *record.PullRequest
	run            record.StepStart
	retro          *record.RunRetro
	retroTask      string
}

// readOwnerPlace reads where the owner's report of the place named, of task, finds key
// (ownerPlace), nil for an issue the daemon does not record.
func (s *server) readOwnerPlace(ctx context.Context, key, task string, named record.TaskPlace) (*ownerPlace, error) {
	var at *ownerPlace
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := s.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		place := &ownerPlace{issue: *issue, treeGeneration: issue.Generation, task: record.PlanTask{Task: plan.DefaultTask}}
		if !claim.IsTreeRoot(issue.Key, issue.Tree) {
			root, err := s.records.Issue(ctx, tx, issue.Tree)
			if err != nil {
				return err
			}
			if root == nil {
				return fmt.Errorf("the tree root %s of %s is not recorded", issue.Tree, issue.Key)
			}
			place.treeGeneration = root.Generation
		}
		stored, err := s.records.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return err
		}
		if stored != nil {
			if place.task, err = stored.Task(); err != nil {
				return err
			}
			place.stored, place.steps = true, stored.Steps[place.task.Task]
			worker, _ := record.PlaceWorker(place.task.Task, named, place.steps)
			place.role = worker.Role
		} else if named == record.ReportedPlace(record.UnstoredAcceptanceStep()) {
			place.role = claim.RoleAcceptance
		}
		rows, err := s.records.Phases(ctx, tx, key)
		if err != nil {
			return err
		}
		place.row = record.PhaseRowOf(rows, place.role)
		if place.pr, err = s.records.PullRequestRow(ctx, tx, key); err != nil {
			return err
		}
		if place.run, err = s.records.StepStarts(ctx, tx, key, named.StepPlace(task)); err != nil {
			return err
		}
		if !record.InWorkflow(*issue) {
			if place.retro, err = s.records.NewestRetroAfterClose(ctx, tx, key); err != nil {
				return err
			}
			if place.retro != nil {
				owed := stored
				if place.retro.Generation != issue.Generation {
					if owed, err = s.records.Plan(ctx, tx, key, place.retro.Generation); err != nil {
						return err
					}
				}
				if owed != nil {
					owedTask, err := owed.Task()
					if err != nil {
						return err
					}
					place.retroTask = owedTask.Task
				}
			}
		}
		at = place
		return nil
	})
	if err != nil {
		return nil, err
	}
	return at, nil
}

// completeStep is the owner's report of a step of its own, `POST /legion/v1/steps/complete`: a step
// whose key is owner, or the retro of a task whose retro is the owner's (complete_step). It takes a
// report from the owner's own claim alone, the issue's own architect (record.OwnerClaim): every
// other architect, one above the issue in its tree that sign_off takes for it among them, is
// refused NOT_THE_OWNER. It takes a report of the step that runs now, whose agent is the owner, and
// refuses any other OWNER_STEP_NOT_RUNNING (record.OwnerStepRuns), as the workflow does again
// under the fact's lock (workflow's ownerStepRefusal); and of the run of that step that is open now,
// the one its task and run name, refusing a report of another run OWNER_STEP_NOT_RUNNING too
// (record.OwnersRunNotRunning): a report read at a run that ended, delayed past it, or naming a task
// stopped and replaced at the same place. A `commit` of another shape than a head's is refused 400
// INVALID_COMMIT, as sign_off and request_backward_move refuse one (namedCommit): the workflow
// records the commit the report names and compares it, as spelled, with the heads the record's
// merge forwards name. The report is held to the rules of a worker's completion of the same place:
// what it carries (stepReportRefusal), its returnTo, the form of its rating, its handoff record,
// read under the owner's session, and, for the implementer's step, the open pull request the
// implementer's completion reads (openPullRequestRead), which the completion carries for the
// workflow to record in its own transaction, where it takes the report and not where it refuses it
// (intake.HandoffComplete.Opened). The owner's acceptance is applied as the acts sign_off and
// request_backward_move apply, so it has one engine path (ownersAcceptance), for a run with plan
// rows and for one with none, whose acceptance is the default steps' acceptance:owner. Every other
// report is the completion of the place's role under the owner's claim (intake.HandoffComplete with
// Step), at the entry of that role's phases row, under a key of the report's own
// (ownerReportFactID), so the same report sent again is answered HANDOFF_ALREADY_RECORDED. Each
// refusal is written before the fact is applied, so nothing is recorded; a report the workflow
// takes queues the read of the issue's pull request, as a worker's completion does
// (Options.HandoffCompleted).
func (s *server) completeStep(w http.ResponseWriter, r *http.Request) {
	var req CompleteStepRequest
	if !s.readBody(w, r, &req, s.redeemIdentityCheck) || !s.requireFailureFields(w, r,
		field{"grantId", req.GrantID}, field{"issue", req.Issue}, field{"step", present(req.Step)}, field{"task", req.Task},
		field{"run", present(req.Run)}, field{"summary", req.Summary}) {
		return
	}
	if !claim.IsIssueKey(req.Issue) {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_ISSUE", "issue is not an issue key")
		return
	}
	step, run := *req.Step, *req.Run
	if step < 0 {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_STEP", fmt.Sprintf(
			"step is %d, and it names a step of the task by its place, 1 for its first, or 0 for the retro; nothing was recorded", step))
		return
	}
	if run < 0 {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_RUN", fmt.Sprintf(
			"run is %d, and it names the run of the step by its count of starts, as the step's owner-step notice names it, 0 or more; nothing was recorded", run))
		return
	}
	// An empty commit, which the request's plain string cannot tell from none, is none here.
	if req.Commit != "" {
		if _, ok := s.namedCommit(w, r, &req.Commit); !ok {
			return
		}
	}
	grant, ok := s.architectGrant(w, r, req.GrantID)
	if !ok {
		return
	}
	if s.pool == nil || s.records == nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACTS_UNAVAILABLE", "fact intake is unavailable")
		return
	}
	named := record.ReportedPlace(step)
	at, err := s.readOwnerPlace(r.Context(), req.Issue, req.Task, named)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the issue record")
		return
	}
	if at == nil {
		s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue is not recorded")
		return
	}
	issue := at.issue
	owner, err := record.OwnerClaim(issue)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", fmt.Sprintf("could not name the owner of %s", issue.Key))
		return
	}
	if grant.Claim != owner {
		s.writeFailure(w, r, http.StatusForbidden, "NOT_THE_OWNER", record.NotTheOwner(issue.Key, owner, grant.Claim))
		return
	}
	// The retro after the close of an issue out of the workflow, where the close kept the owner's
	// claim for it, is reported here too, judged on the run that owes it (ownersRetroReport).
	if at.retro != nil && at.retro.Agent == owner {
		s.ownersRetroReport(w, r, req, at)
		return
	}
	if refusal, runs := record.OwnerStepRuns(issue, at.task.Task, at.stored, at.task.State, step, at.task.Place, at.steps); !runs {
		s.writeFailure(w, r, http.StatusConflict, "OWNER_STEP_NOT_RUNNING", refusal)
		return
	}
	if req.Task != at.task.Task || at.run.Run != record.RunOpen || at.run.Starts != run {
		s.writeFailure(w, r, http.StatusConflict, "OWNER_STEP_NOT_RUNNING", s.runNotRunning(r.Context(), req.Issue, step, req.Task, run))
		return
	}
	completion := req.completion()
	noImplementation := at.stored && taskOfNoImplementation(at.task.Task, at.steps)
	if refusal := stepReportRefusal(at.role, step == 0, true, noImplementation, req.Verdict, req.Commit, issue.Key); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	what := fmt.Sprintf("this report of %s of %s", record.PlaceWords(named), issue.Key)
	if refusal := returnToRefusal(completion, req.Verdict == "fail", what); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	rating, refusal := planRatingOf(completion)
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	machine, running := s.supervisor.Machine(owner)
	if !running {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NO_CLAIM", "the daemon supervises no claim for this grant")
		return
	}
	c := machine.Claim()
	word, writer, recordBacked := phase.Handoff(issue.Phase)
	recordBacked = recordBacked && writer == at.role
	if recordBacked {
		if !s.handoffRecord(w, r, c.Session, &issue, issue.Phase, word, completion) {
			return
		}
	} else if req.HandoffID != "" || req.HandoffVersion != 0 {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_RECORD_MISMATCH", fmt.Sprintf(
			"%s of %s ends with no handoff record, and this report names one: report without handoffId and handoffVersion; nothing was recorded", record.PlaceWords(named), issue.Key))
		return
	}
	eventID := ownerReportFactID(issue, at.treeGeneration, req, named, at.role, recordBacked)
	received := fmt.Sprintf("%s of %s, run %d of task %s", record.PlaceWords(named), issue.Key, run, req.Task)
	entry := record.StepEntry{Place: named.StepPlace(req.Task), Starts: run}
	if at.role == claim.RoleAcceptance {
		if rating != nil {
			refusal := intake.PlanRatingUnexpected(what)
			s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
			return
		}
		s.ownersAcceptance(w, r, req, owner, at, entry, eventID, received)
		return
	}
	var opened *intake.PullRequestOpened
	if at.role == claim.RoleImplementer && issue.Phase == phase.Implementing {
		if opened, _, ok = s.openPullRequestRead(w, r, &issue, at.pr); !ok {
			return
		}
	}
	returnTo := 0
	if req.ReturnTo != nil {
		returnTo = *req.ReturnTo
	}
	s.applyCompletion(w, r, eventID, received, intake.HandoffComplete{Generation: issue.Generation, Issue: issue.Key, Role: at.role, Claim: owner,
		Summary: req.Summary, Verdict: req.Verdict, Commit: req.Commit, HandoffRecord: req.HandoffID, HandoffVersion: req.HandoffVersion,
		PlanRating: rating, MustRate: c.PluginContract >= PlanRatingContract, ReturnTo: returnTo, Entry: at.row.Entry, Step: step, Opened: opened})
}

// ownerReportFactID is the key of the owner's report of a step of its own that is applied as the
// completion of the place's role (applyCompletion): the issue, its generation and its tree's
// (treeGeneration), the run the report names (its task, its place and its count of starts), the
// role of the place, and what the report names, the handoff record of a phase that ends with one
// (recordBacked), at its version, and the commit, with the verdict and the step a fail returns to.
// The tree's generation is in it as in a worker's completion's key: a re-admission raises only the
// root's, and a report the workflow refused while the tree lingered must not take the key of the
// same report after the re-admission. The commit is in it beside the handoff record because an
// owner's review step sends its own commit with the review record, and a commit refused as merged
// forward must leave the report at the landed head a key of its own. So the same report
// sent again is the same fact, answered HANDOFF_ALREADY_RECORDED where its run stays open once the
// workflow took it, as an implementer step taken with no pull request recorded does. The verdict
// and returnTo are in it as they are in a worker's completion's key (answerCompletion): the
// workflow records a refusal it commits as processed, so a report corrected in either is a fact of
// its own. The summary is not: a report that only rewords it is the same report.
func ownerReportFactID(issue record.Issue, treeGeneration uint64, req CompleteStepRequest, named record.TaskPlace, role claim.Role, recordBacked bool) string {
	reported := req.Commit
	if recordBacked {
		reported = fmt.Sprintf("%s@%d@%s", req.HandoffID, req.HandoffVersion, req.Commit)
	}
	id := fmt.Sprintf("steps/complete:%s:%d:%d:%s:%s-%d:%d:%s:%s:%s", issue.Key, treeGeneration, issue.Generation, req.Task, named.Kind, named.Position, *req.Run,
		role, reported, req.Verdict)
	if req.ReturnTo != nil {
		id += fmt.Sprintf(":%d", *req.ReturnTo)
	}
	return id
}

// applyCompletion applies the owner's report of a step of its own as the completion of that
// place's role (intake.HandoffComplete) under eventID (ownerReportFactID), and once the workflow
// took it queues the read of the issue's pull request, as a worker's completion does
// (Options.HandoffCompleted), then answers the empty object. A report whose key the workflow
// already took is answered 409 HANDOFF_ALREADY_RECORDED, naming it by received, and changes
// nothing; a failed apply is FACT_APPLY_FAILED, and a refusal is written as the workflow gave it.
func (s *server) applyCompletion(w http.ResponseWriter, r *http.Request, eventID, received string, completion intake.HandoffComplete) {
	if !s.reportTaken(w, r, eventID, completion, "the report of "+received) {
		return
	}
	if s.handoffCompleted != nil {
		s.handoffCompleted(completion.Issue)
	}
	s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, CompleteStepResponse{})
}

// ownersRetroReport takes the owner's report of the retro after the close of at's issue, an issue
// out of the workflow whose newest retro after its close the close kept the owner's claim for
// (at.retro, whose agent is the owner): the report of that retro, with its rating, on a done
// issue. It is the owner's step 0, of the retro's task and its run's count of starts, as the retro's
// owner-step names them (workflow's tellOwner), held to the run that owes the retro, not to the
// issue's current generation: a report of another step, another task or another run is refused
// OWNER_STEP_NOT_RUNNING, and a report of a retro that ended at its bound or at a todo
// RETRO_NOT_OPEN, naming how. It reports as a retro after a close reports (handoff's retroReport),
// with its rating and with no verdict (RETRO_VERDICT_UNEXPECTED), no returnTo and no handoff record
// (HANDOFF_RECORD_MISMATCH), and is applied as intake.RetroReport of the owner's claim on that run,
// under the event the worker's report of the same retro takes, so the report sent again once its
// retro ended by it is answered HANDOFF_ALREADY_RECORDED. The commit a plugin attaches to a report
// of a step that writes no handoff is held to a head's shape alone (INVALID_COMMIT, completeStep)
// and read nowhere: the retro after a close pushes nothing. Each refusal is written before the fact
// is applied, so nothing is recorded, and the engine judges the retro's agent and its openness
// again under the fact's lock (workflow's retroReported).
func (s *server) ownersRetroReport(w http.ResponseWriter, r *http.Request, req CompleteStepRequest, at *ownerPlace) {
	issue, retro := at.issue, at.retro
	step, run := *req.Step, *req.Run
	what := fmt.Sprintf("this report of the retro after the close of %s run %d", issue.Key, retro.Generation)
	reported := retro.EndedAt != nil
	if reported && retro.EndedBy != record.RetroEndReport {
		s.writeFailure(w, r, http.StatusConflict, "RETRO_NOT_OPEN", retroNotOpen(issue.Key, retro.Generation, retro))
		return
	}
	if step != 0 || req.Task != at.retroTask || at.run.Starts != run || at.run.Run != record.RunOpen && !reported {
		s.writeFailure(w, r, http.StatusConflict, "OWNER_STEP_NOT_RUNNING", fmt.Sprintf(
			"%s is closed, and the step of yours on it is the retro after its close: step 0 of task %s, at the run its owner-step names. This report names step %d of task %s, run %d, and changed nothing.",
			issue.Key, at.retroTask, step, req.Task, run))
		return
	}
	if refusal := retroVerdictRefusal(what, req.Verdict); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	rating, refusal := retroRatingOf(req.completion(), what)
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if req.HandoffID != "" || req.HandoffVersion != 0 {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_RECORD_MISMATCH", fmt.Sprintf(
			"%s names a handoff record, and a retro ends with none: send it again without handoffId and handoffVersion; this report changed nothing", what))
		return
	}
	if !s.reportTaken(w, r, retroAfterCloseEvent(issue.Key, retro.Generation), intake.RetroReport{Issue: issue.Key,
		Claim: retro.Agent, Generation: retro.Generation, PlanRating: *rating},
		fmt.Sprintf("the report of the retro after the close of %s run %d", issue.Key, retro.Generation)) {
		return
	}
	s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, CompleteStepResponse{})
}

// runNotRunning is the sentence of OWNER_STEP_NOT_RUNNING for the owner's report of step of task
// whose run is not the open one (record.OwnersRunNotRunning), naming the run of key open now
// (record.Store.OpenStep), read in one read-only transaction; a failed read names none.
func (s *server) runNotRunning(ctx context.Context, key string, step int, task string, run int64) string {
	var open record.StepEntry
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		open, err = s.records.OpenStep(ctx, tx, key)
		return err
	})
	return record.OwnersRunNotRunning(key, step, task, run, open, err == nil && open != (record.StepEntry{}))
}

// ownersAcceptance applies the owner's report of its acceptance as the acts sign_off and
// request_backward_move apply: pass as sign_off (intake.SignOff), and fail as request_backward_move
// (intake.BackwardMove) with the report's summary as its reason, to the step its returnTo names,
// or, where it names none, to the task's first step of the type implementation before the
// acceptance, as a failed step's work returns (record.ReturnTarget), and on a run with no plan rows
// to implementing, as the owner's request_backward_move of the default steps' acceptance goes. Each
// act carries entry, the run the report named (its task, the acceptance's place and its count of
// starts), which the route held to the run open at its read (readOwnerPlace), never a run read
// again: the workflow refuses an act whose run is not the one open under the fact's lock
// (intake.EnteredRequest), so a report read at run 1 that reaches the engine while run 2 runs
// changes nothing. Each act carries the commit the report names, the commit the owner's review
// read, which the workflow records as the step's reviewed commit (workflow's recordOwnersReview). A
// fail that names no step, with no step of the type implementation before it (an acceptance that is
// its task's first step among them), returns the work nowhere: it is the fail of the step itself,
// applied as the completion of the acceptance's role under the owner's claim (intake.HandoffComplete
// with the verdict fail), under the report's key eventID, which received names (applyCompletion).
func (s *server) ownersAcceptance(w http.ResponseWriter, r *http.Request, req CompleteStepRequest, by claim.Token, at *ownerPlace, entry record.StepEntry,
	eventID, received string) {
	step := *req.Step
	if req.Verdict == "pass" {
		s.applyFact(w, r, requestFactID("steps/complete"), intake.SignOff{Issue: req.Issue, By: by, Generation: at.issue.Generation, Entry: entry,
			Commit: req.Commit, Summary: req.Summary}, CompleteStepResponse{})
		return
	}
	back := 0
	if req.ReturnTo != nil {
		if back = *req.ReturnTo; back >= step {
			s.writeFailure(w, r, http.StatusBadRequest, "INVALID_RETURN_TO", fmt.Sprintf(
				"returnTo is %d, and step %d of task %s of %s is not before step %d, the acceptance that failed: send it again naming an earlier step, or without returnTo; nothing was recorded",
				back, back, at.task.Task, req.Issue, step))
			return
		}
	} else if at.stored {
		back, _ = record.ReturnTarget(at.steps, step)
	}
	to := phase.Implementing
	switch {
	case !at.stored && back > 0:
		to = record.LineSteps(phase.Order)[back-1]
	case at.stored && back > 0:
		to = plan.RunsAs(at.steps[back-1].Role)
	case at.stored:
		s.applyCompletion(w, r, eventID, received, intake.HandoffComplete{Generation: at.issue.Generation, Issue: req.Issue, Role: at.role,
			Claim: by, Summary: req.Summary, Verdict: req.Verdict, Commit: req.Commit, Entry: at.row.Entry, Step: step})
		return
	}
	s.applyFact(w, r, requestFactID("steps/complete"), intake.BackwardMove{Issue: req.Issue, Requester: claim.RoleArchitect,
		To: to, Reason: req.Summary, ReturnTo: back, By: by, Generation: at.issue.Generation, Entry: entry, Commit: req.Commit}, CompleteStepResponse{})
}
