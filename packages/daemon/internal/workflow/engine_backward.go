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
// names which of the guard's readings failed. at is the moved task's phase (TaskScope.at).
// Running steps belong to every task, so only w.Task's worker may choose its backward target.
// Two ambiguous earlier custom steps are named with the role that can choose one with returnTo.
// A task stands at one place, so this is one role, or at a join each role of its steps that has
// not reported.
//
// A step of a join w's task stands at (Walk.joinedPlace) sends the work back with its own report
// and never with a move: the join returns the task once, after each of its steps reported, to the
// earliest step the reports name (settleJoin), and a move from one step would return it before the
// others reported. So the move of a role that runs such a step is refused, whatever its target,
// ahead of the readings of the table's rows (served, two), naming the steps of the join and the
// report that names a step: a tester's fail with returnTo.
//
// A task held before its retro for its CI (heldForCI) is read at the phase its hold stands in
// (backwardFrom: retro on the older line, merging on the line of the retro beside the merge), at,
// and the move out of it is its owner's: no role runs that phase while it waits, and the owner's
// move back is what ends the hold before CI passes. Every other hold is read in held, which no
// line holds, so no row serves a move from it.
//
// It is a function of the issue, its walk and the fact alone and reads no pull request, so the
// rule that a merged change never moves back is none of its readings: backward, which holds the
// transaction, reads the issue's pull request after this answers "" and refuses that move itself.
func backwardRefusal(issue record.Issue, at phase.Phase, w Walk, fact intake.BackwardMove, served bool, two []record.TaskPlace) string {
	var roles []claim.Role
	for _, step := range issue.Running {
		if step.Task == w.Task && step.Phase == at {
			roles = append(roles, step.Role)
		}
	}
	ciHeld := heldForCI(issue, w)
	if ciHeld {
		roles = []claim.Role{claim.RoleArchitect}
	}
	switch {
	case fact.To == "":
		return fmt.Sprintf("a backward move names the phase it moves to; the %s's move of %s named none, so it changed nothing",
			fact.Requester, issue.Key)
	case slices.Contains(roles, fact.Requester) && w.joinedPlace(fact.Requester) > 0:
		places := w.joinAt(w.Place)
		named := make([]string, len(places))
		for i, at := range places {
			named[i] = fmt.Sprintf("%d (%s)", at, w.Steps[at-1].Role)
		}
		return fmt.Sprintf("task %s of %s stands at steps %s, which run together: it returns once, after each of them reported, "+
			"to the earliest step their reports name, so a step of them sends the work back with its own report and not with a move. "+
			"A tester's fail names that step with returnTo, and a report that names none returns the work to the implementation step before them. "+
			"The %s's move to %s changed nothing.", w.Task, issue.Key, strings.Join(named, " and "), fact.Requester, fact.To)
	case len(two) == 2 && len(roles) > 0:
		return fmt.Sprintf("task %s of %s has more than one earlier step that runs as step; the two nearest are %d (%s) and %d (%s), "+
			"so a move back to step does not say which one the task returns to; this move changed nothing. A move back from %s names "+
			"the place with request_backward_move and returnTo, sent by %s.",
			w.Task, issue.Key, two[0].Position, w.Steps[two[0].Position-1].Role, two[1].Position, w.Steps[two[1].Position-1].Role,
			at, theRoles(roles))
	case !served && len(two) != 2:
		return fmt.Sprintf("a backward move reaches an earlier step of the task, at an earlier phase or at step, and no backward row of %s serves %s; the %s's move of %s changed nothing",
			at, fact.To, fact.Requester, issue.Key)
	case !slices.Contains(roles, fact.Requester) && ciHeld:
		return fmt.Sprintf("%s waits before its retro for its CI, and its owner alone moves it back before CI passes, so the %s's move to %s changed nothing",
			issue.Key, fact.Requester, fact.To)
	case !slices.Contains(roles, fact.Requester):
		owners := "no role's"
		if names := theRoles(roles); names != "" {
			owners = names + "'s"
		}
		return fmt.Sprintf("a backward move is the role running the issue's phase: %s of %s is %s, so the %s's move to %s changed nothing",
			at, issue.Key, owners, fact.Requester, fact.To)
	}
	return ""
}

// heldForCI says whether w's task of issue stands held before its retro for its CI, on its own
// standing (record.StandingOfTask, as TaskScope.standing reads a stored walk): a run with no plan
// rows takes no fix, so its task is never held so.
func heldForCI(issue record.Issue, w Walk) bool {
	if !w.Stored {
		return false
	}
	at, hold := record.StandingOfTask(issue, w.planTask(), w.Line)
	return record.HeldForOf(at, hold, record.HoldForCI)
}

