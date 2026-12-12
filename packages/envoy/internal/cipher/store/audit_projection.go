package store

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// auditProjectionSourceSQL is archive projection v1's source query: the one audit row its three
// parameters name, selected once into a materialized row, and that row's spans from the native
// helper (migration 20261206230535_audit_projection_spans), the header first. It reads the row's
// own nullable facts and joins no other table: a later backfill of audit_facts_backfill, or a
// change to a live request or enrollment, does not change what it answers.
const auditProjectionSourceSQL = `WITH selected AS MATERIALIZED (
  SELECT a.source_generation, a.at, a.id, a.xact_id, a.kind,
         a.enrollment_id, a.request_id, a.grant_id, a.actor,
         a.detail, a.facts
  FROM audit AS a
  WHERE a.source_generation = $1 AND a.at = $2 AND a.id = $3
)
SELECT s.source_generation, s.at, s.id, p.*
FROM selected AS s
CROSS JOIN LATERAL audit_projection_spans_v1(
  s.xact_id, s.kind, s.enrollment_id, s.request_id, s.grant_id,
  s.actor, s.detail, s.facts
) AS p
ORDER BY p.record_kind, p.segment, p.ordinal`

// auditProjectionCursor is the one portal a fill's transaction declares.
const auditProjectionCursor = "audit_projection_v1"

// projectionReads distinguishes complete reads and retries in this process. The source
// statement carries the same number, so observers need no query or transaction ID to join it.
var projectionReads atomic.Uint64

// projectionStatement labels a DECLARE with its read/fill identity. Its explicit DescribeExec mode
// uses an unnamed statement, not a cache entry for each read.
func projectionStatement(sql string, read uint64, fill int) string {
	var buf [96]byte
	label := append(buf[:0], " /* audit_projection_read "...)
	label = strconv.AppendUint(label, read, 10)
	label = append(label, ' ')
	label = strconv.AppendInt(label, int64(fill), 10)
	label = append(label, " */"...)
	return sql + string(label)
}

const (
	// auditProjectionFetchRows is the most span rows one FETCH asks for: one audit.Projection
	// batch. A FETCH also asks for no row past the end of the segment it reads.
	auditProjectionFetchRows = 16
	// maxAuditProjectionWindowBytes bounds the payload arena of the 16-span window.
	maxAuditProjectionWindowBytes = auditProjectionFetchRows * audit.MaxProjectionPayloadBytes
	// maxAuditProjectionRowBytes bounds each complete encoded DataRow a fill receives: its type
	// byte, length word, column count and every column's length word and value. A payload piece
	// of audit.MaxProjectionPayloadBytes fits it in binary with room to spare; in text, as hex, it
	// would not.
	maxAuditProjectionRowBytes = 512 << 10
	// auditProjectionSegments is how many segments projection v1 has, audit.SegmentXactID through
	// audit.SegmentFacts, each a count in the header row.
	auditProjectionSegments = int(audit.SegmentFacts) + 1
	// auditProjectionColumns is the source query's column count: the identity, the span columns
	// and the header's eight counts.
	auditProjectionColumns = 3 + 11 + auditProjectionSegments
	// postgresEpochMicros is 2000-01-01 00:00:00 UTC in microseconds since the Unix epoch:
	// timestamptz's binary form counts from it.
	postgresEpochMicros = 946_684_800_000_000
)

// auditProjectionColumnTypes is each source column's type, which a fill's every FETCH must
// answer in binary.
var auditProjectionColumnTypes = func() [auditProjectionColumns]uint32 {
	types := [auditProjectionColumns]uint32{
		pgtype.UUIDOID, pgtype.TimestamptzOID, pgtype.Int8OID,
		// record_kind, segment, ordinal, sequence, piece, byte_offset, span_kind, scalar_length,
		// piece_bytes, boolean_value, data
		pgtype.Int2OID, pgtype.Int2OID, pgtype.Int8OID, pgtype.Int8OID, pgtype.Int8OID, pgtype.Int8OID,
		pgtype.Int2OID, pgtype.Int8OID, pgtype.Int4OID, pgtype.BoolOID, pgtype.ByteaOID,
	}
	for i := 14; i < auditProjectionColumns; i++ {
		types[i] = pgtype.Int8OID
	}
	return types
}()

// ErrAuditProjectionRowMissing is a projection whose identity names no audit row: the source
// query answered no header.
var ErrAuditProjectionRowMissing = errors.New("store: no audit row has the projection's source generation, time and id")

// auditProjectionFillStop is when a caller fill stops adding fragments, counted from just before
// its BEGIN (fillStops): the 10-s source-transaction premise less room for the fragment that runs
// longest (a rewind's re-reads) and the COMMIT.
const auditProjectionFillStop = 8 * time.Second

// Why a caller fill returned: its log line's ended field.
const (
	// fillEndedRow is a fill that returned the row's last byte.
	fillEndedRow = "row"
	// fillEndedBuffer is a fill that filled dst.
	fillEndedBuffer = "buffer"
	// fillEndedTime is a fill the stop rule (fillStops) ended at a fragment boundary.
	fillEndedTime = "time"
)

