package workflow

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The fix rule, and the life of the fix it opens. The rule (fixRule) is the one place that
// decides what a failed check of a CI job does: it runs at the tail of every fact that names an
// issue (apply), over the check states the daemon holds (checkState), so a failure is judged
// once, in the transaction of the fact that made it known. What it decides — a fix opened, joined
// or refused, and the end, the move and the claim of the fix it opened — is here; what a fix is,
// who reads it and the task it is worked under are fix.go's and fix_world.go's.

// firstImplementation is the place of the first step of w's task whose recorded type is
// implementation (record.PlanStep.Type), which a fix runs again; false for a task with none.
func firstImplementation(w Walk) (int, bool) {
	for i, step := range w.Steps {
		if step.Type == plan.TypeImplementation {
			return i + 1, true
		}
	}
	return 0, false
}

// fixPass is what one run of the fix rule read of an issue: its record, its walk, its pull request
// (nil for none), its task's head, the task's open fix (nil for none), whether its run takes a
// fix, and each check failing at the head that stops the task at its end, which no fix can take
// (endFailure, stopAtFailedChecks).
type fixPass struct {
	issue      record.Issue
	w          Walk
	pr         *record.PullRequest
	head       string
	open       *record.TaskFix
	fixesCI    bool
	stopChecks []string
}

// fixRule is the one place a failure of a check that a CI job runs at the task's head is decided,
// applied at the tail of every fact that names the issue key. It takes each failure at the head
// (fixFailures), then reads again the end of a task held before its retro (releaseRetroHold),
// which the fact's failures, its states and its fix's end can all change.
func (e *Engine) fixRule(ctx context.Context, tx pgx.Tx, key string) error {
	if err := e.fixFailures(ctx, tx, key); err != nil {
		return err
	}
	return e.releaseRetroHold(ctx, tx, key)
}

// fixFailures takes the failures at the head of the issue key's task. It returns where the task
// does not run (taskRuns) or has no head (taskHead), and otherwise takes each check that fails at
// the head (failedChecks), in the set's order, to the first of these that applies, by the check's
// failure row at that head (record.CIFailure), which says whom the failure went to:
//
//   - a fix of the task is open (reading its job or running), wherever the task stands: the
//     failure joins that fix, and the implementer gets it as a repair assignment of its fix where
//     the fix runs (assignRepair; a fix still reading its job names it in its task). A failure
//     some fix took already needs nothing. No second fix starts while one is open.
//   - the task stands at its retro or its merge: the failure goes to the merger, which reads
//     GitHub, and nothing else is done.
//   - the task is held at its end (atTaskEndOf): where no fix ran for the check at that head and
//     the task takes a fix and has an implementation step, a fix starts (openFix); a task with no
//     implementation step stops, once for all the checks that fail there (stopAtFailedChecks);
//     else its owner is told once (endFailure).
//   - before the task's end, for a task that takes a fix (a stored walk, record.PlanTask.FixesCI),
//     a failure no one was given yet: where the task's implementation step runs, it goes to that
//     step, whose implementer gets it as a repair assignment of that step (assignRepair); where a
//     step after the task's first implementation step runs or waits, a fix starts (openFix);
//     before the first implementation step nothing is written, and that step's start names the
//     failure.
//
// So a failure is assigned once for each check at each head, by the fix's start or by one
// assignment row, whichever of Dispatch's state and the listener's settlement came first: the
// settlement's report assigns nothing (reportRuns).
//
// A task that takes no fix gets nothing of this rule before its end, and its CI settlements are
// told as before (tellChecks).
func (e *Engine) fixFailures(ctx context.Context, tx pgx.Tx, key string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	scopes, err := e.scopes(ctx, tx, *issue)
	if err != nil {
		return err
	}
	for _, s := range scopes {
		issue, w := s.issue, s.walk
		if !taskRuns(issue, w) {
			continue
		}
		pass := &fixPass{issue: issue, w: w}
		if w.Stored {
			if pass.open, err = e.store.RunningFix(ctx, tx, key, issue.Generation, w.Task); err != nil {
				return err
			}
			if pass.fixesCI, err = e.store.RunFixesCI(ctx, tx, key, issue.Generation); err != nil {
				return err
			}
			if pass.open != nil && pass.open.State == record.FixReading {
				ready, err := e.store.Processed(ctx, tx, "fix-job-ready", fmt.Sprintf("%s:%d:%s:%d", key, issue.Generation, w.Task, pass.open.Fix))
				if err != nil {
					return err
				}
				if ready {
					if err := e.startFix(ctx, tx, issue, *pass.open); err != nil {
						return err
					}
					if pass.open, err = e.store.RunningFix(ctx, tx, key, issue.Generation, w.Task); err != nil {
						return err
					}
				}
			}
		}
		pr, err := e.scopePullRequest(ctx, tx, s)
		if err != nil {
			return err
		}
		repo, head := taskHead(pr)
		if head == "" {
			continue
		}
		held, err := e.store.HeadStates(ctx, tx, key, e.cfg.RepositoryRenames.CanonicalKey(repo), head)
		if err != nil {
			return err
		}
		pass.pr, pass.head = pr, head
		for _, state := range failedChecks(held) {
			if err := e.fixFailure(ctx, tx, pass, state); err != nil {
				return err
			}
		}
		if err := e.stopAtFailedChecks(ctx, tx, pass); err != nil {
			return err
		}
	}
	return nil
}

