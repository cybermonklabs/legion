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
// began the run, while Step gives its kind and its place; a stopped task can be replaced by a task
// of another id at the same place, so Run alone does not name the run. Step, Task and Run are
// required, and Step and Run are pointers so a report naming 0 is told from one naming none. The
// other members are what a worker's completion of that place reports (HandoffCompleteRequest),
// under the same names and rules: the verdict and the commit of the place's role
// (stepReportRefusal), the handoff record of a phase that ends with one, returnTo with a fail, and
// the rating of the plan on the retro. PlanRating, PlanReason and ReturnTo are pointers for the
// reason they are on the completion.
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
		HandoffID: req.HandoffID, HandoffVersion: req.HandoffVersion, ReturnTo: req.ReturnTo,
		PlanRating: req.PlanRating, PlanReason: req.PlanReason}
}

// present is a pointer member of a request as requireFailureFields reads it: blank where the
// request names none.
func present[T any](value *T) string {
	if value == nil {
		return ""
	}
	return "named"
}

// ownerPlace is where the owner's report of one place finds its issue, read in one read-only
// repeatable-read transaction (readOwnerPlace): the issue and the generation of its tree, its
// root's, which a re-admission raises while a child keeps its own (treeGeneration); the task the
// report names and its steps, the default steps' task on TodaysSteps for a run with no plan rows
// (legacy); the stored run of the place the report names (run), with the role its start kept
// (Run.Kept), else the role the report's place is reported as (record.ReportRole), and the phase
// that run's work runs as (Run.Phase); the pull request of that run's task (pr, nil while none is
// recorded); and the retro after a close the record holds open (retro, nil for none), whose run is
// the one that owes it, at that run's generation, never the issue's current one, or, on an issue
// out of the workflow that holds none open, its newest retro after a close where that retro's own
// report ended it (record.RetroEndReport). valid says whether run is the open run of the owner's
// own step that runs now (record.OwnerStepRuns over the task's own standing): the generation's run
// of the task named, open, the owner's claim as the architect, and, for a retro after a close, a
// retro whose agent is the owner. The run of a retro its report ended is valid open or ended: the
// first report was recorded, and the same report sent again is its same event (retroReport).
type ownerPlace struct {
	issue          record.Issue
	treeGeneration uint64
	task           record.PlanTask
	steps          []record.PlanStep
	role           claim.Role
	phase          phase.Phase
	run            record.Run
	pr             *record.PullRequest
	retro          *record.RunRetro
	legacy         bool
	valid          bool
}

