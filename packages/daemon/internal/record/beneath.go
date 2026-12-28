package record

import (
	"slices"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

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

func Above(issue Issue, members []Issue) []Issue {
	return Ancestors(issue, byKey(members))
}

func descends(member Issue, key string, byKey map[string]Issue) bool {
	return slices.ContainsFunc(Ancestors(member, byKey), func(above Issue) bool { return above.Key == key })
}

func byKey(members []Issue) map[string]Issue {
	indexed := make(map[string]Issue, len(members))
	for _, member := range members {
		indexed[member.Key] = member
	}
	return indexed
}

func OpenBeneath(issue Issue, members []Issue) []string {
	return keysBeneath(issue, members, func(member Issue) bool { return InWorkflow(member) || VerificationParked(member) })
}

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
