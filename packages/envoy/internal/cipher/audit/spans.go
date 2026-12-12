package audit

import (
	"context"
	"errors"
	"math"
)

// MaxProjectionPayloadBytes bounds a native payload, not a scalar or a row.
const MaxProjectionPayloadBytes = 256 << 10

// ProjectionSegment identifies one immutable source column. The identity and UTC
// timestamp come from ProjectionIdentity; all variable-width columns use spans.
// This order, including null columns, is part of projection v1.
type ProjectionSegment uint8

const (
	SegmentXactID ProjectionSegment = iota
	SegmentKind
	SegmentEnrollmentID
	SegmentRequestID
	SegmentGrantID
	SegmentActor
	SegmentDetail
	SegmentFacts
	projectionSegmentCount
)

// SpanKind is a structural atom. Numbers carry their exact JSON lexeme. Key and
// string payloads carry decoded UTF-8, not JSON-escaped text. Absent is SQL NULL,
// distinct from a JSON null descriptor; v1 renders either as JSON null.
type SpanKind uint8

const (
	SpanObjectOpen SpanKind = iota
	SpanObjectClose
	SpanArrayOpen
	SpanArrayClose
	SpanKey
	SpanString
	SpanNumber
	SpanBoolean
	SpanNull
	SpanAbsent
	SpanEndSegment
)

// ProjectionSpan is either a descriptor (Piece == -1, Offset == 0, no Data),
// or one payload piece. Sequence starts at zero per segment and increases only
// at descriptors. A scalar descriptor declares Length and PieceBytes. Payload
// indices start at zero, offsets are Piece*PieceBytes, and each piece has exactly
// min(PieceBytes, Length-Offset) bytes. PieceBytes is in [1,256 KiB]. This makes
// replay positions derivable without retaining an index of pieces. Rune cuts
// inside a payload sequence are allowed; scalar EOF is only the declared length.
// Non-scalars have zero Length/PieceBytes. Payloads repeat their descriptor Kind
// and Sequence and have no descriptor metadata. Sources give object keys in
// PostgreSQL JSONB length-then-byte order (C byte comparison), never collation order.
type ProjectionSpan struct {
	Segment    ProjectionSegment
	Sequence   int64
	Piece      int64
	Offset     int64
	Kind       SpanKind
	Length     int64
	PieceBytes int
	Boolean    bool
	Data       []byte
}

// SpanPosition is a structural source position, not an encoded output cursor.
// Ordinal counts descriptors AND payload records within Segment, starting at 0.
type SpanPosition struct {
	Segment ProjectionSegment
	Ordinal int64
}

// ProjectionSpanSource reads an already selected immutable row. ReadSpans fills
// a caller-owned descriptor buffer, with at most MaxProjectionPayloadBytes per
// payload. Data remains valid until the next ReadSpans call or the end of its
// source operation, whichever comes first. A batch boundary is not EOF:
// return (0,io.EOF) only beyond SpanEndSegment, and never (0,nil).
// On any error, all records of that call are discarded. The store has two
// native sources, and neither selects the audit row again for a replay. A
// caller fill's (the store's AuditProjection) resources live for one caller
// fill, not one Projection.Window call: its cursor and transaction stay open
// across every early Window return, lookahead replay and descriptor prepass
// until the caller's buffer is full, the row ends or an error, and are closed,
// with the connection released, before that fill returns. A read that starts
// inside the spans of the fill's last FETCH is answered from them, and any
// other, a replay's included, repositions that same cursor. A run (the store's
// AuditProjectionRun) reads a bounded sequence of rows through one transaction
// and one forward-only cursor, each row's spans once into a bounded buffer that
// answers all of that row's reads, replays included; it ends its transaction at
// a row boundary, before any of its caller's output is written out. This
// interface exports no live reader, database handle, or public trusted cursor.
type ProjectionSpanSource interface {
	ReadSpans(context.Context, SpanPosition, []ProjectionSpan) (int, error)
}

// projectionSource invalidates every borrowed payload when another reader makes
// a native call. Matching and emission can replay independently even when the
// native helper reuses ONE payload buffer for every batch.
type projectionSource struct {
	ProjectionSpanSource
	revision uint64
}

func (s *projectionSource) ReadSpans(ctx context.Context, at SpanPosition, dst []ProjectionSpan) (int, error) {
	s.revision++
	return s.ProjectionSpanSource.ReadSpans(ctx, at, dst)
}

// spanBatch retains only the current native batch, and is cleared at window end.
type spanBatch struct {
	source       *projectionSource
	ctx          context.Context
	segment      ProjectionSegment
	next         int64
	spans        [16]ProjectionSpan
	index, count int
	revision     uint64
}

func (b *spanBatch) reset(ctx context.Context, source *projectionSource, segment ProjectionSegment, ordinal int64) {
	*b = spanBatch{ctx: ctx, source: source, segment: segment, next: ordinal}
}

func (b *spanBatch) read(ordinal int64) (ProjectionSpan, error) {
	if b.index == b.count || ordinal != b.next || b.revision != b.source.revision {
		n, err := b.source.ReadSpans(b.ctx, SpanPosition{b.segment, ordinal}, b.spans[:])
		if err != nil {
			return ProjectionSpan{}, err
		}
		if n < 1 || n > len(b.spans) {
			return ProjectionSpan{}, errors.New("invalid span batch")
		}
		b.index, b.count, b.next = 0, n, ordinal
		b.revision = b.source.revision
	}
	span := b.spans[b.index]
	b.index++
	b.next++
	return span, nil
}

func spanPieceCount(length int64, pieceBytes int) int64 {
	width := int64(pieceBytes)
	count := length / width
	if length%width != 0 {
		count++
	}
	return count
}

func advanceSpanOrdinal(ordinal *int64, length int64, pieceBytes int) bool {
	pieces := spanPieceCount(length, pieceBytes)
	if pieces > math.MaxInt64-*ordinal {
		return false
	}
	*ordinal += pieces
	return true
}
