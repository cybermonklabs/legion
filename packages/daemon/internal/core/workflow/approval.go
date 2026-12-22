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

// placesFrom is the places of line whose step keep takes, in line order.
func placesFrom(keep func(LineStep) bool, line []LineStep) []int64 {
	var places []int64
	for i, step := range line {
		if keep(step) {
			places = append(places, int64(i+1))
		}
	}
	return places
}

// mergePlace is the place of t's merge, 0 where its line holds none.
func mergePlace(t Task) int64 {
	if places := placesFrom(func(step LineStep) bool { return step.Phase == Merging }, t.Line); len(places) > 0 {
		return places[0]
	}
	return 0
}

// beforeMerge is the places of places before t's merge.
func beforeMerge(t Task, places []int64) []int64 {
	merge := mergePlace(t)
	var kept []int64
	for _, p := range places {
		if p < merge {
			kept = append(kept, p)
		}
	}
	return kept
}

// typedStalePlaces is the steps of t's line before its merge, selected by type: the steps of the
// type review, the owner's acceptance aside, and with testing the steps of the type testing too.
func typedStalePlaces(t Task, testing bool) []int64 {
	return beforeMerge(t, placesFrom(func(step LineStep) bool {
		return !step.Owner && step.Phase != Accepting &&
			(step.Phase == Reviewing || step.Type == TypeReview || testing && (step.Phase == Testing || step.Type == TypeTesting))
	}, t.Line))
}

// A task with input attestations needs fresh passes from the steps the merge gate reads.
// The reviewer is also required because only its round can restore the approval.
func gateStalePlaces(s State, t Task, testing bool) []int64 {
	var places []int64
	merge := mergePlace(t)
	for i := range t.Line {
		p := int64(i + 1)
		step, _ := stepAt(t, p)
		if p < merge && isStepPlace(t, p) &&
			(p == rolePlace(t, Reviewer) || len(attestedInputs(s, t, p)) > 0 && (testing || step.Type == TypeReview)) {
			places = append(places, p)
		}
	}
	return places
}