// backwardFrom is the phase a backward move of s's task leaves: the phase the task stands in
// (TaskScope.at), and for a task held before its retro for its CI (heldForCI) the phase the hold
// stands in (TaskScope.standsAt: retro on the older line, merging on the line of the retro beside
// the merge), whose move is its owner's, the architect's.
func backwardFrom(s TaskScope) phase.Phase {
	if heldForCI(s.issue, s.walk) {
		return s.standsAt()
	}
	return s.at()
}

// theRoles is roles as a refusal names them, "the implementer and the reviewer", and "" for none.
func theRoles(roles []claim.Role) string {
	if len(roles) == 0 {
		return ""
	}
	names := make([]string, len(roles))
	for i, role := range roles {
		names[i] = string(role)
	}
	return "the " + strings.Join(names, " and the ")
}

// backwardReturn is the place a move back that names returnTo reaches, or why it is refused,
// which changes nothing: returnTo is judged by the one judge of a named place, the one a failed
// step's returnTo meets (returnStep, with the move's own words), against the place the task stands
// at, a step, or its retro or its merge, which every step ranks below, and the move's to must be
// the phase the named step runs as. A task at no act stands at no step and no later place, so a
// move from there names none.
func backwardReturn(issue record.Issue, w Walk, fact intake.BackwardMove) (record.TaskPlace, string) {
	if w.Stored && !w.Place.Started() {
		return record.TaskPlace{}, fmt.Sprintf("returnTo is %d, and task %s of %s stands at no act, not at a step; send the move again without returnTo; nothing was recorded",
			fact.ReturnTo, w.Task, issue.Key)
	}
	place, refusal := returnStep(issue, w, placeNamed(w.Place, w.placePhase()), fact.ReturnTo, backwardMove)
	if refusal != nil {
		return record.TaskPlace{}, refusal.message()
	}
	if runs := record.PhaseAt(w.Line, place, record.TaskRunning); runs != fact.To {
		return record.TaskPlace{}, fmt.Sprintf("returnTo %d names step %d (%s) of task %s, which runs as %s, and to names %s; this move changed nothing.",
			fact.ReturnTo, place.Position, w.Steps[place.Position-1].Role, w.Task, runs, fact.To)
	}
	return place, ""
}