// fixFailure takes the failure of state's check at the pass's head to the first branch of the
// fix rule that applies (fixFailures).
func (e *Engine) fixFailure(ctx context.Context, tx pgx.Tx, pass *fixPass, state record.HeldCheckState) error {
	issue, w := pass.issue, pass.w
	row, err := e.store.CIFailureAt(ctx, tx, issue.Key, issue.Generation, w.Task, state.Check, pass.head)
	if err != nil {
		return err
	}
	failure := record.CIFailure{Issue: issue.Key, Generation: issue.Generation, Task: w.Task, Check: state.Check, Head: pass.head, At: e.now()}
	// Where the task stands is its own (walkScope), never the issue's copy of its phase.
	at, hold := walkScope(issue, w).standing()
	standsAt, atEnd := record.StandsAtOf(at, hold), atTaskEndOf(at, hold)
	switch {
	case pass.open != nil:
		return e.joinFix(ctx, tx, pass, state, row, failure)
	case (standsAt == phase.Retro || standsAt == phase.Merging) && !atEnd:
		if row != nil {
			return nil
		}
		failure.WentTo = record.CIFailureToMerger
		_, err := e.store.PutCIFailure(ctx, tx, failure)
		return err
	case atEnd:
		return e.endFailure(ctx, tx, pass, state, row, failure)
	case !w.Stored || !pass.fixesCI || row != nil:
		return nil
	}
	first, hasImplementation := firstImplementation(w)
	_, role, typ, _ := stepOfWalk(w, w.Place)
	switch {
	case typ == plan.TypeImplementation:
		readers, err := e.ciReaders(ctx, tx, issue, w)
		if err != nil {
			return err
		}
		reader := readerOf(readers, roleRecipient{issue: issue.Key, role: claim.Role(role)}, true)
		if reader == nil {
			return nil
		}
		failure.WentTo = record.CIFailureToImplementer
		if _, err := e.store.PutCIFailure(ctx, tx, failure); err != nil {
			return err
		}
		return e.assignRepair(ctx, tx, pass, state, *reader, " Fix it in this step.")
	case hasImplementation && w.Place.Kind == record.PlaceStep && w.Place.Position > first:
		return e.openFix(ctx, tx, pass, first, failure, nil)
	}
	return nil
}

// endFailure is the fix rule's branch of a task held at its end (atTaskEndOf) with no fix open,
// row being the failure's row at the head, nil for none. A fix runs once for each check at each
// head, and the end is judged by the row's fix and whether its owner was told, never by whether a
// row exists, so a row of the implementer's or the merger's blocks neither: where no fix ran for
// the check at the head (no row, or a row of no fix) and the task takes a fix and has an
// implementation step, a fix starts there (openFix), the row taking its number. A task with plan
// rows and no implementation step can take no fix: its check is kept for the stop of the task
// after the pass (stopAtFailedChecks), whose one notice tells the owner. Else its owner is told
// once, by one ci-failed notice (record.Store.TellOwnerOnce, ciFailedNotice). Either way the row is
// the owner's where none was written, and it is marked told. A row that says its owner was told
// asks nothing more of the store: the tell would change no row and answer false.
func (e *Engine) endFailure(ctx context.Context, tx pgx.Tx, pass *fixPass, state record.HeldCheckState, row *record.CIFailure, failure record.CIFailure) error {
	issue, w := pass.issue, pass.w
	fixed := row != nil && row.Fix > 0
	first, hasImplementation := firstImplementation(w)
	if !fixed && w.Stored && pass.fixesCI && hasImplementation {
		return e.openFix(ctx, tx, pass, first, failure, row)
	}
	stops := w.Stored && !hasImplementation
	if stops {
		pass.stopChecks = append(pass.stopChecks, state.Check)
	}
	switch {
	case row == nil:
		failure.WentTo = record.CIFailureToOwner
		if _, err := e.store.PutCIFailure(ctx, tx, failure); err != nil {
			return err
		}
	case row.OwnerTold:
		return nil
	}
	told, err := e.store.TellOwnerOnce(ctx, tx, issue.Key, issue.Generation, w.Task, state.Check, pass.head)
	if err != nil || !told || stops {
		return err
	}
	e.logOnCommit(ctx, "workflow: a failed CI check at a task's end that no fix takes is told to its owner", "issue", issue.Key, "task", w.Task,
		"check", state.Check, "head", pass.head, "fixEnded", fixed)
	acts, err := e.ciActsOf(ctx, tx, issue, w)
	if err != nil {
		return err
	}
	why := "no fix takes it"
	if fixed {
		why += ": its one fix ended"
	}
	return e.notice(ctx, tx, issue.Key, ciFailedNotice(issue, w, state.Check, pass.head, why, acts))
}

