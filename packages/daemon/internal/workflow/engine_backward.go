package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// backwardRefusal is why the guard refuses fact, and "" where it does not: the one sentence that
// names which of the guard's readings failed. served is whether the table holds a backward row of
// the issue's phase for the move's target. two is, where the move names step and more than one
// earlier place of w's task runs as step, the two of them nearest where the task stands, the lower
// first (Walk.backwardPlace): the move does not say which, and the refusal names those two and the
// report that names one.
//
// It is a function of the issue, its walk and the fact alone and reads no pull request, so the
// rule that a merged change never moves back is none of its readings: backward, which holds the
// transaction, reads the issue's pull request after this answers "" and refuses that move itself.
func backwardRefusal(issue record.Issue, w Walk, fact intake.BackwardMove, served bool, two []record.TaskPlace) string {
	roles := issue.RolesAt(issue.Phase)
	switch {
	case fact.To == "":
		return fmt.Sprintf("a backward move names the phase it moves to; the %s's move of %s named none, so it changed nothing",
			fact.Requester, issue.Key)
	case len(two) == 2:
		return fmt.Sprintf("task %s of %s has more than one earlier step that runs as step; the two nearest are %d (%s) and %d (%s), "+
			"so a move back to step does not say which one the task returns to; this move changed nothing. The agent of a step names "+
			"the place with handoff_complete, the verdict fail and returnTo.",
			w.Task, issue.Key, two[0].Position, w.Steps[two[0].Position-1].Role, two[1].Position, w.Steps[two[1].Position-1].Role)
	case !served:
		return fmt.Sprintf("a backward move reaches an earlier phase, and no backward row of %s serves %s; the %s's move of %s changed nothing",
			issue.Phase, fact.To, fact.Requester, issue.Key)
	case !slices.Contains(roles, fact.Requester):
		owners := "no role's"
		if len(roles) > 0 {
			names := make([]string, len(roles))
			for i, role := range roles {
				names[i] = string(role)
			}
			owners = "the " + strings.Join(names, " and the ") + "'s"
		}
		return fmt.Sprintf("a backward move is the role running the issue's phase: %s of %s is %s, so the %s's move to %s changed nothing",
			issue.Phase, issue.Key, owners, fact.Requester, fact.To)
	}
	return ""
}

