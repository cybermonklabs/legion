package blockers

import (
	"cmp"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// Dispatch's committed project order ranks the line once the daemon has read it with no unread reason.
// The POST delivery-rank decision still ranks the line for a Dispatch that commits no project order.
func orderAdmissionCandidates(project string, issues []record.Issue, slots []record.Slot, line []record.LineEntry,
	rows map[string]Row, facts *record.LineFacts,
) []record.LineEntry {
	facts.RankCurrent, facts.RankFallback, facts.RankCreationOrder = false, false, false
	facts.RankRefresh, facts.RankRanked, facts.RankGrantable, facts.RankReason = false, 0, 0, ""
	decision, unread := facts.RankState.Decision, facts.RankState.Unread
	waiters := SlotWaiters(line, Blocked(rows, issues, line, *facts))
	noRoute := unread != nil && unread.Reason == record.RankReasonNoRoute
	if !noRoute && decision != nil && decision.Project == project && decision.Committed != nil {
		// Until the daemon reads the committed order again, it grants no slot, and creation order does not replace it.
		if unread != nil {
			facts.RankReason = unread.Reason
			return line
		}
		// What the committed order does not place waits in Dispatch creation order.
		line = decision.OrderLine(byObservedCreation(issues, line, rows), waiters, slots)
		facts.RankCurrent, facts.RankRanked, facts.RankGrantable = true, len(line), len(line)
		return line
	}
	var lastOrder []record.LineEntry
	if !noRoute && decision != nil && decision.Project == project {
		ordered, ranked, ok := record.RankLine(line, *decision)
		if ok {
			lastOrder, facts.RankRanked = ordered, ranked
		}
		switch {
		case unread != nil:
			facts.RankReason = unread.Reason
		case !ok || ranked < len(line):
			facts.RankReason = record.RankReasonLineChanged
		case decision.Expired(facts.Now):
			facts.RankReason = record.RankReasonExpired
		default:
			facts.RankCurrent = true
			facts.RankRefresh = !decision.CoversHolders(slots) || !decision.CoversReturned(ordered) || !decision.CoversWaiting(waiters)
		}
		// A boot requests a refresh of the order already committed before it started.
		// A refused or superseded answer can still explain the line, but cannot grant a slot.
		if ok && ranked > 0 && !decision.Expired(facts.Now) && (unread == nil || unread.Reason == record.RankReasonBoot) {
			facts.RankGrantable = ranked
			return ordered
		}
	} else if unread != nil {
		facts.RankReason = unread.Reason
	} else if decision == nil {
		facts.RankReason = record.RankReasonNoDecision
	} else {
		facts.RankReason = record.RankReasonLineChanged
	}

	if len(waiters) > 0 && !slices.ContainsFunc(waiters, func(key string) bool { return rows[key].CreatedAt == nil }) {
		facts.RankFallback, facts.RankCreationOrder = true, true
		return byObservedCreation(issues, line, rows)
	}
	if noRoute {
		facts.RankFallback = true
		return record.LineBeforeRank(issues, line, *facts)
	}
	if lastOrder != nil {
		return lastOrder
	}
	return line
}

func byObservedCreation(issues []record.Issue, line []record.LineEntry, rows map[string]Row) []record.LineEntry {
	position := make(map[string]int, len(issues))
	for i, issue := range issues {
		position[issue.Key] = i
	}
	slices.SortStableFunc(line, func(a, b record.LineEntry) int {
		left, right := rows[a.Issue.Key].CreatedAt, rows[b.Issue.Key].CreatedAt
		switch {
		case left == nil && right != nil:
			return 1
		case left != nil && right == nil:
			return -1
		case left != nil && right != nil:
			if order := left.Compare(*right); order != 0 {
				return order
			}
		}
		return cmp.Compare(position[a.Issue.Key], position[b.Issue.Key])
	})
	return line
}
