package requests

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// MaxPendingPage is the largest explicit visible page. The extra candidate is
// lookahead, not another response row: a full final page still has no cursor.
const MaxPendingPage = 100

// ErrPendingCursor means after is malformed or belongs to another list scope.
var ErrPendingCursor = errors.New("pending cursor does not match this approver and these states")

type pendingKey struct {
	CreatedAt time.Time `json:"at"`
	ID        string    `json:"id"`
	Expired   bool      `json:"expired"`
}

type pendingCursor struct {
	Version  int        `json:"v"`
	Approver string     `json:"approver"`
	Pending  bool       `json:"pending"`
	Expired  bool       `json:"expired"`
	Key      pendingKey `json:"key"`
}

type pendingScan struct {
	last       pendingKey
	count      int
	strict     bool
	visibility *pendingVisibility
}

// pendingVisibility belongs to one unmarked probe, not to a candidate batch.
// When first needed, the member kind is read before that batch's row work.
// The clocks and their memo start after the first batch's SQL rows close and
// continue through later SQL batches and row reads until exit.
type pendingVisibility struct {
	own, fallback             context.Context
	cancelOwn, cancelFallback context.CancelFunc
	kindRead, approves        bool
	cut                       int
}

func (v *pendingVisibility) close() {
	if v.own == nil {
		return
	}
	v.cancelFallback()
	v.cancelOwn()
}

// Separate first/after statements keep the range predicate reachable even in a
// prepared generic plan. The state lateral's OFFSET 0 barrier remains intact.
const pendingPageFirstQuery = pendingStoredFilter + ` order by cr.created_at desc, cr.id desc limit $4`
const pendingPageAfterQuery = pendingStoredFilter + ` and (cr.created_at,cr.id) < ($4::timestamptz,$5::text) order by cr.created_at desc,cr.id desc limit $6`
const pendingStatesPageFirstQuery = pendingStatesFilter + ` order by s.state = 'expired',cr.created_at desc,cr.id desc limit $6`
const pendingStatesPageAfterQuery = pendingStatesFilter + ` and (
	(s.state = 'expired') > $6::boolean or (s.state = 'expired') = $6::boolean and (cr.created_at,cr.id) < ($7::timestamptz,$8::text)
	) order by s.state = 'expired',cr.created_at desc,cr.id desc limit $9`

func decodePendingCursor(after, login string, states PendingStates) (pendingKey, error) {
	if after == "" {
		return pendingKey{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(after)
	if err != nil {
		return pendingKey{}, ErrPendingCursor
	}
	var cursor pendingCursor
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cursor); err != nil {
		return pendingKey{}, ErrPendingCursor
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return pendingKey{}, ErrPendingCursor
	}
	if cursor.Version != 1 || cursor.Approver != login || cursor.Pending != states.Pending || cursor.Expired != states.Expired ||
		!record.ValidID(cursor.Key.ID) || cursor.Key.CreatedAt.IsZero() {
		return pendingKey{}, ErrPendingCursor
	}
	return cursor.Key, nil
}

func encodePendingCursor(key pendingKey, login string, states PendingStates) string {
	encoded, _ := json.Marshal(pendingCursor{Version: 1, Approver: login, Pending: states.Pending, Expired: states.Expired, Key: key})
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func pendingPageStatement(login string, groups []string, states PendingStates, key pendingKey, limit int) (string, []any) {
	args := []any{login, record.AnyoneApprover, groups}
	if states == (PendingStates{}) {
		if key.ID == "" {
			return pendingPageFirstQuery, append(args, limit)
		}
		return pendingPageAfterQuery, append(args, key.CreatedAt, key.ID, limit)
	}
	args = append(args, states.Pending, states.Expired)
	if key.ID == "" {
		return pendingStatesPageFirstQuery, append(args, limit)
	}
	return pendingStatesPageAfterQuery, append(args, key.Expired, key.CreatedAt, key.ID, limit)
}

// PendingPageForApprover reads a bounded page without materializing the complete
// list. It fills past hidden and unverifiable candidates, closing each batch's
// rows before any visibility call. A failed visibility read fails the page.
// PendingForApprover remains the complete in-process operation.
func (m *Machine) PendingPageForApprover(ctx context.Context, approver string, states PendingStates, limit int, after string) ([]PendingSummary, string, error) {
	return m.pendingPageForApprover(ctx, approver, states, limit, after, true)
}

// PendingProbeForApprover reads the first bounded page for an unmarked list,
// stopping at the 101st visible record to detect overflow. It follows
// PendingForApprover's member-kind and per-row visibility rules, sharing one
// visibility scope across candidate batches. Unanswered rows alone are left out.
// SQL still runs on ctx: if it ends before remaining candidates can be read,
// the probe fails rather than return a partial list.
func (m *Machine) PendingProbeForApprover(ctx context.Context, approver string, states PendingStates) ([]PendingSummary, string, error) {
	return m.pendingPageForApprover(ctx, approver, states, MaxPendingPage, "", false)
}

// pendingPageForApprover shares page filling and scan counting; strict makes a
// visibility failure fail an explicit page instead of following the complete list.
func (m *Machine) pendingPageForApprover(ctx context.Context, approver string, states PendingStates, limit int, after string, strict bool) ([]PendingSummary, string, error) {
	login := record.CanonicalLogin(approver)
	key, err := decodePendingCursor(after, login, states)
	if err != nil {
		return nil, "", err
	}
	if limit < 1 || limit > MaxPendingPage {
		limit = MaxPendingPage
	}
	groups := m.groupApprovers(login, true)
	visible := make([]PendingSummary, 0, limit+1)
	var visibility *pendingVisibility
	if !strict {
		visibility = &pendingVisibility{}
		defer visibility.close()
	}
	var next string
	for {
		if err := ctx.Err(); err != nil {
			return nil, "", err
		}
		batchSize := limit + 1 - len(visible)
		query, args := pendingPageStatement(login, groups, states, key, batchSize)
		scan := &pendingScan{}
		scan.strict = strict
		scan.visibility = visibility
		rows, err := m.pendingRows(ctx, login, states, query, args, scan)
		if err != nil {
			return nil, "", err
		}
		visible = append(visible, rows...)
		if len(visible) > limit {
			last := visible[limit-1]
			next = encodePendingCursor(pendingKey{CreatedAt: last.RequestedAt, ID: last.RecordID, Expired: last.State == "expired"}, login, states)
			visible = visible[:limit]
			break
		}
		if scan.count < batchSize {
			break
		}
		key = scan.last
	}
	// Only a completed probe logs its cuts. An error must not consume the reader's
	// warning limit with a partial count.
	if visibility != nil && visibility.cut > 0 && !errors.Is(ctx.Err(), context.Canceled) {
		m.logFallbackCut(login, visibility.cut, visibility.fallback.Err())
	}
	return visible, next, nil
}
