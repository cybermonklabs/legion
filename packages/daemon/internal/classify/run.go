package classify

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// maxRunSteps bounds a head run: a run longer than this is cut to its newest maxRunSteps steps,
// its anchor moving to the judgement before the first head among them still waiting, and the run
// closing when none of them waits. A run stays open only while a head in it waits for a push of
// its move, and GitHub sends every push, so a run reaches the bound only when a push webhook is
// lost for good, or each of more than this many facts arrives before the push it waits for; the
// heads cut from it keep the judgement the last replay gave them, and no later push replays them.
// The run lets a push go only when the record's own bound does (ApplyPush), so a head whose push
// arrived first is never cut loose from it, however many heads follow one lost push.
const maxRunSteps = 32

// A head run (record.PullRequest.Run) makes the moves made and the CI settlement that stands the
// same in every order GitHub delivers a pull request's pushes, heads and settlements in. A head
// that arrives before every push of its move is recorded opens one: its anchor is the judgement
// before that head, and every fact applied while it is open is a step - a head, a settlement, or
// a reopen. Each step and each push recorded meanwhile replays the run (replayRun): the steps
// again, from the anchor, with every push recorded - which is the order in which every push
// arrived before every head. The run closes once every head in it was judged with a chain of
// pushes, and its front - the steps before the first head still waiting - folds into the anchor.
// The replay decides the judgement only; the pull request's own pushes stay as the facts left
// them (AdvancePullRequestHead).

// JudgementChanged says whether the settlement part of a pull request a head run replays differs
// between before and after: a replay that changed it changes which settlement stands for the
// head. A settlement never made (CheckRuns nil) differs from an empty one; the other lists, the
// commit statuses among them, are compared by what they hold, which the store and the run keep in
// either form. GitHub's verdict on merging the head, which the run replays too, is no part of the
// answer: its caller asks only whether a CI settlement now says something else, and the record is
// written whole either way.
func JudgementChanged(before, after record.PullRequest) bool {
	b, a := judgementOf(before), judgementOf(after)
	return b.HeadSHA != a.HeadSHA || b.CheckedHead != a.CheckedHead ||
		!sameItems(b.Failing, a.Failing) || !sameItems(b.Cancelled, a.Cancelled) || !same(b.CheckRuns, a.CheckRuns) ||
		b.Generation != a.Generation || b.Snapshot != a.Snapshot || !sameItems(b.Statuses, a.Statuses)
}

// runStep applies step to pr's open run and replays it.
func runStep(pr record.PullRequest, step record.RunStep) record.PullRequest {
	run := *pr.Run
	run.Steps = append(clone(run.Steps), step)
	pr.Run = &run
	return replayRun(pr)
}

// replayRun replays pr's open run: its steps from its anchor, with the run's pushes - every push
// recorded since the anchor's, in delivery order, two pushes of the same two heads kept apart -
// less every push whose move the anchor had already made: a push delivered after its move was
// judged before the run opened is spent there, as it is when it arrives first, and its move keeps
// it (pushedMoves). A head step arrives by the move its synchronize named (record.RunStep.Before,
// Sender), with the moves late synchronizes named (record.HeadRun.Names) whenever they were
// recorded, each spent by the arrival that took it. The run stays open from its first head judged
// with no chain of pushes, or still waiting for what its synchronize named, its anchor the
// judgement before that head, and closes when there is none; past maxRunSteps its oldest steps
// fold into the anchor too. The pull request keeps its own pushes. What the pull request
// remembers of its settled heads (record.PullRequest.SettledHeads) starts from the anchor's too
// (record.HeadRun.Settled), so each settlement step is weighed against what was settled before it
// (SettlementFor), as it was when it arrived, and never against a later step that an earlier
// replay applied: started from the pull request's own, a step newer for its statuses alone, or
// newer for some checks and older for others, that showed a head again after a reset would show
// nothing (TestTheSecondOfTwoSettlementsOfAHeadIsJudgedAfterAResetAsWithNone, its reset before the
// pushes, fails so).
func replayRun(pr record.PullRequest) record.PullRequest {
	run, live := pr.Run, pr.Pushes
	at := withJudgement(pr, run.Anchor)
	at.SettledHeads = clone(run.Settled)
	at.Pushes, at.Run = clone(run.Pushes), nil
	for _, p := range at.Pushes {
		at.Moves, _ = pushedMoves(at.Moves, p)
	}
	at.Pushes = unspentPushes(at.Pushes, at.Moves, false)
	type state struct {
		judgement record.Judgement
		pushes    []record.ClassifiedPush
		names     []record.Named
		since     time.Time
		settled   []record.Settlement
	}
	names, since := clone(run.Names), run.Since
	before := make([]state, len(run.Steps))
	var unchained []int
	for i, step := range run.Steps {
		before[i] = state{judgementOf(at), clone(at.Pushes), names, since, at.SettledHeads}
		var chained bool
		at, chained, names = applyStep(at, step, names, since)
		if step.Head != "" {
			since = step.SyncedAt
			if !chained {
				unchained = append(unchained, i)
			}
		}
	}
	// GitHub's verdict is its answer about the head the record stands at, with the time that
	// answer was read. A replay that leaves the record there - one replaying a push or a
	// settlement - keeps them whatever the steps below it say, since those moves were judged when
	// they arrived and the answer is of the head above them. A replay that takes the record to a
	// new head judges the move to it like any other (advance), from the verdict the run was
	// anchored with.
	if pr.MergeState != record.MergeStateUnread && at.HeadSHA == pr.HeadSHA {
		at.Mergeability, at.MergeState, at.StateReadAt = pr.Mergeability, pr.MergeState, pr.StateReadAt
		at.ReviewsRequested, at.HeadChecks, at.EvidenceReadAt = pr.ReviewsRequested, pr.HeadChecks, pr.EvidenceReadAt
		at.NullMergeableReads, at.NullMergeableSince = pr.NullMergeableReads, pr.NullMergeableSince
	}
	waiting := len(run.Steps)
	for _, i := range unchained {
		if i >= len(run.Steps)-maxRunSteps {
			waiting = i
			break
		}
	}
	if waiting < len(run.Steps) {
		at.Run = &record.HeadRun{Anchor: before[waiting].judgement, Pushes: before[waiting].pushes, Names: clone(before[waiting].names),
			Since: before[waiting].since, Settled: clone(before[waiting].settled), Steps: clone(run.Steps[waiting:])}
	}
	at.Pushes = unspentPushes(live, at.Moves, false)
	return at
}