// stopAtFailedChecks stops the task of the pass where checks that a CI job runs fail at its head
// at its end and it has no implementation step to take them (pass.stopChecks, endFailure): no fix
// can start, so Legion stops the task as R7 stops a task with no step to return to
// (stopUnreturned), held from its retro for the stop, and tells its owner once, by the stop's one
// task-stopped notice, which names the checks, the head and the stop. A later version of the plan
// that changes the task starts it again at its first step (afterVersion, restartTask). The checks
// are quoted, as tellChecks quotes a check's name (quotedList). A pass that keeps no check stops
// nothing.
func (e *Engine) stopAtFailedChecks(ctx context.Context, tx pgx.Tx, pass *fixPass) error {
	if len(pass.stopChecks) == 0 {
		return nil
	}
	issue, w := pass.issue, pass.w
	e.logOnCommit(ctx, "workflow: a failed CI check at the end of a task with no implementation step stops the task", "issue", issue.Key, "task", w.Task,
		"checks", pass.stopChecks, "head", pass.head)
	noun, verb := "check", "fails"
	if len(pass.stopChecks) > 1 {
		noun, verb = "checks", "fail"
	}
	why := fmt.Sprintf("%s %s %s at %s, and no step of the type implementation can take the work", noun, quotedList(pass.stopChecks), verb, pass.head)
	s, err := e.scopeOf(ctx, tx, issue, w.Task)
	if err != nil {
		return err
	}
	return e.stopUnreturned(ctx, tx, s, why, stepStopped)
}

// noStepTakesTheWork says whether w's task has plan rows and no implementation step, so that no
// step of it can take its work back: a check that a CI job runs failing at its end stops it
// (endFailure), and so does the merger's return of it from its merge (mergerReturnStops).
func noStepTakesTheWork(w Walk) bool {
	_, hasImplementation := firstImplementation(w)
	return w.Stored && !hasImplementation
}

// ciFailedNotice is the ci-failed notice to the owner of issue, on w, the walk of its run, of
// check failing at head where no fix takes it, why saying what keeps a fix from it: what failed,
// and the owner's acts (acts, ciActsOf): the move back, and the stop of its task only where that
// stop is taken. The check is quoted, as tellChecks quotes a check's name (strconv.Quote). Its
// phase is where w's task stands (walkScope).
func ciFailedNotice(issue record.Issue, w Walk, check, head, why string, acts ciActs) record.Notice {
	return record.Notice{Kind: "ci-failed", Role: claim.RoleArchitect, Phase: walkScope(issue, w).standsAt(), Reason: fmt.Sprintf(
		"Check %s fails at %s of task %s of %s, and %s. Decide with the person: %s.", strconv.Quote(check), head, w.Task, issue.Key, why, acts.decide())}
}

// joinFix is the fix rule's branch of an open fix of the task, pass.open: a failure that no fix
// took (no row, or a row of the implementer, the merger or the owner) joins it, and the
// implementer gets its repair assignment for the fix where the fix runs (assignRepair). A failure
// some fix took already needs nothing.
func (e *Engine) joinFix(ctx context.Context, tx pgx.Tx, pass *fixPass, state record.HeldCheckState, row *record.CIFailure, failure record.CIFailure) error {
	fix := pass.open
	switch {
	case row != nil && row.Fix > 0:
		return nil
	case row == nil:
		failure.WentTo, failure.Fix = record.CIFailureToFix, fix.Fix
		if _, err := e.store.PutCIFailure(ctx, tx, failure); err != nil {
			return err
		}
	default:
		if err := e.store.MarkCIFailureFix(ctx, tx, failure.Issue, failure.Generation, failure.Task, failure.Check, failure.Head, fix.Fix); err != nil {
			return err
		}
	}
	if fix.State != record.FixRunning {
		return nil
	}
	return e.assignRepair(ctx, tx, pass, state, *fixReader(*fix), " It is part of your fix.")
}

// openFix starts fix of the task of the pass for failure's check at the pass's head, at place, the
// task's first implementation step: the fix reads its failed job first (record.FixReading), the
// failure names it, its row written, or row, the one there already, given the fix's number
// (record.Store.MarkCIFailureFix), and one read of the job is queued (record.FixJobRead), whose
// answer starts the fix's step. A task held at its end for its CI is held for its fix from then
// on, from retro still. Each other check that fails at the head in the same pass joins it
// (joinFix), since the pass now holds it open. A merge forward of the head the implementer owes
// does not delay it: the fix takes that merge as its own first work (takeOwedMerge). A fix whose own
// branch cannot be named (claim.BesideBranch) opens not at all: the owner is told once instead
// (refuseFixName), and every other fact of the issue goes on.
func (e *Engine) openFix(ctx context.Context, tx pgx.Tx, pass *fixPass, place int, failure record.CIFailure, row *record.CIFailure) error {
	issue, w, check := pass.issue, pass.w, failure.Check
	latest, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil {
		return err
	}
	// The last fix ended while a step beside it runs, and the way after it waits for that step's
	// end (afterFix). A fix opened now could not take that step's commits, which stay on its
	// branch beside the last fix until its run ends, so the failure waits with no row written: the
	// fix rule reads it again at the fact that takes the way.
	if latest != nil && latest.State == record.FixEnded && fixWay(latest.Way) == wayPending {
		e.logOnCommit(ctx, "workflow: a failed CI check waits for the way after the last fix", "issue", issue.Key, "task", w.Task,
			"fix", latest.Fix, "check", check, "head", pass.head)
		return nil
	}
	number := 1
	if latest != nil {
		number = latest.Fix + 1
	}
	_, err = claim.BesideBranch(issue.Key, issue.Generation, w.Task, number, claim.RoleImplementer)
	if err != nil {
		return e.refuseFixName(ctx, tx, pass, failure, row, err)
	}
	fix := record.TaskFix{Issue: issue.Key, Generation: issue.Generation, Task: w.Task, Fix: number, State: record.FixReading,
		Check: check, Head: pass.head, Place: place}
	if err := e.store.PutFix(ctx, tx, fix); err != nil {
		return err
	}
	if err := e.takeOwedMerge(ctx, tx, pass, number); err != nil {
		return err
	}
	if row != nil {
		if err := e.store.MarkCIFailureFix(ctx, tx, issue.Key, issue.Generation, w.Task, check, pass.head, number); err != nil {
			return err
		}
	} else {
		failure.WentTo, failure.Fix = record.CIFailureToFix, number
		if _, err := e.store.PutCIFailure(ctx, tx, failure); err != nil {
			return err
		}
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.FixJobRead{Generation: issue.Generation, Task: w.Task, Fix: number, Check: check, Head: pass.head}); err != nil {
		return err
	}
	if walkScope(issue, w).heldFor(record.HoldForCI) {
		// The task held at its end for its CI is held for its fix from then on (holdTask takes the
		// new reason and keeps where the hold is from), and the issue is written where its tasks put
		// it (putScope).
		s, err := e.scopeOf(ctx, tx, issue, w.Task)
		if err != nil {
			return err
		}
		if err := e.holdTask(ctx, tx, &s, record.HoldForFix); err != nil {
			return err
		}
		if _, err := e.putScope(ctx, tx, &s); err != nil {
			return err
		}
		pass.issue, pass.w = s.issue, s.walk
	}
	pass.open = &fix
	e.logOnCommit(ctx, "workflow: a failed CI check starts a fix beside the task's steps", "issue", issue.Key, "task", w.Task,
		"fix", number, "check", check, "head", pass.head, "place", place, "phase", walkScope(pass.issue, pass.w).at())
	return nil
}