// backward applies a backward move (request_backward_move): the role running the issue's phase
// sends it back to an earlier phase, with its reason. It is refused BACKWARD_REFUSED, changing
// nothing, where the table's guard refuses it (backwardRefusal), and where the issue's pull
// request has merged, in whichever phase the issue stands: a merged change never moves back.
// GitHub reopens no merged pull request and its change is already on the base branch, so an
// earlier phase has no pull request left to carry new work; that work goes to an issue whose pull
// request is still open, which the architect decides.
//
// The owner's move back of a task held before its retro for its CI is the owner's act that ends
// that hold before CI passes: it is read at the phase the hold stands in (backwardFrom), and the
// one move out of a hold makes it (moveFromHold), which puts that phase back and moves the task
// from there, so the return is counted under the pair of that phase and the target, where the
// deployment's hooks fire.
func (e *Engine) backward(ctx context.Context, tx pgx.Tx, fact intake.BackwardMove) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return intake.Result{}, err
	}
	// The implementer's move while it runs a fix names the fix (fact.Fix): it is the fix's report
	// of a failure, which ends the fix and not the step of the task's phase, so the rule that a
	// move is the role running that phase is not its rule (fixMovedBack).
	if fact.Fix > 0 && fact.Requester == claim.RoleImplementer {
		return e.fixMovedBack(ctx, tx, *issue, fact)
	}
	// The move is of one task's step (backwardScope), whatever the plan's count of tasks: the rest
	// of this handler reads where that task stands (TaskScope.at) and its walk, read once, for the
	// refusal of a parent waiting on its children (waitingRefusal) and for the table below.
	s, refusal, err := e.backwardScope(ctx, tx, *issue, fact)
	if err != nil || refusal != nil {
		return intake.Result{Refusal: refusal}, err
	}
	view, w, at := s.issue, s.walk, s.at()
	issue = &view
	// A parent waiting on its children stands in no phase a move back acts on, so the move is
	// refused with the wait's own code before the table is read, which would only say that no
	// backward row serves the phase (dispatch://INFRA-3320 R11).
	if at == phase.AwaitingChildren {
		return e.waitingRefusal(ctx, tx, *issue, w, actBackwardMove, fact.Requester)
	}
	// The table is the guard, and it reads four things: the move names a target, a backward row
	// of the task's phase serves an earlier place, the caller works that task's running step, and
	// that step is no step of a join, which sends the work back with its report. An empty target is
	// read first, since the row lookup takes it to match any row.
	//
	// The refusal says which of the four failed, because the four are different mistakes and a
	// sentence naming only the role had two readers of this file guess wrong on one day: a target
	// the table does not serve is the caller's own phase misread, a requester mismatch is a role
	// acting on a phase that is not its own, and a move from a step of a join is a report sent as
	// a move.
	//
	// The table is the one of the issue's walk, so a move back to a phase its task's line does not
	// hold is served by no row. The move reaches the one place of its task that runs as its target
	// before where the task stands in the phase the move leaves (backwardFrom, backwardPlace). A
	// named place goes through the same task-local returnStep judge as a failed step, and its phase
	// must match the move's target. The merger's return of a task of a marked run with no
	// implementation step is the one exception: it stops the task (mergerReturnStops), so
	// implementing, which the merger's prompt names and such a line does not hold, is served too.
	from := backwardFrom(s)
	target, found, two := w.backwardPlace(from, fact.To)
	if fact.ReturnTo > 0 && fact.To != "" {
		place, why := backwardReturn(*issue, w, fact)
		if why != "" {
			return refused("BACKWARD_REFUSED", why), nil
		}
		target, found, two = place, true, nil
	}
	served := false
	if found {
		_, served = w.row(from, TriggerBackward, target, Snapshot{Phase: from})
	}
	if !served && fact.Requester == claim.RoleMerger && (fact.To == phase.Implementing || found) {
		if !found && fact.To == phase.Implementing {
			target = record.TaskPlace{Kind: record.PlaceStep}
		}
		if served, err = e.mergerReturnStops(ctx, tx, s, TriggerBackward, target); err != nil {
			return intake.Result{}, err
		}
	}
	if why := backwardRefusal(*issue, from, w, fact, served, two); why != "" {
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
	// here, before anything moves (backwardReasonRefusal). The post names the requester as the
	// mover, the owner where its move ends a hold for CI.
	by := mover{role: fact.Requester}
	if code, why := backwardReasonRefusal(from, fact.To, by, fact.Reason); code != "" {
		return refused(code, why), nil
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree)
	if err != nil {
		return intake.Result{}, err
	}
	if lingers {
		return refusedLingering(*issue, fmt.Sprintf("the %s's backward move to %s", fact.Requester, fact.To)), nil
	}
	row, err := e.phaseRowOn(ctx, tx, *issue, w, fact.Requester)
	if err != nil {
		return intake.Result{}, err
	}
	entry, err := e.entryRunOn(ctx, tx, *issue, w, fact.Requester)
	if err != nil {
		return intake.Result{}, err
	}
	// A phase worker's move is the decision of a turn on the task of the entry its claim serves
	// (PhaseEntry, which its route read). An entry raised since — the phase handed to the role
	// again after the work went back, while that turn still ran — is work that turn never saw, and
	// the move would send it back on a reason written about the work before it. So the move is
	// judged here, on the run of the role's entry this transaction reads, before anything is
	// written, and refused where that run stands on a later entry. The refusal is spent: each
	// request of `phase/backward` is a fact of its own id (api's requestFactID), so no later call is
	// answered under the refused one's.
	if fact.PhaseEntry != 0 && fact.PhaseEntry < entry.Entry.Entry {
		return intake.Result{Refusal: staleBackwardMove(issue.Key, fact.Requester, at, entry.Entry.Entry, fact.PhaseEntry)}, nil
	}
	// A phase worker's move is its step's worker's decision: two claims of one issue can hold one
	// role, and the move names the claim that asked it (By). A claim that does not work the step
	// (entryWorker: the claim of the run of the role's entry there, else the claim the step's start
	// will run it on) works nothing the move would send back, so its move is refused, unspent. A row
	// that runs no step of the plan names no worker, and a move that names no claim, from a route
	// before the claim was carried, is judged by its role as before.
	if fact.Requester != claim.RoleArchitect && fact.By != "" && row.StepTask != "" {
		worker, err := entryWorker(s, fact.Requester, entry)
		if err != nil {
			return intake.Result{}, err
		}
		if fact.By != worker {
			return intake.Result{Refusal: refused("BACKWARD_REFUSED", fmt.Sprintf(
				"%s is a claim of the %s of %s, and %s works its step: only that claim's move sends the step back; this move changed nothing",
				fact.By, fact.Requester, issue.Key, worker)).Refusal, Unspent: true}, nil
		}
	}
	ctx = context.WithValue(ctx, moverKey{}, by)
	if heldForCI(s.issue, w) {
		return intake.Result{}, e.moveFromHold(ctx, tx, s, target, from, row, pr, fact.Reason)
	}
	return intake.Result{}, e.transition(ctx, tx, s, TriggerBackward, target, row, pr, moveWhy{Reason: fact.Reason})
}

// staleBackwardMove is the 409 BACKWARD_REFUSED refusal of requester's move of issue back from p,
// made in a turn on entry served of its phase while its run stands on entry current: the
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
