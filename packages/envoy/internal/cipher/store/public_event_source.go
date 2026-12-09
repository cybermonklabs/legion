package store

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

const publicEventCursor = "audit_public_event_v1"

// The range is bounded before the backfill join or the helper runs. The materialized selection
// and its frozen facts belong to this one statement's snapshot; no identity is selected again.
// The minimum bigint gives the existing composite index its whole lower key while preserving
// the inclusive time bound for every id at Since.
const publicEventSelectedSQL = `WITH selected AS MATERIALIZED (
  SELECT a.source_generation, a.at, a.id, a.xact_id, a.kind,
         a.enrollment_id, a.request_id, a.grant_id, a.actor, a.detail, a.facts
  FROM audit AS a
  WHERE (a.at, a.id) >= ($1, '-9223372036854775808'::bigint) AND a.at < $2`

// OFFSET 0 keeps the lateral SQL-NULL guard ahead of the backfill lookup instead of allowing
// it to become a join filter that runs only after an unnecessary index search.
const publicEventSpansSQL = `
), frozen AS (
  SELECT s.*, coalesce(s.facts, b.facts) AS frozen_facts, b.frozen_at,
         s.facts IS NULL AND b.audit_id IS NULL AS facts_missing
  FROM selected AS s
  LEFT JOIN LATERAL (
    SELECT b.facts, b.frozen_at, b.audit_id
    FROM audit_facts_backfill AS b
    WHERE s.facts IS NULL
      AND (b.source_generation, b.audit_id, b.at) = (s.source_generation, s.id, s.at)
    OFFSET 0
  ) AS b ON true
)
SELECT s.source_generation, s.at, s.id, p.*, s.frozen_at, s.facts_missing
FROM frozen AS s
CROSS JOIN LATERAL audit_projection_spans_v1(
  s.xact_id, s.kind, s.enrollment_id, s.request_id, s.grant_id,
  s.actor, s.detail, s.frozen_facts
) AS p
ORDER BY s.at, s.id, p.record_kind, p.segment, p.ordinal`

// Public provenance adds only fixed-width columns. All original native column checks and the
// complete DataRow bound still apply; archive/default FETCHes accept no extra columns.
var publicEventColumnTypes = func() [auditProjectionColumns + 2]uint32 {
	var types [auditProjectionColumns + 2]uint32
	copy(types[:], auditProjectionColumnTypes[:])
	types[auditProjectionColumns], types[auditProjectionColumns+1] = pgtype.TimestamptzOID, pgtype.BoolOID
	return types
}()

// PublicEventQuery selects frozen public events in [Since, Until), in (at, id) order. Limit is
// already effective: it must be positive and at most MaxGrantLogPage. After, when present, is
// the last completed event; its generation is retained without another cursor-row lookup.
// Unfinished selects exactly that full identity instead of a range, still inside the period
// and after After. These are storage positions, not HTTP cursors or response types.
type PublicEventQuery struct {
	Since, Until      time.Time
	Limit             int
	After, Unfinished *audit.ProjectionIdentity
}

// PublicEvent is one selected row's actual audit.NewPublicEvent projection. Window and Rewind
// work only inside its ReadPublicEvents callback, on that operation's one SCROLL portal. No
// native handle is exposed. It is not safe for concurrent use.
type PublicEvent struct {
	header     *publicEventHeader
	projection *audit.Projection
	source     projectionSource
	done       bool
	err        error
	windows    int
	// A checkpoint probes one output byte to derive non-finality from the source.
	// It is delivered by the next Window, never discarded or accepted from a cursor.
	pending         bool
	pendingByte     byte
	pendingDone     bool
	pendingPosition audit.PublicPosition
}

// Identity is the immutable full identity of the selected row.
func (p *PublicEvent) Identity() audit.ProjectionIdentity { return p.header.identity }

// PureWindowCalls counts the pure codec calls, including early returns and failed calls.
func (p *PublicEvent) PureWindowCalls() int { return p.windows }

