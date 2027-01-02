package requests

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
)

// PendingCursor is the record of a pending list after which its next page starts.
type PendingCursor struct {
	RequestedAt time.Time
	RecordID    string
}

// PendingPage is the page of a pending list to read: at most Limit records, those after After or,
// with none, the first.
type PendingPage struct {
	Limit       int
	After       *PendingCursor
	OldestFirst bool
}

// readOnRecords is how many records a page reads at a time once its first read showed none. Expired
// requests that name another person stay hidden on a list until somebody dismisses them, so a page of
// one record can have hundreds of them to pass.
const readOnRecords = 200

// storedPagePlan has PostgreSQL keep one plan of the page's query. Left to choose, it plans the query
// anew for each page of a long list, since the stored plan looks dearer to it there, and that takes
// several times as long as the read.
const storedPagePlan = `select set_config('plan_cache_mode', 'force_generic_plan', true)`

var (
	newestPendingPageQuery = pendingPageQuery("<", "infinity", "desc")
	oldestPendingPageQuery = pendingPageQuery(">", "-infinity", "asc")
)

// pendingPageQuery reads at most $4 records of the approvers $1 that are pending, with $2, or expired
// and not dismissed, with $3, by creation time and then id: those that follow the record made at $5
// with the id $6, or the first where those are null. Each approver's records are read along
// credential_requests_page, in either direction, and no further than the page needs, so its cost does
// not grow with the records that wait behind it. The condition on expires_at changes no answer, since
// a record is pending only before its deadline and expired only after it: it saves a page of one state
// the reads of the requests and events of the records that the deadline alone rules out, which for
// the pending ones is every record decided longer ago than a request can wait.
func pendingPageQuery(follows, start, direction string) string {
	return `select p.*, p.created_at, p.id, count(*) over ()
	from (select distinct unnest($1::text[]) as approver) asked
	cross join lateral (` + pendingListFrom + `
		where cr.approver = asked.approver
			and (cr.created_at, cr.id) ` + follows + ` (coalesce($5::timestamptz, '` + start + `'), coalesce($6::text, ''))
			and (cr.expires_at > now() and $2::boolean or cr.expires_at <= now() and $3::boolean)
			and (s.state = 'pending' and $2::boolean
				or s.state = 'expired' and $3::boolean and not exists (
					select 1 from credential_request_dismissals d where d.record_id = cr.id))
		order by cr.created_at ` + direction + `, cr.id ` + direction + ` limit $4 + 1) p
	order by p.created_at ` + direction + `, p.id ` + direction + ` limit $4`
}

// PendingPageForApprover is one page of the records PendingForApprover answers for states, in one
// order by creation time and then id, whatever their state. The rules that hide a record from
// approver are applied to the records a read found, so a page can hold fewer than its limit; it reads
// on until it holds one, and is empty only where none follows. The last page names no next one. The
// cursor goes to the approver as it is, so it names a record that the page shows and never a hidden one.
func (m *Machine) PendingPageForApprover(ctx context.Context, approver string, states PendingStates, page PendingPage) ([]PendingSummary, *PendingCursor, error) {
	login := record.CanonicalLogin(approver)
	approvers := append([]string{login, record.AnyoneApprover}, m.groupApprovers(login, true)...)
	query := newestPendingPageQuery
	if page.OldestFirst {
		query = oldestPendingPageQuery
	}
	var madeAt, id any
	if page.After != nil {
		madeAt, id = page.After.RequestedAt, page.After.RecordID
	}
	// Every visiblePending of the page keeps this clock (ownRowsClock), so a Dispatch that does not
	// answer costs the page one wait and not one for each read.
	own, cancel := m.ownRowsClock(projectaccess.AsOfNow(ctx))
	defer cancel()
	for size := page.Limit; ; size = max(page.Limit, readOnRecords) {
		var last PendingCursor
		var read []PendingSummary
		var seen []pendingSeen
		found := 0
		var batch pgx.Batch
		batch.Queue(storedPagePlan)
		batch.Queue(query, approvers, states.Pending, states.Expired, size, madeAt, id).Query(func(rows pgx.Rows) (err error) {
			read, seen, err = m.readPending(rows, login, false, &last.RequestedAt, &last.RecordID, &found)
			return err
		})
		if err := m.Store.Pool.SendBatch(ctx, &batch).Close(); err != nil {
			return nil, nil, err
		}
		visible, err := m.visiblePending(own, approver, read, seen)
		if err != nil {
			return nil, nil, err
		}
		if len(visible) <= page.Limit && found <= size {
			return visible, nil, nil
		}
		if len(visible) > 0 {
			visible = visible[:min(page.Limit, len(visible))]
			end := visible[len(visible)-1]
			return visible, &PendingCursor{RequestedAt: end.RequestedAt, RecordID: end.RecordID}, nil
		}
		madeAt, id = last.RequestedAt, last.RecordID
	}
}
