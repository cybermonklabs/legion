package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// The verdicts of an issue's review steps (spec R4, R5). Each step of the type review
// (plan.TypeReview) - in this release the reviewer's and the owner's acceptance
// (plan.BuiltinRoles) - gives its verdict at a head: the reviewer with its completion of
// reviewing, the owner with its sign_off (approve) or its request_backward_move out of accepting
// (changes), and the agent of a step that has passed with review_verdict at a head the pull
// request moved to after it (reviewVerdict). The daemon takes each only from the claim the step's
// record names (stepCallerRefusal, stepOfAgent) and records it as that step's verdict at that head
// (store.Verdict, keyed by the step's task and place), which the writer of legion-verdict reads
// (VerdictSteps, and the daemon's legionInputs).

// VerdictStep is one step of the task a Legion issue's run walks, as the writer of legion-verdict
// reads it (the daemon's legionInputs): its place, which keys a review step's verdict
// (store.StepVerdictTx), and its type (plan.Type).
type VerdictStep struct {
	Place record.StepPlace
	Type  plan.Type
}

// VerdictSteps is each step of the task issue's run walks (walk), in the task's order, with its
// place and its type. It only reads.
func (e *Engine) VerdictSteps(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]VerdictStep, error) {
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	steps := make([]VerdictStep, 0, len(w.Steps))
	for i, step := range w.Steps {
		if i >= len(w.Line) {
			continue
		}
		steps = append(steps, VerdictStep{Place: record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}.StepPlace(w.Task), Type: step.Type})
	}
	return steps, nil
}

// reviewStep is one review step of an issue's task, a step of the type review (plan.TypeReview):
// its place, the phase it runs as, and its agent (stepAgent), "" where none is known.
type reviewStep struct {
	place record.StepPlace
	at    phase.Phase
	agent claim.Token
}

// reviewSteps is each review step of w's task, the walk of issue's run, in the task's order, with
// its agent (stepAgent).
func (e *Engine) reviewSteps(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) ([]reviewStep, error) {
	var steps []reviewStep
	for i, step := range w.Steps {
		if step.Type != plan.TypeReview || i >= len(w.Line) {
			continue
		}
		place := record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}.StepPlace(w.Task)
		agent, err := e.stepAgent(ctx, tx, issue, place, w.Line[i])
		if err != nil {
			return nil, err
		}
		steps = append(steps, reviewStep{place: place, at: w.Line[i], agent: agent})
	}
	return steps, nil
}

// stepAgent is the agent of the review step at place of issue's task, which runs as at: the claim
// the latest start of that place records (record.StepStart.Agent: the start writes the phase
// worker's claim, stepClaim, and for the owner's acceptance the architect that owns the issue,
// acceptingAgent). A reviewer's step no start recorded an agent of started under a release before
// the daemon recorded each step's start, and can still be at work when this release deploys, so
// its agent is the issue's reviewer claim, the claim that step's role runs under. An acceptance the
// issue stands in whose start recorded no agent - a run opened where the daemon knew no owner of
// the issue, or a record moved into accepting that no start has counted yet - has the agent a
// start of accepting records now, the architect that owns the issue. Any other step no start
// recorded an agent of has no agent, "", an acceptance the issue has not reached among them.
func (e *Engine) stepAgent(ctx context.Context, tx pgx.Tx, issue record.Issue, place record.StepPlace, at phase.Phase) (claim.Token, error) {
	start, err := e.store.StepStarts(ctx, tx, issue.Key, place)
	switch {
	case err != nil || start.Agent != "":
		return claim.Token(start.Agent), err
	case at == phase.Reviewing:
		return stepClaim(issue, issue.Key, claim.RoleReviewer)
	case at == phase.Accepting && record.StandsAt(issue) == phase.Accepting:
		return e.acceptingAgent(ctx, tx, issue)
	}
	return "", nil
}