// ReadPublicEvents owns one work connection, one READ COMMITTED READ ONLY transaction with its
// own 30-second idle bound, and one SCROLL WITHOUT HOLD portal for the entire callback traversal.
// It selects at most q.Limit audit rows once (one exact row for Unfinished), reads each selected
// row's checked eight-count header once, and refuses missing facts before calling visit at all.
// Only bounded header metadata is retained; payloads use projectionFill's last-FETCH window.
//
// visit may make any number of Window/Rewind calls, including classification and reconstruction.
// It returns true only after finishing the event, to visit the next, or false to stop anywhere,
// including inside an unfinished event. Every event and its source expire when visit returns.
// The result counts selected rows, not completed events, and is zero on error. No lookahead audit
// row is selected when the limit is full. A missing exact identity is ErrAuditProjectionRowMissing.
//
// The caller must stage output until this function succeeds and discard it on any error,
// including a later event's decode error or a failed CLOSE/COMMIT. Window clears its failing
// buffer. Cleanup, native cancellation, confirmed rollback/discard and connection release finish
// before return, even on panic; no transaction or portal survives this operation.
func ReadPublicEvents(ctx context.Context, st *Store, q PublicEventQuery, visit func(*PublicEvent) (bool, error)) (selected int, err error) {
	if q.Limit <= 0 || q.Limit > MaxGrantLogPage {
		return 0, fmt.Errorf("%w: public event limit %d, maximum %d", ErrGrantLogLimit, q.Limit, MaxGrantLogPage)
	}
	if !q.Since.Before(q.Until) || visit == nil {
		return 0, errors.New("store: a public source needs an increasing period and a callback")
	}
	// Match pgx's existing timestamptz parameter encoding, including sub-microsecond request
	// bounds. Only stored identities and freeze times require whole microseconds.
	q.Since, q.Until = q.Since.Truncate(time.Microsecond), q.Until.Truncate(time.Microsecond)
	for _, position := range []**audit.ProjectionIdentity{&q.After, &q.Unfinished} {
		if *position == nil {
			continue
		}
		id := **position
		if !publicSourceInstant(id.At) || id.AuditID <= 0 || id.SourceGeneration == [16]byte{} {
			return 0, errors.New("store: an invalid public source identity")
		}
		*position = &id
	}
	if q.After != nil && q.Unfinished != nil && !publicEventAfter(*q.Unfinished, *q.After) {
		return 0, errors.New("store: an unfinished public event must follow the completed position")
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	pool, err := st.WorkPool(ctx)
	if err != nil {
		return 0, err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return 0, err
	}
	f := newFill(ctx, conn, publicEventCursor)
	f.fetchRows, f.position, f.public = auditProjectionFetchRows, -1, &publicEventHeader{}
	f.watch(ctx)
	completed := false
	defer func() {
		if f.err != nil {
			err = f.err
		}
		if cause := context.Cause(ctx); cause != nil && !errors.Is(err, cause) {
			err = errors.Join(err, cause)
		}
		if endErr := f.end(ctx, completed && err == nil); endErr != nil {
			err = errors.Join(err, endErr)
		}
		if err != nil {
			selected = 0
		}
	}()
	f.sent++
	f.tx, err = conn.BeginTx(f.statements, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly})
	if err != nil {
		return 0, err
	}
	f.sent++
	if _, err := f.tx.Exec(f.statements, boundIdleSource); err != nil {
		return 0, err
	}
	sql, args := q.statement()
	f.sent++
	if _, err := f.tx.Exec(f.statements, "declare "+publicEventCursor+" scroll cursor without hold for "+sql, args...); err != nil {
		return 0, err
	}
	headers, err := publicEventHeaders(ctx, f, q)
	if err != nil {
		return 0, err
	}
	for i := range headers {
		if err := ctx.Err(); err != nil {
			return 0, err
		}
		header := &headers[i]
		f.identity, f.counts, f.bases, f.public = header.identity, header.counts, header.bases, header
		f.windowSpans = 0
		clear(f.window[:])
		p := &PublicEvent{header: header, source: projectionSource{identity: header.identity, fill: f}}
		more, err := p.visit(visit)
		if err != nil {
			return 0, err
		}
		if !more {
			break
		}
	}
	completed = true
	return len(headers), nil
}

