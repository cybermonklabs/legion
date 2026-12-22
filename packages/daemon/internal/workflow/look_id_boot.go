package workflow

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// RepairOpenChecks is the boot's one pass over the open production checks of the project (R6 of
// dispatch://INFRA-3518). The daemon runs it at each boot, in one transaction under the
// lock every fact applies under, before the listing's reconcile and before any fact
// (internal/daemon's repairOpenChecks), so no leave, re-entry or start row of the boot reads a
// check before it has run. It closes no check. It answers how many looks it gave a look id and
// how many checks it gave a generation.
//
// An open look with no look id of its own (record.ProductionCheck.CurrentLookID is ""), which an
// older daemon opened or left behind after a rollback, gets one, made as startLook makes it
// (giveLookID), and one start row of that same look as startLook queues it (lookStart): the
// check's role, the look's number and the check's opening time, the generation the issue holds,
// the look id and the task checkTask writes now, from the record's last wake (LastWakeKind,
// LastWakeDetail) and its last mark (Last), with the mark of the new task of an open look
// (record.SuperviseRequest.LookReissue). Where the issue's newest read of its checks is not
// usable, the task names why, and a fresh read is asked for before that row, as startLook asks
// for it (lookChecks). The look keeps its number, its wake and its bound: the check_look row its
// start queued still ends it. The new task takes the place of the old one,
// which gives no look id, or one that is not the current look's, and so never holds (supervise's
// queue and its send), and the old start row finishes at its fence for the same reason (the
// outbox's checkLookHolds). An ordinary rerun's old look finishes there too. A bound reassessment
// of the current next change may deliver its repaired task. A start row so marked that meets a
// hold of the operator's or the controller's waits for the resume, as a phase start does, and does
// not end the look (the outbox's start executor).
//
// An open look with an id of its own, of an issue whose work does not run again or whose
// current change it reassesses (record.ProductionCheck.Reassesses), gets a new id and the same
// start row if its saved task cannot be sent (lookTaskRepairReason). A rollback can leave a task
// with a stale id or none. A task on a claim that cannot report the look is also unusable.
// The new task uses the remaining time of the same look. An ordinary rerun's old look keeps its id:
// checking role can hold that id from the look's task and report with it while the run holds the
// issue (decision 7 of dispatch://INFRA-3518). Its leave, however it reaches the record (the
// listing's reconcile after this pass among them), closes its check as not run
// (closeCheckOfARunThatLeft), and so does its next merge, as replaced by that merge, as the merge
// stands it in verifying (closeEarlierCheck), since this pass
// gives the check, which the way back left with no generation, the issue's generation less one
// (bootGeneration), so no open look of it is left that needs a task.
//
// An open check with no generation (record.ProductionCheck.OpenedGeneration is 0), which an older
// binary opened or the way back left, gets one, read from its issue as the record holds it before
// the reconcile (bootGeneration), so a leave's test of whether the issue ran again (ranAgain)
// reads it from the first fact on.
//
// Its journal names each check it changed by its issue and its look, and never the look id or the
// task (R3 of dispatch://INFRA-3518).
func (e *Engine) RepairOpenChecks(ctx context.Context, tx pgx.Tx) (looks, generations int, err error) {
	open, err := e.store.OpenProductionChecks(ctx, tx)
	if err != nil {
		return 0, 0, err
	}
	for _, check := range open {
		if check.Project != e.cfg.Project {
			continue
		}
		issue, err := e.store.Issue(ctx, tx, check.Issue)
		if err != nil {
			return 0, 0, err
		}
		if issue == nil {
			// No path of the daemon deletes an issue's record, so only a hand-made row reaches
			// here. Such a check starts no look (checkIssue reads its issue first), and one row
			// must not stop the boot of the whole project, so it is named and left as it is.
			e.logOnCommit(ctx, "workflow: the boot left an open production check whose issue is not recorded", "issue", check.Issue,
				"mergeCommit", check.MergeSHA, "look", check.Looks)
			continue
		}
		generation := false
		if check.OpenedGeneration == 0 {
			if opened := bootGeneration(*issue, check); opened != 0 {
				check.OpenedGeneration, generation = opened, true
				generations++
				e.logOnCommit(ctx, "workflow: the boot gave an open production check the generation it opened at", "issue", issue.Key,
					"mergeCommit", check.MergeSHA, "openedGeneration", opened, "generation", issue.Generation, "runsAgain", record.RunsAgain(*issue))
			}
		}
		reissue, why := false, ""
		switch {
		case !check.LookOpen || check.Looks <= 0:
		case check.CurrentLookID() == "":
			reissue, why = true, "the look has no look id of its own"
		case !record.RunsAgain(*issue) || check.Reassesses(*issue):
			if why, err = e.lookTaskRepairReason(ctx, tx, issue, &check); err != nil {
				return 0, 0, err
			}
			reissue = why != ""
		}
		if reissue {
			giveLookID(&check)
			looks++
		}
		if !generation && !reissue {
			continue
		}
		if err := e.store.PutProductionCheck(ctx, tx, check); err != nil {
			return 0, 0, err
		}
		if !reissue {
			continue
		}
		checks, unread, target, err := e.lookChecks(ctx, tx, *issue, check)
		if err != nil {
			return 0, 0, err
		}
		start, err := e.lookStart(ctx, tx, *issue, check, checks, unread, target)
		if err != nil {
			return 0, 0, err
		}
		start.LookReissue = true
		if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
			return 0, 0, err
		}
		e.logOnCommit(ctx, "workflow: the boot gave an open production check look an id of its own and a new task", "issue", issue.Key,
			"mergeCommit", check.MergeSHA, "look", check.Looks, "role", check.Role, "last", check.Last, "why", why, "unread", unread)
	}
	return looks, generations, nil
}

