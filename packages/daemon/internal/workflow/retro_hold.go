package workflow

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// endHold is what holds a task before its retro (retroHold): reason is the hold, "" where nothing
// holds it. held is, for a parent's children (record.HoldForChildren), the first of the three holds
// on its acceptance that holds it (retroHeld), and waits is what a hold for the task's fix or its CI
// waits for: the check and the head of the fix (record.HoldForFix), or what of the CI at the task's
// head has not passed (record.HoldForCI).
type endHold struct {
	reason record.HoldReason
	held   acceptanceHold
	waits  []string
}

// retroHold is what holds issue before its retro where it moves into to, the phase the pass of
// its task's last step moves it into (Walk.afterSteps: the retro, or merging on the line of the
// retro beside the merge), on w, the walk of its run, and no hold for every other move and where
// nothing holds it. A task is done only once nothing holds it here, and the holds are read in this
// order:
//
//  1. record.HoldForChildren, with the first of the three holds on its acceptance that holds it
//     (retroHeld), where w is stored and its task's last step is not the owner's sign-off.
//  2. record.HoldForFix, with the check and the head of a fix of its task that reads its job or
//     runs (record.Store.RunningFix): the steps beside a fix wait for it.
//  3. record.HoldForCI, with what of the CI at its task's head has not passed (ciWaits), for
//     every task of a run that takes a fix (record.Store.RunFixesCI), which only a run with plan
//     rows can be: each check that a CI job runs must pass at the head.
//
// The hold for CI is the run's to take: a run that takes no fix (record.Store.RunFixesCI) ends its
// task with no wait at its end, because nothing opens a fix for a CI failure of such a run and its
// testing step read those checks itself (judgeStates). A release changes no issue that runs
// (dispatch://INFRA-3570 R20): a run takes a fix only where its tasks are marked
// (record.Store.MarkRunFixesCI), which only the first step of a run writes (takeFirstPlan), so a
// run that started before the mark was written takes none.
//
// Each hold stands in place of that post-step work, from the phase the task moved into
// (holdBeforeRetro). A parent held for its children is read at its retro on either line
// (record.StandsAt), and gives up its slot even with a live binding (record.SlotRule.KeepsSlotAt).
// A hold for a fix or CI keeps the phase it is from as its standing (record.PlacedAt); whether it
// keeps a slot is the slot rule's decision at that phase, including any live approval binding.
// The hold ends once nothing holds the issue here any longer (StartHeldRetro).
func (e *Engine) retroHold(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, to phase.Phase) (endHold, error) {
	if to != w.afterSteps() {
		return endHold{}, nil
	}
	held, err := e.retroHeld(ctx, tx, issue, w, to)
	if err != nil {
		return endHold{}, err
	}
	if held.code != "" {
		return endHold{reason: record.HoldForChildren, held: held}, nil
	}
	if !w.Stored {
		// A run with no plan rows takes no fix: plan_tasks stands on a row of issue_plans at the
		// run's generation (20261117034837_issue_plans), which such a run has none of, so
		// record.Store.RunFixesCI reads false for it and the read is not made.
		return endHold{}, nil
	}
	fix, err := e.store.RunningFix(ctx, tx, issue.Key, issue.Generation, w.Task)
	if err != nil {
		return endHold{}, err
	}
	if fix != nil {
		return endHold{reason: record.HoldForFix, waits: []string{fix.Check, fix.Head}}, nil
	}
	fixesCI, err := e.store.RunFixesCI(ctx, tx, issue.Key, issue.Generation)
	if err != nil || !fixesCI {
		return endHold{}, err
	}
	_, waits, err := e.ciWaits(ctx, tx, issue.Key, w.ID)
	if err != nil || len(waits) == 0 {
		return endHold{}, err
	}
	return endHold{reason: record.HoldForCI, waits: waits}, nil
}

