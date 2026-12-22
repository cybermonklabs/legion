package record

import (
	"slices"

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
	under := make([]Issue, 0, len(members))
	walkBeneath(issue, members, func(member Issue) { under = append(under, member) })
	return under
}

func walkBeneath(issue Issue, members []Issue, visit func(Issue)) {
	root := claim.IsTreeRoot(issue.Key, issue.Tree)
	var records map[string]Issue
	if !root {
		records = byKey(members)
	}
	for _, member := range members {
		if member.Key == issue.Key {
			continue
		}
		if root || descends(member, issue.Key, records) {
			visit(member)
		}
	}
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

// OpenBeneath lists the sorted keys of members that still hold the close. A member in
// verifying holds it regardless of its recorded status: its work has merged but its close
// has not finished. Acceptance uses WorkBeneath instead because it needs the merged work,
// not the outcome of the member's checks.
func OpenBeneath(issue Issue, members []Issue) []string {
	return keysBeneath(issue, members, func(member Issue) bool { return InWorkflow(member) || member.Phase == phase.Verifying })
}

// WorkBeneath is the issues beneath issue whose work has still to happen: OpenBeneath less the
// issues whose close waits in verifying, whose work merged and is on the base already (D10). It
// is what the acceptance of an issue waits for — the architect's sign-off (workflow's
// acceptanceHeldOver) and a parent's hold before its retro (openBeneathIn, and acceptanceHeldOver
// in the workflow) — where its close waits for OpenBeneath whole, a child in verifying included:
// the parent's head should carry that child's fix, and its own close waits until the child closes.
func WorkBeneath(issue Issue, members []Issue) []string {
	return keysBeneath(issue, members, RunsAgain)
}

func keysBeneath(issue Issue, members []Issue, include func(Issue) bool) []string {
	keys := []string{}
	walkBeneath(issue, members, func(member Issue) {
		if include(member) {
			keys = append(keys, member.Key)
		}
	})
	slices.Sort(keys)
	return keys
}