// AuditProjection is one audit row's projection, read from the store's work pool. Its Window is
// auditexport.Window. Each Window call is one caller fill: it takes a work-pool connection, opens
// one READ COMMITTED READ ONLY transaction, bounds that transaction's idle time to 30 s
// (boundIdleSource), and in it opens one SCROLL WITHOUT HOLD cursor over the source
// query, which selects the row once, and reads the row's header, the span count of each segment.
// It then drives the pure audit.Projection's Window over that same cursor, through every early
// return, lookahead replay and descriptor prepass, until dst is full, the row ends, the stop rule
// ends it at a fragment boundary or an error.
// The pure projection reads the same spans through several readers, so a read that starts inside
// the rows of the fill's last FETCH is answered from those rows, with no statement. Any other read
// moves the cursor to its span's native row with MOVE ABSOLUTE, unless the cursor is there
// already, and FETCHes a bounded batch in binary, whose rows replace the last FETCH's. It checks
// every row's identity and coordinates against the header's counts as the row arrives: a mismatch
// fails the fill rather than drop or reorder a span. Before Window returns it closes the cursor
// and ends the transaction and gives the connection back, so no native resource lives between
// calls, and only the projection's private continuation carries the row forward; the next call
// selects the row again. The transaction is never given a transaction ID.
//
// A fill's every pure Window call ends at the next fragment boundary at most, a row offset that is
// a multiple of audit.ProjectionFragmentBytes, so the fill sees each boundary it reaches. At each
// boundary with room left in dst it times the fragment it has just read: from the previous
// boundary or, for its first, from the header's FETCH, when PostgreSQL has built the whole row,
// scaled to a whole fragment when the fill started inside it (fragmentStep). It returns at that
// boundary when its time since just before its BEGIN, plus twice the slowest such fragment of the
// fill, is past auditProjectionFillStop (fillStops), so that its source transaction ends within
// 10 s of its BEGIN. A step of less than half a fragment, which only a fill that starts just
// before a boundary has (in the exporter, the fill after an oversized row's classification, a few
// hundred bytes before 8 MiB), is not timed and decides nothing: scaled to a whole fragment, those
// few bytes would stop the fill there and cost one more materialization of the row. The fill's
// first decision then follows the whole fragment after that boundary. A fill always reaches its
// first decision or dst's end, so each makes progress, and where fills end never changes the
// row's bytes.
//
// One lazily grown payload arena is reused across fills within the 16-span bound.
// The active fill owns it and clears its full capacity before native cleanup, even on failure.
//
// A caller whose context ends during a fill has the statement in flight cancelled natively (a
// cancel request); the fill then rolls back within pgmigrate.LockTimeout of that moment, the
// bound the store already gives a reset or a close, and returns the connection to the pool only
// after a confirmed ROLLBACK, discarding it otherwise. Any error fails the projection for good, as
// audit.Projection's does: the row starts again from a new AuditProjection. An AuditProjection is
// not safe for concurrent use.
//
// The exporter reads its ordinary rows through runs (AuditProjectionRun), many rows to one
// source operation, and reads here, one fill at a time, a row that left a run, being above the
// run bound, and each recheck of a stored row.
type AuditProjection struct {
	store      *Store
	projection *audit.Projection
	source     projectionSource
	data       []byte
	done       bool
	err        error
	// fetchRows and pureWindow are 0 in production, auditProjectionFetchRows and the rest of
	// dst; a test sets a smaller FETCH, or a smaller pure Window, to vary them.
	fetchRows, pureWindow int
	// fills, windows and statements count caller fills, pure Window calls and the statements the
	// fills sent, including failed calls.
	fills, windows, statements int
	readID                     uint64
	pid                        uint32
	// offset is the row projection bytes the successful fills returned so far: the row offset
	// the next fill starts at.
	offset int64
	// now is the fills' clock, nil for time.Now; a test sets one to drive the stop rule. A fill
	// on a context that carries an AuditSourceTimer is timed on it too.
	now func() time.Time
	// size counts the row's decoded source bytes across its timed fills (sourceSize); overruns
	// counts the timed fills that ran past auditSourcePremise, and longest is the longest timed
	// fill's duration.
	size     sourceSize
	overruns int
	longest  time.Duration
}

// NewAuditProjection returns the projection, under the recorded codec version, of the audit row
// identity names, read through st's work pool. It reads nothing yet: each Window call selects the
// row once. identity.At must be the row's at to the microsecond, which is what PostgreSQL keeps.
func NewAuditProjection(st *Store, version uint32, identity audit.ProjectionIdentity) (*AuditProjection, error) {
	if identity.At.Nanosecond()%1000 != 0 {
		return nil, errors.New("store: an audit projection's time is a PostgreSQL timestamptz, whole microseconds")
	}
	p := &AuditProjection{store: st, source: projectionSource{identity: identity}, readID: projectionReads.Add(1)}
	projection, err := audit.NewProjection(version, identity, &p.source)
	if err != nil {
		return nil, err
	}
	p.projection = projection
	return p, nil
}

// PureWindowCalls returns the cumulative number of pure audit.Projection.Window calls this
// projection made, including failed calls. Its delta across one caller fill is that fill's count.
func (p *AuditProjection) PureWindowCalls() int { return p.windows }