// ciWaits is the head of task, a task of the issue key (taskHead, over the task's own pull request,
// record.Store.PullRequestRowOfTask), and what of its CI there has not passed (record.CIWaits): each
// check of the head's set that a CI job may run and that has not passed there, in the set's order,
// or the one word that no set of checks is held at the head (record.HeadStates.Checks nil: Dispatch
// has published nothing there yet), as the testing move waits on a set not held (judgeStates). A
// check that no CI job runs waits for nothing here, whatever its state, and a set held empty waits
// for nothing. A task with no open pull request has no head, and nothing waits.
func (e *Engine) ciWaits(ctx context.Context, tx pgx.Tx, key string, task record.TaskID) (head string, waits []string, err error) {
	pr, err := e.store.PullRequestRowOfTask(ctx, tx, task)
	if err != nil {
		return "", nil, err
	}
	repo, head := taskHead(pr)
	if head == "" {
		return "", nil, nil
	}
	held, err := e.store.HeadStates(ctx, tx, key, e.cfg.RepositoryRenames.CanonicalKey(repo), head)
	if err != nil {
		return "", nil, err
	}
	if held.Checks == nil {
		return head, []string{"no check set held at " + head}, nil
	}
	return head, record.CIWaits(held), nil
}

// endHoldNotice is the retro-held notice of issue, on w, the walk of its run, held before its
// retro for its fix or its CI (reason, record.HoldForFix or record.HoldForCI) with detail
// (retroHold), at the head of pr's: what holds it and what ends the hold, and, for a hold for CI,
// what a failure there does (ciFailureClause) and the owner's acts before then (acts, ciActsOf).
// A parent held for its children is told by its own notice (retroHeldNotice, tellRetroHeld). Each
// check it names is quoted, as tellChecks quotes a check's name (strconv.Quote, quotedList).
func endHoldNotice(issue record.Issue, w Walk, pr *record.PullRequest, reason record.HoldReason, detail []string, acts ciActs) record.Notice {
	if reason == record.HoldForFix {
		check, head := "", ""
		if len(detail) == 2 {
			check, head = detail[0], detail[1]
		}
		return retroHeldFor(fmt.Sprintf("%s passed its last step, and Legion holds it before its retro while a fix of task %s runs (check %s at %s).",
			issue.Key, w.Task, strconv.Quote(check), head))
	}
	_, head := taskHead(pr)
	return retroHeldFor(fmt.Sprintf("%s passed its last step, and Legion holds it before its retro until each check a CI job runs passes at %s: %s. "+
		"Nothing is asked of you now: %s. ", issue.Key, head, quotedList(detail), ciFailureClause(w)) + acts.before())
}

// ciFailureClause is what a failure of a check that a CI job runs does to w's task held at its end
// for its CI, as its owner is told it: the retro-held notice's clause (endHoldNotice) and the
// CI_PENDING refusal's (ciPendingReason). A task held for its CI takes a fix (retroHold), so a task
// with no implementation step (noStepTakesTheWork) stops at a failure, its owner told once by the
// stop's notice; any other starts a fix, or its owner is told once.
func ciFailureClause(w Walk) string {
	if noStepTakesTheWork(w) {
		return fmt.Sprintf("task %s has no implementation step, so a failure stops it, and Legion tells you once (task-stopped)", w.Task)
	}
	return "a failure starts a fix where the task has one, else Legion tells you once (ci-failed)"
}

// retroHeldFor is the retro-held notice whose reason is reason, naming the retro and the role whose
// work the hold keeps (record.PlaceRole at the retro's place), as the held notice of any hold names
// the phase it is from (HeldNotice).
func retroHeldFor(reason string) record.Notice {
	return record.Notice{Kind: "retro-held", Role: record.PlaceRole(record.PlaceRetro, record.PlanStep{}), Phase: phase.Retro, Reason: reason}
}

