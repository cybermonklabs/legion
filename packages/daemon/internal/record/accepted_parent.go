package record

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Beneath is the members of issue's tree that lie under it. For a tree root that is every other
// member, whatever each one hangs under: a root's acceptance and its close decide the whole
// tree's order, and its close lingers every member of it, as closeMerged's own wait already
// reads the flat tree rather than the parent relation. For a child it is the members whose chain
// of recorded parents reaches that child, which is what "beneath" means for an issue that is not
// the tree's own root.
func Beneath(issue Issue, members []Issue) []Issue {
	records := byKey(members)
	under := make([]Issue, 0, len(members))
	for _, member := range members {
		if member.Key == issue.Key {
			continue
		}
		if claim.IsTreeRoot(issue.Key, issue.Tree) || descends(member, issue.Key, records) {
			under = append(under, member)
		}
	}
	return under
}

// Above is the members of issue's tree that issue lies beneath, nearest first and the tree's own
// root last: the mirror of Beneath, so a member is in Above(issue) exactly where issue is in
// Beneath(member). It is the one parent-chain walk (Ancestors) over the tree's own members, so
// a gap in the chain is handled here exactly as every other reader of "above" handles it.
//
// It is what a departure reads to find whose wait it may have ended: a merged issue stands in
// verifying, its close waiting for the issues beneath it (OpenBeneath, CloseFacts.Beneath), and
// that wait is no longer a tree root's alone, so the leave of one issue reads every ancestor it
// stood beneath again, and for each that stands in verifying queues a read of its checks and
// judges its close (workflow's leave).
func Above(issue Issue, members []Issue) []Issue {
	return Ancestors(issue, byKey(members))
}

// descends says whether member hangs under key, through the one parent-chain walk (Ancestors)
// over byKey.
func descends(member Issue, key string, byKey map[string]Issue) bool {
	return slices.ContainsFunc(Ancestors(member, byKey), func(above Issue) bool { return above.Key == key })
}

// byKey indexes members by their key, which every rule here reads the parent chain over.
func byKey(members []Issue) map[string]Issue {
	indexed := make(map[string]Issue, len(members))
	for _, member := range members {
		indexed[member.Key] = member
	}
	return indexed
}

// OpenBeneath is the sorted keys of the issues Beneath issue that are still in the workflow
// (InWorkflow), and nothing at all when none is. The close of a tree that never started a phase
// (workflow's closeRootRefusal) is refused while it is not empty, and the close of an issue whose
// pull request merged waits in verifying until it empties (CloseFacts.Beneath, through workflow's
// closeMerged and the close wait). An architect's sign-off, its acceptance of the step before it
// (workflow's signOff), reads WorkBeneath instead: this set less each issue in verifying, whose
// work has merged (D10). A parent is accepted once its checks pass on a base commit that carries
// its children's merges, so a parent accepted first would merge with no check of it run on its
// children's work.
//
// One kind of issue beneath is left out: one the daemon is itself holding at phase.Admitted,
// because an ancestor of it has already been accepted (HeldUnderAccepted). The exclusion was made
// while a root whose pull request merged waited in merging until this set emptied: a child held at
// admitted under that root is InWorkflow — a recorded member at admitted with status todo is — so
// it kept that root open through this set for ever, while the child itself stayed pinned at
// admitted while the root was merging, and a child held under an ancestor above an issue in
// accepting deadlocked that issue's sign-off the same way. A merged issue now waits in verifying
// (workflow's closeMerged), which is no accepted phase (AcceptedPhase), so it holds nothing beneath
// it at admitted (HeldUnderAccepted, D10). Excluding exactly the issues the daemon's own hold has
// stopped costs nothing else: every other issue beneath still holds the close of a merged issue
// above it open (CloseFacts.Beneath), each of them not in verifying still refuses the sign-off
// (WorkBeneath), and the held issue still holds every ancestor that has not been accepted, because
// the hold is what the exclusion is read from.
//
// The close this exclusion allows does not strand the issue it excluded: the expiry of the
// closed tree's linger hands every member that is in the workflow and never started to Legion
// as a root of its own (workflow's unfinishedHandOvers), whatever held it there, so the work a
// person asked for is handed over once that linger ends. This is the one recorded departure from
// the spec of dispatch://INFRA-980, decided by that tree's architect
// (dispatch://INFRA-980/comment/d642164a-31d2-4d6c-ae5e-4da5dd0b9104).
func OpenBeneath(issue Issue, members []Issue) []string {
	records := byKey(members)
	open := []string{}
	for _, member := range Beneath(issue, members) {
		if (!InWorkflow(member) && !VerificationParked(member)) || HeldUnderAccepted(member, records) {
			continue
		}
		open = append(open, member.Key)
	}
	slices.Sort(open)
	return open
}

// WorkBeneath is the issues beneath issue whose work has still to happen: OpenBeneath less the
// issues whose close waits in verifying, whose work merged and is on the base already (D10). It
// is what the acceptance of an issue waits for — the architect's sign-off (workflow's
// acceptanceHeldOver) and a parent's hold before its retro (openBeneathIn, and acceptanceHeldOver
// in the workflow) — where its close waits for OpenBeneath whole, a child in verifying included:
// the parent's head should carry that child's fix, and its own close waits until the child closes.
func WorkBeneath(issue Issue, members []Issue) []string {
	work := []string{}
	byKey := byKey(members)
	for _, key := range OpenBeneath(issue, members) {
		if byKey[key].Phase == phase.Verifying {
			continue
		}
		work = append(work, key)
	}
	return work
}

// AcceptedAncestorOf is the issue above key, in key's own tree, that the daemon has already
// accepted (AcceptedAncestor), and "" when none has been or key is not recorded. It reads the
// tree's records in one query, and it is what the workflow asks when a child of such an ancestor
// enters the tree (engine's enterChild), which is the one caller that holds no read of the tree
// already. The two doors into the workflow — release_children and rerun_child, which refuse
// CHILD_UNDER_ACCEPTED_PARENT — read the tree once for the whole request and ask
// AcceptedAncestorIn of it instead.
//
// parent is the Dispatch parent the caller read for a child that has no record of its own yet,
// which is every child release_children releases from backlog or triage: the chain starts there
// instead, so the rule reaches an unrecorded child exactly as it reaches a recorded one. tree is
// the architect's own tree, whose records the chain is walked over.
func AcceptedAncestorOf(ctx context.Context, store Store, tx pgx.Tx, tree, key, parent string) (string, error) {
	members, err := store.TreeIssues(ctx, tx, tree)
	if err != nil {
		return "", err
	}
	return AcceptedAncestorIn(members, tree, key, parent), nil
}

// AcceptedAncestorIn is AcceptedAncestorOf over members the caller has already read: a handler
// that reads the tree for a request of its own asks this of each child it answers for, rather
// than reading every record of the tree again per child (api's release_children, which answers a
// whole wave, and its rerun_child).
func AcceptedAncestorIn(members []Issue, tree, key, parent string) string {
	records := byKey(members)
	issue, recorded := records[key]
	if !recorded {
		if parent == "" {
			return ""
		}
		issue = Issue{Key: key, Tree: tree, Parent: &parent}
	}
	return AcceptedAncestor(issue, records)
}
