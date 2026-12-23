package classify

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const maxRunSteps = 32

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

func runStep(pr record.PullRequest, step record.RunStep) record.PullRequest {
	run := *pr.Run
	run.Steps = append(clone(run.Steps), step)
	pr.Run = &run
	return replayRun(pr)
}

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

func applyStep(pr record.PullRequest, step record.RunStep, names []record.Named, since time.Time) (record.PullRequest, bool, []record.Named) {
	switch {
	case step.Head != "":
		return advance(pr, Arrival{Before: step.Before, Sender: step.Sender, At: step.SyncedAt, Since: since}, step.Head, names)
	case step.Settlement != nil:
		pr, _ = settle(pr, candidateOf(*step.Settlement))
	case step.Reopened:
		pr.CheckedHead, pr.Failing, pr.Cancelled, pr.CheckRuns, pr.Generation, pr.Snapshot = "", []string{}, nil, nil, 0, ""
		pr.Statuses = nil
	}
	return pr, true, names
}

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

func redundantSettlement(pr record.PullRequest, settlement record.Settlement) bool {
	for _, held := range pr.Run.Steps {
		if held.Settlement != nil && sameSettlement(*held.Settlement, settlement) {
			_, changes := settle(pr, candidateOf(settlement))
			return !changes
		}
	}
	return false
}

func sameSettlement(a, b record.Settlement) bool {
	return a.Head == b.Head && a.Generation == b.Generation && a.Snapshot == b.Snapshot && sameItems(a.CheckRuns, b.CheckRuns) &&
		sameItems(a.Failing, b.Failing) && sameItems(a.Cancelled, b.Cancelled) && sameItems(a.Concluded, b.Concluded) &&
		sameItems(a.Statuses, b.Statuses)
}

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

func judgementOf(pr record.PullRequest) record.Judgement {
	return record.Judgement{HeadSHA: pr.HeadSHA,
		CheckedHead: pr.CheckedHead, Failing: clone(pr.Failing), Cancelled: clone(pr.Cancelled), CheckRuns: clone(pr.CheckRuns),
		Generation: pr.Generation, Snapshot: pr.Snapshot, Statuses: clone(pr.Statuses), Moves: clone(pr.Moves),
		Mergeability: pr.Mergeability, MergeState: pr.MergeState, ReviewsRequested: pr.ReviewsRequested, HeadChecks: pr.HeadChecks,
		NullMergeableReads: pr.NullMergeableReads, NullMergeableSince: pr.NullMergeableSince, EvidenceReadAt: pr.EvidenceReadAt,
		StateReadAt: pr.StateReadAt}
}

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

func clone[T any](s []T) []T {
	if s == nil {
		return nil
	}
	return append(make([]T, 0, len(s)), s...)
}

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