// retroHeld is the first of the three holds on issue's acceptance that holds it (acceptanceHeld,
// in R8's order) where issue moves into the phase the pass of its task's last step moves it into
// (to, Walk.afterSteps: the retro, or merging on the line of the retro beside the merge) and its
// task's last step is not the owner's sign-off, and no hold for every other move. A parent is
// accepted only once checks across the issues under it prove each of its requirements
// (dispatch://INFRA-3320 R8): after the issues beneath it in its tree, the roots of any tree that
// rest on its approval, and its open Dispatch children. The owner's sign-off is refused while any
// of them holds it (acceptanceHolds), so a task whose last step is the sign-off passes into its
// retro, or its merge, with none of them holding it. A task whose last step is another has no such
// refusal before its retro: a task with no step acceptance:owner, and a task whose sign-off stands
// before another step (`implementer acceptance:owner reviewer`), where an issue may come to hold
// the parent after the sign-off. Such a parent is held before its retro instead (transition), from
// the phase it moved into for its children (record.HoldForChildren), until none of the three holds
// it (StartHeldRetro): on the line of the retro beside the merge it is held before its merge and
// its retro, from merging. The hold releases the parent's slot even with a live binding
// (record.SlotRule.KeepsSlotAt, which reads such a parent at its retro on either line), leaving
// that slot free for a child. An issue with no plan rows walks today's line
// (todaysWalk), whose last step is the owner's sign-off, so it is never held so.
func (e *Engine) retroHeld(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, to phase.Phase) (acceptanceHold, error) {
	steps := w.steps()
	if to != w.afterSteps() || len(steps) == 0 || steps[len(steps)-1] == phase.Accepting {
		return acceptanceHold{}, nil
	}
	return e.acceptanceHeld(ctx, tx, issue)
}

// retroHeldNotice tells the owner of parent that Legion holds it before its retro while held, the
// first of the three holds on its acceptance, holds it: the move that entered the hold, the pass of
// its task's last step or, where movedBack, a move back out of merging; what the hold holds the
// parent before, by from, the phase it is from (intake.HeldParentWaitsBefore: on the line of the
// retro beside the merge, from merging, its merge and its retro, which start together); each issue
// of that hold, in the words of the sign-off's refusal of it (acceptanceHold.holding); what that
// refusal tells the owner to do about them (holdTexts.retro); and what starts the retro
// (intake.HeldParentRetroStarts). A notice of the issues beneath it or of its open Dispatch
// children ends with the sentence on a write the daemon has not taken yet and that write's rules
// word for word (endChildWords), as the sign-off's refusal does (endChildrenFirst); a resting root
// is a tree of its own, which no status write of this architect ends. It names the retro and the
// implementer whose work the hold keeps, as the held notice of any hold names the phase it is from
// (HeldNotice).
func retroHeldNotice(parent string, held acceptanceHold, movedBack bool, from phase.Phase) record.Notice {
	texts := acceptanceHolds[held.code]
	entered := "%[1]s passed its last step"
	if movedBack {
		entered = "%[1]s moved back from merging"
	}
	reason := fmt.Sprintf(entered+", and Legion holds it before %[4]s while %[2]s. "+texts.retro+" %[3]s", parent, held.holding(), intake.HeldParentRetroStarts,
		intake.HeldParentWaitsBefore(from))
	if texts.childRules {
		reason += " " + endChildWords
	}
	return retroHeldFor(reason)
}

// tellRetroHeld tells the owner of parent, held before its retro on w, the walk of its run, what
// holds it (retroHeldNotice): once for each of the three holds on its acceptance and each run of
// the retro the hold stands in place of. The hold tells the first that holds the parent as it is
// entered (holdBeforeRetro, where entry is the trigger of the move that entered it), and each read
// of the holds after it (StartHeldRetro, at the settle of each fact and at an admission pass,
// where entry is "") tells the first that holds it then where no notice of the run has named that
// hold: so the owner hears of each hold as it comes first in R8's order, naming each issue that
// holds the parent then, and never again for a settle or a pass that finds the same hold. The run
// is the count of starts of the latest run of the place the hold stands in place of on the
// parent's task (record.Store.LatestRun, 0 where the place has none) in its generation, which the
// release raises: its retro's, or its merge's on the line of the retro beside the merge, whose
// retro starts once in a run and whose merger starts at each release. So a parent held again
// after a later pass of its last step is told again. The marks are written in the notice's own
// transaction.
//
// Each notice of a run names the move that entered its hold: the hold marks a run a move back out
// of merging entered (TriggerBackward), and a later read words its notice by that mark. A run with
// no such mark was entered by the pass of the task's last step, or by an earlier release, whose
// hold marked no move; a later read words the notice of such a run as that pass.
//
// The issues beneath the parent are told by a later read only in a run whose hold this release
// entered, which marks the run so: a hold an earlier release entered held the parent for the
// issues beneath it alone and told its owner of them then, so the first settle after the upgrade
// tells them nothing again, and tells only a hold of the other two that comes to hold the parent.
// A hold of the task's end for its fix or its CI marks the run as entered too (holdBeforeRetro),
// so a hold on the parent's acceptance that comes to hold it later in that run is told.
func (e *Engine) tellRetroHeld(ctx context.Context, tx pgx.Tx, parent record.Issue, w Walk, held acceptanceHold, entry TriggerKind) error {
	run, err := e.enterRetroHeld(ctx, tx, parent, w, entry)
	if err != nil {
		return err
	}
	movedBack := entry == TriggerBackward
	if entry == "" && held.code == signOffChildInWorkflow {
		if ours, err := e.store.Processed(ctx, tx, "retro-held-entered", run); err != nil || !ours {
			return err
		}
	}
	fresh, err := e.store.MarkProcessed(ctx, tx, "retro-held-told", run+":"+held.code)
	if err != nil || !fresh {
		return err
	}
	if entry == "" {
		if movedBack, err = e.store.Processed(ctx, tx, "retro-held-moved-back", run); err != nil {
			return err
		}
	}
	return e.notice(ctx, tx, parent.Key, retroHeldNotice(parent.Key, held, movedBack, w.placePhase()))
}

