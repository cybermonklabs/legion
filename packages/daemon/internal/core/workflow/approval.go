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
// The task itself stays at its merge and waits for nothing: every task is kept as it stood.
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
	tasks := slices.Clone(st.s.Tasks)
	view := t
	view.At = place
	st.rerunStart(view, step, claimOf(st.s, t, place), rerunWords(t, why))
	st.s.Tasks = tasks
}

// holdWhy is why the merger holds (A8).
func holdWhy(a Approval, t Task, head string) string {
	switch {
	case a.State == ApprovalPending:
		return fmt.Sprintf("the comparison of the forward merge from %s to %s has no answer yet", a.Head, head)
	case a.State == ApprovalEnded:
		return fmt.Sprintf("its approval ended (%s); the stale steps run again", a.Why)
	case len(t.Reruns) > 0:
		return "a step whose pass went stale runs again"
	}
	return fmt.Sprintf("its approval of %s does not stand at head %s", a.Head, head)
}

// tellMerger tells the merger of the task at ti, standing at its merge, what it may merge: the head
// its approval stands at, the end of the carry chain, once no stale step runs again; else to hold
// (A8 and Q7; LEGION, 2026-12-17 22:40Z, point 4 at 23:31Z). It is told once for each head and status
// (Approval.Told).
func (st *stepping) tellMerger(ti int) {
	t := st.s.Tasks[ti]
	pr := st.s.PullRequest
	a := pr.Approval
	if standing(t) != Merging || a.Head == "" || pr.State != PullRequestOpen {
		return
	}
	merges := a.State == "" && len(t.Reruns) == 0 && (a.Head == pr.Head || carriedTo(pr, a.Head))
	status := "hold"
	if merges {
		status = "merge"
	}
	told := status + "@" + pr.Head
	if a.Told == told {
		return
	}
	st.s.PullRequest.Approval.Told = told
	merger := claimOf(st.s, t, t.At)
	if merger == "" {
		return
	}
	words := mergeHoldWords(pr, holdWhy(a, t, pr.Head))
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
	st.oweRerun(ti, st.s.PullRequest.Approval.Why)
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
// 2026-12-17 23:31Z, point 2): its run ends passed, it leaves the task's reruns, and the next stale
// step runs, or with none left the merger is told (A8).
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
	worked.Result = ResultPassed
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
	st.oweRerun(ti, st.s.PullRequest.Approval.Why)
	st.tellMerger(ti)
}

// comparisonSubject is the subject of the comparison obligation of pr (Q4).
func comparisonSubject(issue string, pr PullRequest) string {
	return fmt.Sprintf("%s/%s#%d/comparison", issue, pr.Repo, pr.Number)
}

// mootComparison withdraws the approval's open comparison, by by.
func (st *stepping) mootComparison(by core.Withdrawal) {
	a := st.s.PullRequest.Approval
	if a.Asked == 0 {
		return
	}
	st.emit(Effect{Kind: EffectMoot, Moot: core.Moot{Kind: ObligationComparison,
		Subject: comparisonSubject(st.s.Issue, st.s.PullRequest), Episode: a.Asked, By: by}})
	st.s.PullRequest.Approval.Asked = 0
}

// endApproval ends the approval of the task at ti, why (A5, INFRA-3570 R13). Its open comparison is
// withdrawn. The steps of stale join the task's reruns; where the task stands at its merge and none
// ran, the first runs again in place (A6, LEGION's Q2, Q3, Q9 and points 1-3 of 23:31Z), and the
// merger is told to hold (A8). An ended approval moves no work back (R13: "That step runs again at
// the new head while the task stays at its merge").
func (st *stepping) endApproval(ti int, why string, stale []int64) {
	a := st.s.PullRequest.Approval
	if a.Head == "" || a.State == ApprovalEnded {
		return
	}
	st.mootComparison(core.NoLongerWanted)
	st.s.PullRequest.Approval.State, st.s.PullRequest.Approval.Why = ApprovalEnded, why
	t := st.s.Tasks[ti]
	idle := len(t.Reruns) == 0
	t.Reruns = joinReruns(t, stale)
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	if idle {
		st.oweRerun(ti, why)
	}
	st.tellMerger(ti)
}