// readOwnerPlace reads where the owner's report of the place named, of task, finds key
// (ownerPlace), in one snapshot, nil for an issue the daemon does not record. A retro after a close
// is read on the run that owes it, at that run's generation, even after a newer plan or generation
// came (record.Store.RetroStepRun): the open one, else, on an issue out of the workflow, the newest
// one, where its own report ended it, so that the same report sent again finds the retro it ended.
// Every other place is read on the newest run of the place under task at the issue's generation
// (record.Store.LatestRun), with the plan rows of that generation. A retro its report ended is
// read only out of the workflow: an issue back in it reports the retro beside its merge, at its
// own generation.
func (s *server) readOwnerPlace(ctx context.Context, key, task string, named record.TaskPlace) (*ownerPlace, error) {
	var at *ownerPlace
	err := store.TransactWith(ctx, s.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly, IsoLevel: pgx.RepeatableRead}, func(ctx context.Context, tx pgx.Tx) error {
		issue, err := s.records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		place := &ownerPlace{issue: *issue, treeGeneration: issue.TreeRun()}
		at = place
		if issue.Tree != issue.Key {
			root, err := s.records.Issue(ctx, tx, issue.Tree)
			if err != nil {
				return err
			}
			if root == nil {
				return fmt.Errorf("the tree root %s of %s is not recorded", issue.Tree, key)
			}
			place.treeGeneration = root.TreeRun()
		}
		generation := issue.Generation
		if named.Kind == record.PlaceRetro {
			if place.retro, err = s.records.OpenRetroOfIssue(ctx, tx, key); err != nil {
				return err
			}
			if place.retro == nil && !record.InWorkflow(*issue) {
				newest, err := s.records.NewestRetroAfterClose(ctx, tx, key)
				if err != nil {
					return err
				}
				if newest != nil && newest.EndedAt != nil && newest.EndedBy == record.RetroEndReport {
					place.retro = newest
				}
			}
			if place.retro != nil {
				generation = place.retro.Generation
			}
		}
		if named.Kind == record.PlaceRetro && place.retro != nil {
			place.run, place.valid, err = s.records.RetroStepRun(ctx, tx, key, generation)
		} else {
			place.run, place.valid, err = s.records.LatestRun(ctx, tx, key, named.StepPlace(task))
		}
		if err != nil || !place.valid {
			return err
		}
		run := place.run
		if run.Ref.Task().String() != task {
			place.valid = false
			return nil
		}
		owner, err := record.OwnerClaim(*issue)
		if err != nil {
			return err
		}
		reported := place.retro != nil && place.retro.EndedAt != nil
		place.valid = run.Ref.Generation() == generation && (run.Mark == record.RunOpen || reported) &&
			run.Role == claim.RoleArchitect && run.Claim == owner
		stored, err := s.records.Plan(ctx, tx, key, generation)
		if err != nil {
			return err
		}
		if named.Kind == record.PlaceRetro && place.retro != nil {
			place.task = record.PlanTask{ID: run.Ref.Task(), Task: task}
			if stored != nil {
				place.steps = stored.Steps[task]
			}
			place.valid = place.valid && place.retro.Agent == owner
		} else if stored == nil {
			place.legacy = true
			place.steps = record.TodaysSteps
			place.task = record.PlanTask{ID: run.Ref.Task(), Task: task}
			position := named.Position
			if named.Kind == record.PlaceRetro {
				position = 0
			}
			_, own := record.OwnerStepRuns(*issue, task, false, "", position, record.TaskPlace{}, nil)
			place.valid = place.valid && task == plan.DefaultTask && own && record.InWorkflow(*issue)
		} else {
			var found bool
			place.task, found = stored.TaskOf(task)
			if !found {
				place.valid = false
				return nil
			}
			place.steps = stored.Steps[task]
			merging, merges := stored.MergingTask()
			scoped := *issue
			scoped.Phase, scoped.Hold = record.StandingOfTask(*issue, place.task, record.Line(place.steps, merges && task == merging))
			position := named.Position
			if named.Kind == record.PlaceRetro {
				position = 0
			}
			_, own := record.OwnerStepRuns(scoped, task, true, place.task.State, position, place.task.Place, place.steps)
			place.valid = place.valid && run.Ref.Task() == place.task.ID && record.InWorkflow(*issue) && own
		}
		place.role = claim.Role(run.Kept.Role)
		if place.role == "" {
			place.role = record.ReportRole(place.steps, named)
		}
		place.phase, _ = run.Phase()
		place.pr, err = s.records.PullRequestRowOfRun(ctx, tx, run.Ref)
		return err
	})
	return at, err
}