// applyStep applies one step of a head run with the run's named moves and GitHub's clock of the
// head before it (since), says, for a head, whether a chain of pushes led to it with nothing left to
// wait for (advance) - any other step is chained - and returns the named moves the step left.
func applyStep(pr record.PullRequest, step record.RunStep, names []record.Named, since time.Time) (record.PullRequest, bool, []record.Named) {
	switch {
	case step.Head != "":
		return advance(pr, Arrival{Before: step.Before, Sender: step.Sender, At: step.SyncedAt, Since: since, ActivityID: step.ActivityID}, step.Head, names)
	case step.Settlement != nil:
		pr, _ = settle(pr, candidateOf(*step.Settlement))
	case step.Reopened:
		pr.CheckedHead, pr.Failing, pr.Cancelled, pr.CheckRuns, pr.Generation, pr.Snapshot = "", []string{}, nil, nil, 0, ""
		pr.Statuses = nil
	}
	return pr, true, names
}

// nameActivityArrival binds a recovered direct push to the run's latest unnamed arrival.
// The activity must fit between the two observed heads. An ordinary webhook has no
// activity identity and cannot name an arrival this way.
func nameActivityArrival(run *record.HeadRun, push record.ClassifiedPush) {
	if push.Sender == "" || push.ActivityAt.IsZero() {
		return
	}
	latest := -1
	for i := len(run.Steps) - 1; i >= 0; i-- {
		if run.Steps[i].Head != "" {
			latest = i
			break
		}
	}
	if latest < 0 {
		return
	}
	step := run.Steps[latest]
	if step.Head != push.SHA || step.Before != "" || step.Sender != "" || step.SyncedAt.IsZero() || push.ActivityAt.After(step.SyncedAt) {
		return
	}
	before, since := run.Anchor.HeadSHA, run.Since
	for i := latest - 1; i >= 0; i-- {
		if prev := run.Steps[i]; prev.Head != "" {
			before, since = prev.Head, prev.SyncedAt
			break
		}
	}
	if before != push.Before || since.IsZero() || push.ActivityAt.Before(since) {
		return
	}
	step.Before, step.Sender, step.ActivityID = before, push.Sender, push.ActivityID
	run.Steps = clone(run.Steps)
	run.Steps[latest] = step
}

// withStep applies s to pr: as a step of its head run while one is open, and on its own otherwise.
func withStep(pr record.PullRequest, s record.RunStep) record.PullRequest {
	if pr.Run != nil {
		return runStep(pr, s)
	}
	pr, _, _ = applyStep(pr, s, nil, time.Time{})
	return pr
}