func (q PublicEventQuery) statement() (string, []any) {
	sql := publicEventSelectedSQL
	args := []any{pgx.QueryExecModeDescribeExec, q.Since, q.Until}
	if q.Unfinished != nil {
		id := q.Unfinished
		sql += " AND a.source_generation = $3 AND a.at = $4 AND a.id = $5"
		args = append(args, pgtype.UUID{Bytes: id.SourceGeneration, Valid: true}, id.At, id.AuditID)
	} else if q.After != nil {
		sql += " AND (a.at, a.id) > ($3, $4)"
		args = append(args, q.After.At, q.After.AuditID)
	}
	limit := q.Limit
	if q.Unfinished != nil {
		limit = 1
	}
	sql += " ORDER BY a.at, a.id LIMIT $" + strconv.Itoa(len(args)) + publicEventSpansSQL
	return sql, append(args, limit)
}

// Only fixed-size headers are kept, so a missing later row's facts fail before any callback.
// A next header's native position is calculated from checked counts, never a second audit read.
func publicEventHeaders(ctx context.Context, f *projectionFill, q PublicEventQuery) ([]publicEventHeader, error) {
	limit := q.Limit
	if q.Unfinished != nil {
		limit = 1
	}
	headers := make([]publicEventHeader, 0, limit)
	next := int64(1)
	for len(headers) < limit {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var header publicEventHeader
		got, err := f.fetchRaw("fetch absolute "+strconv.FormatInt(next, 10)+" from "+publicEventCursor, func(i int, raw [][]byte) error {
			if i != 0 {
				return errors.New("store: a public header FETCH answered more than one row")
			}
			var err error
			header, err = decodePublicEventHeader(raw, next)
			return err
		})
		if err != nil {
			return nil, err
		}
		if got == 0 {
			if q.Unfinished != nil {
				return nil, ErrAuditProjectionRowMissing
			}
			f.position = -1
			break
		}
		id := header.identity
		if id.At.Before(q.Since) || !id.At.Before(q.Until) || q.After != nil && !publicEventAfter(id, *q.After) ||
			q.Unfinished != nil && !sameIdentity(id, *q.Unfinished) ||
			len(headers) > 0 && !publicEventAfter(id, headers[len(headers)-1].identity) {
			return nil, errors.New("store: a public source header is outside its selection or order")
		}
		f.position = next
		next = header.next
		headers = append(headers, header)
	}
	return headers, nil
}

type publicEventHeader struct {
	identity      audit.ProjectionIdentity
	frozenAt      time.Time
	backfilled    bool
	counts, bases [auditProjectionSegments]int64
	next          int64
}

func decodePublicEventHeader(raw [][]byte, base int64) (publicEventHeader, error) {
	var h publicEventHeader
	if len(raw) != len(publicEventColumnTypes) || len(raw[0]) != 16 {
		return h, errors.New("store: a public source header has invalid identity columns")
	}
	h.identity.SourceGeneration = [16]byte(raw[0])
	var err error
	h.identity.At, err = publicSourceTime(raw[1])
	if err != nil {
		return h, err
	}
	var ok bool
	if h.identity.AuditID, ok = int64Value(raw[2]); !ok || h.identity.AuditID <= 0 || h.identity.SourceGeneration == [16]byte{} {
		return h, errors.New("store: a public source header has an invalid identity")
	}
	missing := raw[auditProjectionColumns+1]
	if len(missing) != 1 || missing[0] > 1 {
		return h, errors.New("store: a public source header has no facts-presence flag")
	}
	if missing[0] == 1 {
		return h, fmt.Errorf("%w: %s/%d", ErrAuditFactsMissing, audit.SourceGeneration(h.identity.SourceGeneration).String(), h.identity.AuditID)
	}
	if frozen := raw[auditProjectionColumns]; frozen != nil {
		h.frozenAt, err = publicSourceTime(frozen)
		if err != nil {
			return h, err
		}
		h.backfilled = true
	}
	var row projectionRow
	if err := row.decode(raw[:auditProjectionColumns], h.identity); err != nil {
		return h, err
	}
	h.counts, h.bases, err = projectionHeader(&row)
	if err != nil {
		return h, err
	}
	last := auditProjectionSegments - 1
	size := h.bases[last] - 1 + h.counts[last]
	if base < 1 || size > math.MaxInt64-base {
		return h, errors.New("store: public source native row positions overflow")
	}
	h.next = base + size
	for i := range h.bases {
		h.bases[i] += base - 1
	}
	return h, nil
}

