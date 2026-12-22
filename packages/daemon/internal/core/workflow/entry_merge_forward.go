package workflow

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/core"
)

// entryApplied selects writes against the new standing. The local copy of the ask follows each
// selected write so a later operation sees the withdrawal, drop or replacement the writer will see.
func entryApplied(s State, at core.Time, e EntryApplied) (State, []Effect) {
	t, known := taskOf(s.Tasks, e.Task)
	pr := s.EntryPullRequest
	if s.Generation != e.Generation || !known || t.At != e.Place || e.Place <= 0 || e.Place > int64(len(t.Line)) || pr.Number == 0 ||
		t.State == TaskDone || t.State == TaskVerifying ||
		e.Kind == EntryHeldRelease && slices.ContainsFunc(t.Line, func(step LineStep) bool { return step.Phase == Retro }) {
		return s, nil
	}
	current, effective, workers := s.EntryCurrentPhase, s.EntryEffectivePhase, s.EntryWorkers
	place := t.Line[e.Place-1]
	implementation := place.Implements && effective == place.Phase
	var ops []MergeForwardOp
	add := func(kind MergeForwardOpKind, role string) {
		ops = append(ops, MergeForwardOp{Kind: kind, Row: PullRequestKey{Repo: pr.Repo, Number: pr.Number}, Head: pr.Head, Role: role, Phase: effective})
	}
	openAgentAsk := func() bool {
		return openMergeForward(pr) && !pr.MergeForward.Withdrawn && pr.MergeForward.asked() != Merger
	}
	withdraw := func() {
		if !s.Lingers && openAgentAsk() {
			add(ForwardWithdraw, pr.MergeForward.asked())
			pr.MergeForward.Withdrawn = true
		}
	}
	if openAgentAsk() && !slices.ContainsFunc(t.Line, func(step LineStep) bool {
		return step.Implements && step.Role == pr.MergeForward.asked()
	}) {
		withdraw()
	}
	owes := func(worker string) bool {
		return openMergeForward(pr) && mergeForwardOwedAt(pr.MergeForward, effective, worker)
	}
	tell := func() {
		if !s.Lingers && !s.OutOfWorkflow && pr.State == PullRequestOpen && conflictRound(pr) && !owes(workers.RunningRole) {
			add(ForwardTell, "")
		}
	}
	hold := func(asked, askedClaim string) {
		if !s.Lingers && workers.HoldRole != "" && workers.HoldRole != asked &&
			(workers.HoldClaim == "" || workers.HoldClaim != askedClaim) {
			add(ForwardHold, workers.HoldRole)
		}
	}
	switch {
	case implementation && current == effective:
		if pr.MergeForward.Head != "" || s.EntryForwardReadPresent {
			add(ForwardDrop, "")
			pr.MergeForward = MergeForward{}
		}
		tell()
	case effective == Testing || effective == Reviewing:
		withdraw()
		tell()
	case owes(workers.RunningRole):
		r := s.EntryReask
		if !s.Lingers && !s.OutOfWorkflow && pr.MergeForward.asked() == Merger && r.Known && !r.Left && r.Task == e.Task &&
			openMergeForward(r.Row) && mergeForwardOwedAt(r.Row.MergeForward, r.Effective, r.RunningRole) &&
			(r.Row.MergeForward.asked() == Merger || r.Recipient != "" && r.Recipient == r.AskedClaim) {
			ops = append(ops, MergeForwardOp{Kind: ForwardReask, Row: PullRequestKey{Repo: r.Row.Repo, Number: r.Row.Number},
				Head: r.Row.Head, Role: r.Row.MergeForward.asked(), Phase: r.Effective, Recipient: r.Recipient})
		}
		if owes(workers.LatestRunRole) {
			hold(pr.MergeForward.asked(), workers.AskedClaim)
		}
	default:
		if why := entryForwardReason(t.Line, effective); !s.Lingers && why != "" && pr.State == PullRequestOpen &&
			effective == place.Phase && conflictRound(pr) && (openMergeForward(pr) || effective == Merging) &&
			!owes(workers.LatestRunRole) && slices.ContainsFunc(t.Line[:e.Place], func(step LineStep) bool { return step.Implements }) {
			role, recipient := workers.ImplementationRole, workers.ImplementationClaim
			if effective == Merging {
				role, recipient = Merger, workers.MergerClaim
			}
			var replaced string
			if role == Merger && openAgentAsk() {
				replaced = pr.MergeForward.asked()
			}
			pr.MergeForward = MergeForward{Head: pr.Head, Role: role, Phase: effective, Own: implementation}
			ops = append(ops, MergeForwardOp{Kind: ForwardAsk, Row: PullRequestKey{Repo: pr.Repo, Number: pr.Number}, Head: pr.Head,
				Role: role, Phase: effective, Own: implementation, Why: why, ReplacedRole: replaced})
			if !implementation {
				hold(role, recipient)
			}
		}
		if !owes(workers.RunningRole) {
			withdraw()
		}
		tell()
	}
	if len(ops) == 0 {
		return s, nil
	}
	st := stepping{s: s, at: at}
	st.emit(Effect{Kind: EffectMergeForward, Step: StepRecord{Task: e.Task, Place: e.Place}, ForwardOps: ops})
	return st.s, st.effects
}

func entryForwardReason(line []LineStep, at Phase) string {
	switch at {
	case Merging:
		return "merge-next"
	case Retro:
		return ""
	case Accepting:
		for i := len(line) - 1; i >= 0; i-- {
			if line[i].Phase == Merging || line[i].Phase == Retro {
				continue
			}
			if line[i].Phase == Accepting {
				return ""
			}
			break
		}
	}
	return "base-rules-unread"
}