// enterRetroHeld is the run of the post-step act that issue's hold before its retro on w, the walk
// of its run, stands in place of (tellRetroHeld): its key, its generation, its task and the count
// of starts of the latest run of that act's place (record.Store.LatestRun, 0 where the place has
// none), the retro's or, on the line of the retro beside the merge, the merge's. Where entry is the
// trigger of the move that entered the hold (holdBeforeRetro), it marks the run entered by this
// release, and moved back out of merging where entry is TriggerBackward; a later read of the holds
// (entry "") marks nothing.
func (e *Engine) enterRetroHeld(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, entry TriggerKind) (string, error) {
	place, _ := w.PlaceOf(w.afterSteps())
	latest, _, err := e.store.LatestRun(ctx, tx, issue.Key, place.StepPlace(w.Task))
	if err != nil {
		return "", err
	}
	run := fmt.Sprintf("%s:%d:%s:%d", issue.Key, issue.Generation, w.Task, latest.Ref.Starts())
	if entry == "" {
		return run, nil
	}
	if _, err := e.store.MarkProcessed(ctx, tx, "retro-held-entered", run); err != nil {
		return "", err
	}
	if entry == TriggerBackward {
		if _, err := e.store.MarkProcessed(ctx, tx, "retro-held-moved-back", run); err != nil {
			return "", err
		}
	}
	return run, nil
}

// heldParentWait is why parent, held before its retro (record.HoldForChildren), still waits,
// decided once (heldParentWaitOf) for both answers that say it: the refusal of a release of the
// hold (planHoldRefusal) and the reason posted beside the status a todo on a held root is set back
// to (releaseHeldRoot). from is the phase its held task's hold is from (TaskScope.placedAt), which
// both answers name. held is the first of the three holds on its acceptance that holds it
// (acceptanceHeld). With none holding it its tree alone holds it, since the settle of every fact
// and every admission pass release such a parent in a tree that runs (releaseHeldParents, admit's
// childrenWaits): the tree lingers after its root left the workflow, where lingers says so, and
// otherwise its root waits in the line for the promotion that opens it, a hand-over among them
// (record.TreeRuns, record.QueuedRoot).
type heldParentWait struct {
	parent  record.Issue
	from    phase.Phase
	held    acceptanceHold
	lingers bool
}

// heldParentWaitOf decides why parent, whose task is held before its retro from the phase from,
// still waits.
func (e *Engine) heldParentWaitOf(ctx context.Context, tx pgx.Tx, parent record.Issue, from phase.Phase) (heldParentWait, error) {
	held, err := e.acceptanceHeld(ctx, tx, parent)
	if err != nil || held.code != "" {
		return heldParentWait{parent: parent, from: from, held: held}, err
	}
	lingers, err := record.TreeLingers(ctx, e.store, tx, parent.Tree)
	return heldParentWait{parent: parent, from: from, lingers: lingers}, err
}