// Window is one caller fill: it writes at most len(dst) bytes of the row's projection, and done
// reports its last byte. A fill may return fewer bytes than dst holds, at a fragment boundary, by
// the stop rule. On an error it clears dst and returns (0, false, err), and every later call
// returns the same error. Each fill logs its safe operation counts at INFO after native cleanup
// has finished, among them the statements it sent on its connection, BEGIN through COMMIT or
// ROLLBACK; the returned byte count and done flag describe no partial output on error. The safe
// join fields read, at and backend_pid identify its read instance, row time and backend. A
// successful fill's line also holds ended, why it returned: "row" (the row's last byte), "buffer"
// (dst full) or "time" (the stop rule), and fragments, the fragments its bytes fall in
// (fillFragments). A failed fill's line instead holds the pure projection's redaction state as
// the failure left it (audit.Projection.RedactionState): offsets, bounded search and anchored
// trial counts, and the last search's start, never scalar bytes.
//
// A fill on a context that carries an AuditSourceTimer is one of the source transactions it
// times, from just before its BEGIN, the stop rule's start, to the end of its COMMIT or ROLLBACK,
// on the fills' clock, and such fills count the row's decoded source bytes (sourceSize). A fill
// past auditSourcePremise counts and logs its overrun line, before its own line, whether or not
// it then fails. The fill that completes a row one or more of whose fills overran also logs the
// row's line (logRowOverran): its exact decoded source bytes when its timed fills counted every
// span row, its overrun count and its longest fill.
func (p *AuditProjection) Window(ctx context.Context, dst []byte) (n int, done bool, err error) {
	if p.err != nil {
		clear(dst)
		return 0, false, p.err
	}
	if p.done {
		return 0, true, nil
	}
	if len(dst) == 0 {
		p.err = errors.New("store: an audit projection fill needs a buffer")
		return 0, false, p.err
	}
	before, sent, start := p.windows, p.statements, p.offset
	ended := ""
	defer func() {
		logger := slog.Default()
		if logger.Enabled(ctx, slog.LevelInfo) {
			attrs := [17]slog.Attr{
				slog.String("generation", audit.SourceGeneration(p.source.identity.SourceGeneration).String()),
				slog.Int64("audit_id", p.source.identity.AuditID),
				slog.Int("fill", p.fills),
				slog.Int("bytes", n),
				slog.Int("window_calls", p.windows-before),
				slog.Int("statements", p.statements-sent),
				slog.Bool("done", done),
				slog.Bool("success", err == nil),
				slog.Uint64("read", p.readID),
				slog.Time("at", p.source.identity.At),
				slog.Uint64("backend_pid", uint64(p.pid)),
			}
			count := 11
			if err == nil {
				attrs[11], attrs[12] = slog.String("ended", ended), slog.Int64("fragments", fillFragments(start, n))
				count = 13
			} else {
				state := p.projection.RedactionState()
				attrs[11], attrs[12] = slog.Bool("redaction_ready", state.Ready), slog.Int64("redaction_start", state.Start)
				attrs[13], attrs[14] = slog.Int64("redaction_end", state.End), slog.Int("redaction_lookaheads", state.Lookaheads)
				attrs[15] = slog.Int64("redaction_last_lookahead", state.LastLookahead)
				attrs[16] = slog.Int("redaction_trials", state.Trials)
				count = len(attrs)
			}
			logger.LogAttrs(ctx, slog.LevelInfo, "audit projection fill", attrs[:count]...)
		}
	}()
	n, ended, err = p.fill(ctx, dst)
	if err != nil {
		clear(dst)
		p.err = fmt.Errorf("audit projection of audit row %d: %w", p.source.identity.AuditID, err)
		return 0, false, p.err
	}
	done = ended == fillEndedRow
	p.done = done
	p.offset += int64(n)
	if done && p.overruns > 0 {
		logRowOverran(ctx, p.source.identity, p.overruns, p.longest, &p.size)
	}
	return n, done, nil
}

// fillFragments is how many audit.ProjectionFragmentBytes fragments a fill's n bytes from row
// offset start fall in: the fragment boundaries (row offsets that are multiples of
// audit.ProjectionFragmentBytes) after start and at or before start+n, plus one when start+n is
// inside a fragment; 0 for a fill that wrote nothing.
func fillFragments(start int64, n int) int64 {
	if n == 0 {
		return 0
	}
	const fragmentBytes = audit.ProjectionFragmentBytes
	end := start + int64(n)
	fragments := end/fragmentBytes - start/fragmentBytes
	if end%fragmentBytes != 0 {
		fragments++
	}
	return fragments
}

// fill opens the fill's source operation, runs the pure Window over it until dst is full, the
// row ends, the stop rule ends it or an error, and ends the operation before it returns. It
// answers why the fill ended. With an AuditSourceTimer on ctx, it times the operation from just
// before its BEGIN to the end of its COMMIT or ROLLBACK, on the fills' clock, and the operation
// counts the row's decoded source bytes.
func (p *AuditProjection) fill(ctx context.Context, dst []byte) (int, string, error) {
	if err := ctx.Err(); err != nil {
		return 0, "", err
	}
	pool, err := p.store.WorkPool(ctx)
	if err != nil {
		return 0, "", err
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		return 0, "", err
	}
	p.fills++
	f := watchFill(ctx, conn, p.source.identity, p.fetchRows)
	f.read, f.fill, p.pid = p.readID, p.fills, conn.Conn().PgConn().PID()
	f.data, p.data = p.data, nil
	timer := auditSourceTimerOf(ctx)
	if timer != nil {
		f.size = &p.size
	}
	now := p.now
	if now == nil {
		now = time.Now
	}
	// Just before its BEGIN: the start of the stop rule's time (fillStops) and of the timer's.
	begin := now()
	n, ended, err := p.read(ctx, f, dst, now, begin)
	if err != nil {
		if f.err != nil && !errors.Is(err, f.err) {
			err = fmt.Errorf("%w: %w", err, f.err)
		}
		if cause := context.Cause(ctx); cause != nil && !errors.Is(err, cause) {
			err = fmt.Errorf("%w: %w", err, cause)
		}
	}
	endErr := f.end(ctx, err == nil)
	if timer != nil {
		p.timeFill(ctx, timer, now().Sub(begin))
	}
	p.statements += f.sent
	if endErr != nil {
		err = errors.Join(err, endErr)
	}
	p.data, f.data = f.data, nil
	if err != nil {
		return 0, "", err
	}
	return n, ended, nil
}

// timeFill reports a fill that ran elapsed, from just before its BEGIN to the end of its COMMIT
// or ROLLBACK, to timer: past auditSourcePremise its line names the row, the header's span count
// and the row's decoded source bytes counted so far, never complete there, and the fill counts
// as one of the row's overruns.
func (p *AuditProjection) timeFill(ctx context.Context, timer *AuditSourceTimer, elapsed time.Duration) {
	p.longest = max(p.longest, elapsed)
	if timer.overran(ctx, sourceFill, p.source.identity.SourceGeneration, elapsed,
		slog.Int64("audit_id", p.source.identity.AuditID), slog.Int64("spans", p.size.spans),
		slog.Int64("source_bytes", p.size.bytes), slog.Bool("source_bytes_complete", false)) {
		p.overruns++
	}
}