// ciFailureSentence is the sentence that names a failure of state's check at head: the check, the
// head and how its CI job ended (its ci_case). The daemon holds no name of the job before a fix
// reads it, so the job is the check's. The check and the case are Dispatch's text, read into the
// implementer's prompt, so each is quoted as tellChecks quotes a check's name (strconv.Quote).
func ciFailureSentence(state record.HeldCheckState, head string) string {
	return fmt.Sprintf("Check %s fails at %s: CI job of the check ended %s.", strconv.Quote(state.Check), head, strconv.Quote(state.CICase))
}

// assignRepair gives the implementer its one repair assignment of the failure of state's check at
// the pass's head (record.CINewsAssignment), for reader, the implementer's current work: the fix
// it runs (record.CIReader.Fix), or its own implementation step, fix 0. The assignment's
// sentence names the failure (ciFailureSentence) and ends with act. It is the fix rule's one way
// to assign a repair besides the fix's own start task, so a failure is assigned once for each
// check at each head, whichever of Dispatch's state and the listener's settlement came first.
func (e *Engine) assignRepair(ctx context.Context, tx pgx.Tx, pass *fixPass, state record.HeldCheckState, reader record.CIReader, act string) error {
	issue := pass.issue
	addressed, err := e.addressRoles(ctx, tx, issue.Project, []roleRecipient{{issue: issue.Key, role: claim.RoleImplementer, row: issue.Key}}, nil, nil)
	if err != nil {
		return err
	}
	for _, to := range addressed {
		if err := e.enqueue(ctx, tx, to.issue, record.CINews{Purpose: record.CINewsAssignment, Role: string(to.token), Generation: issue.Generation,
			Task: pass.w.Task, Repo: pass.pr.Repo, PullRequest: pass.pr.Number, Head: pass.head, Reader: &reader,
			Assigned: &record.CIAssigned{Check: state.Check, Head: pass.head, CICase: state.CICase, Fix: reader.Fix},
			Body:     ciFailureSentence(state, pass.head) + act}); err != nil {
			return err
		}
	}
	return nil
}

// fixRunsAt says whether the run at place is the run of the step the running fix of issue's task
// runs again (Issue.RunningFix): that run stands beside the issue's own step while the fix runs,
// and the fix's end ends it (endFix). A fix still reading its job has started no run.
func (e *Engine) fixRunsAt(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, place record.StepPlace) (bool, error) {
	if issue.RunningFix == 0 || !w.Stored || place.Kind != record.PlaceStep || place.Task != w.Task {
		return false, nil
	}
	fix, err := e.store.RunningFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil || fix == nil {
		return false, err
	}
	return fix.State == record.FixRunning && fix.Place == place.Place, nil
}

// refuseFixName refuses to open a fix of the task of pass for failure's check, failing at the
// pass's head, where the name of the fix's own branch cannot be made (claim.BesideBranch's err):
// the failure is the owner's, its row written where none was, and the owner is told once for the
// check at that head, by one ci-failed notice naming the task and the error; no fix opens, nothing
// of a fix is delivered, and the fact goes on.
func (e *Engine) refuseFixName(ctx context.Context, tx pgx.Tx, pass *fixPass, failure record.CIFailure, row *record.CIFailure, err error) error {
	issue, w, check := pass.issue, pass.w, failure.Check
	e.log.Error("workflow: a fix of this task cannot be opened: no branch beside it can be named", "issue", issue.Key,
		"generation", issue.Generation, "task", w.Task, "check", check, "head", pass.head, "error", err)
	if row == nil {
		failure.WentTo = record.CIFailureToOwner
		if _, err := e.store.PutCIFailure(ctx, tx, failure); err != nil {
			return err
		}
	}
	told, err2 := e.store.TellOwnerOnce(ctx, tx, issue.Key, issue.Generation, w.Task, check, pass.head)
	if err2 != nil || !told {
		return err2
	}
	acts, err2 := e.ciActsOf(ctx, tx, issue, w)
	if err2 != nil {
		return err2
	}
	why := fmt.Sprintf("no fix of task %s can run: Legion cannot name a branch beside it (%v)", w.Task, err)
	return e.notice(ctx, tx, issue.Key, ciFailedNotice(issue, w, check, pass.head, why, acts))
}