// stepOfAgent is the review step of steps whose record names agent its agent, and false where none
// does. No claim is the agent of two steps of one task: each step's agent is its own role's claim.
func stepOfAgent(steps []reviewStep, agent claim.Token) (reviewStep, bool) {
	i := slices.IndexFunc(steps, func(step reviewStep) bool { return step.agent != "" && step.agent == agent })
	if i < 0 {
		return reviewStep{}, false
	}
	return steps[i], true
}

// agentsOf names the agent of each of steps, for a refusal that says whose verdict the daemon
// takes, "no claim yet" for a step with none.
func agentsOf(steps []reviewStep) string {
	if len(steps) == 0 {
		return "its task has no review step"
	}
	named := make([]string, 0, len(steps))
	for _, step := range steps {
		agent := string(step.agent)
		if agent == "" {
			agent = "no claim yet"
		}
		named = append(named, fmt.Sprintf("step %d, run in %s: %s", step.place.Place, step.at, agent))
	}
	return "its review steps' agents are " + strings.Join(named, "; ")
}

// passed says whether step has passed on w, the walk of issue's run: its place stands before the
// place issue stands at, as every step's does in the retro and the merge. The step issue stands in
// has not passed: its own agent's completion or request decides it at the head it stands at.
func (step reviewStep) passed(w Walk, issue record.Issue) bool {
	stands, ok := w.PlaceOf(record.StandsAt(issue))
	if !ok {
		return false
	}
	return stands.Kind != record.PlaceStep || step.place.Place < stands.Position
}

// stepCallerRefusal is the refusal of call, a request by the claim by that carries the verdict of
// the step issue stands in, where that step is a review step (plan.TypeReview) whose agent
// (stepAgent) is another claim: VERDICT_CALLER_FORBIDDEN (spec R5: the daemon takes a review step's
// verdict only from the claim that runs that step, as its step record names it). The call is a
// review step's completion (handoff), or the owner's sign_off or request_backward_move out of
// accepting, its acceptance's approve or changes (signOff, backward), which review_verdict holds to
// the same record past review (reviewVerdict, stepOfAgent). A step with no agent names no claim the
// verdict may come from. nil where by is the step's agent, or the issue stands in no review step.
//
// The record names the agent the step's start wrote: for the owner's acceptance, the architect
// that owned the issue when accepting started (acceptingAgent). A change of owner after that start,
// as when an operator's suspension or a failure of that architect's claim moves the owner walk to
// an architect above it, writes no start, so the new owner's call is refused here as its
// review_verdict is, and the recorded agent's call is taken once its claim is back. Only a later
// start of accepting names another agent.
func (e *Engine) stepCallerRefusal(ctx context.Context, tx pgx.Tx, issue record.Issue, by claim.Token, call string) (*intake.Refusal, error) {
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	place, role, typ, ok := placeOnWalk(w, issue.Phase)
	if !ok || typ != plan.TypeReview {
		return nil, nil
	}
	agent, err := e.stepAgent(ctx, tx, issue, place, issue.Phase)
	if err != nil || agent == by {
		return nil, err
	}
	named := "no claim"
	if agent != "" {
		named = "claim " + string(agent)
	}
	return &intake.Refusal{Status: 403, Code: "VERDICT_CALLER_FORBIDDEN", Message: fmt.Sprintf(
		"the verdict of step %d of %s, the %s's, is taken only from the claim its step record names as its agent, %s, and this %s is claim %s's; nothing was recorded",
		place.Place, issue.Key, role, named, call, by)}, nil
}