// backward applies a backward move (request_backward_move): the role running the issue's phase
// sends it back to an earlier phase, with its reason. It is refused BACKWARD_REFUSED, changing
// nothing, where the table's guard refuses it (backwardRefusal), and where the issue's pull
// request has merged, in whichever phase the issue stands: a merged change never moves back.
// GitHub reopens no merged pull request and its change is already on the base branch, so an
// earlier phase has no pull request left to carry new work; that work goes to an issue whose pull
// request is still open, which the architect decides.
func (e *Engine) backward(ctx context.Context, tx pgx.Tx, fact intake.BackwardMove) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	// The move is of one task's step (backwardScope), whatever the plan's count of tasks: the rest
	// of this handler reads the copy of the issue read for that task, which stands in its own phase,
	// and its walk, read once, for the refusal of a parent waiting on its children
	// (waitingRefusal) and for the table below.
	s, refusal, err := e.backwardScope(ctx, tx, *issue, fact)
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	view, w := s.issue, s.walk
	issue = &view
	// A parent waiting on its children stands in no phase a move back acts on, so the move is
	// refused with the wait's own code before the table is read, which would only say that no
	// backward row serves the phase (dispatch://INFRA-3320 R11).
	if issue.Phase == phase.AwaitingChildren {
		return e.waitingRefusal(ctx, tx, *issue, w, actBackwardMove, fact.Requester)
	}
	// The table is the guard, and it reads three things: the move names a target, a backward row
	// of the issue's phase serves that target - anything but an earlier phase has none - and the
	// caller is the role running that phase. An empty target is read first, since the row lookup
	// takes it to match any row.
	//
	// The refusal says which of the three failed, because the three are different mistakes and a
	// sentence naming only the last had two readers of this file guess wrong on one day: a target
	// the table does not serve is the caller's own phase misread, while a requester mismatch is a
	// role acting on a phase that is not its own.
	//
	// The table is the one of the issue's walk, so a move back to a phase its task's line does not
	// hold is served by no row. The move reaches the one place of its task that runs as its target
	// before where the task stands in the issue's phase (backwardPlace); where the task stands at no
	// place of that phase, or no earlier place or more than one runs as the target, no row serves it.
	target, found, two := w.backwardPlace(issue.Phase, fact.To)
	served := false
	if found {
		_, served = w.row(issue.Phase, TriggerBackward, target, Snapshot{Phase: issue.Phase})
	}
	if why := backwardRefusal(*issue, w, fact, served, two); why != "" {
		return refused("BACKWARD_REFUSED", why), nil
	}
	// The merge of the task's own pull request refuses the move in every phase: in merging, which
	// the merged pull request has finished (PhaseFinished) and which the merge leaves for verifying
	// (closeMerged), and in an earlier phase whose pull request merged early, which the architect is
	// told of (merged). A merge into another issue's branch (record.PullRequest.MergedIntoIssueBase)
	// is no merge of the issue and refuses nothing.
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return intake.Result{}, err
	}
	if record.IssueMerged(pr) {
		return refused("BACKWARD_REFUSED", fmt.Sprintf("the %s's move of %s to %s changed nothing: its pull request has merged; a merged change never moves back",
			fact.Requester, issue.Key, fact.To)), nil
	}
	// The move posts its reason on the issue, so a reason Dispatch would refuse there is refused
	// here, before anything moves (backwardReasonRefusal).
	if code, why := backwardReasonRefusal(issue.Phase, fact.To, fact.Reason); code != "" {
		return refused(code, why), nil
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	if lingers {
		return refusedLingering(*issue, fmt.Sprintf("the %s's backward move to %s", fact.Requester, fact.To)), nil
	}
	row, rowPlace, rowFound, err := e.stepRowOn(ctx, tx, *issue, w, fact.Requester)
	if err != nil {
		return intake.Result{}, err
	}
	// A phase worker's move is the decision of a turn on the task of the entry its claim serves
	// (PhaseEntry, which its route read). An entry raised since — the phase handed to the role
	// again after the work went back, while that turn still ran — is work that turn never saw, and
	// the move would send it back on a reason written about the work before it. So the move is
	// judged here, on the row this transaction reads, before anything is written, and refused
	// where the row stands on a later entry. The refusal is spent: each request of `phase/backward`
	// is a fact of its own id (api's requestFactID), so no later call is answered under the refused
	// one's.
	if fact.PhaseEntry != 0 && fact.PhaseEntry < row.Entry {
		return intake.Result{Refusal: staleBackwardMove(issue.Key, fact.Requester, issue.Phase, row.Entry, fact.PhaseEntry)}, nil
	}
	// A phase worker's move is its step's worker's decision: two claims of one issue can hold one
	// role (record.WorkerClaim), and the move names the claim that asked it (By). A claim that does
	// not work the step (stepWorkerOf, record.StepWorkerAt) works nothing the move would send back,
	// so its move is refused, unspent. A row that runs no step of the plan names no worker, and a
	// move that names no claim, from a route before the claim was carried, is judged by its role as
	// before.
	if fact.Requester != claim.RoleArchitect && fact.By != "" && row.StepTask != "" {
		worker, err := stepWorkerOf(*issue, w, fact.Requester, row, rowPlace, rowFound)
		if err != nil {
			return intake.Result{}, err
		}
		if fact.By != worker {
			return intake.Result{Refusal: refused("BACKWARD_REFUSED", fmt.Sprintf(
				"%s is a claim of the %s of %s, and %s works its step: only that claim's move sends the step back; this move changed nothing",
				fact.By, fact.Requester, issue.Key, worker)).Refusal, Unspent: true}, nil
		}
	}
	return intake.Result{}, e.transition(ctx, tx, s, TriggerBackward, target, row, pr, fact.Reason)
}

// staleBackwardMove is the 409 BACKWARD_REFUSED refusal of requester's move of issue back from p,
// made in a turn on entry served of its phase while its phases row stands on entry current: the
// phase was handed to the role again after that turn took its task, so the move is no answer for
// the work the current entry's task asks for, and it changed nothing. The worker does what a
// worker refused a completion of an entry behind does (intake.StaleEntry): it ends the turn, and
// the current entry's task, owed to its claim, comes by itself.
func staleBackwardMove(issue string, requester claim.Role, p phase.Phase, current, served int64) *intake.Refusal {
	return &intake.Refusal{Status: 409, Code: "BACKWARD_REFUSED", Message: fmt.Sprintf(
		"%s handed the %s phase %s again: this move back is of entry %d, which is %d behind the entry %d the phase is on, so it changed nothing. "+
			"End this turn without moving the issue. The task of the entry the phase is on is owed to this claim, and the daemon sends it by itself: judge that task's work at the head it names, and move the issue back in its turn if that work calls for it",
		issue, requester, p, served, current-served, current)}
}
