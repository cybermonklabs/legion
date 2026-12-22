package workflow

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// rerunWaits keeps the agent wait on the stale step, not on the merge that the task stands at, while
// the task runs there or is held there: a hold keeps the rerun's held start as it keeps a step's
// (invalidAgentWait), and agentWaitReady starts it only once the task runs again.
func rerunWaits(t Task, place int64) bool {
	step, _ := stepAt(t, t.At)
	return (t.State == TaskRunning || t.State == TaskHeld) && t.Wait == "" && step.Phase == Merging && len(t.Reruns) > 0 && t.Reruns[0] == place
}

func mergePlace(t Task) int64 {
	return int64(slices.IndexFunc(t.Line, func(step LineStep) bool { return step.Phase == Merging })) + 1
}

func hasReviewBeforeMerge(t Task) bool {
	merge := mergePlace(t)
	return merge > 1 && slices.ContainsFunc(t.Line[:merge-1], reviewStep)
}

func typedStaleStep(step LineStep, testing bool) bool {
	return !step.Owner && step.Phase != Accepting &&
		(step.Phase == Reviewing || step.Type == TypeReview || testing && (step.Phase == Testing || step.Type == TypeTesting))
}

func lastAcceptance(t Task, place int64, step LineStep) bool {
	return step.Phase == Accepting && !isStepPlace(t, place+1)
}

func acceptanceRerun(t Task) int64 {
	if standing(t) != Merging || len(t.Reruns) == 0 {
		return 0
	}
	place := t.Reruns[0]
	if step, ok := stepAt(t, place); ok && lastAcceptance(t, place, step) {
		return place
	}
	return 0
}

const ToldStaleAcceptance = "stale-acceptance"

func (st *stepping) tellStaleAcceptance(t Task, place int64) {
	head := t.PullHead
	if pr := st.s.PullRequest; taskOwnsApproval(t, pr) && pr.Head != "" {
		head = pr.Head
	}
	mark := Told{Kind: ToldStaleAcceptance, Key: fmt.Sprintf("%s:%d:%s:%d:%s", st.s.Issue, st.s.Generation, t.ID, place, head)}
	if slices.Contains(st.s.Told, mark) {
		return
	}
	st.s.Told = putTold(st.s.Told, mark)
	st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeReviewStuck, Task: t.ID, Place: place,
		Why: fmt.Sprintf("New work at head %s made task %s's acceptance stale. Read the new work and call sign_off again before the merger proceeds.", head, t.ID)}})
}

func (st *stepping) clearStaleAcceptance(t Task, newHead string) {
	for p, merge := int64(1), mergePlace(t); p < merge; p++ {
		step := t.Line[p-1]
		if !lastAcceptance(t, p, step) {
			continue
		}
		if row, ok := rowOf(st.s.Rows, t.ID, p, step.Role); ok && row.Completed != 0 &&
			(row.Commit == "" || newHead != "" && row.Commit != newHead) {
			row.Completed, row.Commit = 0, ""
			st.s.Rows = putRow(st.s.Rows, row)
		}
	}
}

func (st *stepping) settleAcceptanceReruns() {
	if st.s.Lingers || signOffHeld(st.s) {
		return
	}
	for ti, t := range st.s.Tasks {
		p := acceptanceRerun(t)
		if p == 0 {
			continue
		}
		step := t.Line[p-1]
		row := rowAt(st.s.Rows, t.ID, p, step.Role)
		if row.Completed == 0 {
			continue
		}
		view := t
		view.At = p
		_, worked := endingOf(st.s, view, Accepting, row, Run{})
		if st.s.Attests && worked.Commit != "" {
			if !implements(t) {
				t.PassedHeadOnMain = t.PassedHeadOnMain && t.PassedHead == worked.Commit
				t.PassedHead = worked.Commit
			}
			t.JoinedHead = worked.Commit
			st.s.Tasks = putTask(st.s.Tasks, ti, t)
		}
		st.rerunPassed(ti, p, worked)
	}
}