// A non-forward head move also makes testing passes stale; a dismissal leaves the code unchanged.
func stalePlaces(s State, t Task, testing bool) []int64 {
	if s.Attests {
		return gateStalePlaces(s, t, testing)
	}
	return typedStalePlaces(t, testing)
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
//
// It is the one start of a rerun, so a lingering tree starts no rerun at any of its callers (the
// merge's entry, a rerun's pass, a reset that binds reruns, the replacement's reset among them, and
// the settle's start of a carried rerun), as it releases no held retro (releaseHeldRetro) and starts
// no held start (agentAvailable): where its merge cannot land, the settle's run end (runOver) ends
// the rerun's run, and a start owed again would raise it anew at each fact. The reruns stay bound.
func (st *stepping) oweRerun(ti int) {
	t := st.s.Tasks[ti]
	if st.s.Lingers || len(t.Reruns) == 0 {
		return
	}
	place := t.Reruns[0]
	step, ok := stepAt(t, place)
	if !ok || standing(t) != Merging {
		return
	}
	st.forgetRunningAgent(t.ID)
	tasks := slices.Clone(st.s.Tasks)
	view := t
	view.At = place
	st.rerunStart(view, step, claimOf(st.s, t, place), rerunWords(t, t.RerunWhy))
	st.s.Tasks = tasks
}

// An approval can be missing without ever having been reset, so the reason is optional.
func holdWhy(pr PullRequest, t Task) string {
	switch {
	case rolePlace(t, Reviewer) != 0 && !pr.Approval.Yes:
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

func (st *stepping) tellMerger(ti int) {
	t := st.s.Tasks[ti]
	pr := st.s.PullRequest
	if standing(t) != Merging || pr.State != PullRequestOpen {
		return
	}
	needsReview := rolePlace(t, Reviewer) != 0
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
	if merger == "" {
		return
	}
	words := mergeHoldWords(pr, holdWhy(pr, t))
	if merges {
		if needsReview {
			words = mergeMayWords(pr, pr.Head)
		} else {
			words = fmt.Sprintf("No stale step remains for pull request %s: merge head %s only.", prName(pr.Repo, pr.Number), pr.Head)
		}
	}
	st.emit(Effect{Kind: EffectRoleMessage, Message: Message{To: merger, Role: Merger, Body: words}})
}

// A pass can go stale before a task enters its merge: reruns a reset bound at the merge, or a reset
// recorded before the merge (an approval that reads no with its reason, resetOn) whose stale steps
// run again here, as a reset at the merge runs them (rerunAgain), or the merger holds with nothing to
// lift it: no round stands at the merge to set the approval yes again. The core keeps no cause of an
// earlier reset, so the testing steps run again too, as for a new commit.
func (st *stepping) afterEntry(t Task, step LineStep) {
	if step.Phase != Merging {
		return
	}
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	if len(t.Reruns) == 0 {
		pr := st.s.PullRequest
		if rolePlace(t, Reviewer) == 0 || pr.State != PullRequestOpen || pr.Approval.Yes || pr.ResetWhy == "" {
			return
		}
		st.rerunAgain(ti, pr.ResetWhy, stalePlaces(st.s, t, true), true)
		return
	}
	st.oweRerun(ti)
	st.tellMerger(ti)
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

// The next stale step can use the agent the previous rerun released. If the pull request
// merged while stale steps ran, the last pass must take that merge without a new entry.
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
	worked.Result = ResultPassed
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
	if step, ok := stepAt(t, t.At); ok && takesMergeNow(st.s, t) {
		st.takeMerge(t, step, claimOf(st.s, t, t.At), Notice{})
		return
	}
	st.oweRerun(ti)
	st.tellMerger(ti)
}

// ownEvent carries either a review from a live round or a pull request head move.
type ownEvent struct {
	review   *Review
	old, new PullRequest
	work     bool
}

// ReviewDismissed identifies a GitHub review dismissal.
const ReviewDismissed = "dismissed"

// resetBy gives the reason to reset an approval and whether testing passes also go stale.
// Changing the base alone resets nothing. Returning to the exact approved head does not
// require a forward merge from the current head.
func resetBy(e ownEvent) (why string, testing bool, ok bool) {
	if e.review != nil {
		switch e.review.State {
		case ReviewDismissed:
			return "a review was dismissed", false, true
		case DecisionChangesRequested:
			return "a request for changes", false, true
		}
		return "", false, false
	}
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
func (st *stepping) bindReruns(ti int, why string, stale []int64, newCommit bool) {
	before := st.s.Tasks[ti]
	joined := joinReruns(before, stale)
	delivered := len(joined) > 0 && slices.Contains(before.Reruns, joined[0]) && rerunDelivered(st.s, before, joined[0])
	st.supersedeReruns(before)
	t := withoutReruns(before)
	if len(joined) > 0 {
		t.Reruns, t.RerunWhy = joined, why
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	if newCommit || !delivered {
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

// resetForReplacement is the one rule for a replacement pull request at the task's merge
// (ReplacedAtMerge), which the settle (oweCarriedReruns) and each pull request event of the task
// (pullRequestStep) apply: the replacement is a reset of its own. It inherits neither the approval
// nor the reruns of the pull request it replaced, nor the reviewer's decision, a review of the
// replaced one, which is taken back (takenBack), so no rerun of its review round passes on it; it
// holds no approval of its own, so its approval reads no, told why (replacedWhy), the merger is told
// to hold while it stands open, and the task is bound to it. What it owes in place is joined with
// the stale steps the replaced one still owed (bindReruns):
//
//   - at the head the replaced pull request last stood at (MergePullHead), the same code, its own
//     review round alone (stalePlaces without testing, as a dismissal leaves the code unchanged), and
//     a delivered start of the first stays, since it reads that head, but passes only on a decision
//     of a review of the replacement;
//   - at any other head, or where the record holds no row of the replaced one, nothing proves its head
//     was tested, so it owes what a new commit owes (stalePlaces with testing), and the first starts
//     again even where an earlier start of it was delivered.
//
// A replacement GitHub merged before any event of the task loaded it open is reset the same way:
// its merge is taken only once the steps it owes passed (rerunPassed, takesMergeNow), as the merge
// of a bound pull request that merges while its reruns run is. The bind, the reset and the merger's
// word happen together, and only where the state's pull request is the task's own, the
// replacement's row (the loader selects it, workflowcore's pullRequestRow): with another one loaded
// nothing changes, and the rule applies again at the next settle or event. It says whether it reset
// the task.
func (st *stepping) resetForReplacement(ti int) bool {
	t := st.s.Tasks[ti]
	pr := st.s.PullRequest
	if !ReplacedAtMerge(t) || pr.State == "" || pr.Repo != t.PullRepo || pr.Number != t.PullNumber {
		return false
	}
	why := replacedWhy(t)
	newCode := t.MergePullHead == "" || t.MergePullHead != pr.Head
	st.s.Tasks = putTask(st.s.Tasks, ti, boundToOwn(t))
	st.s.PullRequest.Approval, st.s.PullRequest.ResetWhy = Approval{}, why
	if place := rolePlace(t, Reviewer); place != 0 {
		if row, ok := rowOf(st.s.Rows, t.ID, place, Reviewer); ok && row.Decision.State != "" {
			row.Decision = takenBack(row.Decision)
			st.s.Rows = putRow(st.s.Rows, row)
		}
	}
	st.bindReruns(ti, why, stalePlaces(st.s, t, newCode), newCode)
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

// A non-forward change at the merge makes the old passes stale even if they
// already lack an approval. A dismissal without an approval has nothing to reset.
// Each reset that applies names its own cause: the approval's reason and the reruns it owes are
// told why this reset happened, never an earlier reset's reason (a dismissal's where a head move
// now makes the testing passes stale too). A task held at its merge (a hold keeps the task's place)
// stands at it again once released, so its reruns are bound here too; their first start waits for
// the release (oweRerun owes none while it is held, and the release's settle starts it,
// oweCarriedReruns).
func (st *stepping) resetOn(ti int, e ownEvent) {
	why, testing, ok := resetBy(e)
	if !ok {
		return
	}
	t := st.s.Tasks[ti]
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

// A dismissal clears the decision's head, so use the head the notice was told for.
func withToldOf(d, kept ReviewDecision) ReviewDecision {
	d.Stuck = kept.Stuck
	if d.Head == kept.ToldHead {
		d.ToldHead, d.ToldState, d.Told = kept.ToldHead, kept.ToldState, kept.Told
	}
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

// reviewFresh says whether rv is newer, by GitHub's order, than the newest deciding review pr
// consumed.
func reviewFresh(pr PullRequest, rv Review) bool {
	return rv.ID == 0 || rv.Submitted > pr.SeenAt || rv.Submitted == pr.SeenAt && rv.ID > pr.SeenID
}

// seenBy is pr having consumed rv.
func seenBy(pr PullRequest, rv Review) PullRequest {
	if rv.ID == 0 || !reviewFresh(pr, rv) {
		return pr
	}
	pr.SeenAt, pr.SeenID = rv.Submitted, rv.ID
	return pr
}

// A deciding review can approve only the head it read. A rejection removes the
// approval without starting reruns: the round itself can return the work.
func (st *stepping) startApproval(d ReviewDecision, rv Review) {
	pr := st.s.PullRequest
	if d.State == DecisionApproved {
		if d.Head != "" && d.Head == pr.Head {
			st.s.PullRequest.Approval = Approval{Yes: true, Head: d.Head}
		}
		return
	}
	if why, _, ok := resetBy(ownEvent{review: &rv}); pr.Approval.Yes && ok {
		st.s.PullRequest.Approval, st.s.PullRequest.ResetWhy = Approval{}, why
	}
}

// Share a review only among round members at the same head. A linked draft keeps
// its own decision but cannot share it.
// Only the current App run's own review also records the commit the reviewer read.
func (st *stepping) decideEach(t Task, rv Review, d ReviewDecision, own bool, li int, linked bool, entry Run) {
	inRound := own || linked && mergesInRound(st.s.Linked[li], false)
	shares := func(other PullRequest, member bool) bool {
		return inRound && member && d.Head != "" && other.State == PullRequestOpen && other.Head == d.Head
	}
	if own || shares(st.s.PullRequest, true) {
		row := rowAt(st.s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer)
		row.Decision = withToldOf(d, row.Decision)
		if own && rv.ByApp && rv.Entry != 0 && rv.Entry == entry.Entry && entry.Given {
			row.ReviewedHead = rv.Head
			row.Reviews = putReviewRead(row.Reviews, ReviewRead{Claim: rv.Claim, Head: rv.Head, Entry: rv.Entry})
		}
		st.s.Rows = putRow(st.s.Rows, row)
	}
	var decided []PullRequest
	for i, other := range st.s.Linked {
		if linked && i == li || shares(other, mergesInRound(other, false)) {
			if decided == nil {
				decided = slices.Clone(st.s.Linked)
			}
			decided[i].Decision = withToldOf(d, other.Decision)
		}
	}
	if decided != nil {
		st.s.Linked = decided
	}
}

// reviewOn applies a review in a standing or held round. The review must name a pull request
// of the round; its reviewer and head determine whether it can decide.
func (st *stepping) reviewOn(ti int, rv Review) {
	t := st.s.Tasks[ti]
	own := st.s.PullRequest.State != "" && rv.Repo == st.s.PullRequest.Repo && rv.Number == st.s.PullRequest.Number
	li, linked := linkedIndex(st.s.Linked, rv.Repo, rv.Number)
	if !own && !linked {
		return
	}
	place := rolePlace(t, Reviewer)
	entry, ran := entryRun(st.s.Runs, t.ID, place, Reviewer)
	// A dismissal takes back only decisions made by the dismissed review. Dismissing any
	// review on the task's own pull request resets the approval while its round stands.
	if rv.State == ReviewDismissed {
		if rv.ID == 0 {
			return
		}
		if row := rowAt(st.s.Rows, t.ID, place, Reviewer); row.Decision.Review == rv.ID {
			row.Decision = takenBack(row.Decision)
			st.s.Rows = putRow(st.s.Rows, row)
		}
		var taken []PullRequest
		for i, other := range st.s.Linked {
			if other.Decision.Review == rv.ID {
				if taken == nil {
					taken = slices.Clone(st.s.Linked)
				}
				taken[i].Decision = takenBack(other.Decision)
			}
		}
		if taken != nil {
			st.s.Linked = taken
		}
		if own {
			st.resetOn(ti, ownEvent{review: &rv})
		}
		return
	}
	if rv.State != DecisionApproved && rv.State != DecisionChangesRequested {
		return
	}
	pr := st.s.PullRequest
	if !own {
		pr = st.s.Linked[li]
	}
	// Consume App reviews during the wait so they cannot decide once a new run starts.
	consume := func() {
		if own {
			st.s.PullRequest = seenBy(st.s.PullRequest, rv)
			return
		}
		st.s.Linked = slices.Clone(st.s.Linked)
		st.s.Linked[li] = seenBy(pr, rv)
	}
	if rv.ByApp && t.Wait == WaitAgent {
		consume()
		return
	}
	if rv.ByApp && rv.Entry != 0 && ran && rv.Entry != entry.Entry {
		return
	}
	// An App review of the reviewer's rerun at the merge names the rerun's entry: one that names
	// none, as a claim serving no task of the rerun or a replay of its submission does, cannot
	// decide it, nor can one of the run before the rerun while the rerun's start waits for its agent
	// or a later entry is owed and not raised (rerunEntryRaised). A task held at its merge is read as
	// running there, since the review of its held round reaches here too (roundEvent, roundHeld).
	rerunning := t
	if t.State == TaskHeld {
		rerunning.State = TaskRunning
	}
	if rv.ByApp && reviewRerun(rerunning) && (rv.Entry == 0 || !ran || !rerunEntryRaised(st.s, t, place, entry)) {
		return
	}
	if !rv.ByApp && rv.Submitted != 0 && entry.RaisedAt != 0 && rv.Submitted+answerSkew < entry.RaisedAt {
		return
	}
	if !reviewFresh(pr, rv) {
		return
	}
	// Only the standing reviewer's App submission or a person with write access can decide.
	// An App submission for an old head is marked so an older review cannot decide after it.
	if rv.ByApp {
		// In comment mode the reviewer's completion, not its App submission, decides.
		if pr.CommentReviews {
			return
		}
		if reviewer := reviewerClaim(st.s, t); reviewer == "" || rv.Claim != reviewer {
			return
		}
		if rv.Head != pr.Head {
			consume()
			why := fmt.Sprintf("it was submitted at %s, not the head %s", rv.Head, pr.Head)
			if own {
				if row := rowAt(st.s.Rows, t.ID, place, Reviewer); row.Decision.State == "" {
					row.Decision.Refused = why
					st.s.Rows = putRow(st.s.Rows, row)
				}
			} else if cur := st.s.Linked[li]; cur.Decision.State == "" {
				// Keep the freshness mark just written by consume.
				cur.Decision.Refused = why
				st.s.Linked = slices.Clone(st.s.Linked)
				st.s.Linked[li] = cur
			}
			return
		}
	} else if !rv.CanWrite {
		return
	}
	consume()
	// A task whose step waits for a verifying (WaitVerifying, the hold of a rejoin or a return while
	// the issue's merged change verifies) runs no round: nothing re-attests while a task verifies, so
	// its review is seen and decides nothing, and the next change, after the verifying ends, opens
	// the round again (LEGION's rule and ruling (a); main's engine review, #11141).
	if t.Wait == WaitVerifying {
		return
	}
	d := ReviewDecision{State: rv.State, Head: rv.Head, Body: rv.Body, Person: !rv.ByApp, Review: rv.ID, Entry: entry.Entry,
		Base: rv.Base}
	st.decideEach(t, rv, d, own, li, linked, entry)
	if own || mergesInRound(pr, own) && d.Head != "" && st.s.PullRequest.State == PullRequestOpen && st.s.PullRequest.Head == d.Head {
		st.startApproval(d, rv)
	}
}

// A GitHub snapshot cannot overwrite the core's approval or review freshness marks.
// Linked decisions are scoped to the head they read, not to the own pull request's approval.
func (st *stepping) changeOn(ti int, p PullRequestEvent) {
	pr := p.PullRequest
	if st.s.OwnsPullRequest(pr) {
		old := st.s.PullRequest
		pr.Approval, pr.ResetWhy, pr.MergerTold, pr.SeenAt, pr.SeenID = old.Approval, old.ResetWhy, old.MergerTold, old.SeenAt, old.SeenID
		st.s.PullRequest = pr
		if p.NewWork {
			st.resetOn(ti, ownEvent{old: old, new: pr, work: true})
		} else if old.Head != pr.Head {
			st.carryLegacyApproval(ti, old.Head)
		}
		st.tellMerger(ti)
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

// carryLegacyApproval is used only for a forward head move while the task is at its merge.
// A pre-upgrade decision can prove approval at the starting head, but a decision for any
// other head proves nothing about this move. Without proof, owe the reviewer rather than
// leave the merger waiting for a review that has no running round.
func (st *stepping) carryLegacyApproval(ti int, from string) {
	t, pr := st.s.Tasks[ti], st.s.PullRequest
	place := rolePlace(t, Reviewer)
	if place == 0 || standing(t) != Merging || pr.State != PullRequestOpen || pr.Approval.Yes ||
		pr.ResetWhy != "" || len(t.Reruns) != 0 {
		return
	}
	d := rowAt(st.s.Rows, t.ID, place, Reviewer).Decision
	if from != "" && d.State == DecisionApproved && d.Head == from {
		st.s.PullRequest.Approval = Approval{Yes: true, Head: d.Head}
		return
	}
	const why = "no recorded approval names the prior head"
	st.s.PullRequest.ResetWhy = why
	st.rerunAgain(ti, why, []int64{place}, false)
}

// The notice describes the fact; settlement still uses the cause as supplied.
func summaryOf(by string) string {
	switch by {
	case CauseMergeState:
		return byMergeState
	case CauseMergeStateUnread:
		return byMergeStateUnread
	case CauseDraft, CauseLinkedDraft, CauseSynchronizedDraft:
		return byDraft
	case CausePush, CauseOpened, CauseSynchronized, CauseLinkHead:
		return byPush
	}
	return by
}

// RoundOnly reports whether the observation can affect a review round but cannot make
// passes stale or advance the implementing gate.
func RoundOnly(cause string) bool {
	return cause == CauseMergeState || cause == CauseMergeStateUnread || cause == CauseDraft || cause == CausePush ||
		cause == CauseSynchronizedDraft || cause == CauseLinkedDraft
}

// Settle the round from the updated record. A round waiting on GitHub does not
// retain a round obligation. A task whose step waits for a verifying runs no round (reviewOn): no
// fact settles one. A merge-state read that ended the task's deferred read (answerTechnicalRead,
// readEnded) still tells why the round stands stuck while the task waits for a verifying, as the
// read's expiry does (technicalReadPoint) and as main's engine does on that read
// (finishDeferredReview, which the guard of #11141 in settleReview does not reach).
func (st *stepping) roundAfter(ti int, by string, readEnded bool) {
	if t := st.s.Tasks[ti]; roundStands(t) && !st.s.Lingers {
		place := rolePlace(t, Reviewer)
		row := rowAt(st.s.Rows, t.ID, place, Reviewer)
		if t.Wait == WaitVerifying {
			if readEnded {
				if r := reviewRound(st.s, t, row, st.at); r.outcome == roundStuck {
					st.tellStuck(t, row, r, summaryOf(by))
				}
			}
		} else {
			word, writer := handoffOf(Reviewing)
			if writer != row.Role {
				word = ""
			}
			entry, _ := entryRun(st.s.Runs, t.ID, place, Reviewer)
			view := t
			view.At = place
			ended, worked := endingOf(st.s, view, Reviewing, row, entry)
			st.settleRound(ti, row, summaryOf(by), st.at, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session,
				Head: row.Commit, Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked)
		}
	}
	st.endRound(ti)
}

// Round-only observations do not settle a task outside a standing or held round.
// A matching GitHub answer can still clear a technical wait left by an earlier report.
func roundEvent(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	ti, found := taskIndex(s.Tasks, p.Task)
	if !found {
		return s, nil
	}
	t := s.Tasks[ti]
	st := &stepping{s: s, at: at}
	readEnded := false
	if p.Cause == CauseMergeState {
		readEnded = st.answerTechnicalRead(t, p.PullRequest)
	}
	if (p.Cause == CauseReview || RoundOnly(p.Cause)) && !roundStands(t) && !roundHeld(t) {
		return st.s, st.effects
	}
	if standing(t) == Implementing && p.Cause != CauseReview {
		return pullRequestEvent(s, at, p)
	}
	row := rowAt(s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer)
	// An App review from the standing reviewer answers the notice where it was submitted more than
	// answerSkew after the reviewer's completion, as the engine's reviewersAnswer read it: a
	// Completed of 0 is the zero time, before every review with a submission time, so it is a round
	// not completed yet or a completion a daemon older than migration 0026 wrote.
	answered := p.Cause == CauseReview && p.Review.ByApp && !s.PullRequest.CommentReviews && p.Review.Claim == reviewerClaim(s, t) &&
		p.Review.Claim != "" && p.Review.Submitted != 0 && (row.Completed == 0 || p.Review.Submitted > row.Completed+answerSkew)
	by := p.Cause
	if p.Cause == CauseReview {
		st.reviewOn(ti, p.Review)
		by = byOtherReview
		if answered {
			by = byAnswer
		}
	} else {
		st.changeOn(ti, p)
	}
	// Updating the record must not move a passed task whose work is already on main.
	if onMain(t) && stepsPassed(t) {
		return st.s, st.effects
	}
	st.roundAfter(ti, by, readEnded)
	return st.s, st.effects
}

// pullRequestStep applies a pull request event of task p.Task: first the rule for a replacement
// pull request at the task's merge (resetForReplacement), whatever the event's cause but the end of
// a sinks hold, so that no later rule of the event reads the approval or the reruns of the pull
// request the replacement replaced; then the implementing gate for an event with no cause, a
// same-head synchronize or an observed draft synchronize (pullRequestEvent), no rule for a fact that
// changes only GitHub's answer, else the round's (roundEvent); then the read of GitHub's merge state
// the event owes (ReadPullRequestMergeState). The end of a sinks hold (CauseSinksHoldEnded) asks only
// that read: the settle of the fact that ends the hold applies the replacement's reset.
func pullRequestStep(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	st := &stepping{s: s, at: at}
	if ti, found := taskIndex(s.Tasks, p.Task); found && p.Cause != CauseSinksHoldEnded {
		st.resetForReplacement(ti)
	}
	s = st.s
	var effects []Effect
	switch {
	case p.Cause == CauseChecks, p.Cause == CauseReviewRequests, p.Cause == CauseDraftObserved, p.Cause == CauseSinksHoldEnded:
		// Those facts can change GitHub's answer without changing the review round. The end of a
		// sinks hold changes nothing of the round either: it asks only the read the hold kept back.
	case p.Cause == "", p.Cause == CauseSynchronizedDraftObserved,
		p.Cause == CauseSynchronized && !changedReadHead(s, p):
		s, effects = pullRequestEvent(s, at, p)
	default:
		s, effects = roundEvent(s, at, p)
	}
	if len(st.effects) != 0 {
		effects = append(st.effects, effects...)
	}
	if !ReadPullRequestMergeState(s, p) {
		return s, effects
	}
	read := stepping{s: s, effects: effects, at: at}
	pr := p.PullRequest
	read.emit(Effect{Kind: EffectReadMergeState, Read: PullRequestKey{Repo: pr.Repo, Number: pr.Number}})
	return read.s, read.effects
}
