package store

import (
	"cmp"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strconv"
	"time"
	"unsafe"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/cipher/audit"
)

// auditProjectionRunSourceSQL is a run's source query: the audit rows its three parallel arrays
// name, in the arrays' order, each selected once into a materialized row, and each row's spans
// from the same native helper the per-row source query reads (auditProjectionSourceSQL), its
// header first. It answers the per-row query's columns, row after row, and reads each row's own
// nullable facts and no other table. An identity that names no row answers nothing. The
// materialized rows are ordered by their place in the arrays, so the outer sort only orders each
// row's own spans (an incremental sort on that place) and the helper runs for a row only as the
// cursor nears it.
const auditProjectionRunSourceSQL = `WITH selected AS MATERIALIZED (
  SELECT c.place, a.source_generation, a.at, a.id, a.xact_id, a.kind,
         a.enrollment_id, a.request_id, a.grant_id, a.actor,
         a.detail, a.facts
  FROM unnest($1::uuid[], $2::timestamptz[], $3::bigint[]) WITH ORDINALITY AS c(source_generation, at, id, place)
  JOIN audit AS a ON a.source_generation = c.source_generation AND a.at = c.at AND a.id = c.id
  ORDER BY c.place
)
SELECT s.source_generation, s.at, s.id, p.*
FROM selected AS s
CROSS JOIN LATERAL audit_projection_spans_v1(
  s.xact_id, s.kind, s.enrollment_id, s.request_id, s.grant_id,
  s.actor, s.detail, s.facts
) AS p
ORDER BY s.place, p.record_kind, p.segment, p.ordinal`

// auditProjectionRunCursor is the one portal a run's transaction declares. Its name tells a
// run's statements from a caller fill's (auditProjectionCursor).
const auditProjectionRunCursor = "audit_projection_run_v1"

const (
	// auditProjectionRunRows is the most rows one run selects and serves.
	auditProjectionRunRows = 1000
	// auditProjectionRunTime is how long after its BEGIN a run goes on taking rows: the first row
	// boundary after it ends the run's transaction.
	auditProjectionRunTime = 2 * time.Second
	// auditProjectionRunFetchRows is the most native rows one FETCH FORWARD of a run asks for,
	// across row boundaries.
	auditProjectionRunFetchRows = 256
	// auditProjectionRunRowBytes bounds a row a run serves: its decoded source bytes as the run
	// holds them, each span's record (auditProjectionRunSpanBytes) and payload. A row above it
	// leaves the run. It is no stored or compressed size: a compressible row is small on disk and
	// large once decoded.
	auditProjectionRunRowBytes = 256 << 10
	// auditProjectionRunSpanBytes is what one buffered span's record costs a run.
	auditProjectionRunSpanBytes = int64(unsafe.Sizeof(audit.ProjectionSpan{}))
)

// Why a run's transaction ended, the run log line's ended word.
const (
	// runEndedRows: the run read every row it selected (auditProjectionRunRows at most).
	runEndedRows = "limit-rows"
	// runEndedTime: auditProjectionRunTime passed, and the run ended at the next row boundary.
	runEndedTime = "limit-time"
	// runEndedLeft: a row was above auditProjectionRunRowBytes and left the run.
	runEndedLeft = "left"
	// runEndedClosed: the caller closed the run, or a fill returned before its row's end.
	runEndedClosed = "closed"
	// runEndedError: an error ended it, its transaction rolled back.
	runEndedError = "error"
)

var (
	// ErrAuditProjectionRunEnded is a row a run does not serve: the run ended before its cursor
	// reached the row, or the row is not the run's next one. A new run, or the per-row source,
	// serves it; nothing of it was output.
	ErrAuditProjectionRunEnded = errors.New("store: the audit projection run serves no more rows")
	// ErrAuditProjectionRunLeft is a row whose decoded source is above the run bound
	// (auditProjectionRunRowBytes): it left the run before any of its output was produced, and
	// the per-row source (AuditProjection) serves it.
	ErrAuditProjectionRunLeft = errors.New("store: the audit row's decoded source is above the run bound; it left the run")
)

