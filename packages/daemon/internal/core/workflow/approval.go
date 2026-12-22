package workflow

import (
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

func rerunStanding(t Task) bool {
	return t.Wait == "" && (t.State == TaskRunning && standing(t) == Merging ||
		t.State == TaskPassed && !Merges(t))
}

func rerunWaits(t Task, place int64) bool {
	return rerunStanding(t) && len(t.Reruns) > 0 && t.Reruns[0] == place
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

func mergePlace(t Task) int64 {
	return int64(slices.IndexFunc(t.Line, func(step LineStep) bool { return step.Phase == Merging })) + 1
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
		return typedStaleStep(step, testing)
	}, t.Line))
}

func typedStaleStep(step LineStep, testing bool) bool {
	return !step.Owner && step.Phase != Accepting &&
		(step.Phase == Reviewing || step.Type == TypeReview || testing && (step.Phase == Testing || step.Type == TypeTesting))
}

func hasNamedAttestation(s State, t Task) bool {
	if implements(t) {
		return true
	}
	return slices.ContainsFunc(namedAttestationTargets(s.Tasks, t, false), func(id string) bool {
		input, found := taskOf(s.Tasks, id)
		return found && !input.EndedUnmerged
	})
}

// Only a step that attests work can lose its pass at the merge.
func gateStalePlaces(s State, t Task, testing bool) []int64 {
	if !hasNamedAttestation(s, t) {
		return nil
	}
	var places []int64
	merge := mergePlace(t)
	for i, step := range t.Line {
		p := int64(i + 1)
		if p < merge && step.Attests && typedStaleStep(step, testing) {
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

// A passed task still supplies its head to its dependents while its stale attesters run.
func (st *stepping) owePassedReruns() {
	for ti, t := range st.s.Tasks {
		if t.State != TaskPassed || !rerunStanding(t) || onMain(t) || len(t.Reruns) != 0 || t.JoinedHead == "" {
			continue
		}
		if stale := stalePassPlaces(st.s, t, t.JoinedHead); len(stale) != 0 {
			st.rerunAgain(ti, "its later step passed at a new head", stale, false)
		}
	}
}

func stalePassPlaces(s State, t Task, head string) []int64 {
	if !hasNamedAttestation(s, t) {
		return nil
	}
	var stale []int64
	for p := int64(1); p <= t.At; p++ {
		step, ok := stepAt(t, p)
		if !ok || !step.Attests {
			continue
		}
		pass := rowAt(s.Rows, t.ID, p, step.Role)
		if pass.Verdict == VerdictPass && pass.Completed != 0 && pass.Commit != "" &&
			pass.Commit != head && !(head == t.PullHead && carriedTo(t, pass.Commit)) {
			stale = append(stale, p)
		}
	}
	return stale
}

// A changed check invalidates the step that decided it, not the owner's acceptance of the code.
func staleCheck(s State, at core.Time, task, check string) (State, []Effect) {
	ti, found := taskIndex(s.Tasks, task)
	if !found || s.Lingers || s.OutOfWorkflow {
		return s, nil
	}
	t := s.Tasks[ti]
	if !rerunStanding(t) || standing(t) != Merging || t.PullState != PullRequestOpen || onMain(t) ||
		s.Attests && !hasNamedAttestation(s, t) {
		return s, nil
	}
	var testers, reviewers []int64
	for p := int64(1); p < t.At; p++ {
		step, _ := stepAt(t, p)
		if !typedStaleStep(step, true) || s.Attests && !step.Attests {
			continue
		}
		if step.Phase == Testing || step.Type == TypeTesting {
			testers = append(testers, p)
		} else {
			reviewers = append(reviewers, p)
		}
	}
	places := testers
	if len(places) == 0 {
		places = reviewers
	}
	if len(places) == 0 {
		return s, nil
	}
	st := &stepping{s: s, at: at}
	reason := fmt.Sprintf("a new approved version of check %s needs a result", check)
	st.rerunAgain(ti, reason, places, true)
	st.tellMergerApproval(ti)
	return st.s, st.effects
}

// The held start belongs to the stale step's place, not the merge.
func (st *stepping) holdRerun(view Task, step LineStep, claim, reason string) {
	// A rerun can be superseded before it reports. Keep the previous pass until then.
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

// Only the start uses the stale step's place; the task keeps its standing.
func (st *stepping) oweRerun(ti int, why string) {
	t := st.s.Tasks[ti]
	if len(t.Reruns) == 0 {
		return
	}
	place := t.Reruns[0]
	step, ok := stepAt(t, place)
	if !ok || !rerunStanding(t) {
		return
	}
	if step.Phase == Accepting {
		claim := claimOf(st.s, t, place)
		st.s.Rows = putRow(st.s.Rows, Row{Task: t.ID, Place: place, Role: step.Role, Claim: claim})
		st.s.Runs = putRun(st.s.Runs, Run{Task: t.ID, Place: place, Role: step.Role, Claim: claim})
		st.owe(EffectOweTask, Owe{Task: t.ID, Place: place, Role: step.Role, Claim: claim, Phase: Accepting,
			Reason: fmt.Sprintf("Accept the new head %s before task %s merges.", t.PullHead, t.ID)})
		return
	}
	st.forgetRunningAgent(t.ID)
	tasks := slices.Clone(st.s.Tasks)
	view := t
	view.At = place
	st.rerunStart(view, step, claimOf(st.s, t, place), rerunWords(t, why))
	st.s.Tasks = tasks
}

const (
	approvalRerunUnavailable = "no reviewer step can run again before this merge"
	missingPriorApproval     = "no recorded approval names the prior head"
)

// An approval can be missing without ever having been reset, so the reason is optional.
func holdWhy(pr PullRequest, needsReview bool) string {
	if !needsReview || pr.Approval.Yes {
		return "a step whose pass went stale runs again"
	}
	if pr.ResetWhy == approvalRerunUnavailable {
		return pr.ResetWhy
	}
	why := ""
	if pr.ResetWhy != "" {
		why = " (" + pr.ResetWhy + ")"
	}
	return "its approval reads no" + why + "; a review that approves the head sets it to yes"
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
	if standing(t) != Merging || pr.State != PullRequestOpen || pr.Task != t.ID {
		return
	}
	needsReview := mergeReviewPlace(st.s, t) != 0
	// A pre-upgrade task already at this head has no saved approval. A fact
	// that leaves no rerun owed must not give its merger a hold it cannot lift.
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
		words = mergeHoldWords(pr, holdWhy(pr, needsReview))
	}
	if reviewStuck {
		st.emit(Effect{Kind: EffectNotice, Notice: Notice{To: st.s.Owner, Kind: NoticeReviewStuck, Task: t.ID,
			Place: t.At, Why: words}})
	}
	if merger != "" {
		st.emit(Effect{Kind: EffectRoleMessage, Message: Message{To: merger, Role: Merger, Body: words}})
	}
}

func (st *stepping) prepareDeferredApprovalRerun(ti int, t Task) Task {
	pr := st.s.PullRequest
	if t.State != TaskRunning || standing(t) != Merging || len(t.Reruns) != 0 ||
		pr.Task != t.ID || pr.Approval.Yes || pr.ResetWhy != missingPriorApproval ||
		(pr.State != PullRequestOpen && pr.State != PullRequestMerged) {
		return t
	}
	place, eligible := legacyReviewPlace(st.s, t, mergePlace(t))
	if place == 0 {
		return t
	}
	if !eligible {
		st.markApprovalRerunUnavailable()
		return t
	}
	t.Reruns = []int64{place}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	return t
}

// A pass can go stale before a task enters its merge.
func (st *stepping) afterEntry(t Task, step LineStep) {
	if step.Phase != Merging {
		return
	}
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	hasReruns := len(t.Reruns) > 0
	if hasReruns {
		st.oweRerun(ti, st.s.PullRequest.ResetWhy)
	}
	if st.checkMergerApproval(ti) || hasReruns || st.s.PullRequest.ResetWhy == approvalRerunUnavailable {
		st.tellMergerApproval(ti)
	}
}

// Returning from the merge runs the steps again in line, so their in-place starts no longer apply.
func (st *stepping) clearReruns(ti int) {
	t := st.s.Tasks[ti]
	t.Reruns = nil
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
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
		t.Reruns = nil
		if t.State == TaskPassed && worked.Commit != "" && worked.Commit == t.PullHead {
			t.JoinedHead = worked.Commit
		}
	}
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.forgetRunningAgent(t.ID)
	worked.Result = ResultPassed
	st.emit(Effect{Kind: EffectEndStep, Step: worked})
	if step, ok := stepAt(t, t.At); ok && step.Phase == Merging && takesMergeNow(st.s, t) {
		st.takeMerge(t, step, claimOf(st.s, t, t.At), Notice{})
		return
	}
	st.oweRerun(ti, st.s.PullRequest.ResetWhy)
	st.tellMerger(ti)
}

// ownEvent carries the head change the engine classified as new work or a merge of main.
type ownEvent struct {
	old, new PullRequest
	work     bool
}

// ReviewDismissed identifies a GitHub review dismissal.
const ReviewDismissed = "dismissed"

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

// Keep a delivered start only if it can report on the head that still stands.
// Read whether it was delivered before withdrawing any owed or held start; otherwise
// the earlier run could be mistaken for the replacement.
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
		return w.Task == t.ID && slices.Contains(t.Reruns, w.Place)
	}, core.EntrySuperseded)
}

