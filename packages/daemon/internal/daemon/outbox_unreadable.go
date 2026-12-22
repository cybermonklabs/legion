package daemon

import (
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const outboxUnreadableLine = "this build cannot read the outbox row, so the row stays in place, unrun, and its lane waits behind it"

// unreadableListed is why this build cannot read a row a lane listed, nil where it can: the
// decoder's verdict, and for a row the decoder reads, a stored lane this build does not run, whose
// order only the build that wrote it knows.
func unreadableListed(row record.OutboxRow) *record.Unreadable {
	if _, unreadable := record.DecodeOutboxPayload(row); unreadable != nil {
		return unreadable
	}
	if lane := record.EffectiveLane(row); !lane.Known() {
		return &record.Unreadable{Why: record.UnreadableLane, Detail: fmt.Sprintf("row %d: lane %q is not a lane this build runs", row.ID, lane)}
	}
	return nil
}

// unreadableAt is one row of a lane's list this build cannot read: its place in the list, why,
// and whether this process sees it for the first time.
type unreadableAt struct {
	at    int
	why   *record.Unreadable
	first bool
}

// unreadableRows keeps each lane's latest counts by kind and the row IDs it has logged.
// The sweep forgets a lane only when no row of it remains; a stored row does not move lanes.
type unreadableRows struct {
	mu     sync.Mutex
	latest map[record.LaneKey]map[record.OutboxKind]int
	logged map[record.LaneKey]map[int64]bool
}

// remember replaces lane key's unreadable rows with those of rows, the lane's latest list, and
// answers them in the list's order.
func (u *unreadableRows) remember(key record.LaneKey, rows []record.OutboxRow) []unreadableAt {
	var unread []unreadableAt
	for i, row := range rows {
		if why := unreadableListed(row); why != nil {
			unread = append(unread, unreadableAt{at: i, why: why})
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(unread) == 0 {
		delete(u.latest, key)
		return nil
	}
	if u.latest == nil {
		u.latest = map[record.LaneKey]map[record.OutboxKind]int{}
		u.logged = map[record.LaneKey]map[int64]bool{}
	}
	kinds := map[record.OutboxKind]int{}
	if u.logged[key] == nil {
		u.logged[key] = map[int64]bool{}
	}
	for i, listed := range unread {
		row := rows[listed.at]
		kinds[row.Kind]++
		if !u.logged[key][row.ID] {
			unread[i].first = true
			u.logged[key][row.ID] = true
		}
	}
	u.latest[key] = kinds
	return unread
}

// lanes is every lane with an unreadable row in its latest list.
func (u *unreadableRows) lanes() []record.LaneKey {
	u.mu.Lock()
	defer u.mu.Unlock()
	return slices.Collect(maps.Keys(u.latest))
}

// loggedBefore returns the warning counts to reconcile after a sweep's lane read.
// Warnings marked while the read is in flight do not belong to its snapshot.
func (u *unreadableRows) loggedBefore() map[record.LaneKey]int {
	u.mu.Lock()
	defer u.mu.Unlock()
	if len(u.logged) == 0 {
		return nil
	}
	before := make(map[record.LaneKey]int, len(u.logged))
	for key, ids := range u.logged {
		before[key] = len(ids)
	}
	return before
}

// forget drops only absent lanes whose warning history has not grown since the sweep began.
func (u *unreadableRows) forget(lanes []record.LaneKey, before map[record.LaneKey]int) {
	if len(before) == 0 {
		return
	}
	keep := make(map[record.LaneKey]bool, len(lanes))
	for _, key := range lanes {
		keep[key] = true
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for key, count := range before {
		if !keep[key] && len(u.logged[key]) == count {
			delete(u.logged, key)
			delete(u.latest, key)
		}
	}
}

// countInto adds the rows of every lane's latest list by kind.
func (u *unreadableRows) countInto(counts map[string]int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, kinds := range u.latest {
		for kind, count := range kinds {
			counts[string(kind)] += count
		}
	}
}

// readableHead records the rows of lane key's list this build cannot read (unreadableRows), logs
// each the first time this process sees it, and answers the rows before the first of them, which
// are all the lane may run: an unreadable row holds its lane, and the rows after it wait.
func (r *outbox) readableHead(key record.LaneKey, rows []record.OutboxRow) []record.OutboxRow {
	unread := r.unread.remember(key, rows)
	for _, listed := range unread {
		if !listed.first {
			continue
		}
		row := rows[listed.at]
		r.log.Warn(outboxUnreadableLine, "row", row.ID, "kind", row.Kind, "issue", row.Issue, "lane", key.Lane,
			"why", listed.why.Why, "detail", listed.why.Detail)
	}
	if len(unread) == 0 {
		return rows
	}
	return rows[:unread[0].at]
}

// UnreadableRows is the count, by kind, of the rows this build cannot read over every lane's latest
// list.
func (r *outbox) UnreadableRows() map[string]int {
	counts := map[string]int{}
	r.unread.countInto(counts)
	if r.gatewayUnread != nil {
		r.gatewayUnread.countInto(counts)
	}
	return counts
}