// AuditProjectionRun serves a bounded run of audit rows' projections, in export order, from one
// source operation on the store's work pool: one READ COMMITTED READ ONLY transaction, its idle
// time bounded to 30 s (boundIdleSource), and one NO SCROLL WITHOUT HOLD cursor over the run's
// source query, which selects each of its rows once. The run reads that cursor with FETCH
// FORWARD alone, in batches of native rows that cross row boundaries, and never moves it back:
// its transaction holds BEGIN, the idle bound, the DECLARE, FETCH FORWARD statements, CLOSE and
// COMMIT or ROLLBACK, and nothing else. Every native row is held to the per-row source's checks:
// its binary columns and DataRow bound, its row's identity, its header's counts and its span's
// coordinates, piece rules and continuity.
//
// The run collects each row's spans, once, into a buffer of its own, bounded by
// auditProjectionRunRowBytes, before any of the row's output is made; that buffer answers every
// read of the row's pure audit.Projection, its lookahead replays and descriptor prepasses
// included, so the projection is byte for byte the per-row source's. A row found above the bound
// (from its header's span count, or as its payload arrives) leaves the run: the run's transaction
// ends at that row's boundary with CLOSE and COMMIT, and the row's Window answers
// ErrAuditProjectionRunLeft, for the per-row source to serve it. The rows a FETCH read beyond the
// current one are held, each within the same bound, for their turn.
//
// A run ends its transaction at a row boundary: once it read every row it selected, at most
// auditProjectionRunRows; at the first row boundary after auditProjectionRunTime from its BEGIN,
// a row the cursor was reading then read to its end first; and when a row leaves it. A fill that
// returns before its row's end, so that no transaction is open while the caller writes out a part
// of a row, and Close end it wherever the cursor stands. Rows it read whole before its end are
// still served from their buffers; a row it had not read whole, none of whose output was made,
// answers ErrAuditProjectionRunEnded at Row, for a new run. The transaction is never given a
// transaction ID.
//
// A caller whose context ends while a call runs a statement has it cancelled natively, and the
// run rolls back within pgmigrate.LockTimeout and gives its connection back only after a
// confirmed ROLLBACK, discarding it otherwise, as a fill does (AuditProjection). An error of the
// run's source fails the run for good: the row being filled and every later call answer it, and
// nothing of the row is output. A run is not safe for concurrent use; Close logs one line of its
// safe counts.
//
// A run opened on a context that carries an AuditSourceTimer is one of the source transactions
// it times, from just before its BEGIN to the end of its COMMIT or ROLLBACK; its overrun line
// names its first row and the last row its cursor reached.
type AuditProjectionRun struct {
	store   *Store
	version uint32
	ids     []audit.ProjectionIdentity
	// fetchRows, pureWindow, maxRows and maxTime are 0 in production: auditProjectionRunFetchRows,
	// the rest of dst, auditProjectionRunRows and auditProjectionRunTime. A test lowers them.
	fetchRows, pureWindow, maxRows int
	maxTime                        time.Duration

	// fill is the run's source operation while its transaction is open; watching is whether a
	// call's context is being watched for it.
	fill     *projectionFill
	watching bool
	opened   bool
	begun    time.Time
	// timer times the run's transaction, from timed, just before its BEGIN: the AuditSourceTimer
	// on the context of the call that opened it, nil for none.
	timer *AuditSourceTimer
	timed time.Time
	// ended is why the transaction ended, "" before; ending is limit-time once Row refused a row
	// for the time limit, before Close ended the transaction.
	ended, ending string
	closed        bool
	err           error

	// selected is how many of ids the run's query names; passed how many of those the cursor has
	// gone past, its header read or its absence shown; next the index of the row Row hands out
	// next. entries[i] is ids[i]'s row from when Row hands it out or the cursor reaches it until
	// it is served; fetching is the row whose spans are still arriving. draining is set once a row
	// left inside the FETCH in flight, whose answer is then drained unread; exhausted once the
	// cursor answered its end.
	selected, passed, next int
	entries                []*runRow
	free                   []*runRow
	fetching               *runRow
	draining, exhausted    bool
	scratch                projectionRow

	// The run's safe counts: rows served, rows that left, FETCH statements, pure Window calls and
	// projected bytes, and the audit id of the last row served or left.
	rows, left, fetches, windows int
	bytes                        int64
	last                         int64
	readID                       uint64
	pid                          uint32
}