func (h *publicEventHeader) checkProvenance(raw [][]byte) error {
	if len(raw) != len(publicEventColumnTypes) || len(raw[auditProjectionColumns+1]) != 1 || raw[auditProjectionColumns+1][0] != 0 {
		return errors.New("store: a public span has invalid facts provenance")
	}
	frozen := raw[auditProjectionColumns]
	if h.backfilled {
		micros, ok := int64Value(frozen)
		if !ok || micros != h.frozenAt.UnixMicro()-postgresEpochMicros {
			return errors.New("store: a public span has another facts freeze time")
		}
	} else if frozen != nil {
		return errors.New("store: an inline public span has backfill provenance")
	}
	return nil
}

func publicSourceInstant(at time.Time) bool {
	return at.UTC().Year() >= 0 && at.UTC().Year() <= 9999 && at.Nanosecond()%1000 == 0
}

func publicSourceTime(raw []byte) (time.Time, error) {
	if len(raw) != 8 {
		return time.Time{}, errors.New("store: a public source timestamp has invalid width")
	}
	micros := int64(binary.BigEndian.Uint64(raw))
	if micros < -62_167_219_200_000_000-postgresEpochMicros || micros > 253_402_300_799_999_999-postgresEpochMicros {
		return time.Time{}, errors.New("store: a public source timestamp is outside years 0 to 9999")
	}
	return time.UnixMicro(micros + postgresEpochMicros).UTC(), nil
}

func publicEventAfter(a, b audit.ProjectionIdentity) bool {
	return a.At.After(b.At) || a.At.Equal(b.At) && a.AuditID > b.AuditID
}

func (p *PublicEvent) visit(visit func(*PublicEvent) (bool, error)) (bool, error) {
	defer func() {
		p.source.fill = nil
		p.projection = nil
		p.clearPending()
	}()
	if err := p.Rewind(); err != nil {
		return false, err
	}
	more, err := visit(p)
	if p.err != nil {
		return false, p.err
	}
	if err == nil && more && !p.done {
		err = errors.New("store: a public source cannot skip an unfinished event")
	}
	return more, err
}

// Rewind reconstructs the event from its immutable beginning without another source operation.
// It resets codec progress, not the operation's first error or its last-FETCH window.
func (p *PublicEvent) Rewind() error {
	if p.err != nil {
		return p.err
	}
	if p.source.fill == nil {
		return errors.New("store: a public event read outside its source callback")
	}
	var err error
	p.projection, err = audit.NewPublicEvent(audit.PublicEventVersion1, p.header.identity, p.header.frozenAt, &p.source)
	p.done = false
	p.clearPending()
	p.err = err
	return err
}

// Window fills dst across early pure Window returns, on the operation's same native portal.
// On failure it clears all of dst, reports no bytes or completion, and retains the first native
// source error rather than the codec's source-error code. No later call can turn it into EOF.
func (p *PublicEvent) Window(ctx context.Context, dst []byte) (int, bool, error) {
	if p.err != nil {
		clear(dst)
		return 0, false, p.err
	}
	f := p.source.fill
	if f == nil {
		clear(dst)
		return 0, false, errors.New("store: a public event read outside its source callback")
	}
	var n int
	var err error
	switch {
	case f.err != nil:
		err = f.err
	case ctx.Err() != nil:
		err = ctx.Err()
	case len(dst) == 0:
		err = errors.New("store: a public event window needs a buffer")
	default:
		if p.pending {
			dst[0], n, p.done = p.pendingByte, 1, p.pendingDone
			p.clearPending()
		}
		for n < len(dst) && !p.done {
			var k int
			k, p.done, err = p.projection.Window(ctx, dst[n:])
			p.windows++
			if err != nil {
				break
			}
			if k < 0 || k > len(dst)-n || k == 0 && !p.done {
				err = errors.New("store: the public projection window made no valid progress")
				break
			}
			n += k
		}
	}
	if f.err != nil {
		err = f.err
	}
	if err != nil {
		p.err = err
		p.clearPending()
		clear(dst)
		return 0, false, err
	}
	return n, p.done, nil
}