// Reopen is the pull request a reopen at head leaves: moved to head as a synchronize would move it
// (AdvancePullRequestHead), its check fence emptied, and the head's next settlement weighed
// against the fence the pull request remembers for it (SettlementFor). A reopen that names no head
// moves none (MovesBy), as a close or a merge that names none leaves the recorded head (workflow's
// closed and merged): a move to no head would chain by a push that names none either when no head
// run is open, and replay as nothing inside one (applyStep reads a step with no head as no
// arrival), so where that push fell would decide the head. While a head run is open the reopen is
// a step of it.
func Reopen(pr record.PullRequest, head string) record.PullRequest {
	if MovesBy(pr, head) {
		pr = AdvancePullRequestHead(pr, Arrival{}, head)
	}
	return withStep(pr, record.RunStep{Reopened: true})
}

// ApplyCheckSettlement applies a CI settlement to the pull request when it stands for the head and
// is newer than the fence it is weighed against, or shows a reset head's remembered fence again
// (settle), and says whether the judgement changed. While a head run is open the settlement is a
// step of it, recorded whether it stands or not, and the pull request then changed either way:
// the judgement changed when the replay with it differs. A redelivery of one of the run's steps
// that changes nothing is no new step (redundantSettlement), so the listener's redeliveries do not
// use up the run's bound (maxRunSteps).
func ApplyCheckSettlement(pr record.PullRequest, candidate SettlementCandidate) (record.PullRequest, bool) {
	if pr.Run == nil {
		return settle(pr, candidate)
	}
	step := record.Settlement{Head: candidate.Head, CheckRuns: clone(candidate.CheckRuns), Generation: candidate.Generation,
		Snapshot: candidate.Snapshot, Failing: clone(candidate.Failing), Cancelled: clone(candidate.Cancelled),
		Concluded: clone(candidate.Concluded), Statuses: clone(candidate.Statuses)}
	if redundantSettlement(pr, step) {
		return pr, false
	}
	replayed := runStep(pr, record.RunStep{Settlement: &step})
	return replayed, JudgementChanged(pr, replayed)
}

// redundantSettlement is whether settlement is the listener's redelivery of a step of pr's open
// head run - a copy of it is one of the steps (sameSettlement) - that changes nothing of the pull
// request (settle). pr holds an open head run: ApplyCheckSettlement asks only then. Such a
// redelivery would replay as nothing in every order of the pushes still to come: the CI part of a
// replay reads no push - a head step moves the head to its own, whatever pushes it waits for
// (advance), and a settlement or a reopen step reads the CI part alone (applyStep) - so every
// replay meets the redelivery, at the end of the steps, with the fence the pull request holds now,
// which is what the replay of those steps left (replayRun).
//
// A redelivery that changes the pull request is a step of its own, wherever its copy stands: one
// that comes after a settlement of its head that a renumbered listener record sent - a record the
// bucket's TTL removed and the reconcile wrote again numbers its settlements afresh, so it can
// report the same runs and one more check at a lower generation - reports the same runs as the
// fence for every check it names, the fence's other checks counting for nothing
// (CompareAttemptSets), at a higher generation, so it is newer (ClassifySettlement) and puts its
// generation and snapshot back, as it does with no run open. Dropping it because a copy came
// before made the settlement that stands depend on whether the push came before its head.
func redundantSettlement(pr record.PullRequest, settlement record.Settlement) bool {
	for _, held := range pr.Run.Steps {
		if held.Settlement != nil && sameSettlement(*held.Settlement, settlement) {
			_, changes := settle(pr, candidateOf(settlement))
			return !changes
		}
	}
	return false
}

// sameSettlement is whether a and b are the same report of the same settlement: every field of
// each, the commit statuses with the rest. Two settlements of one generation and snapshot can
// differ in their statuses alone: a redelivery whose list the daemon could not read names none
// (workflow's checks), and a record the bucket's TTL removed numbers its settlements afresh, so a
// settlement of the record written again can carry a generation and snapshot an earlier one
// carried, with a status created later. Each such pair is two steps, and the replay decides the
// second by its statuses (ClassifySettlement): one that names no newer status replays as the
// duplicate it is, and one that names a newer status as newer for its statuses alone
// (SettlementStatusesOnly).
func sameSettlement(a, b record.Settlement) bool {
	return a.Head == b.Head && a.Generation == b.Generation && a.Snapshot == b.Snapshot && sameItems(a.CheckRuns, b.CheckRuns) &&
		sameItems(a.Failing, b.Failing) && sameItems(a.Cancelled, b.Cancelled) && sameItems(a.Concluded, b.Concluded) &&
		sameItems(a.Statuses, b.Statuses)
}