// refusal is the answer to a release of the hold, which would start the retro's role early: the
// hold that holds the parent, naming each of its issues (intake.RetryOfHeldParent), or why the
// tree runs nothing yet (intake.RetryOfHeldParentUntilTreeRuns).
func (w heldParentWait) refusal() *intake.Refusal {
	if w.held.code != "" {
		return intake.RetryOfHeldParent(w.parent.Key, w.from, w.held.holding())
	}
	return intake.RetryOfHeldParentUntilTreeRuns(w.parent.Key, w.from, w.parent.Tree, w.lingers)
}

// reason is the reason posted beside the status a todo on the held root is set back to, which the
// person who set the todo reads: the hold that holds the root, naming each of its issues
// (intake.HeldParentWaitsForChildren), or why its tree runs nothing yet
// (intake.HeldParentWaitsForTree). It carries none of the architect's rules for ending a child,
// which only the architect's retro-held notice gives (retroHeldNotice).
func (w heldParentWait) reason() string {
	if w.held.code != "" {
		return intake.HeldParentWaitsForChildren(w.parent.Key, w.from, w.held.holding())
	}
	return intake.HeldParentWaitsForTree(w.parent.Key, w.from, w.parent.Tree, w.lingers)
}

// releaseHeldParents is where a parent held before its retro (record.HoldForChildren) is released
// at the settle of every fact and of every other transaction the daemon settles (SettleFact,
// intake.OpenSettlers): each such parent of each tree in which the fact wrote an issue
// (record.IssuesWritten), or which holds an ancestor a root stopped resting on in the fact
// (restEnded), has its retro started where none of the three holds on its acceptance holds it and
// its tree runs, and is told a hold no notice of its run has named where one does
// (StartHeldRetro). Every change of what stands beneath a parent is the write of an issue of the
// parent's tree: an issue beneath it that leaves the workflow (leave), a re-parent in Dispatch
// that moves one out from under it (admit's recordObservation), the parent itself handed over as a
// root of its own with its hold and its plan once its old root's linger closes (admit's readmit),
// and the promotion or the reopen of a root, which makes a tree that ran nothing run again. A root
// that rests on the parent's approval stops resting on it when it leaves the workflow or when its
// step's wait on the parent's approval request ends, each of which names the parent (restEnded).
// The end of a hold over a Dispatch child, a child never released among them, changes the daemon's
// mirror of Dispatch alone, which the admission pass reads for every held parent of its project
// (admit's childrenWaits, StartHeldRetro). So nothing leaves a parent held with nothing holding it
// in a tree that runs past the next settle or pass: such a parent stands in a tree that runs
// nothing, whose root lingers or waits in the line, and the hold's refusal of a retry names that
// wait (planHoldRefusal) where it names no issue that holds it. Each tree is read once, and a fact
// that wrote no issue and ended no rest reads nothing.
func (e *Engine) releaseHeldParents(ctx context.Context, tx pgx.Tx, written []string) error {
	var trees []string
	for _, key := range written {
		issue, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if issue != nil && !slices.Contains(trees, issue.Tree) {
			trees = append(trees, issue.Tree)
		}
	}
	for _, tree := range trees {
		members, err := e.store.TreeIssues(ctx, tx, tree)
		if err != nil {
			return err
		}
		for _, member := range members {
			if _, err := e.StartHeldRetro(ctx, tx, member); err != nil {
				return err
			}
		}
	}
	return nil
}

// releaseRetroHold reads again the end of the issue key where it is held before its retro
// (StartHeldRetro), at the tail of every fact that names it (fixRule): a fact that holds a state
// of its checks or ends its fix can end what holds it, and no such fact need write the issue,
// which the settle reads. A push or a synchronize names no issue, but applyAndFix reaches each
// issue their handler wrote, so the rule reads those task ends too.
func (e *Engine) releaseRetroHold(ctx context.Context, tx pgx.Tx, key string) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	_, err = e.StartHeldRetro(ctx, tx, *issue)
	return err
}