// read opens the source operation and makes the fill's pure Window calls, each ending at the next
// fragment boundary at most. At each boundary with room left in dst it times the fragment it has
// just read (fragmentStep) on now, the first from the moment open has read the header, and
// returns there when the stop rule says so (fillStops), its time counted from begin, just before
// the BEGIN. A step of less than half a fragment it does not time and decides nothing at: scaled
// to a whole fragment, the few hundred bytes a fill can start before a boundary would stop it
// there, for one more materialization of the row; the fill's next step is timed from that
// boundary instead. It answers why the fill ended.
func (p *AuditProjection) read(ctx context.Context, f *projectionFill, dst []byte, now func() time.Time, begin time.Time) (int, string, error) {
	if err := f.open(); err != nil {
		return 0, "", err
	}
	// The header's FETCH, open's last statement, is when PostgreSQL has built the whole row.
	previous := now()
	p.source.fill = f
	defer func() { p.source.fill = nil }()
	const fragmentBytes = audit.ProjectionFragmentBytes
	// boundary is where in dst the previous boundary, or the fill's start, is, and slowest the
	// fill's slowest fragment so far.
	n, boundary := 0, 0
	var slowest time.Duration
	for n < len(dst) {
		end := min(len(dst), n+fragmentBytes-int((p.offset+int64(n))%fragmentBytes))
		if p.pureWindow > 0 {
			end = min(end, n+p.pureWindow)
		}
		k, done, err := p.projection.Window(ctx, dst[n:end])
		p.windows++
		if err != nil {
			return 0, "", err
		}
		if k < 0 || k > end-n || k == 0 && !done {
			return 0, "", errors.New("store: the projection window made no valid progress")
		}
		n += k
		if done {
			return n, fillEndedRow, nil
		}
		if n == len(dst) || (p.offset+int64(n))%fragmentBytes != 0 {
			continue
		}
		at := now()
		if n-boundary >= fragmentBytes/2 {
			slowest = max(slowest, fragmentStep(at.Sub(previous), n-boundary))
			if fillStops(at.Sub(begin), slowest) {
				return n, fillEndedTime, nil
			}
		}
		previous, boundary = at, n
	}
	return n, fillEndedBuffer, nil
}

// fragmentStep is a fill's time for its bytes of output up to a fragment boundary, elapsed,
// scaled to a whole audit.ProjectionFragmentBytes fragment: elapsed × fragment / bytes, which
// saturates rather than overflows. Only a fill's first step can cover fewer bytes than a
// fragment, and read times no step of less than half of one, so the scale is at most 2: a few
// hundred bytes scaled to a whole fragment would stop the fill at its first boundary.
func fragmentStep(elapsed time.Duration, bytes int) time.Duration {
	const fragmentBytes = audit.ProjectionFragmentBytes
	if bytes >= fragmentBytes {
		return elapsed
	}
	if elapsed > math.MaxInt64/fragmentBytes {
		return math.MaxInt64
	}
	return elapsed * fragmentBytes / time.Duration(bytes)
}

// fillStops is the stop rule: whether a fill at a fragment boundary, elapsed after just before
// its BEGIN and whose slowest fragment so far took slowest (fragmentStep), returns there rather
// than read another fragment, because elapsed + 2 × slowest is past auditProjectionFillStop.
func fillStops(elapsed, slowest time.Duration) bool {
	left := auditProjectionFillStop - elapsed
	return left < 0 || slowest > left/2
}

// projectionSource is the audit.ProjectionSpanSource an AuditProjection's pure projection reads:
// the fill open now, and nothing between fills.
type projectionSource struct {
	identity audit.ProjectionIdentity
	fill     *projectionFill
}

// ReadSpans reads from the open fill's cursor. Data expires at the next call or the fill's end.
func (s *projectionSource) ReadSpans(ctx context.Context, at audit.SpanPosition, dst []audit.ProjectionSpan) (int, error) {
	f := s.fill
	if f == nil {
		return 0, errors.New("store: an audit projection read outside a fill")
	}
	n, err := f.readSpans(ctx, at, dst)
	if err != nil && err != io.EOF && f.err == nil {
		f.err = err
	}
	return n, err
}

// projectionFill is one source operation's native state: its connection, transaction and cursor,
// and, for a caller fill, the header's counts, where the cursor stands and the window, the spans
// of its last FETCH. The public source also uses these checked windows, with fixed provenance
// columns (public). A run (AuditProjectionRun) uses its native lifecycle and cleanup alone.
type projectionFill struct {
	conn *pgxpool.Conn
	tx   pgx.Tx
	// statements is the context every statement of the fill runs on: the caller's values without
	// its cancellation, which the fill turns into a native cancel request instead (watchFill).
	// cut ends it, which makes pgx close the connection under a statement still running.
	statements context.Context
	cut        context.CancelFunc
	// cursor is the portal the transaction declares: auditProjectionCursor, or a run's
	// auditProjectionRunCursor.
	cursor string
	// public is non-nil only for a public source: its current row's fixed facts provenance.
	// Archive FETCHes still require exactly auditProjectionColumns columns.
	public *publicEventHeader
	// stopWatch stops the caller's cancellation watch. cancelOnce shares a single native cancel
	// request and cleanup deadline between that watch and a failed read; watched closes when
	// the request finishes.
	stopWatch     func() bool
	cancelOnce    sync.Once
	watched       chan struct{}
	cleanup       context.Context
	cleanupCancel context.CancelFunc

	identity  audit.ProjectionIdentity
	fetchRows int64
	counts    [auditProjectionSegments]int64
	bases     [auditProjectionSegments]int64
	// position is the native row the cursor is on, -1 where a failed statement left it unknown.
	position int64
	// window holds the checked spans of the last FETCH, windowSpans of them from windowAt: a read
	// that starts inside them is answered from them, and only the next FETCH replaces them.
	window      [auditProjectionFetchRows]audit.ProjectionSpan
	windowAt    audit.SpanPosition
	windowSpans int
	// data holds the window's payloads in span order, borrowed from its AuditProjection for
	// this fill. end clears its full capacity before native cleanup and returns it empty.
	data []byte
	// size counts the row's decoded source bytes for its AuditProjection's overrun lines: the
	// header's span count and each span row a FETCH reads, once across the row's fills. It is
	// nil for a fill on a context that carries no AuditSourceTimer, and for a run.
	size *sourceSize
	// sent counts the statements the operation sent on its connection, BEGIN through COMMIT or
	// ROLLBACK: a caller fill logs it, and a run, which counts its own FETCHes, reads it nowhere.
	sent int
	read uint64
	fill int
	// err is the first error a read met, which the pure projection reports only by a code.
	err error
}