// copyMoveAfterFix is the head a start of a step of w's task moves the task's working copy to, and
// the task's latest fix whose move that start carries, nil for none, which start marks carried
// (record.TaskFix.MoveCarried) in the transaction that writes the start. The fix pushes from a
// working copy of its own, so the task's copy stands where the fix started until a start after the
// fix moves it; a later start finds the copy there or past it, where a move could take it back from
// a commit made since. So one start carries each fix's move, and the fix's mark, not any moment,
// records which: the way's own start, which moves the copy to the head the way chose (moveToOf, the
// first two ways), and otherwise the first start after the fix ended with commits of its own (its
// end is not the head it started at), which moves the copy to where the branch stands after it
// (headAfterFix). That is a restart of the task after a stop, a leave or a new generation ended the
// fix (wayNone), the retro, the merge or a step after a way that left each step its result (wayOn),
// and a start while the way is pending.
// A start after the one that carried the move answers "", and so does every start of a task that
// has had no fix, or whose latest fix is open or ended with no commit of its own outside a way's
// start.
func (e *Engine) copyMoveAfterFix(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (string, *record.TaskFix, error) {
	moveTo := moveToOf(ctx)
	if !w.Stored {
		return moveTo, nil, nil
	}
	fix, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	switch {
	case err != nil || fix == nil || fix.State != record.FixEnded:
		return moveTo, nil, err
	case fix.MoveCarried:
		return "", nil, nil
	case moveTo != "":
		return moveTo, fix, nil
	case !fixMadeCommits(*fix):
		return "", nil, nil
	}
	pr, err := e.store.PullRequestOfTask(ctx, tx, w.ID)
	if err != nil {
		return "", nil, err
	}
	return headAfterFix(*fix, pr), fix, nil
}

// fixCompleted ends fix, which the implementer's completion fact ended: the fix passed, at the
// commit the completion reports, or, for one that names none, at the task's head as it stands
// (taskHead), since only the fix pushes while it runs. Its run ends with the completion's report.
func (e *Engine) fixCompleted(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, fix *record.TaskFix, fact intake.HandoffComplete, pr *record.PullRequest) error {
	endHead := fact.Commit
	if endHead == "" {
		_, endHead = taskHead(pr)
	}
	return e.endFix(ctx, tx, issue, w, fix, StepEnd{Result: ResultPassed, Report: fact.HandoffRecord}, endHead)
}

// fixNamed is the walk of issue's run and its task's fix number n where that fix runs, nil where
// it does not (runningFixOf).
func (e *Engine) fixNamed(ctx context.Context, tx pgx.Tx, issue record.Issue, n int) (Walk, *record.TaskFix, error) {
	scopes, err := e.scopes(ctx, tx, issue)
	if err != nil {
		return Walk{}, nil, err
	}
	var walk Walk
	var found *record.TaskFix
	for _, s := range scopes {
		if !s.walk.Stored {
			continue
		}
		fix, err := e.store.RunningFix(ctx, tx, issue.Key, issue.Generation, s.walk.Task)
		if err != nil {
			return Walk{}, nil, err
		}
		if fix == nil || fix.Fix != n || fix.State != record.FixRunning {
			continue
		}
		if found != nil {
			return Walk{}, nil, fmt.Errorf("fix %d of %s names more than one running task; name its task", n, issue.Key)
		}
		walk, found = s.walk, fix
	}
	return walk, found, nil
}

// runningFixOf is the walk of issue's run and its task's fix number n, where that fix runs (the
// fix the issue record names, record.Issue.RunningFix, with its entry raised): the fix a
// completion or a move back of the implementer's claim names ends it. A fix that reads its job
// still, has ended, or was never run is no fix a completion ends: the completion is refused as one
// of an entry the issue has moved past (HANDOFF_STALE_ENTRY), changing nothing.
func (e *Engine) runningFixOf(ctx context.Context, tx pgx.Tx, issue record.Issue, n int) (Walk, *record.TaskFix, *intake.Refusal, error) {
	w, fix, err := e.fixNamed(ctx, tx, issue, n)
	if err != nil || fix != nil {
		return w, fix, nil, err
	}
	return w, nil, refused("HANDOFF_STALE_ENTRY", fmt.Sprintf("the implementer's completion of fix %d of task %s of %s is of a fix that runs no more; this completion changed nothing",
		n, w.Task, issue.Key)).Refusal, nil
}

// fixClaimFailed takes the failure of the implementer's claim while the fix the issue record names
// runs (record.Issue.RunningFix), and answers whether it did: the fix ends stopped with the
// failure (TaskFix.ClaimFailed), at the task's head as it stands, since only the fix pushes while
// it runs, and its end decides what runs next by the three ways (endFix, afterFix). The issue is
// not held, since the step beside the fix goes on, and no second fix starts for the check at that
// head. The owner is told by one worker-died notice naming the fix, its check and head, the
// failure, what runs next, and the move back that starts the implementer again.
func (e *Engine) fixClaimFailed(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.ClaimFailed) (bool, error) {
	if fact.Role != claim.RoleImplementer || issue.RunningFix == 0 {
		return false, nil
	}
	w, fix, err := e.fixNamed(ctx, tx, issue, issue.RunningFix)
	if err != nil || fix == nil {
		return false, err
	}
	pr, err := e.store.PullRequestOfTask(ctx, tx, w.ID)
	if err != nil {
		return false, err
	}
	_, head := taskHead(pr)
	failure := deathReason(fact, false)
	fix.ClaimFailed = failure
	if err := e.endFix(ctx, tx, issue, w, fix, StepEnd{Result: ResultStopped}, head); err != nil {
		return false, err
	}
	ended, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil || ended == nil {
		return false, err
	}
	next := "The step beside it goes on, and what runs next is decided when it ends."
	switch fixWay(ended.Way) {
	case wayReturn:
		next = fmt.Sprintf("The task returns to step %d.", ended.ReturnTo)
	case wayAfterFix:
		next = fmt.Sprintf("The steps after the fix run again at %s.", head)
	case wayOn:
		next = "Each step keeps its result."
	}
	return true, e.notice(ctx, tx, issue.Key, record.Notice{Kind: "worker-died", Role: fact.Role, Phase: walkScope(issue, w).at(), Failure: noticeFailure(fact),
		Reason: fixClaimFailedReason(*fix, failure, besideWorkSentence(issue.Key, issue.Generation, fix.Task, fix.Fix), next)})
}

// fixClaimFailedReason is the reason of the worker-died notice of a claim of the implementer that
// failed while it ran fix (fixClaimFailed): the fix, its check quoted as tellChecks quotes a
// check's name (strconv.Quote) and its head, failure, the claim's own failure, beside, where the
// work beside the fix stands, and next, what runs after it.
func fixClaimFailedReason(fix record.TaskFix, failure, beside, next string) string {
	return fmt.Sprintf("The implementer's claim failed while it ran fix %d of task %s (check %s at %s): %s. "+
		"The fix ended, and Legion starts no second fix for this check at this head.%s %s "+
		"Where the check still fails at the task's end you are told; send the task back with request_backward_move to start the implementer again.",
		fix.Fix, fix.Task, strconv.Quote(fix.Check), fix.Head, failure, beside, next)
}

// fixMadeCommits says whether fix ended with commits of its own: it has an end
// (record.TaskFix.EndHead), and that end is not the head it started at.
func fixMadeCommits(fix record.TaskFix) bool {
	return fix.EndHead != "" && fix.EndHead != fix.Head
}

// headAfterFix is where the task's branch stands after fix, which made commits of its own (its end
// is not the head it started at): the copy follows the branch from the fix's end by the moves the
// record holds, and stands at the fix's end where no move leads from it to the record's head.
// Only the two commits' ancestry says which holds the other, and the engine reads no repository,
// so it reads the record's moves (record.PullRequest.Moves): each the two heads of one push of the
// task's branch, recorded as the push and its synchronize arrive, the last classify.maxMoves of
// them.
//
// What that gives, case by case. A push over the fix's end moves the copy to it, and it holds the
// fix's commits. A reset or a force push to a commit before the fix's end moves the copy there
// too, and the fix's commits are gone from it: that is the branch, and a step that started at the
// fix's end would push them back. The fix's own completion can reach the engine before the
// synchronize of its end push, so the record's head can be a commit pushed before that end — a
// person's push the fix's take rebased onto — and no move leads from the end to it, so the copy
// stands at the end, which holds both. A synchronize that waits for its push makes no move
// (classify's advance), so a start in that window stands at the fix's end as well, and the step
// meets that push when it pushes.
func headAfterFix(fix record.TaskFix, pr *record.PullRequest) string {
	if _, head := taskHead(pr); head != "" && movedFrom(pr.Moves, fix.EndHead, head) {
		return head
	}
	return fix.EndHead
}

// endFix is the one writer of a fix's end: the fix row ends (record.FixEnded) with end's result,
// at endHead, the commit the fix's own completion reports, or the task's head where its end
// reports none. EndHead against Head is one of the two readings of new commits that the way after
// the fix counts, the fix's own (fixWayOf); the other is the task's head against Head, a push the
// fix did not make. A fix that failed returns the task to the earlier of the step a step beside it
// returned the task to and the step the fix's own report names (earlierReturn). The run of the
// step the fix ran again ends with end (endRun), its report and its return among it. The fix's own
// end decides what runs after it (afterFix), which waits while another step of the task runs.
func (e *Engine) endFix(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, fix *record.TaskFix, end StepEnd, endHead string) error {
	now := e.now()
	fix.State, fix.Result, fix.EndHead, fix.EndedAt = record.FixEnded, string(end.Result), endHead, &now
	end.Commit = endHead
	if end.Result == ResultFailed {
		fix.Failed = true
		if end.ReturnedTo != nil {
			fix.ReturnTo = earlierReturn(fix.ReturnTo, *end.ReturnedTo)
		}
	}
	if err := e.store.UpdateFix(ctx, tx, *fix); err != nil {
		return err
	}
	// The way can finish before the synchronize arrives, and a later fix can
	// replace this one as latest, so the ask must retain its own disposition.
	if fixMadeCommits(*fix) {
		pr, err := e.store.PullRequestOfTask(ctx, tx, w.ID)
		if err != nil {
			return err
		}
		if err := e.passMergeForwardByFix(ctx, tx, pr, fix); err != nil {
			return err
		}
	}
	place := record.TaskPlace{Kind: record.PlaceStep, Position: fix.Place}
	if _, role, typ, ok := stepOfWalk(w, place); ok && recordsSteps(issue) {
		at := place.StepPlace(w.Task)
		run, ran, err := e.store.LatestRun(ctx, tx, issue.Key, at)
		if err != nil {
			return err
		}
		if ran && run.Mark == record.RunOpen {
			drawn, err := e.variantOf(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			if _, err := e.endRun(ctx, tx, run, end, func(ended record.Run) record.StepRecord {
				return stepWrite(issue, drawn, at, role, typ, string(ended.Claim), ended.Ref.Starts())
			}); err != nil {
				return err
			}
		}
	}
	e.logOnCommit(ctx, "workflow: a fix ends", "issue", issue.Key, "task", fix.Task, "fix", fix.Fix, "result", fix.Result,
		"check", fix.Check, "head", fix.Head, "endHead", fix.EndHead, "returnTo", fix.ReturnTo, "phase", walkScope(issue, w).at())
	return e.afterFix(ctx, tx, issue, w, nil)
}

// afterFix takes the way after the latest fix of w's task once (R7a's three ways): only where that
// fix has ended, its way is not taken (wayPending, never wayNone), and no step of the task runs; it
// does nothing otherwise, and the end of the last step running beside the fix calls it again
// (besideFix). It writes the way on the fix row in the transaction of its act, so the way is taken
// once. The first two ways return the task, held or not, by the one move out of a hold
// (moveFromHold), at the head the started step's working copy moves to: the task's head, or where
// the fix made commits, where the branch stands after it (headAfterFix). The third
// makes pending, the move of the table transition took no row for, where there is one. After the
// way's act, in its transaction, the conflict that waited while the fix held the task's branch is
// read again (mergeForwardAfterFix).
func (e *Engine) afterFix(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, pending *rowMove) error {
	if !w.Stored {
		return nil
	}
	fix, err := e.store.LatestFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil || fix == nil || fix.State != record.FixEnded || fixWay(fix.Way) != wayPending {
		return err
	}
	if runs, err := e.taskStepRuns(ctx, tx, issue, w); err != nil || runs {
		return err
	}
	pr, err := e.store.PullRequestOfTask(ctx, tx, w.ID)
	if err != nil {
		return err
	}
	_, head := taskHead(pr)
	s, err := e.scopeOf(ctx, tx, issue, w.Task)
	if err != nil {
		return err
	}
	way, place := fixWayOf(*fix, len(w.Steps), head)
	fix.Way = int(way)
	if err := e.store.UpdateFix(ctx, tx, *fix); err != nil {
		return err
	}
	// The head the started step's working copy moves to: the task's head, and where the fix made
	// commits of its own, where the branch stands after it (headAfterFix), which is that head
	// where the record's moves lead to it from the fix's end and the fix's end otherwise. No guard
	// on an empty head: headAfterFix answers the fix's end there, which is the head the copy must
	// move to, and the log below names it.
	moveTo := head
	if fixMadeCommits(*fix) {
		moveTo = headAfterFix(*fix, pr)
	}
	e.logOnCommit(ctx, "workflow: the way after a fix is taken", "issue", issue.Key, "task", w.Task, "fix", fix.Fix, "way", way,
		"place", place, "moveTo", moveTo)
	if way == wayOn {
		if pending != nil {
			if err := e.transition(context.WithValue(ctx, wayMoveKey{}, wayMove{}), tx, s, pending.trigger, pending.target, pending.handoff, pending.pr, pending.why); err != nil {
				return err
			}
		}
		return e.mergeForwardAfterFix(ctx, tx, w.ID)
	}
	ctx = context.WithValue(context.WithValue(ctx, wayMoveKey{}, wayMove{moveTo: moveTo}), moverKey{}, mover{fix: fix.Fix})
	fixWalk := w
	fixWalk.Place = record.TaskPlace{Kind: record.PlaceStep, Position: fix.Place}
	handoff, err := e.phaseRowOn(ctx, tx, issue, fixWalk, claim.RoleImplementer)
	if err != nil {
		return err
	}
	steps := w.steps()
	if err := e.moveFromHold(ctx, tx, s, record.TaskPlace{Kind: record.PlaceStep, Position: place}, steps[fix.Place-1], handoff, pr, wayMoveReason(*fix)); err != nil {
		return err
	}
	return e.mergeForwardAfterFix(ctx, tx, w.ID)
}

// wayMoveReason is the reason of the move the way after fix makes (afterFix), which the started
// step's task and the move's notice carry: the fix, its task, its check quoted as tellChecks quotes
// a check's name (strconv.Quote), the head the check failed at and the head the fix ended at.
func wayMoveReason(fix record.TaskFix) string {
	return fmt.Sprintf("fix %d of task %s, for check %s failed at %s, ended at %s", fix.Fix, fix.Task, strconv.Quote(fix.Check), fix.Head, fix.EndHead)
}

// movedFrom says whether the moves lead from the head from to the head to: to is from, or a chain
// of moves, each from the head the one before it moved to, goes from from to to.
func movedFrom(moves []record.Move, from, to string) bool {
	reached := map[string]bool{to: true}
	for grew := true; grew && !reached[from]; {
		grew = false
		for _, move := range moves {
			if reached[move.SHA] && !reached[move.Before] {
				reached[move.Before], grew = true, true
			}
		}
	}
	return reached[from]
}

// earlierReturn is the earlier of two places a task returns to, by place from 1, where 0 is none.
func earlierReturn(stored, reported int) int {
	if stored == 0 || (reported > 0 && reported < stored) {
		return reported
	}
	return stored
}

// moveFromHold is the one move that returns a held task, and the move of the way after a fix
// (afterFix): where s's task is held for its fix or its CI (fixOrCIHoldOf, on the task's own
// standing), the task is released (releaseTask) and the issue written where its tasks put it
// (putScope), in one write; then, where target is another place than the one the task stands at,
// the task moves back to target on TriggerBackward, which transition counts as a return by the pair
// of the two phases, firing the deployment's hooks there. Where target is the place the task stands
// at, no row moves the task: the step there starts again as a return to it, its task naming
// handoff's report, and the return is counted by the pair (rerunFrom, target), the act that sends
// the task back being the fix's, out of its step into the step after it. pr is the task's own pull
// request, which that start names (decidedPull).
func (e *Engine) moveFromHold(ctx context.Context, tx pgx.Tx, s TaskScope, target record.TaskPlace, rerunFrom phase.Phase, handoff record.PhaseRow,
	pr *record.PullRequest, reason string) error {
	current, err := e.scopeAgain(ctx, tx, s)
	if err != nil {
		return err
	}
	s = current
	from := s.at()
	if fixOrCIHoldOf(s.standing()) {
		if err := e.releaseTask(ctx, tx, &s); err != nil {
			return err
		}
		if _, err := e.putScope(ctx, tx, &s); err != nil {
			return err
		}
	}
	issue, w := s.issue, s.walk
	if target != w.Place {
		return e.transition(ctx, tx, s, TriggerBackward, target, handoff, pr, moveWhy{Reason: reason})
	}
	to := w.placePhase()
	if err := e.recordPass(ctx, tx, s, rerunFrom, to, pr, false); err != nil {
		return err
	}
	role := w.endingRole(to)
	if err := e.clearHandoff(ctx, tx, issue, w, role); err != nil {
		return err
	}
	report := startReport(issue, handoff, priorReportsOf(w))
	if err := e.start(ctx, tx, s, role, record.WaitedStart{StartReport: report, StartReason: reason, StepWaitFrom: from, StartMovedBack: true},
		decidedPull(pr)); err != nil {
		return err
	}
	return e.queueMovedNews(ctx, tx, issue)
}

// fixWayOf is the way fix's end takes (R7a's three ways) on a task of steps steps, and the place
// of the step the task returns to for the first two. taskHead is the head of the task's branch
// when the way is taken, "" where the record holds none.
//
// The commits the way counts are the task's, not the fix's own alone: a branch that no longer
// stands at the head the fix's check failed at carries work the steps after the fix have not
// seen, whether the fix pushed it or anyone else did while the fix ran. Two readings say so, and
// either is enough. The fix's own end (EndHead) answers before the synchronize of its end push
// has moved the record's head, and taskHead, the head of the task's branch when the way is taken
// ("" where the record holds none), answers for a push the fix did not make. The first way: the
// fix failed, or a step beside it failed to a step other than the fix's, so the task returns to
// the earliest such step, or, where the branch holds new commits, to the step after the fix where
// that is earlier. The second: the branch holds new commits, or the fix got a failed step's
// report, so the steps after it run again. The third, in each other case, and where no step comes
// after the fix's: each step keeps its result.
func fixWayOf(fix record.TaskFix, steps int, taskHead string) (way fixWay, place int) {
	next := fix.Place + 1
	madeCommits := fixMadeCommits(fix) || (taskHead != "" && taskHead != fix.Head)
	switch {
	case fix.Failed || fix.ReturnTo > 0:
		place = fix.ReturnTo
		if place == 0 || (madeCommits && next < place) {
			place = next
		}
		way = wayReturn
	case madeCommits || fix.GotReport:
		way, place = wayAfterFix, next
	}
	if way == wayPending || place > steps {
		return wayOn, 0
	}
	return way, place
}

// taskStepRuns says whether a step of w's task runs: the latest run of one of its places is open.
func (e *Engine) taskStepRuns(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk) (bool, error) {
	for place := range w.Steps {
		run, _, err := e.store.LatestRun(ctx, tx, issue.Key, record.StepPlace{Task: w.Task, Kind: record.PlaceStep, Place: place + 1})
		if err != nil || run.Mark == record.RunOpen {
			return err == nil, err
		}
	}
	return false, nil
}

// wayMoveKey is the context key of a wayMove.
type wayMoveKey struct{}

// wayMove is a move the way after a fix makes (afterFix), which its context carries: moveTo is the
// head the working copy of the task moves to before the started step's task (moveToOf), for the
// first two ways the task's head or, where the fix made commits, where the branch stands after it
// (headAfterFix), and none for the third; its presence marks the move as the way's own, which
// besideFix lets through.
type wayMove struct{ moveTo string }

// rowMove is a move of the table that transition took no row for while a fix's way was pending
// (besideFix): afterFix makes it where the way leaves each step its result.
type rowMove struct {
	trigger TriggerKind
	target  record.TaskPlace
	handoff record.PhaseRow
	pr      *record.PullRequest
	why     moveWhy
}

// moveToOf is the head the start of a step moves the task's working copy to: the head the first
// two ways after a fix chose (wayMove), "" for every other start.
func moveToOf(ctx context.Context) string {
	move, _ := ctx.Value(wayMoveKey{}).(wayMove)
	return move.moveTo
}