// acceptanceHeadRefusal is the refusal of the owner's call from accepting, what (sign_off or its
// request_backward_move), that names commit where the record holds issue's pull request pr at
// another head: VERDICT_HEAD_NOT_CURRENT (spec R5: the owner's acceptance is its verdict at the
// head it names, and a head the pull request has moved off, by a merge forward among others, is
// code the call does not accept). It is judged under the fact's lock, before the call records or
// moves anything, so a refused call changes nothing. nil where commit is the current head, where
// the call names no commit, as an architect's plugin before the step verdicts sends it, and where
// the record holds no pull request: there is no head to judge, and no verdict is recorded.
func acceptanceHeadRefusal(issue record.Issue, pr *record.PullRequest, what, commit string) *intake.Result {
	if pr == nil || commit == "" || commit == pr.HeadSHA {
		return nil
	}
	result := refused("VERDICT_HEAD_NOT_CURRENT", fmt.Sprintf(
		"this %s of %s names %s, and the head of its pull request #%d is %s: read that head and call %s again naming it; nothing was recorded",
		what, issue.Key, commit, pr.Number, pr.HeadSHA, what))
	return &result
}

// recordAcceptance records the owner's acceptance as the verdict of its review step (spec R5):
// by's sign_off as approve, and its request_backward_move as changes, word either, at commit, the
// head the owner accepted or sent back, or at the pull request's current head where the call names
// none, as an architect's plugin before the step verdicts sends it. Its caller has held by to the
// claim the step's record names (stepCallerRefusal) and commit to the pull request's current head
// (acceptanceHeadRefusal). It asks, on that commit, for the write of legion-verdict there
// (askVerdictWrite): with the default steps the acceptance is the last review step to pass, so its
// approve is what writes success, and its changes refuse the head (spec R4). An issue that does not
// stand in accepting, a request that names no claim, a pull request not recorded or at no head,
// and a tree that lingers, whose request changes nothing, record nothing and ask nothing.
func (e *Engine) recordAcceptance(ctx context.Context, tx pgx.Tx, issue record.Issue, by claim.Token, word store.VerdictWord, pr *record.PullRequest, commit string) error {
	if issue.Phase != phase.Accepting || by == "" || pr == nil {
		return nil
	}
	if commit == "" {
		commit = pr.HeadSHA
	}
	if commit == "" {
		return nil
	}
	if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
		return err
	}
	if err := e.recordStepVerdict(ctx, tx, issue, pr, phase.Accepting, by, string(word), commit); err != nil {
		return err
	}
	return e.askVerdictWrite(ctx, tx, pr, commit)
}

// recordStepVerdict records the verdict of the review step issue runs at at on the walk of its run,
// by the claim by, on pr at commit: the row the writer of legion-verdict reads a Legion head's review
// step's verdict from (store.Verdict, keyed by the step's task and place). The round's decision
// (record.PhaseRow.Decision) cannot be that row, since a person's request for changes replaces it,
// and a person's later approval of the same head lifts that refusal and leaves the reviewer's
// approve to write success again (spec R4). A pull request not recorded yet records nothing, since
// there is no head to write on, and neither does a phase the walk runs no review step at.
func (e *Engine) recordStepVerdict(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest, at phase.Phase, by claim.Token, word, commit string) error {
	if pr == nil {
		return nil
	}
	w, err := e.walk(ctx, tx, issue)
	if err != nil {
		return err
	}
	place, _, typ, ok := placeOnWalk(w, at)
	if !ok || typ != plan.TypeReview {
		return nil
	}
	return e.recordVerdict(ctx, tx, issue.Key, pr, place, by, word, commit)
}

// recordVerdict records by's verdict word of the review step at place of issue's task on pr at
// commit (recordStepVerdict, reviewVerdict).
func (e *Engine) recordVerdict(ctx context.Context, tx pgx.Tx, issue string, pr *record.PullRequest, place record.StepPlace, by claim.Token, word, commit string) error {
	repository, err := ghrepo.Parse("the repository of "+issue+"'s pull request", pr.Repo)
	if err != nil {
		return err
	}
	_, err = store.RecordVerdictTx(ctx, tx, store.Verdict{Repository: repository, Number: pr.Number, Head: commit, Issue: issue,
		Task: place.Task, Step: place.Place, Verdict: store.VerdictWord(word), Session: string(by), RecordedAt: e.now()})
	return err
}