func stalePlaces(s State, t Task, testing bool) []int64 {
	merge := mergePlace(t)
	var places []int64
	for p := int64(1); p < merge; p++ {
		step := t.Line[p-1]
		if testing && lastAcceptance(t, p, step) {
			if row := rowAt(s.Rows, t.ID, p, step.Role); row.Completed == 0 || row.Commit == "" {
				places = append(places, p)
			}
			continue
		}
		if !s.Attests {
			if typedStaleStep(step, testing) {
				places = append(places, p)
			}
			continue
		}
		if isStepPlace(t, p) && (reviewStep(step) ||
			testing && !step.Owner && step.Phase != Accepting && len(attestedInputs(s, t, p)) > 0) {
			places = append(places, p)
		}
	}
	return places
}

// joinReruns is t's reruns joined with stale, each place once, in line order.
func joinReruns(t Task, stale []int64) []int64 {
	var places []int64
	for i := range t.Line {
		if p := int64(i + 1); slices.Contains(t.Reruns, p) || slices.Contains(stale, p) {
			places = append(places, p)
		}
	}
	return places
}

// The held start belongs to the stale step's place, not the merge.
func (st *stepping) holdRerun(view Task, step LineStep, claim, reason string) {
	if row, entered := enteredRow(st.s, view, step); entered {
		st.s.Rows = putRow(st.s.Rows, row)
	}
	st.mootOwed(func(o Owed) bool { return o.Task == view.ID && o.Place == view.At && o.Role == step.Role }, core.EntrySuperseded)
	st.waitAgent(view, step, Owe{Claim: claim, Reason: reason}, st.at)
}

// rerunStart uses the same agent wait and entry checks as a new step.
func (st *stepping) rerunStart(view Task, step LineStep, claim, reason string) {
	if agentBusy(st.s, view, step, claim) {
		st.holdRerun(view, step, claim, reason)
		return
	}
	st.enterReady(view, step, claim, false, Handoff{}, reason, Notice{}, false, FailedInput{}, false)
}

// Only the rerun's start uses the stale step's place. The task stays at the merge
// and no longer reserves the agent of the previous rerun. The start is told why the reruns are
// owed as the task holds it (Task.RerunWhy), never the reason of whichever pull request the state
// loaded, which can be another task's or a replacement's that never reset.
func (st *stepping) oweRerun(ti int) {
	t := st.s.Tasks[ti]
	if len(t.Reruns) == 0 || st.s.Lingers && st.s.MergeCannotLand {
		return
	}
	place := t.Reruns[0]
	step, ok := stepAt(t, place)
	if !ok || standing(t) != Merging {
		return
	}
	if acceptanceRerun(t) != 0 {
		st.tellStaleAcceptance(t, place)
		return
	}
	st.forgetRunningAgent(t.ID)
	tasks := slices.Clone(st.s.Tasks)
	view := t
	view.At = place
	st.rerunStart(view, step, claimOf(st.s, t, place), rerunWords(t, t.RerunWhy))
	st.s.Tasks = tasks
}

const (
	approvalRerunUnavailable = "no reviewer step can run again before this merge"
	missingPriorApproval     = "no recorded approval names the prior head"
)

// An approval can be missing without ever having been reset, so the reason is optional.
func holdWhy(pr PullRequest, t Task) string {
	for _, place := range t.Reruns {
		if step, ok := stepAt(t, place); ok && lastAcceptance(t, place, step) {
			return "the owner must sign off again after the other stale steps report"
		}
	}
	switch {
	case (hasReviewBeforeMerge(t) || pr.ResetWhy == approvalRerunUnavailable) && !pr.Approval.Yes:
		if pr.ResetWhy == approvalRerunUnavailable {
			return pr.ResetWhy
		}
		why := ""
		if pr.ResetWhy != "" {
			why = " (" + pr.ResetWhy + ")"
		}
		return "its approval reads no" + why + "; a review that approves the head sets it to yes"
	case len(t.Reruns) > 0:
		return "a step whose pass went stale runs again"
	}
	return fmt.Sprintf("the approval reads yes at head %s", pr.Head)
}

