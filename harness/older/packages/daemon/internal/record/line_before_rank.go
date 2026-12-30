package record

import (
	"slices"
	"sort"
)

func LineBeforeRank(issues []Issue, line []LineEntry, facts LineFacts) []LineEntry {
	byKey := passOver(issues, facts).own()
	ordered := slices.Clone(line)
	if first := slices.IndexFunc(ordered, func(entry LineEntry) bool { return entry.Part == PartStarting }); first >= 0 {
		starting := ordered[first:]
		sort.SliceStable(starting, func(i, j int) bool {
			left, right := starting[i].Issue, starting[j].Issue
			if left.Tree != right.Tree {
				return RankLess(byKey[left.Tree], byKey[right.Tree])
			}
			return RankLess(left, right)
		})
	}
	bands := make(map[string]uint8, len(ordered))
	for _, entry := range ordered {
		bands[entry.Issue.Key] = bandBeforeRank(priorityBeforeRank(entry.Issue, byKey[entry.Issue.Tree]))
	}
	sort.SliceStable(ordered, func(i, j int) bool { return bands[ordered[i].Issue.Key] < bands[ordered[j].Issue.Key] })
	return ordered
}

func priorityBeforeRank(issue, root Issue) Priority {
	if issue.Resolved.Known || issue.Priority != NoPriority {
		return issue.AdmissionPriority()
	}
	return root.Priority
}

func bandBeforeRank(priority Priority) uint8 {
	if priority == NoPriority {
		return uint8(P3) + 1
	}
	return uint8(priority)
}