// runRowState is how far a run has read one of its rows.
type runRowState uint8

const (
	// rowPending: handed out, its header not read yet.
	rowPending runRowState = iota
	// rowFetching: its header read, its spans arriving.
	rowFetching
	// rowComplete: every span read and checked.
	rowComplete
	// rowOver: above the run bound; it leaves the run.
	rowOver
	// rowMissing: no audit row has its identity.
	rowMissing
	// rowDropped: the run's transaction ended before the row was read whole.
	rowDropped
)

// runRow is one row of a run and its buffer: its header's counts, the index of each segment's
// first span, and the spans read so far, each payload in data.
type runRow struct {
	identity  audit.ProjectionIdentity
	state     runRowState
	counts    [auditProjectionSegments]int64
	starts    [auditProjectionSegments]int
	segment   int
	ordinal   int64
	remaining int64
	size      int64
	spans     []audit.ProjectionSpan
	data      []byte
}

// NewAuditProjectionRun returns a run, under the recorded codec version, over the audit rows
// identities names, in export order, read through st's work pool. It reads nothing yet: the first
// row's first Window call opens the run. It selects at most the first auditProjectionRunRows
// identities. Each identity's At must be the row's at to the microsecond, and identities must not
// change while the run is open.
func NewAuditProjectionRun(st *Store, version uint32, identities []audit.ProjectionIdentity) (*AuditProjectionRun, error) {
	if len(identities) == 0 {
		return nil, errors.New("store: an audit projection run needs a row")
	}
	for _, identity := range identities {
		if identity.At.Nanosecond()%1000 != 0 {
			return nil, errors.New("store: an audit projection's time is a PostgreSQL timestamptz, whole microseconds")
		}
	}
	// The codec refuses a version it has not, before the run reads anything.
	if _, err := audit.NewProjection(version, identities[0], &runSource{}); err != nil {
		return nil, err
	}
	return &AuditProjectionRun{store: st, version: version, ids: identities, readID: projectionReads.Add(1)}, nil
}

// Row hands out identity's row, which must be the run's next: its Window serves the row's
// projection from the run. It answers ErrAuditProjectionRunEnded, and hands out nothing, when the
// run will not read that row: it is not the next one, the run selected no more rows, or the run's
// transaction ended, or passed auditProjectionRunTime, before its cursor reached the row.
func (r *AuditProjectionRun) Row(identity audit.ProjectionIdentity) (*AuditProjectionRunRow, error) {
	if r.err != nil {
		return nil, r.err
	}
	if r.closed {
		return nil, ErrAuditProjectionRunEnded
	}
	if r.entries == nil {
		r.selected = min(len(r.ids), cmp.Or(r.maxRows, auditProjectionRunRows))
		r.entries = make([]*runRow, r.selected)
	}
	if r.next >= r.selected || !sameIdentity(r.ids[r.next], identity) {
		return nil, ErrAuditProjectionRunEnded
	}
	row := r.entries[r.next]
	reached := row != nil && (row.state == rowComplete || row.state == rowOver || row.state == rowMissing ||
		row.state == rowFetching && r.fill != nil)
	if !reached {
		if r.ended != "" {
			return nil, ErrAuditProjectionRunEnded
		}
		if r.timeUp() {
			r.ending = runEndedTime
			return nil, ErrAuditProjectionRunEnded
		}
	}
	row = r.entry(r.next)
	r.next++
	return &AuditProjectionRunRow{run: r, index: r.next - 1, row: row, readID: projectionReads.Add(1)}, nil
}