// approvalCurrent says whether the decision of t's review step stands for the approval record: it
// approves the record's head.
func approvalCurrent(s State, t Task) bool {
	d := rowAt(s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer).Decision
	a := s.PullRequest.Approval
	return a.Head != "" && d.State == DecisionApproved && d.Head == a.Head
}

// approvalOnHead moves the approval at a change of the task's own pull request (A3, A4, A5(a),
// A5(b)): a change of base ends it; a new head back at the approved one stands; any other new head
// waits for the comparison of a forward merge from the approved head (R13: "The approval reads
// pending while the comparison of a forward merge runs"), asked once for that head and opened as its
// obligation (Q4), the earlier one withdrawn as superseded.
func (st *stepping) approvalOnHead(ti int) {
	t := st.s.Tasks[ti]
	pr := st.s.PullRequest
	a := pr.Approval
	if a.State == ApprovalEnded || !approvalCurrent(st.s, t) {
		return
	}
	if a.Base != "" && pr.Base != "" && pr.Base != a.Base {
		st.endApproval(ti, "the pull request's base changed", stalePlaces(st.s, t, false))
		return
	}
	if pr.State != PullRequestOpen || pr.Head == "" || pr.Head == a.At {
		return
	}
	st.mootComparison(core.EntrySuperseded)
	if pr.Head == a.Head {
		st.s.PullRequest.Approval.State, st.s.PullRequest.Approval.At = "", pr.Head
		st.tellMerger(ti)
		return
	}
	id := st.emit(Effect{Kind: EffectReadForward, Forward: ForwardAnswer{Repo: pr.Repo, Number: pr.Number, From: a.Head,
		Head: pr.Head, Base: a.Base}})
	st.emit(Effect{Kind: EffectOpen, Open: core.Open{Kind: ObligationComparison, Subject: comparisonSubject(st.s.Issue, pr),
		Episode: int64(id), Owner: st.s.Owner, WorkLimit: core.ComparisonBound}})
	st.s.PullRequest.Approval.State, st.s.PullRequest.Approval.At, st.s.PullRequest.Approval.Asked = ApprovalPending, pr.Head, int64(id)
	st.tellMerger(ti)
}