// watchFill starts a fill on conn and watches ctx: once ctx ends, the watch starts the fill's
// cleanup bound, pgmigrate.LockTimeout, sends the backend a cancel request within it, and cuts
// the statement in flight, closing the connection, if it is still running when the bound passes.
func watchFill(ctx context.Context, conn *pgxpool.Conn, identity audit.ProjectionIdentity, fetchRows int) *projectionFill {
	// A FETCH's rows become the window, which holds auditProjectionFetchRows: a test may ask for
	// fewer, never more.
	if fetchRows <= 0 || fetchRows > auditProjectionFetchRows {
		fetchRows = auditProjectionFetchRows
	}
	f := newFill(ctx, conn, auditProjectionCursor)
	f.identity, f.fetchRows, f.position = identity, int64(fetchRows), -1
	f.watch(ctx)
	return f
}

// newFill is a source operation on conn whose statements run on ctx's values without its
// cancellation, and whose transaction declares cursor. Nothing watches a context yet.
func newFill(ctx context.Context, conn *pgxpool.Conn, cursor string) *projectionFill {
	statements, cut := context.WithCancel(context.WithoutCancel(ctx))
	return &projectionFill{conn: conn, statements: statements, cut: cut, cursor: cursor, watched: make(chan struct{})}
}

// watch makes ctx's end start the operation's native cancellation (cancelNative) until
// stopWatch. A fill watches its one caller's context; a run watches each call's in turn, and
// stops each watch before the call returns.
func (f *projectionFill) watch(ctx context.Context) {
	f.stopWatch = context.AfterFunc(ctx, f.cancelNative)
}

// cancelNative starts a five-second cleanup bound (pgmigrate.LockTimeout) and sends a native
// cancel before a failed query is drained. If the backend does not answer in time, cut interrupts
// the detached statement context, so neither Rows.Close nor rollback can hold the connection
// indefinitely.
func (f *projectionFill) cancelNative() {
	f.cancelOnce.Do(func() {
		defer close(f.watched)
		f.cleanup, f.cleanupCancel = context.WithTimeout(context.WithoutCancel(f.statements), pgmigrate.LockTimeout)
		context.AfterFunc(f.cleanup, f.cut)
		_ = f.conn.Conn().PgConn().CancelRequest(f.cleanup)
	})
}

// open begins the fill's transaction, bounds its idle time, declares its cursor and reads the
// header, native row 1.
func (f *projectionFill) open() error {
	f.sent++
	tx, err := f.conn.BeginTx(f.statements, pgx.TxOptions{IsoLevel: pgx.ReadCommitted, AccessMode: pgx.ReadOnly})
	if err != nil {
		return err
	}
	f.tx = tx
	f.sent++
	if _, err := tx.Exec(f.statements, boundIdleSource); err != nil {
		return err
	}
	id := f.identity
	f.sent++
	if _, err := tx.Exec(f.statements, projectionStatement("declare "+auditProjectionCursor+" scroll cursor without hold for "+auditProjectionSourceSQL, f.read, f.fill),
		pgx.QueryExecModeDescribeExec, pgtype.UUID{Bytes: id.SourceGeneration, Valid: true}, id.At, id.AuditID); err != nil {
		return err
	}
	headers, err := f.fetch("fetch absolute 1 from "+auditProjectionCursor, func(_ int, row *projectionRow) error {
		return f.header(row)
	})
	if err != nil {
		return err
	}
	if headers != 1 {
		return ErrAuditProjectionRowMissing
	}
	f.position = 1
	return nil
}

// header takes the header row's counts (projectionHeader), and its span count for the row's
// size where the fill counts it.
func (f *projectionFill) header(row *projectionRow) error {
	counts, bases, err := projectionHeader(row)
	if err != nil {
		return err
	}
	f.counts, f.bases = counts, bases
	if f.size != nil {
		f.size.header(counts)
	}
	return nil
}

// projectionHeader checks a header row and answers its counts and the native row of each
// segment's first span, counted from the header, 1: each segment holds at least its value's
// descriptor and its end, and the native rows they number, 1 for the header and the counts' sum,
// fit an int64.
func projectionHeader(row *projectionRow) (counts, bases [auditProjectionSegments]int64, err error) {
	if row.recordKind != 0 || row.spanColumns != 0 || row.data != nil || row.countColumns != auditProjectionSegments {
		return counts, bases, errors.New("store: the projection's first native row is not its header")
	}
	total := int64(1)
	for segment, count := range row.counts {
		if count < 2 || count > math.MaxInt64-total {
			return counts, bases, fmt.Errorf("store: the projection header counts %d spans in segment %d", count, segment)
		}
		bases[segment] = total + 1
		total += count
	}
	return row.counts, bases, nil
}

