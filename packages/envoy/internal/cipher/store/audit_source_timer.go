package store

import (
	"context"
	"log/slog"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/audit"
	"github.com/sjawhar/envoy/internal/metrics"
)

// auditSourcePremise is R6's premise for each source transaction of the audit exporter: it ends
// within 10 s of its BEGIN. A transaction that runs longer overruns it (AuditSourceTimer); one
// that runs exactly that long does not.
const auditSourcePremise = 10 * time.Second

// The kinds of source transaction an AuditSourceTimer measures: its overrun line's kind field.
const (
	// sourceFill is a per-row fill's transaction (AuditProjection.Window).
	sourceFill = "fill"
	// sourceRun is a run's one transaction (AuditProjectionRun).
	sourceRun = "run"
	// sourceDiscovery is the REPEATABLE READ snapshot of a discovery or a range read
	// (DiscoverAuditExport, ReadAuditExportRange).
	sourceDiscovery = "discovery"
)

// The messages of the overrun lines.
const (
	// sourceOverranLine is one source transaction that ran past auditSourcePremise.
	sourceOverranLine = "audit export source transaction overran"
	// rowOverranLine is a per-row projection that completed after one or more of its fills
	// overran (logRowOverran).
	rowOverranLine = "audit projection row completed after overruns"
)

// AuditSourceTimer measures each source transaction of the audit exporter from just before its
// BEGIN to the end of its COMMIT or ROLLBACK: a per-row fill (AuditProjection), a run
// (AuditProjectionRun) and the snapshot of a discovery or a range read (DiscoverAuditExport,
// ReadAuditExportRange). One that runs past auditSourcePremise, R6's 10-s premise, adds one to
// its counter and logs one line at WARN, "audit export source transaction overran", which holds
// no row content: kind (fill, run or discovery), generation, the audit ids the transaction held
// and duration_seconds. A fill names its row's audit_id; a run first_audit_id and last_audit_id,
// its first row and the last row its cursor reached; a discovery first_audit_id and
// last_audit_id, the first and last candidates it returned, and no id when it returned none. A
// fill's line also holds the row's span count from its header (spans) and its decoded source
// bytes counted so far (source_bytes, sourceSize), with source_bytes_complete false: the row's
// exact count is the line its projection writes once it completes (logRowOverran). A transaction
// at or under the premise counts and logs nothing.
//
// The exporter's context carries the one timer (WithAuditSourceTimer) to every source transaction
// opened on it or on a context derived from it. A transaction on a context that carries none is
// not timed, reads no clock and counts no source bytes. A timer is safe for concurrent use.
type AuditSourceTimer struct {
	overruns *metrics.Counter
	// now is the clock runs and discoveries are timed on, nil for time.Now; a test sets one. A
	// fill is timed on its projection's clock (AuditProjection.now), which its stop rule reads.
	now func() time.Time
}

// NewAuditSourceTimer returns a timer that counts each overrun on overruns, a counter on the
// broker's metrics registry; a nil counter counts nothing (metrics.Counter.Add).
func NewAuditSourceTimer(overruns *metrics.Counter) *AuditSourceTimer {
	return &AuditSourceTimer{overruns: overruns}
}

// auditSourceTimerKey is the context key WithAuditSourceTimer stores a timer under.
type auditSourceTimerKey struct{}

// WithAuditSourceTimer returns ctx carrying t: t times every fill, run and discovery opened on
// ctx or on a context derived from it.
func WithAuditSourceTimer(ctx context.Context, t *AuditSourceTimer) context.Context {
	return context.WithValue(ctx, auditSourceTimerKey{}, t)
}

// auditSourceTimerOf is the timer ctx carries, nil for none.
func auditSourceTimerOf(ctx context.Context) *AuditSourceTimer {
	t, _ := ctx.Value(auditSourceTimerKey{}).(*AuditSourceTimer)
	return t
}

// clock reads t's clock.
func (t *AuditSourceTimer) clock() time.Time {
	if t.now != nil {
		return t.now()
	}
	return time.Now()
}

// begin reads t's clock just before a run's or a discovery's BEGIN; a nil t reads none.
func (t *AuditSourceTimer) begin() time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.clock()
}

// end reports, once its COMMIT or ROLLBACK has ended, a run's or a discovery's transaction of
// generation that began at begun (begin) and held the audit ids held: overran, with its time on
// t's clock. A nil t reports nothing.
func (t *AuditSourceTimer) end(ctx context.Context, kind string, generation audit.SourceGeneration, begun time.Time, held ...slog.Attr) {
	if t == nil {
		return
	}
	t.overran(ctx, kind, generation, t.clock().Sub(begun), held...)
}

