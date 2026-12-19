package daemon

import (
	"fmt"
	"sync"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// outboxUnreadableLine is the line the runner logs, once in the life of its process, for each
// outbox row this build cannot read: a row a newer build wrote, of a kind, a crit name, a value or
// a lane this build does not know. Such a row is never claimed, run, retried or finished, so its
// lane waits behind it until a build that reads it runs it.
const outboxUnreadableLine = "this build cannot read the outbox row, so the row stays in place, unrun, and its lane waits behind it"

// unreadableListed is why this build cannot read a row a lane listed, nil where it can: the
// decoder's verdict, and for a row the decoder reads, a stored lane this build does not run, whose
// order only the build that wrote it knows.
func unreadableListed(row record.OutboxRow) *record.Unreadable {
	if _, unreadable := record.DecodeOutboxPayload(row); unreadable != nil {
		return unreadable
	}
	if lane := record.EffectiveLane(row); record.LaneKinds(lane) == nil {
		return &record.Unreadable{Why: record.UnreadableLane, Detail: fmt.Sprintf("row %d: lane %q is not a lane this build runs", row.ID, lane)}
	}
	return nil
}

// listedUnreadable is one row of a lane's list this build cannot read: its place in the list, why,
// and whether this process sees it for the first time.
type listedUnreadable struct {
	at    int
	why   *record.Unreadable
	first bool
}

// unreadableRows is the runner's memory of the rows it cannot read: for each lane, the kinds of the
// unreadable rows of that lane's latest list, which UnreadableRows counts, and the rows it has
// logged in this process, so each is logged once however often its lane lists it. A lane leaves
// both when the sweep finds no row of it in the outbox (forget): its rows are gone, and a row's
// lane never changes, so no row of it comes back. So the outbox's size bounds the memory.
type unreadableRows struct {
	mu     sync.Mutex
	latest map[record.LaneKey]map[int64]record.OutboxKind
	logged map[record.LaneKey]map[int64]bool
}

// remember replaces lane key's unreadable rows with those of rows, the lane's latest list, and
// answers them in the list's order.
func (u *unreadableRows) remember(key record.LaneKey, rows []record.OutboxRow) []listedUnreadable {
	var unread []listedUnreadable
	kinds := map[int64]record.OutboxKind{}
	for i, row := range rows {
		if why := unreadableListed(row); why != nil {
			unread = append(unread, listedUnreadable{at: i, why: why})
			kinds[row.ID] = row.Kind
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.latest == nil {
		u.latest, u.logged = map[record.LaneKey]map[int64]record.OutboxKind{}, map[record.LaneKey]map[int64]bool{}
	}
	if len(unread) == 0 {
		delete(u.latest, key)
		return nil
	}
	u.latest[key] = kinds
	if u.logged[key] == nil {
		u.logged[key] = map[int64]bool{}
	}
	for i, listed := range unread {
		id := rows[listed.at].ID
		unread[i].first = !u.logged[key][id]
		u.logged[key][id] = true
	}
	return unread
}

// lanes is every lane with an unreadable row in its latest list.
func (u *unreadableRows) lanes() []record.LaneKey {
	u.mu.Lock()
	defer u.mu.Unlock()
	keys := make([]record.LaneKey, 0, len(u.latest))
	for key := range u.latest {
		keys = append(keys, key)
	}
	return keys
}

// forget drops every lane but those of lanes, the lanes the sweep found a row of.
func (u *unreadableRows) forget(lanes []record.LaneKey) {
	keep := make(map[record.LaneKey]bool, len(lanes))
	for _, key := range lanes {
		keep[key] = true
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	for key := range u.logged {
		if !keep[key] {
			delete(u.logged, key)
			delete(u.latest, key)
		}
	}
}

// count is the rows of every lane's latest list by kind.
func (u *unreadableRows) count() map[string]int {
	u.mu.Lock()
	defer u.mu.Unlock()
	counts := map[string]int{}
	for _, rows := range u.latest {
		for _, kind := range rows {
			counts[string(kind)]++
		}
	}
	return counts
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
	return r.unread.count()
}