// readSpans is ReadSpans on the fill's cursor: at most len(dst) spans of at's segment from at,
// and (0, io.EOF) only past the segment's end. A read that starts inside the window is answered
// from it with no statement, with as many of its spans from at as dst holds. Any other moves the
// cursor to at's native row unless it stands just before it, and FETCHes at most len(dst) spans,
// the fill's FETCH bound and what is left of the segment; those spans, checked, become the window.
func (f *projectionFill) readSpans(ctx context.Context, at audit.SpanPosition, dst []audit.ProjectionSpan) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if int(at.Segment) >= auditProjectionSegments || at.Ordinal < 0 || len(dst) == 0 {
		return 0, errors.New("store: an invalid projection source position")
	}
	count := f.counts[at.Segment]
	if at.Ordinal >= count {
		return 0, io.EOF
	}
	if at.Segment == f.windowAt.Segment && at.Ordinal >= f.windowAt.Ordinal && at.Ordinal-f.windowAt.Ordinal < int64(f.windowSpans) {
		return copy(dst, f.window[at.Ordinal-f.windowAt.Ordinal:f.windowSpans]), nil
	}
	want := min(int64(len(dst)), f.fetchRows, count-at.Ordinal)
	row := f.bases[at.Segment] + at.Ordinal
	if f.position != row-1 {
		f.position = -1
		f.sent++
		tag, err := f.tx.Exec(f.statements, "move absolute "+strconv.FormatInt(row-1, 10)+" in "+f.cursor)
		if err != nil {
			return 0, err
		}
		if tag.String() != "MOVE 1" {
			return 0, fmt.Errorf("store: the projection's native row %d is missing, though its header counts it", row-1)
		}
		f.position = row - 1
	}
	f.windowSpans = 0
	f.data = f.data[:0]
	clear(f.window[:])
	got, err := f.fetch("fetch forward "+strconv.FormatInt(want, 10)+" from "+f.cursor, func(i int, r *projectionRow) error {
		if int64(i) >= want {
			return errors.New("store: a projection FETCH answered more rows than it asked for")
		}
		span, err := f.span(r, at.Segment, at.Ordinal+int64(i))
		if err != nil {
			return err
		}
		if f.size != nil {
			f.size.count(row+int64(i), len(span.Data))
		}
		f.window[i] = span
		return nil
	})
	if err != nil {
		f.position = -1
		return 0, err
	}
	if int64(got) != want {
		f.position = -1
		return 0, fmt.Errorf("store: a projection FETCH answered %d of the %d rows its header counts", got, want)
	}
	f.position = row - 1 + want
	// Growth can move data while earlier entries still point into the cleared old arena.
	// Only this successful FETCH's entries borrow the final arena, with no spare slice capacity.
	offset := 0
	for i := range f.window[:got] {
		if size := len(f.window[i].Data); size > 0 {
			f.window[i].Data = f.data[offset : offset+size : offset+size]
			offset += size
		}
	}
	if err := checkSpanContinuity(f.window[:got], at.Ordinal, count); err != nil {
		return 0, err
	}
	f.windowAt, f.windowSpans = at, got
	return copy(dst, f.window[:got]), nil
}

// span checks one native span row against its place, at ordinal of segment, and the row's own
// rules, and answers it, its payload copied into the fill's data.
func (f *projectionFill) span(r *projectionRow, segment audit.ProjectionSegment, ordinal int64) (audit.ProjectionSpan, error) {
	span, err := projectionSpan(r, segment, ordinal)
	if err != nil || span.Data == nil {
		return span, err
	}
	start := len(f.data)
	end := start + len(span.Data)
	if end > maxAuditProjectionWindowBytes {
		return audit.ProjectionSpan{}, errors.New("store: a projection window exceeds its payload bound")
	}
	if end > cap(f.data) {
		grown := make([]byte, start, min(max(2*cap(f.data), end, 4<<10), maxAuditProjectionWindowBytes))
		copy(grown, f.data)
		clear(f.data[:cap(f.data)])
		f.data = grown
	}
	f.data = f.data[:end]
	copy(f.data[start:], span.Data)
	span.Data = f.data[start:end:end]
	return span, nil
}

// projectionSpan checks one native span row against its place, at ordinal of segment, and the
// row's own rules, and answers it. A payload piece's Data is the row's own, valid only until the
// next native row is read.
func projectionSpan(r *projectionRow, segment audit.ProjectionSegment, ordinal int64) (audit.ProjectionSpan, error) {
	if r.recordKind != 1 || r.spanColumns != spanCoordinates || r.countColumns != 0 {
		return audit.ProjectionSpan{}, errors.New("store: a projection span row has a header's columns")
	}
	if r.segment != int16(segment) || r.ordinal != ordinal {
		return audit.ProjectionSpan{}, fmt.Errorf("store: the projection's native row for segment %d ordinal %d holds segment %d ordinal %d", segment, ordinal, r.segment, r.ordinal)
	}
	if r.spanKind < 0 || r.spanKind > int16(audit.SpanEndSegment) {
		return audit.ProjectionSpan{}, errors.New("store: a projection span of no known kind")
	}
	span := audit.ProjectionSpan{
		Segment: segment, Sequence: r.sequence, Piece: r.piece, Offset: r.offset,
		Kind: audit.SpanKind(r.spanKind), Length: r.length, PieceBytes: int(r.pieceBytes), Boolean: r.boolean,
	}
	scalar := span.Kind == audit.SpanKey || span.Kind == audit.SpanString || span.Kind == audit.SpanNumber
	switch {
	case span.Sequence < 0 || span.Piece < -1 || span.Offset < 0 || span.Length < 0:
		return audit.ProjectionSpan{}, errors.New("store: a projection span with a negative coordinate")
	case span.Piece == -1:
		valid := span.Offset == 0 && r.data == nil && (span.Kind == audit.SpanBoolean || !span.Boolean)
		if scalar {
			valid = valid && span.PieceBytes >= 1 && span.PieceBytes <= audit.MaxProjectionPayloadBytes
		} else {
			valid = valid && span.Length == 0 && span.PieceBytes == 0
		}
		if !valid {
			return audit.ProjectionSpan{}, errors.New("store: a projection descriptor breaks the descriptor rules")
		}
	default:
		width := int64(len(r.data))
		if span.Piece > 0 {
			width = span.Offset / span.Piece
		}
		if !scalar || span.Length != 0 || span.PieceBytes != 0 || span.Boolean || r.data == nil ||
			len(r.data) == 0 || len(r.data) > audit.MaxProjectionPayloadBytes ||
			span.Piece == 0 && span.Offset != 0 || span.Piece > 0 && (span.Offset%span.Piece != 0 || width > audit.MaxProjectionPayloadBytes) ||
			int64(len(r.data)) > width {
			return audit.ProjectionSpan{}, errors.New("store: a projection payload piece breaks the piece rules")
		}
		span.Data = r.data[:len(r.data):len(r.data)]
	}
	return span, nil
}