// overran reports one source transaction of kind and generation that ran elapsed, from just
// before its BEGIN to the end of its COMMIT or ROLLBACK, with held its audit-id fields and, for a
// fill, its size fields. Past auditSourcePremise it adds one to t's counter, logs the transaction's
// line and answers true; at or under it, it does neither and answers false, as a nil t does.
func (t *AuditSourceTimer) overran(ctx context.Context, kind string, generation audit.SourceGeneration, elapsed time.Duration, held ...slog.Attr) bool {
	if t == nil || elapsed <= auditSourcePremise {
		return false
	}
	t.overruns.Inc()
	logger := slog.Default()
	if logger.Enabled(ctx, slog.LevelWarn) {
		attrs := make([]slog.Attr, 0, len(held)+3)
		attrs = append(attrs, slog.String("kind", kind), slog.String("generation", generation.String()))
		attrs = append(attrs, held...)
		attrs = append(attrs, slog.Float64("duration_seconds", elapsed.Seconds()))
		logger.LogAttrs(ctx, slog.LevelWarn, sourceOverranLine, attrs...)
	}
	return true
}

// sourceSize counts one row's decoded source bytes as a run counts them
// (auditProjectionRunRowBytes): auditProjectionRunSpanBytes for each span row the row's header
// counts, and each span's payload, before redaction. A per-row projection reads some span rows
// more than once (a rewind or a lookahead replay reads them again), so it counts each span row
// once, by its native row number, across all of the row's fills, whatever order they reach it in.
// Its memory is one bit for each span row, from the row's first header on.
type sourceSize struct {
	// spans is the span rows the row's header counts, 0 before a header was read.
	spans int64
	// seen holds one bit for each span row, set once it is counted; counted is how many are.
	seen    []uint64
	counted int64
	// bytes is the decoded source bytes of the span rows counted.
	bytes int64
}

// header takes the span count of the row's header, its segments' counts, at the row's first
// header; the row is immutable, so every later fill's header counts the same.
func (s *sourceSize) header(counts [auditProjectionSegments]int64) {
	if s.seen != nil {
		return
	}
	var spans int64
	for _, count := range counts {
		spans += count
	}
	s.spans, s.seen = spans, make([]uint64, (spans+63)/64)
}

// count counts the span row at native row number native (the header is 1, the first span row 2),
// whose payload is payload bytes, unless it was counted before.
func (s *sourceSize) count(native int64, payload int) {
	i := native - 2
	if i < 0 || i >= s.spans {
		return
	}
	word, bit := i/64, uint64(1)<<(i%64)
	if s.seen[word]&bit != 0 {
		return
	}
	s.seen[word] |= bit
	s.counted++
	s.bytes += auditProjectionRunSpanBytes + int64(payload)
}

// complete reports whether every span row the header counts was counted: bytes is then the row's
// exact decoded source bytes.
func (s *sourceSize) complete() bool {
	return s.spans > 0 && s.counted == s.spans
}

// logRowOverran logs, at WARN, "audit projection row completed after overruns" for the per-row
// projection of identity, which completed after overruns of its fills ran past auditSourcePremise,
// the longest of its timed fills lasting longest: generation, audit_id, overruns,
// longest_seconds, the header's span count (spans) and, when size counted every span row, the
// row's exact decoded source bytes (source_bytes) with source_bytes_complete true. Otherwise it
// writes source_bytes_complete false and claims no total. It holds no row content.
func logRowOverran(ctx context.Context, identity audit.ProjectionIdentity, overruns int, longest time.Duration, size *sourceSize) {
	logger := slog.Default()
	if !logger.Enabled(ctx, slog.LevelWarn) {
		return
	}
	attrs := [7]slog.Attr{
		slog.String("generation", audit.SourceGeneration(identity.SourceGeneration).String()),
		slog.Int64("audit_id", identity.AuditID),
		slog.Int("overruns", overruns),
		slog.Float64("longest_seconds", longest.Seconds()),
		slog.Int64("spans", size.spans),
		slog.Bool("source_bytes_complete", size.complete()),
	}
	count := 6
	if size.complete() {
		attrs[6] = slog.Int64("source_bytes", size.bytes)
		count = 7
	}
	logger.LogAttrs(ctx, slog.LevelWarn, rowOverranLine, attrs[:count]...)
}