// completeStep is the owner's report of a step of its own, `POST /legion/v1/steps/complete`: a step
// whose key is owner, or the retro of a task whose retro is the owner's (complete_step). It takes a
// report from the owner's own claim alone, the issue's own architect (record.OwnerClaim): every
// other architect, one above the issue in its tree that sign_off takes for it among them, is
// refused NOT_THE_OWNER. It takes a report of the open run of the owner's step that runs now, the
// one its step, task and run name, and refuses any other OWNER_STEP_NOT_RUNNING (readOwnerPlace's
// valid, record.OwnerStepRuns): a report read at a run that ended, delayed past it, or naming a task
// stopped and replaced at the same place; the workflow judges the same again under the fact's lock
// (workflow's ownerReportRefusal). A `commit` of another shape than a head's is refused 400
// INVALID_COMMIT, as sign_off and request_backward_move refuse one (namedCommit). The retro after
// the close of an issue whose open retro is the owner's is reported as a retro after a close
// reports (retroReport), on the run that owes it. So is a report of the run of a retro after a
// close whose own report ended it (readOwnerPlace), which is not refused OWNER_STEP_NOT_RUNNING
// although the retro ended: the first report was recorded, and the same report sent again, as a
// plugin sends it again when the answer to it was lost, is the same event of the issue and the run
// (retroReport), answered HANDOFF_ALREADY_RECORDED with nothing recorded. Every
// other report is held to the rules of a worker's completion of the same place: what it carries
// (stepReportRefusal), its returnTo, which names a step before this one, the form of its rating,
// its handoff record where the run's phase ends with one its role writes, read under the owner's
// session, and, for the implementer's step, the pull request the implementer's completion reads
// (implementationPullRequestRead), which the completion carries for the workflow to record in its
// own transaction. The owner's acceptance is applied as the acts sign_off and
// request_backward_move apply: a pass as sign_off, judged as the acceptance route judges it
// (acceptStatus), and a fail as a backward move to the step its returnTo names, else the task's
// first step of the type implementation before it (record.ReturnTarget); a fail that returns
// nowhere is the fail of the step itself. Every other report is the completion of
// the place's role under the owner's claim (intake.HandoffComplete with OwnerRun), under a key of
// the report's own (ownerReportFactID), so the same report sent again is answered
// HANDOFF_ALREADY_RECORDED. A run with no plan rows reports its task as "", the default steps'.
// Each refusal is written before the fact is applied, so nothing is recorded; a report the workflow
// takes queues the read of the task's pull request, as a worker's completion does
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
	if *req.Step < 0 || *req.Run < 0 {
		code, field := "INVALID_STEP", "step"
		if *req.Run < 0 {
			code, field = "INVALID_RUN", "run"
		}
		s.writeFailure(w, r, http.StatusBadRequest, code, field+" must be 0 or above; nothing was recorded")
		return
	}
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
	named := record.ReportedPlace(*req.Step)
	at, err := s.readOwnerPlace(r.Context(), req.Issue, req.Task, named)
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "RECORD_UNAVAILABLE", "could not read the issue record")
		return
	}
	if at == nil {
		s.writeFailure(w, r, http.StatusNotFound, "ISSUE_NOT_FOUND", "issue is not recorded")
		return
	}
	owner, err := record.OwnerClaim(at.issue)
	if err != nil || grant.Claim != owner {
		s.writeFailure(w, r, http.StatusForbidden, "NOT_THE_OWNER", record.NotTheOwner(req.Issue, owner, grant.Claim))
		return
	}
	if !at.valid || at.run.Ref.Starts() != *req.Run {
		s.writeFailure(w, r, http.StatusConflict, "OWNER_STEP_NOT_RUNNING", fmt.Sprintf(
			"step %d of task %s of %s at run %d is not your open step; nothing was recorded", *req.Step, req.Task, req.Issue, *req.Run))
		return
	}
	machine, running := s.supervisor.Machine(owner)
	if !running {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_NO_CLAIM", "the daemon supervises no claim for this grant")
		return
	}
	completion := req.completion()
	if at.retro != nil && at.retro.Agent == owner {
		s.retroReport(w, r, grant, at.issue, at.retro, at.retro.Generation, at.run.Ref, completion, AnswerEmptyObject, CompleteStepResponse{})
		return
	}
	if refusal := stepReportRefusal(at.role, *req.Step == 0, true, taskOfNoImplementation(req.Task, at.steps), req.Verdict, req.Commit, req.Issue); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if refusal := returnToRefusal(completion, req.Verdict == "fail", "this owner's step report"); refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	if req.ReturnTo != nil && *req.Step > 0 && *req.ReturnTo >= *req.Step {
		s.writeFailure(w, r, http.StatusBadRequest, "INVALID_RETURN_TO", "returnTo must name a step before this one; nothing was recorded")
		return
	}
	rating, refusal := planRatingOf(completion)
	if refusal != nil {
		s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
		return
	}
	word, writer, backed := phase.Handoff(at.phase)
	backed = backed && writer == at.role
	if backed {
		if !s.handoffRecord(w, r, machine.Claim().Session, &at.issue, at.phase, word, completion) {
			return
		}
	} else if req.HandoffID != "" || req.HandoffVersion != 0 {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_RECORD_MISMATCH", "this step ends with no handoff record; nothing was recorded")
		return
	}
	id := ownerReportFactID(at.issue, at.treeGeneration, req, named, at.role, backed)
	entry := record.StepEntry{Place: at.run.Ref.Place(), Starts: at.run.Ref.Starts()}
	task := req.Task
	if at.legacy {
		task = ""
	}
	if at.role == claim.RoleAcceptance {
		if rating != nil {
			refusal := intake.PlanRatingUnexpected("this owner's acceptance")
			s.writeFailure(w, r, refusal.Status, refusal.Code, refusal.Message)
			return
		}
		if req.Verdict == "pass" {
			fact := intake.SignOff{Issue: req.Issue, Task: task, By: owner, Generation: at.issue.Generation, Entry: entry, Commit: req.Commit, Summary: req.Summary}
			var judge acceptJudge
			if s.acceptance != nil {
				judge = func(ctx context.Context, tx pgx.Tx) (*intake.Refusal, bool, error) {
					return s.acceptance.SignOffRefusal(ctx, tx, fact)
				}
			}
			s.acceptStatus(w, r, acceptAct{act: "complete_step", issue: req.Issue, status: "retro", judge: judge, written: s.signOffWritten,
				route: "steps/complete", fact: fact, response: CompleteStepResponse{}})
			return
		}
		target := 0
		if req.ReturnTo != nil {
			target = *req.ReturnTo
		} else {
			target, _ = record.ReturnTarget(at.steps, named.Position)
		}
		if target > 0 && target < named.Position && target <= len(at.steps) {
			fact := intake.BackwardMove{Issue: req.Issue, Task: task, Requester: claim.RoleArchitect, By: owner,
				Generation: at.issue.Generation, Entry: entry, ReturnTo: target, To: plan.RunsAs(at.steps[target-1].Role),
				Commit: req.Commit, Reason: req.Summary}
			s.applyFact(w, r, id, fact, CompleteStepResponse{})
			return
		}
	}
	var opened *intake.PullRequestOpened
	unread := false
	if at.role == claim.RoleImplementer && at.phase == phase.Implementing {
		var goesOn bool
		opened, goesOn, unread = s.implementationPullRequestRead(w, r, &at.issue, at.task.BranchOf(req.Issue), at.pr, req.Commit, id)
		if !goesOn {
			return
		}
	}
	returnTo := 0
	if req.ReturnTo != nil {
		returnTo = *req.ReturnTo
	}
	fact := intake.HandoffComplete{Issue: req.Issue, Task: task, Generation: at.issue.Generation, Role: at.role, Claim: owner,
		OwnerRun: at.run.Ref, Opened: opened, GitHubUnread: unread, Summary: req.Summary, Verdict: req.Verdict, Commit: req.Commit,
		HandoffRecord: req.HandoffID, HandoffVersion: req.HandoffVersion, ReturnTo: returnTo, Entry: at.run.Entry.Entry,
		PlanRating: rating, MustRate: true}
	result, err := s.apply(r.Context(), "api", id, fact)
	if !s.ownerReportTaken(w, r, &req, result, err) {
		return
	}
	if s.handoffCompleted != nil {
		s.handoffCompleted(req.Issue, task)
	}
	s.writeAnswer(w, r, AnswerEmptyObject, http.StatusOK, CompleteStepResponse{})
}