// A non-forward change at the merge makes the old passes stale even if they
// already lack an approval. A dismissal without an approval has nothing to reset.
func (st *stepping) resetOn(ti int, e ownEvent) {
	why, testing, ok := resetBy(e)
	if !ok {
		return
	}
	t := st.s.Tasks[ti]
	atMerge := standing(t) == Merging
	if st.s.PullRequest.Approval.Yes {
		st.s.PullRequest.Approval, st.s.PullRequest.ResetWhy = Approval{}, why
	} else if !testing || !atMerge {
		return
	} else if st.s.PullRequest.ResetWhy == "" {
		st.s.PullRequest.ResetWhy = why
	}
	if atMerge {
		stale := stalePlaces(st.s, t, testing)
		if len(stale) != 0 && st.s.Attests && implements(t) && rerunStanding(t) && e.new.Head != "" {
			// A rewrite replaces the task's own work. The old evidence still names
			// the old head. While the stale steps run, the task stays at its merge
			// and cannot pass there on that evidence.
			t.PassedHead, t.PassedHeadOnMain = e.new.Head, false
			st.s.Tasks = putTask(st.s.Tasks, ti, t)
		}
		for p := int64(1); p < t.At; p++ {
			step, _ := stepAt(t, p)
			if step.Phase == Accepting {
				stale = append(stale, p)
			}
		}
		st.rerunAgain(ti, st.s.PullRequest.ResetWhy, stale, testing)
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
	if pr.Task != t.ID || !pr.Approval.Yes || slices.ContainsFunc(st.s.Rows, func(row Row) bool {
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
	if t, old := st.s.Tasks[ti], st.s.PullRequest; pr.Task == t.ID && old.Task == t.ID && st.s.OwnsPullRequest(pr) {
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

func mergeReviewPlace(s State, t Task) int64 {
	place := rolePlace(t, Reviewer)
	if s.Attests {
		if step, ok := stepAt(t, place); !ok || !step.Attests || !hasNamedAttestation(s, t) {
			return 0
		}
	}
	return place
}

func legacyReviewPlace(s State, t Task, merge int64) (int64, bool) {
	place := mergeReviewPlace(s, t)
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
	if pr.Task != t.ID || pr.State != PullRequestOpen || pr.Approval.Yes {
		return
	}
	atMerge, merge := standing(t) == Merging, mergePlace(t)
	place, eligible := legacyReviewPlace(st.s, t, merge)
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

// Settle the round from the updated record. A decisive answer ends a deferred
// technical read before deciding what notice to tell. The engine asks for the
// read itself, so the core does not ask for it here too.
func (st *stepping) roundAfter(ti int, by string) {
	if t := st.s.Tasks[ti]; roundStands(t) && !st.s.Lingers {
		place := rolePlace(t, Reviewer)
		row := rowAt(st.s.Rows, t.ID, place, Reviewer)
		pr := st.s.PullRequest
		if by == CauseMergeState && pr.Task == t.ID && deferredFor(row, pr) &&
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
			Head: row.Commit, Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked, 0)
	}
	st.endRound(ti)
}

// roundEvent updates the pull request facts the review round reads. GitHub reviews cannot change
// the verdict, including while the round waits on an independent merge-state read.
func roundEvent(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	if p.Cause == CauseReview {
		return s, nil
	}
	ti, found := taskIndex(s.Tasks, p.Task)
	if !found {
		return s, nil
	}
	t := s.Tasks[ti]
	if p.Cause == CauseDeferredReviewExpired {
		if !s.Lingers && roundStands(t) {
			st := &stepping{s: s, at: at}
			st.tellDeferredReviewExpired(t, rowAt(s.Rows, t.ID, rolePlace(t, Reviewer), Reviewer), at)
			return st.s, st.effects
		}
		return s, nil
	}
	if RoundOnly(p.Cause) && !roundStands(t) && !roundHeld(t) {
		return s, nil
	}
	if t.State == TaskPassed && s.Attests && p.NewWork && rerunStanding(t) && !onMain(t) && !s.Lingers && !s.OutOfWorkflow &&
		p.PullRequest.Task == t.ID && p.PullRequest.State == PullRequestOpen && s.OwnsPullRequest(p.PullRequest) &&
		s.PullRequest.Head != "" && s.PullRequest.Head != p.PullRequest.Head {
		if stale := stalePassPlaces(s, t, p.PullRequest.Head); len(stale) != 0 {
			st := &stepping{s: s, at: at}
			st.changeOn(ti, p)
			t = st.s.Tasks[ti]
			t.PullHead = p.PullRequest.Head
			st.s.Tasks = putTask(st.s.Tasks, ti, t)
			st.rerunAgain(ti, "new work arrived after its last step passed", stale, true)
			return st.s, st.effects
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

func pullRequestStep(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	if p.Cause == "" {
		return pullRequestEvent(s, at, p)
	}
	return roundEvent(s, at, p)
}
