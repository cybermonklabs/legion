package record

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// OpenBeneath is the sorted keys of the issues in Legion's work whose Dispatch chains pass
// through key (Chains.Under), and nothing at all when none is. The close of an issue that never
// started a phase (workflow's closeRootRefusal) is refused while it is not empty, and the close of
// an issue whose pull request merged waits in verifying until it empties (CloseFacts.Beneath,
// through workflow's closeMerged and the close wait). An architect's sign-off, its acceptance of
// the step before it (workflow's signOff), reads WorkBeneath instead: this set less each issue in
// verifying, whose work has merged (D10). A parent is accepted once its checks pass on a base
// commit that carries its children's merges, so a parent accepted first would merge with no check
// of it run on its children's work.
//
// One kind of issue beneath is left out: one the daemon is itself holding at phase.Admitted,
// because an issue above it has already been accepted (HeldUnderAccepted). The exclusion was made
// while an issue whose pull request merged waited in merging until this set emptied: an issue held
// at admitted under it is in Legion's work, so it kept that issue open through this set for ever,
// while the held issue itself stayed pinned at admitted while the issue above it stood in retro or
// merging, and an issue held under an ancestor above an issue in accepting deadlocked that issue's
// sign-off the same way. A merged issue now waits in verifying (workflow's closeMerged), which is
// no accepted phase (AcceptedPhase), so it holds nothing beneath it at admitted
// (HeldUnderAccepted, D10). Excluding exactly the issues the daemon's own hold has stopped costs
// nothing else: every other issue beneath still holds the close of a merged issue above it open
// (CloseFacts.Beneath), each of them not in verifying still refuses the sign-off (WorkBeneath), and
// the held issue still holds every ancestor that has not been accepted, because the hold is what
// the exclusion is read from. This is the one recorded departure from the spec of
// dispatch://INFRA-980, decided by that tree's architect
// (dispatch://INFRA-980/comment/d642164a-31d2-4d6c-ae5e-4da5dd0b9104).
func OpenBeneath(chains *Chains, key string) []string {
	open := []string{}
	for _, under := range chains.Under(key) {
		if issue, _ := chains.Record(under); HeldUnderAccepted(chains, issue) {
			continue
		}
		open = append(open, under)
	}
	slices.Sort(open)
	return open
}

// WorkBeneath is the issues beneath key whose work has still to happen: OpenBeneath less the
// issues whose close waits in verifying, whose work merged and is on the base already (D10). It
// is what the acceptance of an issue waits for — the architect's sign-off (workflow's
// acceptanceHeldOver) and a parent's hold before its retro (HoldForChildren's Beneath, and
// acceptanceHeldOver in the workflow) — where its close waits for OpenBeneath whole, a child in
// verifying included: the parent's head should carry that child's fix, and its own close waits
// until the child closes.
func WorkBeneath(chains *Chains, key string) []string {
	work := []string{}
	for _, under := range OpenBeneath(chains, key) {
		if issue, _ := chains.Record(under); issue.Phase == phase.Verifying {
			continue
		}
		work = append(work, under)
	}
	return work
}

// AcceptedAncestorIn is the issue above key in Legion's work that the daemon has already accepted
// (AcceptedAncestor), and "" when none has been, over chains the caller has already read with key
// and parent named: a handler that reads the chains for a request of its own asks this of each
// child it answers for, rather than reading them again per child (api's release_children, which
// answers a whole wave, and its rerun_child), and the workflow asks it when an issue it records
// enters the workflow beneath such an issue (engine's enterChild), over the child's own chain.
//
// parent is the Dispatch parent the caller read for an issue the copy may hold no row of yet,
// which is every child release_children releases before the reading of it reaches the copy: where
// the copy holds no row of key and the caller read its parent, the walk starts at that parent
// instead, so the rule reaches such a child exactly as it reaches one the copy holds: the parent
// itself where it is in Legion's work and accepted, else the issue above it that is.
func AcceptedAncestorIn(chains *Chains, key, parent string) string {
	if chain := chains.Chain(key); parent == "" || chain.Cause != ChainMissingRow || chain.At != key {
		return AcceptedAncestor(chains, key)
	}
	if issue, recorded := chains.Record(parent); recorded && InLegionsWork(issue) && Accepted(issue) {
		return parent
	}
	return AcceptedAncestor(chains, parent)
}