// ownerReportFactID is the key of the owner's report of a step of its own that is applied as the
// completion of the place's role: the issue, its generation and its tree's (tree), the run the
// report names (its task, its place and its count of starts), the role of the place, and what the
// report names, the handoff record of a phase that ends with one (backed), at its version, and the
// commit, with the verdict and the step a fail returns to. The tree's generation is in it as in a
// worker's completion's key: a re-admission raises only the root's, and a report the workflow
// refused while the tree lingered must not take the key of the same report after the re-admission.
// The commit is in it beside the handoff record because an owner's review step sends its own
// commit with the review record, and a commit refused as merged forward must leave the report at
// the landed head a key of its own. So the same report sent again is the same fact, answered
// HANDOFF_ALREADY_RECORDED. The verdict and returnTo are in it as they are in a worker's
// completion's key: the workflow records a refusal it commits as processed, so a report corrected
// in either is a fact of its own. The summary is not: a report that only rewords it is the same
// report.
func ownerReportFactID(issue record.Issue, tree uint64, req CompleteStepRequest, named record.TaskPlace, role claim.Role, backed bool) string {
	report := req.Commit
	if backed {
		report = fmt.Sprintf("%s@%d@%s", req.HandoffID, req.HandoffVersion, req.Commit)
	}
	id := fmt.Sprintf("steps/complete:%s:%d:%d:%s:%s-%d:%d:%s:%s:%s", issue.Key, tree, issue.Generation,
		req.Task, named.Kind, named.Position, *req.Run, role, report, req.Verdict)
	if req.ReturnTo != nil {
		id += fmt.Sprintf(":%d", *req.ReturnTo)
	}
	return id
}

// ownerReportTaken writes the failure of an owner's report the workflow did not take and answers
// false, true where it took it: a failed apply is FACT_APPLY_FAILED, a report whose key the
// workflow already took 409 HANDOFF_ALREADY_RECORDED, which changes nothing, and a refusal is
// written as the workflow gave it.
func (s *server) ownerReportTaken(w http.ResponseWriter, r *http.Request, req *CompleteStepRequest, result intake.Result, err error) bool {
	if err != nil {
		s.writeFailure(w, r, http.StatusInternalServerError, "FACT_APPLY_FAILED", "could not apply the owner's report")
		return false
	}
	if result.Duplicate {
		s.writeFailure(w, r, http.StatusConflict, "HANDOFF_ALREADY_RECORDED", fmt.Sprintf(
			"your report of step %d of task %s of %s at run %d was already received; this call changed nothing",
			*req.Step, req.Task, req.Issue, *req.Run))
		return false
	}
	if result.Refusal != nil {
		s.writeFailure(w, r, result.Refusal.Status, result.Refusal.Code, result.Refusal.Message)
		return false
	}
	return true
}