// A replacement cannot use the merge's approval until resetForReplacement binds it.
func taskOwnsApproval(t Task, pr PullRequest) bool {
	step, _ := stepAt(t, t.At)
	return pr.Task == t.ID && (step.Phase != Merging || t.MergePull == 0 ||
		pr.Number == t.MergePull && pr.Repo == t.PullRepo)
}

func reviewFailureAllowsMerge(s State, t Task, pr PullRequest) bool {
	if !taskOwnsApproval(t, pr) || pr.Head == "" || codeOnItsWay(pr) {
		return false
	}
	return slices.ContainsFunc(s.Rows, func(row Row) bool {
		if row.Task != t.ID || row.Commit != pr.Head && !(t.PullHead == pr.Head && carriedTo(t, row.Commit)) ||
			!reviewFailureOnMain(s, t, row) {
			return false
		}
		entry, ok := entryRun(s.Runs, t.ID, row.Place, row.Role)
		return ok && entry.Entry == row.Decision.Entry
	})
}

func (st *stepping) tellMerger(ti int) {
	st.checkMergerApproval(ti)
	st.tellMergerApproval(ti)
}

func (st *stepping) checkMergerApproval(ti int) bool {
	t, pr := st.s.Tasks[ti], st.s.PullRequest
	if standing(t) != Merging || pr.State != PullRequestOpen || !st.discardUnbackedApproval(t) {
		return false
	}
	st.carryLegacyApproval(ti, pr.Head, true)
	return true
}

func (st *stepping) tellMergerApproval(ti int) {
	t := st.s.Tasks[ti]
	pr := st.s.PullRequest
	if standing(t) != Merging || pr.State != PullRequestOpen || !taskOwnsApproval(t, pr) {
		return
	}
	reviewFailedOnMain := reviewFailureAllowsMerge(st.s, t, pr)
	needsReview := (hasReviewBeforeMerge(t) || pr.ResetWhy == approvalRerunUnavailable) && !reviewFailedOnMain
	// A pre-upgrade task already at this head has no saved approval. A fact
	// that leaves no rerun owed must not give its merger a hold it cannot lift.
	// A replacement pull request at the merge is no such case: its reset
	// (resetForReplacement) records why before any merger is told.
	if needsReview && !pr.Approval.Yes && pr.ResetWhy == "" && len(t.Reruns) == 0 {
		return
	}
	merges := len(t.Reruns) == 0 && (!needsReview || pr.Approval.Yes)
	status := "hold"
	if merges {
		status = "merge"
	}
	told := status + "@" + pr.Head
	if pr.MergerTold == told {
		return
	}
	st.s.PullRequest.MergerTold = told
	merger := claimOf(st.s, t, t.At)
	reviewStuck := needsReview && !pr.Approval.Yes && pr.ResetWhy == approvalRerunUnavailable
	if merger == "" && !reviewStuck {
		return
	}
	var words string
	if merges {
		if needsReview {
			words = mergeMayWords(pr, pr.Head)
		} else {
			words = fmt.Sprintf("No stale step remains for pull request %s: merge head %s only.", prName(pr.Repo, pr.Number), pr.Head)
		}
	} else {
		words = mergeHoldWords(pr, holdWhy(pr, t))
	}
	if reviewStuck {
		st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeReviewStuck, Task: t.ID,
			Place: t.At, Why: words}})
	}
	if merger != "" {
		st.emit(Effect{Kind: EffectRoleMessage, Message: Message{To: merger, Role: Merger, Body: words}})
	}
}