// forwardOn takes the comparison's answer (A3, A4, A5(a), A5(e); LEGION's Q1, Q4 and N7). An answer
// of another comparison, or one no read gave, changes nothing: the approval stays pending, and its
// obligation tells the issue's architect at its work point (R7). A read that answered closes the
// obligation. Every commit the base lacks a forward merge, none by the approver, carries the
// approval to the head; else it ends, the review steps stale for the approver's own commit and the
// testing and review steps for a commit that is no forward merge (Q9).
func (st *stepping) forwardOn(ti int, f ForwardAnswer) {
	pr := st.s.PullRequest
	a := pr.Approval
	if f.Repo != pr.Repo || f.Number != pr.Number || a.State != ApprovalPending || f.From != a.Head ||
		f.Head != a.At || f.Head != pr.Head || f.Base != a.Base || !f.Read {
		return
	}
	st.emit(Effect{Kind: EffectClose, Close: core.Close{Kind: ObligationComparison, Subject: comparisonSubject(st.s.Issue, pr),
		Episode: a.Asked, Outcome: core.Answered}})
	st.s.PullRequest.Approval.Asked = 0
	t := st.s.Tasks[ti]
	switch {
	case f.Carries && !slices.Contains(f.Authors, a.Approver):
		st.s.PullRequest.Approval.State = ""
		st.tellMerger(ti)
	case f.Carries:
		st.endApproval(ti, "a commit by the agent that approved", stalePlaces(st.s, t, false))
	default:
		st.endApproval(ti, "a commit that is no forward merge", stalePlaces(st.s, t, true))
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

// startApproval starts the approval a review that decides a round gives the task's own pull request
// (A1): its head, base, review, approver (the claim of the step's agent, or a person's login:
// LEGION's N7, Q8), and the entry of its run. A request for changes ends the approval it follows
// (A5(d)).
func (st *stepping) startApproval(d ReviewDecision, rv Review) {
	pr := st.s.PullRequest
	switch {
	case d.State == DecisionApproved:
		st.mootComparison(core.EntrySuperseded)
		base := rv.Base
		if base == "" {
			base = pr.Base
		}
		approver := rv.Author
		if rv.ByApp {
			approver = rv.Claim
		}
		st.s.PullRequest.Approval = Approval{Head: d.Head, Base: base, Review: rv.ID, Approver: approver, Person: !rv.ByApp,
			Entry: d.Entry, At: d.Head}
	case pr.Approval.Head != "" && pr.Approval.State != ApprovalEnded:
		st.mootComparison(core.NoLongerWanted)
		st.s.PullRequest.Approval.State, st.s.PullRequest.Approval.Why = ApprovalEnded, "a request for changes"
	}
}

// decideEach writes the decision d of a review rv on each pull request of the round it decides
// (INFRA-3570 spec v109, R27, "A review round"; the engine's decideEach): on the reviewed pull
// request itself, and on each other pull request of the round at the head it was given at. The
// task's own is the review step's row's, where Legion's own review of the entry that stands also
// moves the commit the step read (R11; R27, "The commit that a review read"). Told marks stay with
// the run.
func (st *stepping) decideEach(t Task, rv Review, d ReviewDecision, own bool, li int, linked bool, entry Run) {
	shares := func(other PullRequest) bool {
		return d.Head != "" && other.State == PullRequestOpen && other.Head == d.Head
	}
	if own || shares(st.s.PullRequest) {
		row := rowAt(st.s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer)
		row.Decision = withToldOf(d, row.Decision)
		if own && rv.ByApp && rv.Entry != 0 && rv.Entry == entry.Entry {
			row.ReviewedHead = rv.Head
			row.Reviews = putReviewRead(row.Reviews, ReviewRead{Claim: rv.Claim, Head: rv.Head, Entry: rv.Entry})
		}
		st.s.Rows = putRow(st.s.Rows, row)
	}
	var decided []PullRequest
	for i, other := range st.s.Linked {
		if linked && i == li || shares(other) {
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
	// A dismissal takes back the decisions its review gave and ends the approval it gave (A5(c); Q3:
	// "GitHub's stale-review dismissal included").
	if rv.State == "dismissed" {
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
		if own && st.s.PullRequest.Approval.Review == rv.ID {
			st.endApproval(ti, "the approving review was dismissed", stalePlaces(st.s, t, false))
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
	if !rv.ByApp && entry.RaisedAt != 0 && rv.Submitted+answerSkew < entry.RaisedAt {
		return
	}
	if !reviewFresh(pr, rv) {
		return
	}
	consume()
	// Who decides: the review Legion posted for the step's agent at the head its record holds, or a
	// person with write access (R27, "Who decides"). Legion's own posted at a head the pull request
	// has left is set aside at that head, and the round's undecided notice names it.
	if rv.ByApp {
		if reviewer := reviewerClaim(st.s, t); reviewer == "" || rv.Claim != reviewer {
			return
		}
		if rv.Head != pr.Head {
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
	// After the round, at the merge: a request for changes ends the approval and returns the task as
	// R24 says (A5(d); Q2: "that return leaves the merge, and the open retro keeps running"); any other
	// review decides nothing (N8). On work already on main it sends nothing back: the reviewer is told
	// the failure is main's (S1's merged-never-back over S3; LEGION 22:52Z).
	if !roundStands(t) {
		a := st.s.PullRequest.Approval
		if own && rv.State == DecisionChangesRequested && standing(t) == Merging && a.Head != "" && a.State != ApprovalEnded {
			if onMain(t) {
				st.tellRejection(t, rowAt(st.s.Rows, t.ID, place, Reviewer), 0)
				return
			}
			st.startApproval(ReviewDecision{}, rv)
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
	if own || d.Head != "" && st.s.PullRequest.State == PullRequestOpen && st.s.PullRequest.Head == d.Head {
		st.startApproval(d, rv)
	}
}

// changeOn takes a change of a pull request of the task, as the event carries it: the task's own
// (ownPullRequest, which the core derives from State.PullRequest; S1) takes the place of the
// state's, the fields the core alone writes kept (its approval and the reviews it consumed, LEGION's
// Q5), and moves its approval (approvalOnHead); a linked one takes its place among Linked, its
// decision kept and taken back where it no longer stands at the head (INFRA-3570 spec v109, R27,
// "Linked pull requests"; N5).
func (st *stepping) changeOn(ti int, p PullRequestEvent) {
	pr := p.PullRequest
	if ownPullRequest(st.s, pr) {
		old := st.s.PullRequest
		pr.Approval, pr.SeenAt, pr.SeenID = old.Approval, old.SeenAt, old.SeenID
		st.s.PullRequest = pr
		st.approvalOnHead(ti)
		return
	}
	li, found := linkedIndex(st.s.Linked, pr.Repo, pr.Number)
	if !found {
		return
	}
	old := st.s.Linked[li]
	pr.Decision, pr.SeenAt, pr.SeenID = old.Decision, old.SeenAt, old.SeenID
	if pr.Decision.State != "" && !approvalStands(pr, pr.Decision.Head) {
		pr.Decision = takenBack(pr.Decision)
	}
	st.s.Linked = slices.Clone(st.s.Linked)
	st.s.Linked[li] = pr
}

// waitOnGitHub asks, where the round of the task at ti waits on GitHub's merge state (roundWaits),
// the read of its pull request's merge state (read_merge_state, which the daemon's ladder carries;
// INFRA-3570 spec v109, R27, "A report at a conflicting head" and "The wait on GitHub"; N1 and N11).
// It opens no obligation of its own: the round's own obligation (openRound) bounds the wait.
func (st *stepping) waitOnGitHub(ti int) {
	if roundWaits(st.s, st.s.Tasks[ti]) {
		st.emit(Effect{Kind: EffectReadMergeState, Read: PullRequestKey{Repo: st.s.PullRequest.Repo, Number: st.s.PullRequest.Number}})
	}
}

// roundAfter settles, after a pull-request event, the round of the task at ti where it stands
// (INFRA-3570 spec v109, R27; the engine's re-ask of the round at each fact), with by the fact's
// summary, and its wait on GitHub follows (N1). A read of GitHub's merge state that GitHub would merge
// from, or that confirms the conflict with the head's checks concluded, ends a deferred technical
// read first (R27, "A report at a conflicting head"), so the round tells its undecided notice once.
func (st *stepping) roundAfter(ti int, by string) {
	if t := st.s.Tasks[ti]; roundStands(t) && !st.s.Lingers {
		place := rolePlace(t, Reviewer)
		row := rowAt(st.s.Rows, t.ID, place, Reviewer)
		pr := st.s.PullRequest
		if by == CauseMergeState && deferredFor(row, pr) &&
			(pr.Mergeability == MergeabilityMergeable || conflictRound(pr) && pr.HeadChecks == HeadChecksConcluded) {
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
		st.settleRound(ti, row, by, st.at, Handoff{Word: word, Version: row.Version, Role: row.Role, Session: row.Session,
			Head: row.Commit, Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked)
	}
	st.waitOnGitHub(ti)
}

// roundEvent takes the widened pull_request event (S3). At implementing, a change of the task's own
// pull request is the implementing gate's, as before (pullRequestEvent). Elsewhere the review event,
// the comparison's answer or the change applies, then the round settles (roundAfter).
func roundEvent(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	ti, found := taskIndex(s.Tasks, p.Task)
	if !found {
		return s, nil
	}
	t := s.Tasks[ti]
	if standing(t) == Implementing && p.Cause != CauseReview && p.Cause != CauseForward {
		return pullRequestEvent(s, at, p)
	}
	row := rowAt(s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer)
	// The reviewer's own review given after its report is its answer (R27, "A stuck round"; the
	// engine's reviewersAnswer).
	answered := p.Cause == CauseReview && p.Review.ByApp && p.Review.Claim == reviewerClaim(s, t) &&
		p.Review.Claim != "" && row.Completed != 0 && p.Review.Submitted > row.Completed+answerSkew
	st := &stepping{s: s, at: at}
	by := p.Cause
	switch p.Cause {
	case CauseReview:
		st.reviewOn(ti, p.Review)
		by = byOtherReview
		if answered {
			by = byAnswer
		}
	case CauseForward:
		st.forwardOn(ti, p.Forward)
		by = byComparison
	default:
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