// checkSpanContinuity holds one batch, read from ordinal first of a segment of count spans, to
// the stream's order: a descriptor's sequence is the one before it plus one, a scalar's pieces
// follow its descriptor with consecutive indices and offsets, each as long as its declared length
// leaves, and every piece but a scalar's last is as wide as the rest; the segment's end is its
// last span and nothing else is. A batch may begin inside a scalar whose descriptor it does not
// hold; its pieces are then held to each other.
func checkSpanContinuity(spans []audit.ProjectionSpan, first, count int64) error {
	var (
		seen, known           bool
		sequence              int64
		kind                  audit.SpanKind
		length, width         int64
		remaining             int64
		nextPiece, nextOffset int64
		lastPayload           int64
	)
	for i, span := range spans {
		ordinal := first + int64(i)
		if (span.Kind == audit.SpanEndSegment) != (ordinal == count-1) {
			return fmt.Errorf("store: the projection's segment %d ends at ordinal %d, but its header counts %d spans", span.Segment, ordinal, count)
		}
		if ordinal == 0 && (span.Piece != -1 || span.Sequence != 0) {
			return errors.New("store: a projection segment does not begin with descriptor 0")
		}
		if span.Piece == -1 {
			if seen && (span.Sequence != sequence+1 || known && remaining != 0) {
				return fmt.Errorf("store: the projection's descriptor at ordinal %d breaks the sequence", ordinal)
			}
			sequence, kind, known = span.Sequence, span.Kind, true
			remaining, nextPiece, nextOffset = 0, 0, 0
			if span.PieceBytes > 0 {
				length, width = span.Length, int64(span.PieceBytes)
				remaining = length / width
				if length%width != 0 {
					remaining++
				}
			}
		} else {
			size := int64(len(span.Data))
			if seen && (span.Sequence != sequence || span.Kind != kind || span.Piece != nextPiece || span.Offset != nextOffset) {
				return fmt.Errorf("store: the projection's piece at ordinal %d does not follow the span before it", ordinal)
			}
			switch {
			case known:
				if remaining == 0 || span.Offset != span.Piece*width || size != min(width, length-span.Offset) {
					return fmt.Errorf("store: the projection's piece at ordinal %d is not its descriptor's", ordinal)
				}
				remaining--
			case seen && span.Piece > 0 && lastPayload != span.Offset/span.Piece:
				return fmt.Errorf("store: the projection's piece before ordinal %d is not as wide as the scalar's pieces", ordinal)
			}
			sequence, kind = span.Sequence, span.Kind
			nextPiece, nextOffset, lastPayload = span.Piece+1, span.Offset+size, size
		}
		seen = true
	}
	return nil
}

// fetch runs one FETCH or the header's in binary and hands each row, decoded and held to the
// fill's identity, to each, in order, and answers how many rows came (fetchRaw).
func (f *projectionFill) fetch(sql string, each func(int, *projectionRow) error) (int, error) {
	var row projectionRow
	return f.fetchRaw(sql, func(n int, raw [][]byte) error {
		if f.public != nil {
			if err := f.public.checkProvenance(raw); err != nil {
				return err
			}
			raw = raw[:auditProjectionColumns]
		}
		if err := row.decode(raw, f.identity); err != nil {
			return err
		}
		return each(n, &row)
	})
}

