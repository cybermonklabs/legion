package requests

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// PendingCursor is the place in a pending list where a page of it ended.
type PendingCursor struct {
	// AsOf is the store's clock when the first page was read. It fixes each record's place for the
	// pages after it: one whose deadline passes between two pages stays among the pending ones, and
	// is not listed a second time among the expired.
	AsOf time.Time
	// Late, RequestedAt and RecordID are the place of the last record the page read: whether its
	// deadline had passed at AsOf, when it was made, and its id.
	Late        bool
	RequestedAt time.Time
	RecordID    string
}

// pendingPageQuery reads records of the list pendingOrExpiredForApproverQuery reads whole, in its order
// and then by record id: of the approvers $1 and the states $2 and $3, at most $4 of those whose
// deadline had passed at $5, or, with $6 false, had not, that follow the record made at $7 with the
// id $8, or the newest where those are null. Each approver's records are read newest first along
// credential_requests_page and no further than the page needs, so its cost does not grow with the
// records that wait. The filter on expires_at changes no answer: it passes over an approver's decided
// records before their requests and events are read.
var pendingPageQuery = `select p.*, p.created_at, p.id, count(*) over ()
	from (select distinct unnest($1::text[]) as approver) asked
	cross join lateral (` + pendingListFrom + `
		where cr.approver = asked.approver
			and (cr.created_at, cr.id) < (coalesce($7::timestamptz, 'infinity'), coalesce($8::text, ''))
			and ($6::boolean or cr.expires_at > $5::timestamptz)
			and (` + recordDeadlineSQL + ` <= $5::timestamptz) = $6::boolean
			and (s.state = 'pending' and $2::boolean
				or s.state = 'expired' and $3::boolean and not exists (
					select 1 from credential_request_dismissals d where d.record_id = cr.id))
		order by cr.created_at desc, cr.id desc limit $4 + 1) p
	order by p.created_at desc, p.id desc limit $4`

// PendingPageForApprover is at most limit records of the list PendingForApprover answers for
// states, those that follow after or, with none, the first. The rules that hide a record from
// approver are read for the page's own records alone, so a page can hold fewer than limit, or none,
// and still name where the next one starts. The last page names no next one.
func (m *Machine) PendingPageForApprover(ctx context.Context, approver string, states PendingStates, limit int, after *PendingCursor) ([]PendingSummary, *PendingCursor, error) {
	login := record.CanonicalLogin(approver)
	approvers := append([]string{login, record.AnyoneApprover}, m.groupApprovers(login, true)...)
	var at PendingCursor
	if after != nil {
		at = *after
	} else if err := m.Store.Pool.QueryRow(ctx, `select now()`).Scan(&at.AsOf); err != nil {
		return nil, nil, err
	}
	var out []PendingSummary
	var reads []pendingSeen
	left, more := limit, false
	for _, late := range []bool{false, true} {
		if late && !states.Expired || !late && (!states.Pending || at.Late) {
			continue
		}
		if left == 0 {
			more = true
			break
		}
		var madeAt, id any
		if at.RecordID != "" && at.Late == late {
			madeAt, id = at.RequestedAt, at.RecordID
		}
		rows, err := m.Store.Pool.Query(ctx, pendingPageQuery, approvers, states.Pending, states.Expired, left, at.AsOf, late, madeAt, id)
		if err != nil {
			return nil, nil, err
		}
		last, found := PendingCursor{AsOf: at.AsOf, Late: late}, 0
		listed, seen, err := m.readPending(rows, login, false, &last.RequestedAt, &last.RecordID, &found)
		if err != nil {
			return nil, nil, err
		}
		out, reads = append(out, listed...), append(reads, seen...)
		if found > 0 {
			at = last
		}
		if found > left {
			more = true
			break
		}
		left -= found
	}
	visible, err := m.visiblePending(ctx, approver, out, reads)
	if err != nil || !more {
		return visible, nil, err
	}
	return visible, &at, nil
}
