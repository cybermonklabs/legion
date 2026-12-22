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
	step, _ := stepAt(t, t.At)
	holdsMerge := t.State == TaskHeld && t.Wait == "" && step.Phase == Merging
	return (rerunStanding(t) || holdsMerge) && len(t.Reruns) > 0 && t.Reruns[0] == place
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
	return slices.ContainsFunc(attestationTargets(s.Tasks, t, false), func(id string) bool {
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
			if t.JoinedHead == t.PullHead {
				waiting := false
				for _, place := range stale {
					step := t.Line[place-1]
					read := rowAt(st.s.Rows, t.ID, place, step.Role).Commit
					if forwardDue(t, read) {
						st.readForward(t, read)
						waiting = true
						break
					}
				}
				if waiting {
					continue
				}
			}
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
	if (t.State != TaskRunning && t.State != TaskHeld && t.State != TaskPassed) ||
		t.PullState != PullRequestOpen || onMain(t) || s.Attests && !hasNamedAttestation(s, t) {
		return s, nil
	}
	var testers, reviewers []int64
	for p := int64(1); p <= t.At; p++ {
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
	places = slices.DeleteFunc(places, func(p int64) bool {
		step, _ := stepAt(t, p)
		row := rowAt(s.Rows, t.ID, p, step.Role)
		return row.Completed == 0 || row.Verdict != VerdictPass || row.Commit == "" ||
			(row.Commit != t.PullHead && !carriedTo(t, row.Commit))
	})
	if len(places) == 0 {
		return s, nil
	}
	st := &stepping{s: s, at: at}
	reason := fmt.Sprintf("a new approved version of check %s needs a result", check)
	st.bindMergePull(ti)
	st.bindReruns(ti, reason, places, true)
	if !rerunStanding(t) {
		return st.s, st.effects
	}
	st.tellMerger(ti)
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

// Only the start uses the stale step's place. The task keeps its standing and
// the start uses the reason recorded on that task.
func (st *stepping) oweRerun(ti int) {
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
	words := rerunWords(t, t.RerunWhy)
	if readsCleanupOnly(st.s, t, place) {
		words += "\nThis rerun reads only cleanup another attesting step passed. Do not commit or push."
	}
	st.rerunStart(view, step, claimOf(st.s, t, place), words)
	st.s.Tasks = tasks
}

// A later own attester's pass can advance the read without advancing the
// implementation it attests. At the merge, the replacement moves PassedHead
// first; JoinedHead still names the implementation the cleanup pass read.
func readsCleanupOnly(s State, t Task, place int64) bool {
	if t.PassedHead == "" || t.JoinedHead == "" || t.PassedHead == t.JoinedHead {
		return false
	}
	source, head := t.PassedHead, t.JoinedHead
	if standing(t) == Merging && head != t.PullHead {
		source, head = t.JoinedHead, t.PassedHead
	}
	for _, a := range s.Evidence {
		if a.Task != t.ID || a.Attester != t.ID || a.Position <= place || a.Attempt != t.JoinAttempt ||
			a.SourceHead != source || a.ReadHead != head || a.Verdict != VerdictPass {
			continue
		}
		step, ok := stepAt(t, a.Position)
		if !ok || !step.Attests {
			continue
		}
		run, ran := entryRun(s.Runs, t.ID, a.Position, step.Role)
		if ran && run.Entry == a.Entry {
			return true
		}
	}
	return false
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
	t.Reruns, t.RerunWhy = []int64{place}, pr.ResetWhy
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	return t
}

// A pass can go stale before its task enters the merge. Start its reruns there.
func (st *stepping) afterEntry(t Task, step LineStep) {
	if step.Phase != Merging {
		return
	}
	ti, _ := taskIndex(st.s.Tasks, t.ID)
	pr := st.s.PullRequest
	if len(t.Reruns) == 0 && pr.Task == t.ID && pr.State == PullRequestOpen && !pr.Approval.Yes &&
		pr.ResetWhy != "" && pr.ResetWhy != approvalRerunUnavailable && pr.ResetWhy != missingPriorApproval {
		st.rerunAgain(ti, pr.ResetWhy, staleMergePlaces(st.s, t, true), true)
		return
	}
	hasReruns := len(t.Reruns) > 0
	if hasReruns {
		st.oweRerun(ti)
	}
	if st.checkMergerApproval(ti) || hasReruns || st.s.PullRequest.ResetWhy == approvalRerunUnavailable {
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
		if t.State == TaskPassed && worked.Commit != "" && carriedTo(t, worked.Commit) {
			t.JoinedHead = t.PullHead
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
	st.oweRerun(ti)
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

// forwardAnswered acts on the open entry that asked for this exact comparison.
// A comparison of an earlier pass cannot wake or replace a different run.
func forwardAnswered(s State, at core.Time, read ReadForward) (State, []Effect) {
	ti, ok := taskIndex(s.Tasks, read.Task)
	if !ok || s.Lingers || s.OutOfWorkflow {
		return s, nil
	}
	t, pr, waiter := s.Tasks[ti], s.PullRequest, read.Rerun
	if waiter.Entry == 0 || !rerunWaits(t, waiter.Place) || onMain(t) ||
		pr.Task != t.ID || pr.State != PullRequestOpen || pr.Head != read.To || t.PullHead != read.To {
		return s, nil
	}
	run, ok := entryRun(s.Runs, t.ID, waiter.Place, waiter.Role)
	if !ok || run.Entry != waiter.Entry || run.Claim != waiter.Claim || !rerunEntryRaised(s, t, waiter.Place, run) ||
		!slices.Contains(s.OpenRuns, OpenRun{Generation: s.Generation, Task: t.ID, Place: waiter.Place,
			Role: waiter.Role, Claim: waiter.Claim, Entry: waiter.Entry}) {
		return s, nil
	}
	carries, decided := forwardDecision(t, read.From)
	if !decided {
		return s, nil
	}
	st := &stepping{s: s, at: at}
	if carries {
		st.emit(Effect{Kind: EffectTell, Tell: Tell{Task: t.ID, Role: waiter.Role, Claim: waiter.Claim,
			Why: fmt.Sprintf("Only forward merges lead from %s to %s for task %s. Retry the same completion at %s if this entry is still current. Do not change the report.", read.From, read.To, t.ID, read.From)}})
	} else {
		var stale []int64
		if t.State == TaskPassed {
			stale = stalePassPlaces(s, t, read.To)
		} else {
			stale = staleMergePlaces(s, t, true)
		}
		const reason = "the head changed without a forward merge of main"
		st.s.PullRequest.Approval, st.s.PullRequest.ResetWhy = Approval{}, reason
		st.resetRerunHead(ti, read.To, reason, stale, true)
	}
	return st.s, st.effects
}

func (st *stepping) resetRerunHead(ti int, head, why string, stale []int64, newCode bool) {
	t := st.s.Tasks[ti]
	if len(stale) == 0 {
		stale = t.Reruns
	}
	t = st.replacedWorkHead(t, head, stale, newCode)
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.rerunAgain(ti, why, stale, newCode)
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
	t = boundToOwn(t)
	stale := staleMergePlaces(st.s, t, newCode)
	t = st.replacedWorkHead(t, pr.Head, stale, newCode)
	st.s.Tasks = putTask(st.s.Tasks, ti, t)
	st.s.PullRequest.Approval, st.s.PullRequest.ResetWhy = Approval{}, why
	if place := rolePlace(t, Reviewer); place != 0 {
		if row, ok := rowOf(st.s.Rows, t.ID, place, Reviewer); ok && row.Decision.State != "" {
			row.Decision = takenBack(row.Decision)
			st.s.Rows = putRow(st.s.Rows, row)
		}
	}
	st.bindReruns(ti, why, stale, newCode)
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
		return w.Task == t.ID && slices.Contains(t.Reruns, w.Place)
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
		st.resetRerunHead(ti, e.new.Head, why, staleMergePlaces(st.s, t, testing), testing)
	}
}

// Owner acceptance follows work changes, not a new review of the same code.
func staleMergePlaces(s State, t Task, newCode bool) []int64 {
	stale := stalePlaces(s, t, newCode)
	if newCode {
		for i, step := range t.Line {
			place := int64(i + 1)
			if place >= t.At {
				break
			}
			if step.Phase == Accepting {
				stale = append(stale, place)
			}
		}
	}
	return stale
}

// New work replaces the task's own source, not the heads of its inputs.
func (st *stepping) replacedWorkHead(t Task, head string, stale []int64, newCode bool) Task {
	if newCode && head != "" && len(stale) != 0 && st.s.Attests && implements(t) {
		t.PassedHead, t.PassedHeadOnMain = head, false
	}
	return t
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
// read itself. A task waiting for verification cannot advance its round.
func (st *stepping) roundAfter(ti int, by string) {
	if t := st.s.Tasks[ti]; roundStands(t) && !st.s.Lingers {
		place := rolePlace(t, Reviewer)
		row := rowAt(st.s.Rows, t.ID, place, Reviewer)
		pr := st.s.PullRequest
		readEnds := by == CauseMergeState && pr.Task == t.ID && deferredFor(row, pr) &&
			(pr.Mergeability == MergeabilityMergeable ||
				conflictRound(pr) && pr.Mergeability == MergeabilityConflicting && pr.HeadChecks == HeadChecksConcluded)
		if readEnds {
			st.s.Rows = putRow(st.s.Rows, withoutDeferred(row))
		}
		row = rowAt(st.s.Rows, t.ID, place, Reviewer)
		if t.Wait == WaitVerifying {
			if r := reviewRound(st.s, t, row, st.at); readEnds && r.outcome == roundStuck {
				st.tellStuck(t, row, r, summaryOf(by))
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
				Head: row.Commit, Verdict: row.Verdict, Summary: row.Summary, Body: row.Report}, ended, worked, 0)
		}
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
		st := &stepping{s: s, at: at}
		st.deferredReviewExpired(t, p.PullRequest, at)
		return st.s, st.effects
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
			t = st.replacedWorkHead(t, p.PullRequest.Head, stale, true)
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

// pullRequestStep applies a pull request event of task p.Task: first the rule for a replacement
// pull request at the task's merge (resetForReplacement), whatever the event's cause, so that no
// later rule of the event reads the approval or the reruns of the pull request the replacement
// replaced; then the implementing gate for an event with no cause (pullRequestEvent), else the
// round's (roundEvent).
func pullRequestStep(s State, at core.Time, p PullRequestEvent) (State, []Effect) {
	if p.Cause == CauseReview {
		return s, nil
	}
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