// fetchRaw runs one FETCH or the header's in binary and hands each row's binary values to each,
// in order, and answers how many rows came. Every complete encoded DataRow is held to
// maxAuditProjectionRowBytes and every column to its type. An error, each's included, starts
// the operation's native cancellation before the rest of the answer is drained.
//
// It sends the FETCH in pgx's cache-describe mode: the first FETCH of a statement text on a
// connection describes that text once (Parse, Describe, Sync), and once the description is cached
// each FETCH costs one round trip, one Parse, Bind, Describe, Execute and Sync, whose
// RowDescription the column check reads. Each exchange of a fill waits for the broker's CPU, and
// a large row's fill sends thousands of FETCHes, so a second round trip for each would double
// that wait. Open refuses a database URL that turns the description cache off.
func (f *projectionFill) fetchRaw(sql string, each func(int, [][]byte) error) (n int, err error) {
	types := auditProjectionColumnTypes[:]
	if f.public != nil {
		types = publicEventColumnTypes[:]
	}
	f.sent++
	rows, err := f.tx.Query(f.statements, sql, pgx.QueryExecModeCacheDescribe, pgx.QueryResultFormats{pgx.BinaryFormatCode})
	if err != nil {
		return 0, err
	}
	defer func() {
		if err != nil {
			f.cancelNative()
		}
		rows.Close()
	}()
	for rows.Next() {
		// Query can defer a server error until Next. Check the description only after a row
		// arrives, so a cancelled FETCH reports its server error, not an absent description.
		if n == 0 {
			fields := rows.FieldDescriptions()
			if len(fields) != len(types) {
				return 0, fmt.Errorf("store: the projection cursor answers %d columns, want %d", len(fields), len(types))
			}
			for i, field := range fields {
				if field.DataTypeOID != types[i] || field.Format != pgx.BinaryFormatCode {
					return 0, fmt.Errorf("store: the projection cursor's column %d is type %d in format %d, want type %d in binary", i, field.DataTypeOID, field.Format, types[i])
				}
			}
		}
		raw := rows.RawValues()
		if size := encodedDataRowBytes(raw); size > maxAuditProjectionRowBytes {
			return 0, fmt.Errorf("store: a projection native row encodes in %d bytes, over the %d-byte bound", size, maxAuditProjectionRowBytes)
		}
		if err := each(n, raw); err != nil {
			return 0, err
		}
		n++
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	return n, nil
}

// encodedDataRowBytes is a DataRow's whole length on the wire: its type byte, length word and
// column count, and each column's length word and value (none for SQL NULL).
func encodedDataRowBytes(values [][]byte) int {
	size := 1 + 4 + 2
	for _, value := range values {
		size += 4 + len(value)
	}
	return size
}

// spanCoordinates is how many fixed-width span columns a span row holds: segment, ordinal,
// sequence, piece, byte_offset, span_kind, scalar_length, piece_bytes and boolean_value.
const spanCoordinates = 9

// projectionRow is one native row of the source query, decoded from binary.
type projectionRow struct {
	recordKind int16
	// spanColumns counts the span coordinates present, spanCoordinates on a span row (data is
	// apart); countColumns the header counts present, auditProjectionSegments on the header.
	spanColumns, countColumns int
	segment, spanKind         int16
	ordinal, sequence, piece  int64
	offset, length            int64
	pieceBytes                int32
	boolean                   bool
	data                      []byte
	counts                    [auditProjectionSegments]int64
}

// decode reads raw, one row of binary values, and holds its identity to identity's.
func (r *projectionRow) decode(raw [][]byte, identity audit.ProjectionIdentity) error {
	if len(raw) != auditProjectionColumns {
		return errors.New("store: a projection native row of the wrong width")
	}
	if len(raw[0]) != 16 || [16]byte(raw[0]) != identity.SourceGeneration ||
		len(raw[1]) != 8 || int64(binary.BigEndian.Uint64(raw[1])) != identity.At.UnixMicro()-postgresEpochMicros ||
		len(raw[2]) != 8 || int64(binary.BigEndian.Uint64(raw[2])) != identity.AuditID {
		return errors.New("store: a projection native row belongs to another audit row")
	}
	*r = projectionRow{data: raw[13]}
	var ok bool
	if r.recordKind, ok = int16Value(raw[3]); !ok {
		return errors.New("store: a projection native row without its record kind")
	}
	present := 0
	for i, target := range []*int16{&r.segment, &r.spanKind} {
		if value, ok := int16Value(raw[[]int{4, 9}[i]]); ok {
			*target = value
			present++
		}
	}
	for i, target := range []*int64{&r.ordinal, &r.sequence, &r.piece, &r.offset, &r.length} {
		if value, ok := int64Value(raw[[]int{5, 6, 7, 8, 10}[i]]); ok {
			*target = value
			present++
		}
	}
	if len(raw[11]) == 4 {
		r.pieceBytes = int32(binary.BigEndian.Uint32(raw[11]))
		present++
	}
	if len(raw[12]) == 1 && raw[12][0] <= 1 {
		r.boolean = raw[12][0] == 1
		present++
	}
	r.spanColumns = present
	for i := range r.counts {
		if value, ok := int64Value(raw[14+i]); ok {
			r.counts[i] = value
			r.countColumns++
		}
	}
	for i, value := range raw {
		if value != nil && i != 13 && wantWidth(auditProjectionColumnTypes[i]) != len(value) {
			return fmt.Errorf("store: the projection native row's column %d is %d bytes", i, len(value))
		}
	}
	return nil
}

func int16Value(raw []byte) (int16, bool) {
	if len(raw) != 2 {
		return 0, false
	}
	return int16(binary.BigEndian.Uint16(raw)), true
}

func int64Value(raw []byte) (int64, bool) {
	if len(raw) != 8 {
		return 0, false
	}
	return int64(binary.BigEndian.Uint64(raw)), true
}

// wantWidth is the binary width of a fixed-width source column of type oid.
func wantWidth(oid uint32) int {
	switch oid {
	case pgtype.UUIDOID:
		return 16
	case pgtype.TimestamptzOID, pgtype.Int8OID:
		return 8
	case pgtype.Int4OID:
		return 4
	case pgtype.Int2OID:
		return 2
	default:
		return 1
	}
}

// end ends the fill's source operation. A fill that completed, whose caller's context is still
// live, closes its cursor (f.cursor) and commits. Any other rolls back, within the cleanup bound
// its watch started, or else within a new pgmigrate.LockTimeout. The connection goes back to the
// pool only once the transaction ended with an answer and left the session idle, outside any
// transaction; otherwise it is closed and taken out of the pool. end answers the error of a
// completed fill's close or commit. The watch it stops is the one armed last (watch).
func (f *projectionFill) end(ctx context.Context, completed bool) error {
	defer f.cut()
	clear(f.data[:cap(f.data)])
	f.data, f.windowSpans = f.data[:0], 0
	clear(f.window[:])
	pg := f.conn.Conn().PgConn()
	var err error
	committed := false
	if completed && ctx.Err() == nil {
		f.sent++
		if _, err = f.conn.Exec(f.statements, "close "+f.cursor); err == nil {
			f.sent++
			err = f.tx.Commit(f.statements)
			committed = err == nil
		}
	}
	if !completed || err != nil || ctx.Err() != nil {
		f.cancelNative()
	}
	// Keep watching through CLOSE and COMMIT too: either can be the statement in flight when
	// the caller cancels. Wait for a started cancel request before attempting cleanup or reuse.
	watched := !f.stopWatch()
	if watched {
		<-f.watched
	}
	if f.cleanup != nil {
		defer f.cleanupCancel()
	}
	if completed {
		if cause := context.Cause(ctx); cause != nil {
			err = errors.Join(err, cause)
		} else if committed && !pg.IsClosed() && pg.TxStatus() == 'I' {
			f.conn.Release()
			return nil
		} else if err == nil {
			err = errors.New("store: the projection's commit did not confirm an idle session")
		}
	}
	cleanup := f.cleanup
	if cleanup == nil {
		var cancel context.CancelFunc
		cleanup, cancel = context.WithTimeout(context.WithoutCancel(ctx), pgmigrate.LockTimeout)
		defer cancel()
	}
	if !pg.IsClosed() {
		f.sent++
		if _, rollbackErr := f.conn.Exec(cleanup, "rollback"); rollbackErr == nil && !pg.IsClosed() && pg.TxStatus() == 'I' {
			f.conn.Release()
			return err
		} else if rollbackErr != nil {
			err = errors.Join(err, fmt.Errorf("store: the projection rollback was not confirmed: %w", rollbackErr))
		} else {
			err = errors.Join(err, errors.New("store: the projection rollback did not confirm an idle session"))
		}
	}
	discard(cleanup, f.conn)
	return err
}

// discard takes conn out of its pool at once (Hijack), whether or not pgx has already closed it,
// and closes it within ctx.
func discard(ctx context.Context, conn *pgxpool.Conn) {
	_ = conn.Hijack().Close(ctx)
}

var _ audit.ProjectionSpanSource = (*projectionSource)(nil)