// Close ends the run: an open transaction closes its cursor and commits, or rolls back when ctx
// has ended, and a row it had read only in part is dropped. Then it logs the run's one line,
// "audit projection run", at INFO: its generation, first and last audit id, rows served and left,
// FETCH statements, pure Window calls, bytes, why it ended and whether it succeeded.
// It also records read, backend_pid and selected_rows, the selected safe row identities.
// A second Close does nothing. A row already handed out and read whole may still finish from its buffer.
func (r *AuditProjectionRun) Close(ctx context.Context) error {
	if r.closed {
		return nil
	}
	r.closed = true
	var err error
	switch {
	case r.fill != nil:
		err = r.end(ctx, cmp.Or(r.ending, runEndedClosed))
	case r.ended == "":
		r.ended = cmp.Or(r.ending, runEndedClosed)
	}
	r.free = nil
	logger := slog.Default()
	if logger.Enabled(ctx, slog.LevelInfo) {
		logger.LogAttrs(ctx, slog.LevelInfo, "audit projection run",
			slog.String("generation", audit.SourceGeneration(r.ids[0].SourceGeneration).String()),
			slog.Int64("first_audit_id", r.ids[0].AuditID),
			slog.Int64("last_audit_id", r.last),
			slog.Int("rows", r.rows),
			slog.Int("rows_left", r.left),
			slog.Int("fetches", r.fetches),
			slog.Int("window_calls", r.windows),
			slog.Int64("bytes", r.bytes),
			slog.String("ended", r.ended),
			slog.Bool("success", r.err == nil),
			slog.Uint64("read", r.readID),
			slog.Uint64("backend_pid", uint64(r.pid)),
			slog.Any("selected_rows", r.ids[:r.selected]))
	}
	return err
}

// sameIdentity reports whether a and b name the same audit row.
func sameIdentity(a, b audit.ProjectionIdentity) bool {
	return a.SourceGeneration == b.SourceGeneration && a.AuditID == b.AuditID && a.At.Equal(b.At)
}

// timeUp reports whether auditProjectionRunTime has passed since the run's BEGIN.
func (r *AuditProjectionRun) timeUp() bool {
	return r.opened && time.Since(r.begun) >= cmp.Or(r.maxTime, auditProjectionRunTime)
}

// entry is ids[i]'s row, a new pending one if the run holds none yet.
func (r *AuditProjectionRun) entry(i int) *runRow {
	if r.entries[i] == nil {
		row := &runRow{}
		if n := len(r.free); n > 0 {
			row = r.free[n-1]
			r.free = r.free[:n-1]
		}
		*row = runRow{identity: r.ids[i], spans: row.spans[:0], data: row.data[:0]}
		r.entries[i] = row
	}
	return r.entries[i]
}

// release forgets ids[i]'s row, served, and keeps its buffers for a later row.
func (r *AuditProjectionRun) release(i int, row *runRow) {
	if r.entries[i] == row {
		r.entries[i] = nil
	}
	if !r.closed {
		r.free = append(r.free, row)
	}
}

// prepare reads, for one of the run's calls on ctx, until row is complete, above the bound or
// shown missing, opening the run if it is not yet, and then ends the run's transaction if it
// stands at a row boundary it must end at (settle). An error fails the run (abort).
func (r *AuditProjectionRun) prepare(ctx context.Context, row *runRow) error {
	if r.err != nil {
		return r.err
	}
	waiting := row.state == rowPending || row.state == rowFetching
	if !waiting && r.fill == nil {
		return nil
	}
	if r.fill == nil && (r.opened || r.closed) {
		// The run's transaction ended, or the run was closed, before its cursor reached the row.
		return nil
	}
	if err := ctx.Err(); err != nil {
		return r.abort(ctx, err)
	}
	if r.fill == nil {
		if err := r.open(ctx); err != nil {
			return r.abort(ctx, err)
		}
	}
	r.arm(ctx)
	for (row.state == rowPending || row.state == rowFetching) && !r.draining && !r.exhausted {
		count := int64(cmp.Or(r.fetchRows, auditProjectionRunFetchRows))
		if r.fetching != nil && r.timeUp() {
			count = min(count, r.fetching.remaining)
		}
		if err := r.fetch(count); err != nil {
			return r.abort(ctx, err)
		}
	}
	return r.settle(ctx)
}