// StartHeldRetro is the one release of an issue held before its retro (retroHold), and answers
// whether it started the retro: for its children (record.HoldForChildren), where none of the three
// holds on its acceptance holds it (acceptanceHeld), at the settle of a fact that wrote an issue of
// its tree (releaseHeldParents) and at an admission pass; and for its fix or its CI at its task's
// end (atTaskEndOf), at the tail of a fact that names it (releaseRetroHold) as well. Every other
// issue it leaves as it stands. A tree that runs nothing (record.TreeRunning), one whose root
// lingers or waits in the line for its tree to open, starts no retro, as it runs no transition: the
// promotion or the reopen that runs it again writes its root, and that settle starts the retro.
// Where retroHold still answers a hold, the issue stays held, for the reason it answers now, and
// its owner is told a hold no notice has named yet (rehold): the last issue beneath a parent can
// leave while its CI runs, a fix can end at a head whose CI has not passed, and a parent's
// acceptance can come to be held by another of its three holds. The admission pass reads, with
// nobody acting, a held parent of its project whose holds its own facts show changed or gone
// (admit's childrenWaits), because the end of a hold over a Dispatch child, a child closed, moved
// to icebox or moved out from under the parent, never released or not, and the start of one,
// change the daemon's mirror of Dispatch alone, which no settle of the engine reads.
//
// The hold is cleared and the issue stands where its task already stands, the phase the hold is
// from: its retro ({retro 0}, moveTask at the hold), or, on the line of the retro beside the merge,
// its merge ({merge 0}). That phase's Dispatch status is queued through Engine.status, since the
// hold wrote none and the record still holds the status of the last step (PhaseStatus(held) is
// empty). The phase's worker is started with the task the pass of the last step would have started
// it with (transition): the reports of the task's final step or final join, each kept on its own
// step row (retroReport for the last of them), and the task's selected pull request. Its start
// raises its entry and start count rather than restarting an act that never ran. Beside the merge,
// the release starts the merger or takes its already merged pull request, and gives the
// implementation worker the retro as a task of no phase (startMove). The act, which the log line
// names, is children_done for a parent's hold and ci_passed for a task's end: no row of the table
// moves a held issue. Every held task is read on its own scope.
func (e *Engine) StartHeldRetro(ctx context.Context, tx pgx.Tx, parent record.Issue) (bool, error) {
	if !record.InWorkflow(parent) {
		return false, nil
	}
	// Each hold is read on the copy of the issue for the task held for it (scopeStanding),
	// whatever the plan's count of tasks: the task whose line runs a retro, or a running task at
	// its retro whose issue the release before held for its children. Fix and CI end holds are
	// selected beside the parent's hold, each on its own task.
	scopes, err := e.scopes(ctx, tx, parent)
	if err != nil {
		return false, err
	}
	started := false
	for _, s := range scopes {
		if !s.heldFor(record.HoldForChildren) && !atTaskEndOf(s.standing()) {
			continue
		}
		took, err := e.startHeldTaskRetro(ctx, tx, s)
		if err != nil {
			return false, err
		}
		started = started || took
	}
	return started, nil
}