// A usable task wins over stale or misrouted copies. Without one, the boot replaces an
// unsendable task, but does not restart a look just because its worker already took the task.
func (e *Engine) lookTaskRepairReason(ctx context.Context, tx pgx.Tx, issue *record.Issue, check *record.ProductionCheck) (string, error) {
	const staleTask = "no task with the current id can reach the role that reports the look"
	starts, err := e.store.QueuedLookStarts(ctx, tx, issue.Key, check.Role)
	if err != nil {
		return "", err
	}
	var why string
	for _, start := range starts {
		look := supervise.CheckLook{Look: start.CheckLook, OpenedAt: start.CheckOpenedAt}
		if record.LookHolds(issue, check, start.Role, look, start.LookID) {
			return "", nil
		}
		if record.LookNeedsNewTask(issue, check, start.Role, look, start.LookID) {
			why = staleTask
		}
	}
	if !claim.IsRole(check.Role) || !claim.IsIssueKey(issue.Key) {
		return why, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
	if err != nil {
		return "", err
	}
	tokens := make([]claim.Token, len(claims))
	for i, c := range claims {
		tokens[i] = c.Token
	}
	held, err := e.store.RoleClaims(ctx, tx, tokens)
	if err != nil {
		return "", err
	}
	for _, c := range held {
		if task := c.Pending; task != nil {
			if record.LookHolds(issue, check, c.Role, task.CheckLook, task.LookID) {
				return "", nil
			}
			if record.LookNeedsNewTask(issue, check, c.Role, task.CheckLook, task.LookID) {
				why = staleTask
			}
		}
	}
	return why, nil
}

// bootGeneration is the generation the boot gives an open check that has none, read from its
// issue as the record holds it (RepairOpenChecks). An older binary opened a check only at a done
// and closed a child's check at its re-entry, and the way back (docs/rollbacks/20261127171352_production_check_look_id.md, "Rolling back
// the release whose look report gives its look id") closes the open checks of the children that
// run again. Outside a bound reassessment (record.ProductionCheck.Reassesses), an issue whose work
// runs again holds such a check as a root re-admitted after its merge: it gets generation less one,
// which is below the generation it runs at however many times it was re-admitted, so its leave with no
// merge closes the check (ranAgain). An issue whose work does not run again, one out of the
// workflow or waiting in verifying, gets its own generation: a child's such check is the check of
// its last merge, and a root that an older binary re-admitted and that then left with no merge
// keeps its check open, as that binary left it, and closes it at its next run that leaves with no
// merge. 0 for an issue at no generation, which leaves the check with none.
// A bound reassessment already names this change's generation and keeps it across recovery.
func bootGeneration(issue record.Issue, check record.ProductionCheck) uint64 {
	if record.RunsAgain(issue) && !check.Reassesses(issue) && issue.Generation > 0 {
		return issue.Generation - 1
	}
	return issue.Generation
}
