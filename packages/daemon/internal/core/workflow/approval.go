package workflow

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// This file is S3 (INFRA-3570, one decider S3; the copy's Step.lean, its S3 sections): the steps
// that run again in place at the merge and what the merger is told, the approval of the task's own
// pull request, the review event, and the widened pull_request event, whose review round the core
// settles wherever the task's round stands.

// rerunWaits says whether t stands at its merge and holds the start of its first stale step at
// place, keyed to that place, while t itself waits for nothing (LEGION, 2026-12-17 23:31Z, point 3).
func rerunWaits(t Task, place int64) bool {
	step, _ := stepAt(t, t.At)
	return t.State == TaskRunning && t.Wait == "" && step.Phase == Merging && len(t.Reruns) > 0 && t.Reruns[0] == place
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

// gateStalePlaces is the places before t's merge whose current pass at the head the merge waits for
// on a plan whose tasks attest: the approval's own step, the reviewer's (the merger merges only on a
// standing approval, A8, and only that step's run gives it again, reviewOn at reviewRerun), and each
// step place at which the gate reads attested inputs, with testing off only the steps of the type
// review.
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

// stalePlaces is the steps of t before its merge whose pass an ended approval makes stale and that
// run again in place there (INFRA-3570 R13, R24; LEGION's Q3, a dismissal and a change of base: "The
// review step runs again in place"; Q1, the approver's own commit; with testing, Q9: "A non-forward
// commit at the merge reruns the tester and reviewer in place"). They are exactly the steps whose
// current pass at the head the merge waits for (LEGION 2026-12-18 18:37Z and 18:41Z): on a plan whose
// tasks attest, the approval's own step and the gate's own places (gateStalePlaces); on a plan
// without attestations the merge's gate is the approval itself (A8), so the review steps and, on a
// non-forward commit, the testers (typedStalePlaces).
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

// holdRerun holds the start of a stale step whose agent is busy, keyed to the step's own place
// (view is the task as it stood there): its row entered, its owed start withdrawn, and its wait
// (point 3).
func (st *stepping) holdRerun(view Task, step LineStep, claim, reason string) {
	if row, entered := enteredRow(st.s, view, step); entered {
		st.s.Rows = putRow(st.s.Rows, row)
	}
	st.mootOwed(func(o Owed) bool { return o.Task == view.ID && o.Place == view.At && o.Role == step.Role }, core.EntrySuperseded)
	st.waitAgent(view, step, Owe{Claim: claim, Reason: reason}, st.at)
}

// rerunStart is the start of a stale step at its own place: the entry of a move's (enterReady), or
// its held start where its agent is busy (holdRerun; points 1-3).
func (st *stepping) rerunStart(view Task, step LineStep, claim, reason string) {
	if agentBusy(st.s, view, step, claim) {
		st.holdRerun(view, step, claim, reason)
		return
	}
	st.enterReady(view, step, claim, false, Handoff{}, reason, Notice{}, false, FailedInput{})
}

// oweRerun runs the first stale step of the task at ti again in place while the task stands at its
// merge (rerunStart, on the task as it stood at that place; LEGION, 2026-12-17 23:31Z, points 1-3).
// The task itself stays at its merge and waits for nothing: every task is kept as it stood. The
// task's running agent is forgotten first, as a move's entry forgets it (enter): a rerun before this
// one ended, or this start replaces one that has not run, and the start remembers its own agent
// (enterReady) or holds for it, as the record reads the task then (the loader's rerun occupant).
func (st *stepping) oweRerun(ti int, why string) {
	t := st.s.Tasks[ti]
	if len(t.Reruns) == 0 {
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
	st.rerunStart(view, step, claimOf(st.s, t, place), rerunWords(t, why))
	st.s.Tasks = tasks
}

// holdWhy is why the merger holds (A8): the approval reads no, with why it last reset in brackets,
// none where it never reset (a push before a first approval; the copy's hold_words_never_reset and
// hold_words_reset), a stale step runs again, or else (the merger is told to hold only at the first
// two) the head the approval reads yes at.
func holdWhy(pr PullRequest, t Task) string {
	switch {
	case !pr.Approval.Yes:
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

// tellMerger tells the merger of the task at ti, standing at its merge, that it may merge the head
// where the approval reads yes and no stale step runs again; else to hold (INFRA-3570 spec v117,
// R13 and A8; point 4 of LEGION's 2026-12-17 23:31Z). It is told once for each head and status
// (PullRequest.MergerTold), the approval reading no included.
func (st *stepping) tellMerger(ti int) {
	t := st.s.Tasks[ti]
	pr := st.s.PullRequest
	if standing(t) != Merging || pr.State != PullRequestOpen {
		return
	}
	merges := pr.Approval.Yes && len(t.Reruns) == 0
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
		words = mergeMayWords(pr, pr.Head)
	}
	st.emit(Effect{Kind: EffectRoleMessage, Message: Message{To: merger, Role: Merger, Body: words}})
}

// afterEntry runs, after a task's entry at step, the first of the steps whose pass went stale on its
// way to its merge again in place there, and its merger holds (INFRA-3570 R24: "once the last step of
// the task passed"; R13; A8).
func (st *stepping) afterEntry(t Task, step LineStep) {
	if step.Phase != Merging || len(t.Reruns) == 0 {
		return
	}
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	st.oweRerun(ti, st.s.PullRequest.ResetWhy)
	st.tellMerger(ti)
}

// clearReruns has the task at ti leave its merge's reruns: a step that ran again there failed, or a
// request for changes returned it (LEGION's Q2: "that return leaves the merge").
func (st *stepping) clearReruns(ti int) {
	t := st.s.Tasks[ti]
	t.Reruns = nil
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
}

// rerunPassed records that the stale step at place passed again in place at the merge (LEGION,
// 2026-12-17 23:31Z, point 2): its run ends passed, so the task no longer holds that step's agent
// (CHECK's S3OnMain finding of 2026-12-20 10:58Z: kept, two tasks' crossed reruns each waited for
// the other's finished agent), it leaves the task's reruns, and the next stale step runs. With none
// left the merge already made of the task's own pull request is taken here (takesMergeNow), since
// the move that would have taken it ran before that merge (CHECK's stall of 2026-12-20 22:09Z);
// else the merger is told (A8).
func (st *stepping) rerunPassed(ti int, place int64, worked StepRecord) {
	t := st.s.Tasks[ti]
	if len(t.Reruns) == 0 || t.Reruns[0] != place {
		return
	}
	t.Reruns = slices.Clone(t.Reruns[1:])
	if len(t.Reruns) == 0 {
		t.Reruns = nil
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.forgetRunningAgent(t.ID)
	worked.Result = ResultPassed
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
	if step, ok := stepAt(t, t.At); ok && takesMergeNow(st.s, t) {
		st.takeMerge(t, step, claimOf(st.s, t, t.At), Notice{})
		return
	}
	st.oweRerun(ti, st.s.PullRequest.ResetWhy)
	st.tellMerger(ti)
}

// ownEvent is what happened to the task's own pull request, as an event carries it, for the
// approval's resets (the copy's OwnEvent): a review (review set: reviewOn reads it of a review that
// decides, R27 "Who decides", or of a dismissal), or else a change of the pull request from old to
// new whose new head holds a new commit that is no merge of main where work
// (PullRequestEvent.NewWork).
type ownEvent struct {
	review   *Review
	old, new PullRequest
	work     bool
}

// ReviewDismissed is the state of a review event that dismisses a review (R13 v117: a dismissal
// resets the approval).
const ReviewDismissed = "dismissed"

// resetBy is the events that reset the approval of the task's own pull request (INFRA-3570 spec
// v117, R13 and design row 13, with the owner's answer to D7, INFRA-3570 ask cb294037), each with why
// and whether the passes of the testing steps go stale with the review steps' (LEGION's Q9); ok false
// for none. The list is this function and its table cases only:
//
//   - a new commit that is no merge of main: a change of the task's work (R24), a rebase, a
//     force-push with new commits, or a commit of the reviewing agent;
//   - a dismissal;
//   - a request for changes.
//
// A change of the base branch resets nothing, and a merge of main never resets, extra edits
// included: a merge commit with main among its parents is a merge of main, which the engine reads
// from the commits' parents (NewWork), with no comparison.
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
	if e.work && e.new.Head != e.old.Head {
		return "a new commit that is no merge of main: a change of the task's work, a rebase or a force-push", true, true
	}
	return "", false, false
}

// resetApproval resets the approval of the task at ti to no, why (INFRA-3570 spec v117, R13: "An
// event that resets the approval sets it to no when the event happens"). The steps of stale join the
// task's reruns. The reset withdraws the reruns' starts that have not run (supersedeReruns), then,
// where the task stands at its merge, runs the first of the joined reruns again in place, whether or
// not that first place moved (A6, LEGION's Q2, Q3, Q9 and points 1-3 of 23:31Z; Main's ruling of
// 2026-12-20 06:16Z on the stall CHECK's S3OnMain found: a reset that owed nothing while a rerun ran
// left no step that could move the task), and the merger is told to hold (A8). The reruns join only
// a task standing at its merge, as resetOn's branch for an approval that already reads no requires
// (CHECK's S3OnMain finding of 2026-12-20 17:21Z, joining_gains_reruns): a task that left its merge
// to wait for its join runs its steps again from its first attesting place, so reruns joined there
// would run the same steps a second time once it is back at its merge. A reset moves no work back
// (R13: "That step runs again at the new head while the task stays at its merge"). An approval that
// reads no is left as it is.
func (st *stepping) resetApproval(ti int, why string, stale []int64, newCommit bool) {
	if !st.s.PullRequest.Approval.Yes {
		return
	}
	st.s.PullRequest.Approval.Yes, st.s.PullRequest.ResetWhy = false, why
	if standing(st.s.Tasks[ti]) == Merging {
		st.rerunAgain(ti, why, stale, newCommit)
	}
}

// rerunAgain joins the steps of stale to the reruns of the task at ti, withdraws the reruns' starts
// that have not run (supersedeReruns), and runs the first of the joined reruns again in place where
// the task stands at its merge, whether or not that first place moved, then tells the merger to hold
// (A8). A run's report counts only for the commit that run reviewed (Main's ruling of 2026-12-20
// 07:4xZ): on a new commit (newCommit) a run already delivered at the first place reviewed an older
// commit, so the start owed there supersedes it (its report is refused, HANDOFF_RUN_SUPERSEDED,
// unspent); with no new commit such a run reviewed the commit that stands and is that place's one
// start, so nothing more is owed. Whether that run was delivered is read before the withdrawal
// (CHECK's trace of 07:46Z: read after it, a start owed or held and then withdrawn looked
// delivered, and nothing ran at the first place).
func (st *stepping) rerunAgain(ti int, why string, stale []int64, newCommit bool) {
	before := st.s.Tasks[ti]
	joined := joinReruns(before, stale)
	delivered := len(joined) > 0 && slices.Contains(before.Reruns, joined[0]) && rerunDelivered(st.s, before, joined[0])
	st.supersedeReruns(before)
	t := before
	t.Reruns = joined
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	if newCommit || !delivered {
		st.oweRerun(ti, why)
	}
	st.tellMerger(ti)
}

// rerunDelivered says whether the start of t's step at place was delivered: the run of that step's
// role there of the highest entry stands, s owes no start of that step at that entry or a later one,
// and no start of t waits for its agent at that place (a held start raises no entry, so the highest
// run is an earlier one). An owe of a later entry is a start owed after that run (a new commit's),
// which no run has taken yet: the run before it is not the place's start (CHECK's S3OnMain finding C
// of 2026-12-20 23:4xZ: read by equality, run 5 under an owe of entry 6 looked delivered, the owe
// was mooted, and nothing ran at the place again).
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

// supersedeReruns withdraws, as superseded by a reset (core.EntrySuperseded), the starts of t's
// reruns that have not run: each start owed at a rerun place and not yet delivered, and each start
// held for its agent at a rerun place, through the same withdrawal mootAgentTask makes
// (withdrawAgentWaits: a held start loaded with no episode is removed with no moot, one of an
// earlier generation is mooted as its run's end). A run already delivered is not withdrawn here: at
// the first place of the joined reruns rerunAgain decides whether it stands, and a report of one at
// a later place is judged by the existing rules (not current: rule 10, spent, moving no decision;
// Main's ruling of 2026-12-20 07:2xZ).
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

// resetOn resets the approval of the task at ti where e, an event of its own pull request, is a
// reset event (resetBy), with the stale steps that event names (resetApproval). Where the approval
// already reads no, a new commit that is no merge of main still makes the steps it names stale at
// the merge and supersedes a rerun that ran on the old commit (rerunAgain): a run's report counts
// only for the commit that run reviewed, whatever brought the new commit (Main's ruling of
// 2026-12-20 07:4xZ). Any other event changes nothing here.
func (st *stepping) resetOn(ti int, e ownEvent) {
	why, testing, ok := resetBy(e)
	if !ok {
		return
	}
	stale := stalePlaces(st.s, st.s.Tasks[ti], testing)
	if st.s.PullRequest.Approval.Yes {
		st.resetApproval(ti, why, stale, testing)
		return
	}
	if t := st.s.Tasks[ti]; testing && len(t.Reruns) > 0 && standing(t) == Merging {
		st.rerunAgain(ti, st.s.PullRequest.ResetWhy, stale, true)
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

// startApproval sets the approval a review that decides a round (A1) gives the task's own pull
// request (R13 v117): an approval of its head sets it to yes, an approval of another head sets
// nothing. A request for changes resets an approval that reads yes (resetBy), with no step stale: the
// round returns the task (A5(d)).
func (st *stepping) startApproval(d ReviewDecision, rv Review) {
	pr := st.s.PullRequest
	if d.State == DecisionApproved {
		if d.Head != "" && d.Head == pr.Head {
			st.s.PullRequest.Approval = Approval{Yes: true}
		}
		return
	}
	if why, _, ok := resetBy(ownEvent{review: &rv}); pr.Approval.Yes && ok {
		st.s.PullRequest.Approval.Yes, st.s.PullRequest.ResetWhy = false, why
	}
}

// decideEach writes the decision d of a review rv on each pull request of the round it decides
// (INFRA-3570 spec v109, R27, "A review round"; the engine's decideEach): on the reviewed pull
// request itself, and, where that pull request is in the round, on each other member of the round
// at the head it was given at (rule sheet W2: "it also decides each other member of the round at the
// same head"; a draft link is no member, mergesInRound). The task's own is the review step's row's,
// where Legion's own review of the entry that stands, its task given, also moves the commit the step
// read (R11; R27, "The commit that a review read"). Told marks stay with the run.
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

// reviewOn takes the review event (LEGION's Q5): who decides, of which run, and what it decides
// (INFRA-3570 spec v109, R27, "Who decides", "A review of an earlier run", "A review round"; the
// round settles after, roundAfter), and the approval it starts, dismisses or ends (A1, A5(c), A5(d);
// Q3, N8).
func (st *stepping) reviewOn(ti int, rv Review) {
	t := st.s.Tasks[ti]
	own := st.s.PullRequest.State != "" && rv.Repo == st.s.PullRequest.Repo && rv.Number == st.s.PullRequest.Number
	li, linked := linkedIndex(st.s.Linked, rv.Repo, rv.Number)
	if !own && !linked {
		return
	}
	place := rolePlace(t, Reviewer)
	entry, ran := entryRun(st.s.Runs, t.ID, place, Reviewer)
	// A dismissal takes back the decisions its review gave and resets the approval (A5(c); Q3:
	// "GitHub's stale-review dismissal included"; R13 v117: "a dismissal").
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
	// A review of an earlier run decides nothing; one the review App posts while the step waits for its
	// agent is consumed (R27, "A review of an earlier run").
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
	if !rv.ByApp && rv.Submitted != 0 && entry.RaisedAt != 0 && rv.Submitted+answerSkew < entry.RaisedAt {
		return
	}
	if !reviewFresh(pr, rv) {
		return
	}
	// Only a review that decides is consumed (rule sheet W1(c); spec R27, "Of two reviews that decide
	// one run, the later one decides"), and Legion's own refused for its head (LEGION 22:53Z).
	// Who decides: the review Legion posted for the step's agent at the head its record holds, or a
	// person with write access (R27, "Who decides"). Legion's own posted at a head the pull request
	// has left is set aside at that head, and the round's undecided notice names it.
	if rv.ByApp {
		// Under review_on_github comment the reviewer's verdict at its completion decides its round,
		// so no review of the review App decides, the reviewer's own included (commentReviewsDecideNothing).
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
				// The refusal is written on the linked pull request as the consumption left it, so the
				// newest deciding review it consumed stays marked (LEGION 22:53Z; R27, "Of two reviews that
				// decide one run, the later one decides, in GitHub's order").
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
	// After the round, a request for changes resets the approval (R13 v117). At the merge it returns
	// the task as R24 says (A5(d); Q2: "that return leaves the merge, and the open retro keeps
	// running"); before the merge its review step runs again at the merge (resetApproval); any other
	// review decides nothing (N8). On work already on main it sends nothing back: the reviewer is told
	// the failure is main's (S1's merged-never-back over S3; LEGION 22:52Z). A review given while the
	// task is held from its round's place decides that round as at a standing round (roundHeld), and
	// the release's retry settles it (roundAfter).
	if !roundStands(t) && !roundHeld(t) {
		if own && rv.State == DecisionChangesRequested && st.s.PullRequest.Approval.Yes {
			if standing(t) != Merging {
				st.resetOn(ti, ownEvent{review: &rv})
				return
			}
			st.startApproval(ReviewDecision{}, rv)
			if onMain(t) {
				st.tellRejection(t, rowAt(st.s.Rows, t.ID, place, Reviewer), 0, byOtherReview)
				return
			}
			merger, _ := entryRun(st.s.Runs, t.ID, t.At, Merger)
			st.clearReruns(ti)
			st.returnWork(ti, 0, Handoff{}, rv.Body, Notice{},
				StepRecord{Task: t.ID, Place: t.At, Role: Merger, Claim: merger.Claim, Entry: merger.Entry})
		}
		return
	}
	d := ReviewDecision{State: rv.State, Head: rv.Head, Body: rv.Body, Person: !rv.ByApp, Review: rv.ID, Entry: entry.Entry,
		Base: rv.Base}
	st.decideEach(t, rv, d, own, li, linked, entry)
	if own || mergesInRound(pr, own) && d.Head != "" && st.s.PullRequest.State == PullRequestOpen && st.s.PullRequest.Head == d.Head {
		st.startApproval(d, rv)
	}
}

// changeOn takes a change of a pull request of the task, as the event carries it: the task's own
// (ownPullRequest, which the core derives from State.PullRequest; S1) takes the place of the
// state's, the fields the core alone writes kept (its approval, why it last reset, the merger's mark
// and the reviews it consumed, LEGION's Q5), its approval resets where the new head holds a new
// commit that is no merge of main (resetOn, R13 v117), and the merger is told what it now reads (A8,
// tellMerger: a merge of main at the merge moves the merger's mark to the new head); a linked one
// takes its place among Linked, its decision kept and taken back where it no longer stands at the
// head (INFRA-3570 spec v109, R27, "Linked pull requests"; N5).
func (st *stepping) changeOn(ti int, p PullRequestEvent) {
	pr := p.PullRequest
	if st.s.OwnsPullRequest(pr) {
		old := st.s.PullRequest
		pr.Approval, pr.ResetWhy, pr.MergerTold, pr.SeenAt, pr.SeenID = old.Approval, old.ResetWhy, old.MergerTold, old.SeenAt, old.SeenID
		st.s.PullRequest = pr
		st.resetOn(ti, ownEvent{old: old, new: pr, work: p.NewWork})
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

// summaryOf is the summary of the fact by in a round's notice: the engine's words for a read of
// GitHub's merge state (byMergeState), a failed read of it (byMergeStateUnread), a change of the
// draft flag alone (byDraft) and a push to the branch (byPush), any other summary as it is. It names
// the notice only: roundAfter reads the cause itself to end a deferred technical read.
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

// roundOnly says whether cause names a change only the review round reads: GitHub's merge-state
// answer, a failed read of it, a change of the draft flag alone, or a push to the branch, which
// records only the head on its way. Main's engine raised the core no event of these: its round read
// them where it stood, and the implementing gate's event was raised only at opened, reopened,
// synchronize, merge and close.
func roundOnly(cause string) bool {
	return cause == CauseMergeState || cause == CauseMergeStateUnread || cause == CauseDraft || cause == CausePush
}

// roundAfter settles, after a pull-request event, the round of the task at ti where it stands
// (INFRA-3570 spec v109, R27; the engine's re-ask of the round at each fact), with by the fact's
// summary (summaryOf), and then ends the round's obligation where the round may no longer hold one
// (endRound: a round that waits on GitHub holds none). A read of GitHub's merge state ends a
// deferred technical read first where the read itself answers it: it answers MERGEABLE, or
// CONFLICTING at the head the record holds conflicting with the head's checks concluded (R27, "A
// report at a conflicting head"), so the round tells its undecided notice once. The core asks no read
// of the merge state here: the engine's askMergeState asks each read a fact owes until S3b moves
// the read request to the core (read_merge_state), and two askers would read GitHub twice.
func (st *stepping) roundAfter(ti int, by string) {
	if t := st.s.Tasks[ti]; roundStands(t) && !st.s.Lingers {
		place := rolePlace(t, Reviewer)
		row := rowAt(st.s.Rows, t.ID, place, Reviewer)
		pr := st.s.PullRequest
		if by == CauseMergeState && deferredFor(row, pr) &&
			(pr.Mergeability == MergeabilityMergeable ||
				conflictRound(pr) && pr.Mergeability == MergeabilityConflicting && pr.HeadChecks == HeadChecksConcluded) {
			st.s.Rows = putRow(st.s.Rows, withoutDeferred(row))
		}
		row = rowAt(st.s.Rows, t.ID, place, Reviewer)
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
	st.endRound(ti)
}

// roundEvent takes the widened pull_request event (S3). A change only the review round reads
// (roundOnly) changes nothing where the round neither stands nor is held from its place. At
// implementing, any other change of the task's own pull request is the implementing gate's, as
// before (pullRequestEvent). Elsewhere the review event or the change applies, then the round
// settles (roundAfter).
func roundEvent(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	ti, found := taskIndex(s.Tasks, p.Task)
	if !found {
		return s, nil
	}
	t := s.Tasks[ti]
	if roundOnly(p.Cause) && !roundStands(t) && !roundHeld(t) {
		return s, nil
	}
	if standing(t) == Implementing && p.Cause != CauseReview {
		return pullRequestEvent(s, at, p)
	}
	row := rowAt(s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer)
	// The reviewer's own review given after its report is its answer (R27, "A stuck round"; the
	// engine's reviewersAnswer).
	answered := p.Cause == CauseReview && p.Review.ByApp && !s.PullRequest.CommentReviews && p.Review.Claim == reviewerClaim(s, t) &&
		p.Review.Claim != "" && row.Completed != 0 && p.Review.Submitted > row.Completed+answerSkew
	st := &stepping{s: s, at: at}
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
	// A passed task whose work is on main moves nothing at a pull-request event: the event writes the
	// round's record, as S1's pullRequestEvent does (S1's merged-never-back over S3).
	if onMain(t) && stepsPassed(t) {
		return st.s, st.effects
	}
	st.roundAfter(ti, by)
	return st.s, st.effects
}

// pullRequestStep is Step at a pull_request event: the implementing gate's own event, or the widened
// one (S3).
func pullRequestStep(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	if p.Cause == "" {
		return pullRequestEvent(s, at, p)
	}
	return roundEvent(s, at, p)
}