func (e *Engine) startHeldTaskRetro(ctx context.Context, tx pgx.Tx, s TaskScope) (bool, error) {
	held, w := s.issue, s.walk
	// What holds the task, read on its own standing before the release clears it, which the log
	// line names: the issue's own hold can be another task's, or none, while another task runs.
	fromChildren, heldAs := s.heldFor(record.HoldForChildren), s.hold()
	// A parent whose plan rows a way back dropped is held by no plan (planHold): it is a plain
	// hold, which a retry releases, and nothing starts a retro its task cannot stand at. A task's
	// end is held for its CI or its fix only in a run that takes a fix, which has plan rows
	// (retroHold), so its place is checked below.
	if !w.Stored {
		return false, nil
	}
	root, err := e.store.Issue(ctx, tx, held.Tree)
	if err != nil || root == nil {
		return false, err
	}
	if running, err := record.TreeRunning(ctx, e.store, tx, *root, e.cfg.Steps); err != nil || !running {
		return false, err
	}
	into := w.afterSteps()
	if place, _ := w.PlaceOf(into); len(w.steps()) == 0 || w.Place != place {
		return false, fmt.Errorf("start the held retro of %s: task %s stands at %+v of the line %v, not at its %s", held.Key, w.Task, w.Place, w.Line, into)
	}
	hold, err := e.retroHold(ctx, tx, held, w, into)
	if err != nil {
		return false, err
	}
	if hold.reason != "" {
		return false, e.rehold(ctx, tx, s, hold)
	}
	// Nothing holds the task any longer, and no step of it runs again: the branches beside its
	// fixes go (queueTaskEnd).
	if err := e.queueTaskEnd(ctx, tx, held, w); err != nil {
		return false, err
	}
	// The report of the task's last step (retroReport): the step the owner's acceptance accepted
	// where that is the task's last step, else the last step's row at its own place.
	last, err := e.retroReport(ctx, tx, s)
	if err != nil {
		return false, err
	}
	// Keep the final join's step rows in place order; a serial final step has no reports slice.
	steps := w.steps()
	var reports []record.PhaseRow
	first := plan.JoinStart(len(steps), func(at int) bool { return w.Steps[at-1].Together })
	if first < len(steps) {
		rows, err := e.store.Phases(ctx, tx, held.Key)
		if err != nil {
			return false, err
		}
		reports = make([]record.PhaseRow, len(steps)-first+1)
		for place := first; place < len(steps); place++ {
			reports[place-first], _ = record.StepRowOf(rows, claim.Role(w.Steps[place-1].Role), w.Task, place)
		}
		reports[len(reports)-1] = last
	}
	// A new start selects the task's current branch-own pull request once.
	pull, err := e.startPull(ctx, tx, s, taskPull{})
	if err != nil {
		return false, err
	}
	pr := pull.row
	status := PhaseStatus(into)
	if err := e.status(ctx, tx, held, status, ""); err != nil {
		return false, err
	}
	// The task held with its issue where it stands runs again there (releaseTask, the scope's
	// release of its own task), as the issue does: the release moves no task (moveTask). A hold for
	// children read the issue's running steps at its retro (record.RunningOf), each marked held
	// with its task (record.RunningStep.Held), so the scope in hand reads them again with the hold
	// gone, as a fresh read of the issue does (runningAt, at the task's standing): at its retro, or,
	// where the release puts back merging, the steps of that phase.
	if err := e.releaseTask(ctx, tx, &s); err != nil {
		return false, err
	}
	s.issue.Status = status
	if err := e.readRunning(ctx, tx, &s); err != nil {
		return false, err
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return false, err
	}
	if binding := s.issue.LiveSlotBinding(); binding != nil && binding.Task == w.Task && e.cfg.SlotRule.KeepsSlotAt(s.issue, into) {
		if err := e.oweSlot(ctx, tx, &s.issue, *binding); err != nil {
			return false, err
		}
	}

	// The release takes the issue out of held into a phase, which is a movement (the rule in
	// dispatchIssue).
	if err := e.store.MarkIssueMoved(ctx, tx, held.Key, e.now()); err != nil {
		return false, err
	}
	act := "ci_passed"
	if fromChildren {
		act = "children_done"
	}
	var reason record.HoldReason
	if heldAs != nil {
		reason = heldAs.Reason
	}
	e.logOnCommit(ctx, "workflow: nothing holds a task before its post-step work any longer", "issue", held.Key, "tree", held.Tree,
		"task", w.Task, "act", act, "hold", reason, "from", phase.Held, "to", into, "status", status)
	// The rest is the part of a move the release shares with the pass of the last step (startMove,
	// as transition calls it), whose end of the waits on an accepted issue ends every wait of a step
	// of another root on the issue as an ancestor: the issue now stands in its retro or its merge,
	// with no hold, so it is accepted (record.Accepted) as the pass of its last step makes it.
	// The role it starts, and whose handoff it clears, is read as transition reads it, on the
	// task's walk (Walk.endingRole): the implementer of the retro, or the merger of the merge. It
	// differs in two ways, each for its own reason. The release sends no notice of its move: the
	// notice of the hold told the owner what its release starts (retroHeldNotice,
	// intake.HeldParentRetroStarts, endHoldNotice), and the log line above names the release. And a
	// release into the retro, on the line of a run whose row holds retro_beside_merge false, asks
	// nothing of the merge forward, as the hold before it asked nothing (holdBeforeRetro): the retro
	// is where the merge comes next (classify.MergeComesNext), an ask made in implementing stays on
	// the record for the move into merging, which asks the merger, and the merge policy of the retro
	// (mergeForwardOnEntry) writes, so the release does not apply it: it withdraws an implementer's
	// ask the retro does not owe, holds a worker an open ask holds there, and tells a confirmed
	// conflict. The start carries each report of the final step or join and the selected pull request.
	if err := e.startMove(ctx, tx, s, pr, moveStart{into: into, role: w.endingRole(into), pull: pull,
		start:             record.WaitedStart{StartReport: moveReport(s.issue, last, reports, priorReportsOf(s.walk)), StepWaitFrom: phase.Held},
		skipsMergeForward: !w.RetroBesideMerge}); err != nil {
		return false, err
	}
	return true, nil
}