// open takes a work-pool connection, begins the run's READ COMMITTED READ ONLY transaction,
// bounds its idle time and declares its NO SCROLL cursor over its selected rows.
func (r *AuditProjectionRun) open(ctx context.Context) error {
	pool, err := r.store.WorkPool(ctx)
	if err != nil {
		return err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return err
	}
	f := newFill(ctx, conn, auditProjectionRunCursor)
	r.pid = conn.Conn().PgConn().PID()
	r.fill, r.opened, r.begun = f, true, time.Now()
	r.arm(ctx)
	r.timer = auditSourceTimerOf(ctx)
	r.timed = r.timer.begin()
	tx, err := conn.BeginTx(f.statements, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	f.tx = tx
	if _, err := tx.Exec(f.statements, boundIdleSource); err != nil {
		return err
	}
	generations := make([]pgtype.UUID, r.selected)
	ats := make([]time.Time, r.selected)
	ids := make([]int64, r.selected)
	for i, identity := range r.ids[:r.selected] {
		generations[i] = pgtype.UUID{Bytes: identity.SourceGeneration, Valid: true}
		ats[i], ids[i] = identity.At, identity.AuditID
	}
	_, err = tx.Exec(f.statements, projectionStatement("declare "+auditProjectionRunCursor+" no scroll cursor without hold for "+auditProjectionRunSourceSQL, r.readID, 0),
		pgx.QueryExecModeDescribeExec, generations, ats, ids)
	return err
}

// fetch runs one FETCH FORWARD of at most count native rows and takes each in turn. An answer
// short of count is the cursor's end: the rows it never reached have no audit row.
func (r *AuditProjectionRun) fetch(count int64) error {
	r.fetches++
	got, err := r.fill.fetchRaw("fetch forward "+strconv.FormatInt(count, 10)+" from "+auditProjectionRunCursor, func(i int, raw [][]byte) error {
		if int64(i) >= count {
			return errors.New("store: a run's FETCH answered more rows than it asked for")
		}
		return r.take(raw)
	})
	if err != nil {
		return err
	}
	if int64(got) < count && !r.draining {
		if row := r.fetching; row != nil {
			return fmt.Errorf("store: the run's cursor ended %d native rows short of audit row %d's header counts", row.remaining, row.identity.AuditID)
		}
		for ; r.passed < r.selected; r.passed++ {
			r.entry(r.passed).state = rowMissing
		}
		r.exhausted = true
	}
	return nil
}

// take reads one native row: the next span of the row being read, or else the header of the
// next row the cursor reaches, any selected rows before it shown missing. After a row left
// inside this FETCH, the rest of its answer is drained unread.
func (r *AuditProjectionRun) take(raw [][]byte) error {
	if r.draining {
		return nil
	}
	if row := r.fetching; row != nil {
		if err := r.scratch.decode(raw, row.identity); err != nil {
			return err
		}
		span, err := projectionSpan(&r.scratch, audit.ProjectionSegment(row.segment), row.ordinal)
		if err != nil {
			return err
		}
		row.size += int64(len(span.Data))
		if row.size > auditProjectionRunRowBytes {
			r.leave(row)
			return nil
		}
		if span.Data != nil {
			span.Data = row.keep(span.Data)
		}
		row.spans = append(row.spans, span)
		row.remaining--
		if row.ordinal++; row.ordinal == row.counts[row.segment] {
			row.segment, row.ordinal = row.segment+1, 0
		}
		if row.remaining > 0 {
			return nil
		}
		r.fetching = nil
		for segment, count := range row.counts {
			if err := checkSpanContinuity(row.spans[row.starts[segment]:row.starts[segment]+int(count)], 0, count); err != nil {
				return err
			}
		}
		row.state = rowComplete
		return nil
	}
	at, err := r.headerOf(raw)
	if err != nil {
		return err
	}
	if err := r.scratch.decode(raw, r.ids[at]); err != nil {
		return err
	}
	counts, bases, err := projectionHeader(&r.scratch)
	if err != nil {
		return err
	}
	for ; r.passed < at; r.passed++ {
		r.entry(r.passed).state = rowMissing
	}
	row := r.entry(at)
	r.passed = at + 1
	if row.state != rowPending {
		return fmt.Errorf("store: the run read audit row %d's header twice", row.identity.AuditID)
	}
	row.counts = counts
	last := auditProjectionSegments - 1
	spans := bases[last] + counts[last] - 2
	if spans > auditProjectionRunRowBytes/auditProjectionRunSpanBytes {
		r.leave(row)
		return nil
	}
	for segment := range bases {
		row.starts[segment] = int(bases[segment] - 2)
	}
	row.state, row.remaining, row.size = rowFetching, spans, spans*auditProjectionRunSpanBytes
	row.spans = slices.Grow(row.spans[:0], int(spans))
	r.fetching = row
	return nil
}

// headerOf is the index in the run's selected rows of the row a header names: the next one the
// cursor has not passed, or a later one when the rows between have no audit row.
func (r *AuditProjectionRun) headerOf(raw [][]byte) (int, error) {
	if len(raw) != auditProjectionColumns || len(raw[0]) != 16 || len(raw[1]) != 8 || len(raw[2]) != 8 {
		return 0, errors.New("store: a projection native row without its row's identity")
	}
	generation := [16]byte(raw[0])
	at := int64(binary.BigEndian.Uint64(raw[1])) + postgresEpochMicros
	id := int64(binary.BigEndian.Uint64(raw[2]))
	for i := r.passed; i < r.selected; i++ {
		if c := r.ids[i]; c.AuditID == id && c.SourceGeneration == generation && c.At.UnixMicro() == at {
			return i, nil
		}
	}
	return 0, errors.New("store: a run's native row belongs to none of the rows it has still to read")
}

// leave marks row above the run bound, keeps none of its spans, and drains the rest of the FETCH
// in flight: the run ends at the row's boundary.
func (r *AuditProjectionRun) leave(row *runRow) {
	row.state, row.spans, row.data = rowOver, row.spans[:0], row.data[:0]
	r.fetching, r.draining = nil, true
}

// keep copies payload into the row's data and answers the copy. When data must grow, every span
// kept so far moves with it: their payloads lie in data in span order.
func (row *runRow) keep(payload []byte) []byte {
	if len(row.data)+len(payload) > cap(row.data) {
		grown := make([]byte, len(row.data), min(max(2*cap(row.data), len(row.data)+len(payload), 4<<10), auditProjectionRunRowBytes))
		copy(grown, row.data)
		at := 0
		for i := range row.spans {
			if n := len(row.spans[i].Data); n > 0 {
				row.spans[i].Data = grown[at : at+n : at+n]
				at += n
			}
		}
		row.data = grown
	}
	start := len(row.data)
	row.data = append(row.data, payload...)
	return row.data[start:len(row.data):len(row.data)]
}

// settle ends the run's transaction when its cursor stands at a row boundary it must end at: a
// row left, every selected row was read, or the time limit passed, a row still arriving then
// read to its end first. Otherwise it stops watching the call's context, and a context that ended
// meanwhile fails the run.
func (r *AuditProjectionRun) settle(ctx context.Context) error {
	if r.fill == nil {
		return nil
	}
	if r.timeUp() && !r.draining && !r.exhausted {
		for r.fetching != nil {
			if err := r.fetch(min(int64(cmp.Or(r.fetchRows, auditProjectionRunFetchRows)), r.fetching.remaining)); err != nil {
				return r.abort(ctx, err)
			}
		}
	}
	switch {
	case r.draining:
		return r.end(ctx, runEndedLeft)
	case r.exhausted || r.passed == r.selected && r.fetching == nil:
		return r.end(ctx, runEndedRows)
	case r.timeUp() && r.fetching == nil:
		return r.end(ctx, runEndedTime)
	}
	if r.disarm() {
		return r.abort(ctx, context.Cause(ctx))
	}
	return nil
}

// arm watches ctx for the run's open transaction, once per call.
func (r *AuditProjectionRun) arm(ctx context.Context) {
	if r.fill != nil && !r.watching {
		r.fill.watch(ctx)
		r.watching = true
	}
}

// disarm stops watching the call's context and reports whether its end already started the
// native cancellation.
func (r *AuditProjectionRun) disarm() bool {
	if !r.watching {
		return false
	}
	r.watching = false
	if r.fill.stopWatch() {
		return false
	}
	<-r.fill.watched
	return true
}

// end closes the run's cursor and commits at the row boundary it stands at, for reason (the
// projectionFill's end, which rolls back instead once ctx ended), and drops every row it had not
// read whole.
func (r *AuditProjectionRun) end(ctx context.Context, reason string) error {
	f := r.fill
	r.arm(ctx)
	r.fill, r.watching = nil, false
	r.drop()
	err := f.end(ctx, true)
	r.timeEnd(ctx)
	if err != nil {
		r.ended = runEndedError
		r.err = fmt.Errorf("audit projection run: %w", err)
		return r.err
	}
	r.ended = reason
	return nil
}

// abort fails the run for good with err, rolling back an open transaction within the cleanup
// bound (projectionFill's end), and answers the run's error.
func (r *AuditProjectionRun) abort(ctx context.Context, err error) error {
	if cause := context.Cause(ctx); cause != nil && !errors.Is(err, cause) {
		err = fmt.Errorf("%w: %w", err, cause)
	}
	if f := r.fill; f != nil {
		r.arm(ctx)
		r.fill, r.watching = nil, false
		endErr := f.end(ctx, false)
		r.timeEnd(ctx)
		if endErr != nil {
			err = errors.Join(err, endErr)
		}
	}
	r.drop()
	r.ended = runEndedError
	r.err = fmt.Errorf("audit projection run: %w", err)
	return r.err
}

// timeEnd reports the run's transaction, whose COMMIT or ROLLBACK has just ended, to its timer:
// its first row and the last row its cursor reached, the header it read last or the row it
// showed missing last, or its first row when it reached none.
func (r *AuditProjectionRun) timeEnd(ctx context.Context) {
	if r.timer == nil {
		return
	}
	last := r.ids[max(r.passed, 1)-1]
	r.timer.end(ctx, sourceRun, r.ids[0].SourceGeneration, r.timed,
		slog.Int64("first_audit_id", r.ids[0].AuditID), slog.Int64("last_audit_id", last.AuditID))
}

// drop marks every row the run had not read whole when its transaction ended.
func (r *AuditProjectionRun) drop() {
	for _, row := range r.entries {
		if row != nil && (row.state == rowPending || row.state == rowFetching) {
			row.state, row.spans, row.data = rowDropped, row.spans[:0], row.data[:0]
		}
	}
	r.fetching = nil
}

// AuditProjectionRunRow is one row of a run, handed out by AuditProjectionRun.Row. Its Window is
// auditexport.Window: each call is one caller fill of the row's projection, from the row's buffer
// once the run read it whole. A row above the run bound answers ErrAuditProjectionRunLeft, one
// the run did not reach ErrAuditProjectionRunEnded, and one with no audit row
// ErrAuditProjectionRowMissing, each with no output. An error fails the row for good.
type AuditProjectionRunRow struct {
	run        *AuditProjectionRun
	index      int
	row        *runRow
	source     runSource
	projection *audit.Projection
	done       bool
	err        error
	windows    int
	readID     uint64
	fills      int
}

// PureWindowCalls returns the cumulative number of pure audit.Projection.Window calls this row
// made, including failed calls.
func (w *AuditProjectionRunRow) PureWindowCalls() int { return w.windows }

// Window writes at most len(dst) bytes of the row's projection, and done reports its last byte.
// Its first call reads the row from the run. A call that returns before the row's end first ends
// the run's transaction, the row read whole, so no source transaction is open while the caller
// writes the part out. On an error it clears dst and returns (0, false, err), and every later call
// returns the same error.
// Each call that starts a fill logs "audit projection run fill" at INFO with its safe row,
// read/run/fill identity, backend_pid, Window count, bytes, done, success and left flags.
func (w *AuditProjectionRunRow) Window(ctx context.Context, dst []byte) (n int, done bool, err error) {
	if w.err != nil {
		clear(dst)
		return 0, false, w.err
	}
	if w.done {
		return 0, true, nil
	}
	if len(dst) == 0 {
		w.err = errors.New("store: an audit projection fill needs a buffer")
		return 0, false, w.err
	}
	r := w.run
	w.fills++
	startWindows := w.windows
	defer func() {
		logger := slog.Default()
		if logger.Enabled(ctx, slog.LevelInfo) {
			id := r.ids[w.index]
			logger.LogAttrs(ctx, slog.LevelInfo, "audit projection run fill",
				slog.String("generation", audit.SourceGeneration(id.SourceGeneration).String()),
				slog.Time("at", id.At),
				slog.Int64("audit_id", id.AuditID),
				slog.Uint64("read", w.readID),
				slog.Uint64("run", r.readID),
				slog.Int("fill", w.fills),
				slog.Int("window_calls", w.windows-startWindows),
				slog.Int("bytes", n),
				slog.Bool("done", done),
				slog.Bool("success", err == nil),
				slog.Bool("left", errors.Is(err, ErrAuditProjectionRunLeft)),
				slog.Uint64("backend_pid", uint64(r.pid)))
		}
	}()
	if w.projection == nil {
		if err := r.prepare(ctx, w.row); err != nil {
			return w.fail(dst, err)
		}
		switch w.row.state {
		case rowOver:
			r.left++
			r.last = w.row.identity.AuditID
			return w.fail(dst, ErrAuditProjectionRunLeft)
		case rowMissing:
			return w.fail(dst, ErrAuditProjectionRowMissing)
		case rowDropped, rowPending, rowFetching:
			return w.fail(dst, ErrAuditProjectionRunEnded)
		}
		w.source.row = w.row
		projection, err := audit.NewProjection(r.version, w.row.identity, &w.source)
		if err != nil {
			return w.fail(dst, err)
		}
		w.projection = projection
	}
	n, done, err = w.read(ctx, dst)
	r.windows += w.windows - startWindows
	if err != nil {
		return w.fail(dst, err)
	}
	r.bytes += int64(n)
	if done {
		w.done = true
		r.rows++
		r.last = w.row.identity.AuditID
		r.release(w.index, w.row)
		w.row, w.source.row, w.projection = nil, nil, nil
		return n, true, nil
	}
	if r.fill != nil {
		if err := r.end(ctx, runEndedClosed); err != nil {
			return w.fail(dst, err)
		}
	}
	return n, false, nil
}

// read makes the fill's pure Window calls over the row's buffer.
func (w *AuditProjectionRunRow) read(ctx context.Context, dst []byte) (int, bool, error) {
	n := 0
	for n < len(dst) {
		end := len(dst)
		if pure := w.run.pureWindow; pure > 0 {
			end = min(end, n+pure)
		}
		k, done, err := w.projection.Window(ctx, dst[n:end])
		w.windows++
		if err != nil {
			if w.source.err != nil && !errors.Is(err, w.source.err) {
				err = fmt.Errorf("%w: %w", err, w.source.err)
			}
			return 0, false, err
		}
		if k < 0 || k > end-n || k == 0 && !done {
			return 0, false, errors.New("store: the projection window made no valid progress")
		}
		n += k
		if done {
			return n, true, nil
		}
	}
	return n, false, nil
}

// fail clears dst and fails the row for good with err.
func (w *AuditProjectionRunRow) fail(dst []byte, err error) (int, bool, error) {
	clear(dst)
	w.err = fmt.Errorf("audit projection of audit row %d: %w", w.run.ids[w.index].AuditID, err)
	return 0, false, w.err
}

// runSource is the audit.ProjectionSpanSource a run row's pure projection reads: the row's
// buffer, read whole and checked before the first read. Data stays valid for the row's life.
type runSource struct {
	row *runRow
	// err is the first error a read met, which the pure projection reports only by a code.
	err error
}

// ReadSpans answers at most len(dst) spans of at's segment from at, and (0, io.EOF) only past
// the segment's end.
func (s *runSource) ReadSpans(ctx context.Context, at audit.SpanPosition, dst []audit.ProjectionSpan) (int, error) {
	n, err := s.read(ctx, at, dst)
	if err != nil && err != io.EOF && s.err == nil {
		s.err = err
	}
	return n, err
}

func (s *runSource) read(ctx context.Context, at audit.SpanPosition, dst []audit.ProjectionSpan) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	row := s.row
	if row == nil || row.state != rowComplete {
		return 0, errors.New("store: an audit projection read of a run row it has not read whole")
	}
	if int(at.Segment) >= auditProjectionSegments || at.Ordinal < 0 || len(dst) == 0 {
		return 0, errors.New("store: an invalid projection source position")
	}
	count := row.counts[at.Segment]
	if at.Ordinal >= count {
		return 0, io.EOF
	}
	start := row.starts[at.Segment] + int(at.Ordinal)
	return copy(dst, row.spans[start:start+int(min(int64(len(dst)), count-at.Ordinal))]), nil
}

var _ audit.ProjectionSpanSource = (*runSource)(nil)