func (st *stepping) prepareMergeReruns(ti int, t Task) Task {
	pr := st.s.PullRequest
	if t.State != TaskRunning || standing(t) != Merging || len(t.Reruns) != 0 ||
		!taskOwnsApproval(t, pr) || pr.Approval.Yes || reviewFailureAllowsMerge(st.s, t, pr) {
		return t
	}
	switch pr.ResetWhy {
	case "", approvalRerunUnavailable:
		return t
	case missingPriorApproval:
		if pr.State != PullRequestOpen && pr.State != PullRequestMerged {
			return t
		}
		place, eligible := legacyReviewPlace(t, mergePlace(t))
		if place == 0 {
			return t
		}
		if !eligible {
			st.markApprovalRerunUnavailable()
			return t
		}
		t.Reruns = []int64{place}
	default:
		if !hasReviewBeforeMerge(t) || pr.State != PullRequestOpen {
			return t
		}
		t.Reruns = stalePlaces(st.s, t, true)
		st.clearStaleAcceptance(t, "")
	}
	if len(t.Reruns) != 0 {
		t.RerunWhy = pr.ResetWhy
		st.s.Tasks = putTask(st.s.Tasks, ti, t)
	}
	return t
}

// Owe stale steps after entering the merge, but choose them before taking an already-made merge.
// Missing prior approval calls for a new reviewer only; a recorded reset can also stale tests.
func (st *stepping) afterEntry(t Task, step LineStep) {
	if step.Phase != Merging {
		return
	}
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	hasReruns := len(t.Reruns) > 0
	if hasReruns {
		st.oweRerun(ti)
	}
	if st.checkMergerApproval(ti) || hasReruns || st.s.PullRequest.ResetWhy == approvalRerunUnavailable ||
		reviewFailureAllowsMerge(st.s, t, st.s.PullRequest) {
		st.tellMergerApproval(ti)
	}
}

// Returning from the merge runs the steps again in line, so their in-place starts no longer apply.
func (st *stepping) clearReruns(ti int) {
	st.s.Tasks = putTask(st.s.Tasks, ti, withoutReruns(st.s.Tasks[ti]))
}

// withoutReruns is t holding no reruns, and so no reason for them (Task.RerunWhy).
func withoutReruns(t Task) Task {
	t.Reruns, t.RerunWhy = nil, ""
	return t
}