// settle applies candidate when it stands for the head and is newer than the fence it is weighed
// against (SettlementFor, ApplySettlement), and otherwise leaves pr as it was. The fence it applies
// to is remembered for its head (rememberSettled), so a later reset of the head's fence takes
// nothing of it.
//
// Where the fence had been reset and SettlementFor put the remembered one back, a settlement that
// is not newer and not stale either - the newest one delivered again, or one of the same runs and
// generation that another listener record numbered (SettlementDuplicate, SettlementConflict) -
// shows the remembered fence again: it says what the head came to, which the reset fence does not
// say, and what it says is no newer than that fence, so the fence is what stands, as it stands
// when nothing reset it. A stale one changes nothing, as it changes nothing of a fence that stands.
func settle(pr record.PullRequest, candidate SettlementCandidate) (record.PullRequest, bool) {
	stood, stands := SettlementFor(pr, candidate)
	if !stands {
		return pr, false
	}
	if applied, ok := ApplySettlement(stood, candidate); ok {
		applied.SettledHeads = rememberSettled(applied.SettledHeads, applied)
		return applied, true
	}
	if stood.CheckedHead != pr.CheckedHead && ClassifySettlement(stood, candidate) != SettlementStale {
		return stood, true
	}
	return pr, false
}

func candidateOf(s record.Settlement) SettlementCandidate {
	return SettlementCandidate{Head: s.Head, CheckRuns: clone(s.CheckRuns), Generation: s.Generation, Snapshot: s.Snapshot,
		Failing: clone(s.Failing), Cancelled: clone(s.Cancelled), Concluded: clone(s.Concluded), Statuses: clone(s.Statuses)}
}

// judgementOf is the part of pr a head run replays.
func judgementOf(pr record.PullRequest) record.Judgement {
	return record.Judgement{HeadSHA: pr.HeadSHA,
		CheckedHead: pr.CheckedHead, Failing: clone(pr.Failing), Cancelled: clone(pr.Cancelled), CheckRuns: clone(pr.CheckRuns),
		Generation: pr.Generation, Snapshot: pr.Snapshot, Statuses: clone(pr.Statuses), Moves: clone(pr.Moves),
		Mergeability: pr.Mergeability, MergeState: pr.MergeState, ReviewsRequested: pr.ReviewsRequested, HeadChecks: pr.HeadChecks,
		NullMergeableReads: pr.NullMergeableReads, NullMergeableSince: pr.NullMergeableSince, EvidenceReadAt: pr.EvidenceReadAt,
		StateReadAt: pr.StateReadAt}
}

// withJudgement is pr with j as its judgement. GitHub's verdict on merging the head, and the time
// it was read, are the one part of it a record that holds one of its own keeps: the replay starts
// at the anchor's head, where the anchor's verdict was read, and every step re-judges it
// (advance), but a read made while the run was open answered for the head the run had reached by
// then - a read is dropped unless the record still stands at the head GitHub answered for
// (workflow's mergeability) - and that answer is newer than the anchor's about an older head.
// The read time moves under the same guard as the merge state it belongs to, so a replay moves the
// pair together and never pairs one read's state with another read's time; a pair written without
// a time stays without one (record.PullRequest.StateReadAt says when that is).
func withJudgement(pr record.PullRequest, j record.Judgement) record.PullRequest {
	pr.HeadSHA = j.HeadSHA
	pr.CheckedHead, pr.Failing, pr.Cancelled, pr.CheckRuns = j.CheckedHead, clone(j.Failing), clone(j.Cancelled), clone(j.CheckRuns)
	pr.Generation, pr.Snapshot, pr.Statuses = j.Generation, j.Snapshot, clone(j.Statuses)
	pr.Moves = clone(j.Moves)
	if pr.MergeState == record.MergeStateUnread {
		pr.Mergeability, pr.MergeState, pr.StateReadAt = j.Mergeability, j.MergeState, j.StateReadAt
		pr.ReviewsRequested, pr.HeadChecks, pr.EvidenceReadAt = j.ReviewsRequested, j.HeadChecks, j.EvidenceReadAt
		pr.NullMergeableReads, pr.NullMergeableSince = j.NullMergeableReads, j.NullMergeableSince
	}
	return pr
}

// clone is a copy of s, nil when s is: a nil set of check runs is one never settled, apart from an
// empty one.
func clone[T any](s []T) []T {
	if s == nil {
		return nil
	}
	return append(make([]T, 0, len(s)), s...)
}

// same is whether a and b hold the same elements in the same order, a nil slice apart from an
// empty one (clone).
func same[T comparable](a, b []T) bool {
	if (a == nil) != (b == nil) || len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// sameItems is whether a and b hold the same elements in the same order, a nil slice the same as
// an empty one.
func sameItems[T comparable](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