// rehold keeps s's task, standing before its retro, held for what holds it now (hold, retroHold),
// read on the task's own standing (TaskScope.hold). A parent still held for its children is told a
// hold on its acceptance no notice of its run has named yet (tellRetroHeld). Any other hold of the
// reason the task stands held for already changes nothing. A hold of another reason is written on
// the task in its place (holdTask), from the same post-step phase still, the issue written where
// its tasks then put it (putScope), and its owner is told what holds the task now: by the notice of
// the hold on its acceptance (tellRetroHeld) for its children, and by its retro-held notice
// (endHoldNotice) for its fix or its CI. So the last issue beneath a parent can leave while its CI
// has not passed, and a fix can end at a head where it has not. The task keeps its post-step
// place, so the same release later starts either the retro or the merge and retro.
func (e *Engine) rehold(ctx context.Context, tx pgx.Tx, s TaskScope, hold endHold) error {
	held, w := s.issue, s.walk
	if current := s.hold(); current != nil && current.Reason == hold.reason {
		if hold.reason == record.HoldForChildren {
			return e.tellRetroHeld(ctx, tx, held, w, hold.held, "")
		}
		return nil
	}
	if err := e.holdTask(ctx, tx, &s, hold.reason); err != nil {
		return err
	}
	if _, err := e.putScope(ctx, tx, &s); err != nil {
		return err
	}
	if hold.reason == record.HoldForChildren {
		return e.tellRetroHeld(ctx, tx, s.issue, w, hold.held, "")
	}
	pr, err := e.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return err
	}
	acts, err := e.ciActsOf(ctx, tx, s.issue, w)
	if err != nil {
		return err
	}
	return e.notice(ctx, tx, held.Key, endHoldNotice(s.issue, w, pr, hold.reason, hold.waits, acts))
}

// retroReport is the one answer of the report s's retro is told, on its walk: where its task's
// last step is the owner's acceptance (a stored walk ending in acceptance:owner), the report of
// the step the sign-off accepted (acceptedReport), which the sign-off's own move hands its
// transition; else the phases row of the last step's role at that step's own place. The task
// stands at its retro, the implementer's place 0, on the older line, so the engine's row of the
// implementer where the task stands is the retro's own, which no start has raised yet, and a last
// step of the implementer's would give the retro no report. The role is the one the stored step
// names (acceptedRoleOn reads a step's role so too): a step of a role the deployment or the plan
// defines runs as step, whose phase names no role of its own, and its report names its role.
// The move into the retro and the release of a hold before it read it alike, so the two cannot
// tell the retro two reports.
func (e *Engine) retroReport(ctx context.Context, tx pgx.Tx, s TaskScope) (record.PhaseRow, error) {
	w := s.walk
	if len(w.Steps) == 0 {
		return record.PhaseRow{}, fmt.Errorf("the retro's report of %s: task %s has no step", s.issue.Key, w.Task)
	}
	last := w.Steps[len(w.Steps)-1]
	if last.Role == "acceptance" {
		return e.acceptedReport(ctx, tx, s.issue, s.walk)
	}
	rows, err := e.store.Phases(ctx, tx, s.issue.Key)
	if err != nil {
		return record.PhaseRow{}, err
	}
	row, _ := record.StepRowOf(rows, claim.Role(last.Role), w.Task, len(w.Steps))
	return row, nil
}