func (st *stepping) rerunPassed(ti int, place int64, worked StepRecord) {
	t := st.s.Tasks[ti]
	if len(t.Reruns) == 0 || t.Reruns[0] != place {
		return
	}
	t.Reruns = slices.Clone(t.Reruns[1:])
	if len(t.Reruns) == 0 {
		t = withoutReruns(t)
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.forgetRunningAgent(t.ID)
	if worked.Result == "" {
		worked.Result = ResultPassed
	}
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
	if step, ok := stepAt(t, t.At); ok && takesMergeNow(st.s, t) {
		st.takeMerge(t, step, claimOf(st.s, t, t.At), Notice{})
		return
	}
	st.oweRerun(ti)
	st.tellMerger(ti)
}

// ownEvent carries the head change the engine classified as new work or a merge of main.
type ownEvent struct {
	old, new PullRequest
	work     bool
}

// resetBy gives the reason to reset an approval and whether testing passes also go stale.
// Changing the base alone resets nothing. Returning to the exact approved head does not
// require a forward merge from the current head.
func resetBy(e ownEvent) (why string, testing bool, ok bool) {
	if e.work && e.new.Head != e.old.Head &&
		!(e.old.Approval.Yes && e.old.Approval.Head != "" && e.new.Head == e.old.Approval.Head) {
		return "the head changed without a forward merge of main", true, true
	}
	return "", false, false
}

// rerunAgain binds the task at ti to its own pull request at its merge where it is bound to none
// (bindMergePull), joins stale to its reruns, owed for why (bindReruns), and tells the merger.
func (st *stepping) rerunAgain(ti int, why string, stale []int64, newCommit bool) {
	st.bindMergePull(ti)
	st.bindReruns(ti, why, stale, newCommit)
	st.tellMerger(ti)
}

// bindReruns joins stale to the reruns of the task at ti, in line order, owed for why
// (Task.RerunWhy). Keep a delivered start only if it can report on the head that still stands. Read
// whether it was delivered before withdrawing any owed or held start; otherwise the earlier run could
// be mistaken for the replacement.
func (st *stepping) bindReruns(ti int, why string, stale []int64, restart bool) {
	before := st.s.Tasks[ti]
	joined := joinReruns(before, stale)
	delivered := len(joined) > 0 && slices.Contains(before.Reruns, joined[0]) && rerunDelivered(st.s, before, joined[0])
	st.supersedeReruns(before)
	t := withoutReruns(before)
	if len(joined) > 0 {
		t.Reruns, t.RerunWhy = joined, why
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	if restart || !delivered {
		st.oweRerun(ti)
	}
}

// bindMergePull binds the task at ti, standing at its merge and bound to no pull request, to its own
// open one (Task.MergePull): the pull request whose approval its merge reads from then on.
func (st *stepping) bindMergePull(ti int) {
	t := st.s.Tasks[ti]
	if t.MergePull != 0 || t.PullNumber == 0 || t.PullState != PullRequestOpen || standing(t) != Merging {
		return
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, boundToOwn(t))
}

// boundToOwn is t with its merge bound to its own pull request, whose head the bound row's is then.
func boundToOwn(t Task) Task {
	t.MergePull, t.MergePullHead = t.PullNumber, t.PullHead
	return t
}

// ReplacedAtMerge says whether t stands at its merge bound to a pull request (Task.MergePull) while
// its own pull request (Task.PullNumber) is another one that stands open or merged to main: a
// replacement opened on the task's branch, which no binding chose. The record gives the task the
// bound pull request as its own while that one stands open or merged as the issue's own (record's
// mergeStandsOn), so another one is its own only once the bound one closed unmerged, merged into
// another issue's branch or its row is gone, and the core alone decides to bind the merge to it
// (resetForReplacement). A task bound to none, as one that stood at its merge before the upgrade, has
// no replacement. The loader reads it to load the replacement's row for a settle (workflowcore's
// settleSubject); every other read of the task at its merge loads it already (workflowcore's
// pullRequestRow, record's boundMergeRun).
func ReplacedAtMerge(t Task) bool {
	return standing(t) == Merging && t.MergePull != 0 && t.PullNumber != 0 && t.PullNumber != t.MergePull &&
		(t.PullState == PullRequestOpen || onMainByOwnPullRequest(t))
}

// A replacement may reuse a test run at the old pull request's last head, but a review
// completion must name the replacement even if the head did not change.
func (st *stepping) resetForReplacement(ti int) bool {
	t := st.s.Tasks[ti]
	pr := st.s.PullRequest
	if !ReplacedAtMerge(t) || pr.State == "" || pr.Task != t.ID || pr.Repo != t.PullRepo || pr.Number != t.PullNumber {
		return false
	}
	why := replacedWhy(t)
	newCode := t.MergePullHead == "" || t.MergePullHead != pr.Head
	restart := newCode
	if !restart && len(t.Reruns) > 0 {
		step, _ := stepAt(t, t.Reruns[0])
		restart = step.Phase == Reviewing || step.Type == TypeReview
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, boundToOwn(t))
	st.s.PullRequest.Approval, st.s.PullRequest.ResetWhy = Approval{}, why
	if newCode {
		st.clearStaleAcceptance(t, pr.Head)
	}
	if place := rolePlace(t, Reviewer); place != 0 {
		if row, ok := rowOf(st.s.Rows, t.ID, place, Reviewer); ok && row.Decision.State != "" {
			row.Decision = takenBack(row.Decision)
			st.s.Rows = putRow(st.s.Rows, row)
		}
	}
	st.bindReruns(ti, why, stalePlaces(st.s, t, newCode), restart)
	st.tellMerger(ti)
	return true
}

// A later owe or a held start means the latest run is not the start that stands.
// Holding a start does not raise an entry until the agent is free.
func rerunDelivered(s State, t Task, place int64) bool {
	step, ok := stepAt(t, place)
	if !ok || slices.ContainsFunc(s.AgentWaiters, func(w AgentWaiter) bool { return w.Task == t.ID && w.Place == place }) {
		return false
	}
	run, ok := entryRun(s.Runs, t.ID, place, step.Role)
	return ok && run.Given && !slices.ContainsFunc(s.Owed, func(o Owed) bool {
		return o.Task == t.ID && o.Place == place && o.Role == step.Role && o.Entry >= run.Entry
	})
}

// rerunEntryRaised says whether run, the run of the highest entry at place, is the entry of t's
// rerun there, as rerunDelivered reads a held start and a later owe: no start of the place waits for
// its agent, which raises no entry until the agent is free, and no owe of the place names a later
// entry than run's, whose run is not raised yet. An owe of run's own entry is that entry's start not
// yet told delivered; its entry is raised, so it stands here, though rerunDelivered owes it again.
func rerunEntryRaised(s State, t Task, place int64, run Run) bool {
	return !slices.ContainsFunc(s.AgentWaiters, func(w AgentWaiter) bool { return w.Task == t.ID && w.Place == place }) &&
		!slices.ContainsFunc(s.Owed, func(o Owed) bool {
			return o.Task == t.ID && o.Place == place && o.Role == run.Role && o.Entry > run.Entry
		})
}

// Withdraw only starts that were not delivered. rerunAgain decides whether the
// first delivered run still stands; reports from later places cannot pass that step.
func (st *stepping) supersedeReruns(t Task) {
	for _, place := range t.Reruns {
		step, ok := stepAt(t, place)
		if !ok {
			continue
		}
		st.mootOwed(func(o Owed) bool { return o.Task == t.ID && o.Place == place && o.Role == step.Role }, core.EntrySuperseded)
	}
	st.withdrawAgentWaits(func(w AgentWaiter) bool {
		return w.Task == t.ID && slices.Contains(t.Reruns, w.Place) && w.Place != t.At
	}, core.EntrySuperseded)
}

// A reset at a held merge records the stale steps now, but their start waits for release.
func (st *stepping) resetOn(ti int, e ownEvent) {
	why, testing, ok := resetBy(e)
	if !ok {
		return
	}
	t := st.s.Tasks[ti]
	if testing {
		st.clearStaleAcceptance(t, e.new.Head)
	}
	step, _ := stepAt(t, t.At)
	atMerge := standing(t) == Merging || t.State == TaskHeld && step.Phase == Merging
	if st.s.PullRequest.Approval.Yes {
		st.s.PullRequest.Approval = Approval{}
	} else if !testing || !atMerge {
		return
	}
	st.s.PullRequest.ResetWhy = why
	if atMerge {
		st.rerunAgain(ti, why, stalePlaces(st.s, t, testing), testing)
	}
}

// takenBack is d taken back: its review is no decision any more; its told marks stay.
func takenBack(d ReviewDecision) ReviewDecision {
	return ReviewDecision{ToldHead: d.ToldHead, ToldState: d.ToldState, Told: d.Told, Stuck: d.Stuck}
}

// withToldOf is d carrying the told marks of kept: the marks stay with the run.
func withToldOf(d, kept ReviewDecision) ReviewDecision {
	d.ToldHead, d.ToldState, d.Told, d.Stuck = kept.ToldHead, kept.ToldState, kept.Told, kept.Stuck
	return d
}

// linkedIndex is the index in linked of the pull request repo#number.
func linkedIndex(linked []PullRequest, repo string, number int64) (int, bool) {
	i := slices.IndexFunc(linked, func(pr PullRequest) bool { return pr.Repo == repo && pr.Number == number })
	if i < 0 {
		return 0, false
	}
	return i, true
}

func completionApproves(row Row, head string) bool {
	d := row.Decision
	return d.State == DecisionApproved && d.Head == head && completionDecided(row, d)
}

func (st *stepping) discardUnbackedApproval(t Task) bool {
	pr := &st.s.PullRequest
	if !taskOwnsApproval(t, *pr) || !pr.Approval.Yes || slices.ContainsFunc(st.s.Rows, func(row Row) bool {
		return row.Task == t.ID && completionApproves(row, pr.Approval.Head)
	}) {
		return false
	}
	pr.Approval = Approval{}
	return true
}

// A GitHub snapshot cannot overwrite the approval recorded by a completion.
// Linked decisions stay scoped to the heads they read.
func (st *stepping) changeOn(ti int, p PullRequestEvent) {
	pr := p.PullRequest
	if t, old := st.s.Tasks[ti], st.s.PullRequest; taskOwnsApproval(t, pr) && old.Task == t.ID && st.s.OwnsPullRequest(pr) {
		moved := old.Head != pr.Head
		unbacked := (moved || standing(t) == Merging) && st.discardUnbackedApproval(t)
		old = st.s.PullRequest
		pr.Approval, pr.ResetWhy, pr.MergerTold, pr.SeenAt, pr.SeenID = old.Approval, old.ResetWhy, old.MergerTold, old.SeenAt, old.SeenID
		st.s.PullRequest = pr
		from := old.Head
		if p.NewWork && moved {
			st.resetOn(ti, ownEvent{old: old, new: pr, work: true})
			from = ""
		}
		if unbacked || moved && !p.NewWork {
			st.carryLegacyApproval(ti, from, unbacked)
		}
		st.tellMergerApproval(ti)
		return
	}
	li, found := linkedIndex(st.s.Linked, pr.Repo, pr.Number)
	if !found {
		return
	}
	old := st.s.Linked[li]
	pr.Decision, pr.SeenAt, pr.SeenID = old.Decision, old.SeenAt, old.SeenID
	if pr.Decision.State != "" && !approvalStands(pr, false, pr.Decision.Head) {
		pr.Decision = takenBack(pr.Decision)
	}
	st.s.Linked = slices.Clone(st.s.Linked)
	st.s.Linked[li] = pr
}

func legacyReviewPlace(t Task, merge int64) (int64, bool) {
	place := rolePlace(t, Reviewer)
	if !isStepPlace(t, place) || place >= t.At {
		return 0, false
	}
	return place, place < merge && typedStaleStep(t.Line[place-1], false)
}

func (st *stepping) markApprovalRerunUnavailable() {
	if st.s.PullRequest.ResetWhy != approvalRerunUnavailable {
		st.s.PullRequest.ResetWhy = approvalRerunUnavailable
		// An earlier hold at this head may have given a different reason.
		st.s.PullRequest.MergerTold = ""
	}
}

func (st *stepping) carryLegacyApproval(ti int, preMergeHead string, discarded bool) {
	t, pr := st.s.Tasks[ti], st.s.PullRequest
	if !taskOwnsApproval(t, pr) || pr.State != PullRequestOpen || pr.Approval.Yes {
		return
	}
	atMerge, merge := standing(t) == Merging, mergePlace(t)
	place, eligible := legacyReviewPlace(t, merge)
	if place == 0 || !atMerge && (!discarded || t.At >= merge) {
		return
	}
	if !eligible {
		st.markApprovalRerunUnavailable()
		return
	}
	if !discarded && (pr.ResetWhy != "" || len(t.Reruns) != 0) {
		return
	}
	if completionApproves(rowAt(st.s.Rows, t.ID, place, Reviewer), preMergeHead) {
		st.s.PullRequest.Approval = Approval{Yes: true, Head: preMergeHead}
		return
	}
	if slices.Contains(t.Reruns, place) {
		return
	}
	st.s.PullRequest.ResetWhy = missingPriorApproval
	if atMerge {
		st.rerunAgain(ti, missingPriorApproval, []int64{place}, false)
	}
}

// CauseDeferredReviewExpired is the expiry of a deferred merge-state read, not a new GitHub answer.
const CauseDeferredReviewExpired = "deferred_review_expired"

// The notice describes the fact; settlement still uses the cause as supplied.
func summaryOf(by string) string {
	switch by {
	case CauseMergeState:
		return byMergeState
	case CauseMergeStateUnread:
		return byMergeStateUnread
	case CauseDraft:
		return byDraft
	case CausePush:
		return byPush
	}
	return by
}

// RoundOnly reports whether the observation can affect a review round but cannot make
// passes stale or advance the implementing gate.
func RoundOnly(cause string) bool {
	return cause == CauseMergeState || cause == CauseMergeStateUnread || cause == CauseDraft || cause == CausePush
}

func answersDeferredReview(t Task, row Row, pr PullRequest, by string) bool {
	return by == CauseMergeState && taskOwnsApproval(t, pr) && deferredFor(row, pr) &&
		(pr.Mergeability == MergeabilityMergeable ||
			conflictRound(pr) && pr.Mergeability == MergeabilityConflicting && pr.HeadChecks == HeadChecksConcluded)
}

// A merge-state reply can finish the technical read while verification holds the round.
func (st *stepping) roundAfter(ti int, by string) {
	t := st.s.Tasks[ti]
	if !st.s.Lingers {
		pr := st.s.PullRequest
		standingRound := roundStands(t)
		view := t
		if t.Wait == WaitVerifying {
			view.Wait = ""
		}
		place, step, _ := currentReviewStep(view)
		row := rowAt(st.s.Rows, t.ID, place, step.Role)
		readEnds := roundStands(view) && answersDeferredReview(t, row, pr, by)
		if readEnds {
			row = withoutDeferred(row)
			st.s.Rows = putRow(st.s.Rows, row)
		}
		if standingRound {
			word, writer := handoffOf(step.Phase)
			if writer != row.Role {
				word = ""
			}
			entry, _ := entryRun(st.s.Runs, t.ID, place, step.Role)
			view.At = place
			ended, worked := endingOf(st.s, view, step.Phase, row, entry)
			st.settleRound(ti, row, summaryOf(by), st.at, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session,
				Head: row.Commit, Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked, 0)
		} else if readEnds {
			if r := reviewRound(st.s, view, row, st.at); r.outcome == roundStuck {
				st.tellStuck(t, row, r, summaryOf(by))
			}
			return
		}
	}
	st.endRound(ti)
}

func roundEvent(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	ti, found := taskIndex(s.Tasks, p.Task)
	if !found {
		return s, nil
	}
	t := s.Tasks[ti]
	if p.Cause == CauseDeferredReviewExpired {
		st := &stepping{s: s, at: at}
		st.deferredReviewExpired(t, p.PullRequest, at)
		return st.s, st.effects
	}
	if RoundOnly(p.Cause) && !roundStands(t) && !roundHeld(t) {
		view, pr := t, p.PullRequest
		view.Wait = ""
		if t.Wait != WaitVerifying || s.Lingers || !roundStands(view) || !s.OwnsPullRequest(pr) ||
			!answersDeferredReview(t, reviewRoundRow(s, view), pr, p.Cause) {
			return s, nil
		}
	}
	if standing(t) == Implementing {
		return pullRequestEvent(s, at, p)
	}
	st := &stepping{s: s, at: at}
	st.changeOn(ti, p)
	// Updating the record must not move a passed task whose work is already on main.
	if onMain(t) && stepsPassed(t) {
		return st.s, st.effects
	}
	st.roundAfter(ti, p.Cause)
	return st.s, st.effects
}

// A replacement must reset before a pull request observation can use its approval or reruns.
func pullRequestStep(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	st := &stepping{s: s, at: at}
	if ti, found := taskIndex(s.Tasks, p.Task); found {
		st.resetForReplacement(ti)
	}
	var effects []Effect
	if p.Cause == "" {
		s, effects = pullRequestEvent(st.s, at, p)
	} else {
		s, effects = roundEvent(st.s, at, p)
	}
	if len(st.effects) == 0 {
		return s, effects
	}
	return s, append(st.effects, effects...)
}
