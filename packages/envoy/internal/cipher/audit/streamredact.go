package audit

import (
	"context"
	"errors"
	"io"
	"unicode/utf8"
)

var errProjectionSpan = errors.New("invalid projection span")

// scalarDescriptor is positional: it contains no scalar or key bytes.
type scalarDescriptor struct {
	segment                   ProjectionSegment
	ordinal, sequence, length int64
	pieceBytes                int
	kind                      SpanKind
}

// scalarReader checks native continuity even when the regexp reads arbitrarily
// far ahead. A declared length, not a native batch boundary or reader error,
// determines string EOF. firstError is checked separately after FindReaderIndex:
// regexp deliberately treats EVERY ReadRune error as end-of-text.
type scalarReader struct {
	descriptor scalarDescriptor
	batch      spanBatch
	position   int64
	piece      int64
	data       []byte
	firstError error
	lookahead  *scalarLookahead
	revision   uint64
}

func (r *scalarReader) reset(ctx context.Context, source *projectionSource, descriptor scalarDescriptor, offset int64, lookahead *scalarLookahead) {
	*r = scalarReader{descriptor: descriptor, position: offset, piece: -1, lookahead: lookahead}
	r.batch.reset(ctx, source, descriptor.segment, 0)
}

// seek keeps both the first source error and the revision-checked borrowed piece.
func (r *scalarReader) seek(offset int64) { r.position = offset }

// nativePiece borrows only until another native read. Callers reacquire it after
// a regexp trial, which can move this reader through any number of pieces.
func (r *scalarReader) nativePiece() ([]byte, error) {
	if r.position == r.descriptor.length {
		return nil, io.EOF
	}
	if r.position < 0 || r.position > r.descriptor.length {
		return nil, r.failed(errProjectionSpan)
	}
	piece := r.position / int64(r.descriptor.pieceBytes)
	if piece != r.piece || r.revision != r.batch.source.revision {
		span, err := r.batch.read(r.descriptor.ordinal + 1 + piece)
		if err != nil {
			return nil, r.failed(err)
		}
		offset := piece * int64(r.descriptor.pieceBytes)
		length := min(int64(r.descriptor.pieceBytes), r.descriptor.length-offset)
		if span.Segment != r.descriptor.segment || span.Sequence != r.descriptor.sequence || span.Kind != r.descriptor.kind || span.Piece != piece || span.Offset != offset || span.Length != 0 || span.PieceBytes != 0 || span.Boolean || int64(len(span.Data)) != length || len(span.Data) > MaxProjectionPayloadBytes {
			return nil, r.failed(errProjectionSpan)
		}
		r.piece, r.data = piece, span.Data
		r.revision = r.batch.source.revision
	}
	return r.data, nil
}

func (r *scalarReader) readByte() (byte, error) {
	data, err := r.nativePiece()
	if err != nil {
		return 0, err
	}
	b := data[r.position%int64(r.descriptor.pieceBytes)]
	if r.lookahead != nil {
		r.lookahead.record(r.position, b)
	}
	r.position++
	return b, nil
}
func (r *scalarReader) failed(err error) error {
	if r.firstError == nil {
		r.firstError = err
	}
	return err
}
func (r *scalarReader) ReadRune() (rune, int, error) {
	b, err := r.readByte()
	if err != nil {
		return 0, 0, err
	}
	if b < utf8.RuneSelf {
		return rune(b), 1, nil
	}
	width := utf8SequenceWidth(b)
	if width == 0 {
		return 0, 0, r.failed(errProjectionSpan)
	}
	var data [utf8.UTFMax]byte
	data[0] = b
	for i := 1; i < width; i++ {
		data[i], err = r.readByte()
		if err != nil {
			return 0, 0, r.failed(errProjectionSpan)
		}
	}
	rn, n := utf8.DecodeRune(data[:width])
	if rn == utf8.RuneError && n == 1 {
		return 0, 0, r.failed(errProjectionSpan)
	}
	return rn, width, nil
}

// A search keeps only its first and last 4096 decoded bytes. The tail is a ring.
// Everything between is replayed from the SAME immutable source. These buffers
// are workspace, cleared at each window boundary, never continuation contents.
type scalarLookahead struct {
	head       [4096]byte
	tail       [4096]byte
	start, end int64
	dirty      bool
	active     bool
}

func (b *scalarLookahead) reset(start int64) { b.start, b.end, b.active = start, start, true }
func (b *scalarLookahead) record(offset int64, value byte) {
	if !b.active || offset < b.end {
		return
	}
	if offset != b.end {
		b.active = false
		return
	}
	b.dirty = true
	if offset-b.start < int64(len(b.head)) {
		b.head[offset-b.start] = value
	}
	b.tail[offset%int64(len(b.tail))] = value
	b.end++
}

// recordBytes appends only the contiguous, consumed frontier. Rescans cannot
// regress end or overwrite the tail with bytes from an earlier part of a scalar.
func (b *scalarLookahead) recordBytes(offset int64, data []byte) {
	if !b.active {
		return
	}
	if offset < b.end {
		skip := min(b.end-offset, int64(len(data)))
		offset += skip
		data = data[skip:]
	}
	if len(data) == 0 {
		return
	}
	if offset != b.end {
		b.active = false
		return
	}
	b.dirty = true
	if head := offset - b.start; head < int64(len(b.head)) {
		copy(b.head[head:], data)
	}
	b.end += int64(len(data))
	// Only the final ring's worth survives a bulk append.
	if len(data) > len(b.tail) {
		offset += int64(len(data) - len(b.tail))
		data = data[len(data)-len(b.tail):]
	}
	at := int(offset % int64(len(b.tail)))
	n := copy(b.tail[at:], data)
	copy(b.tail[:], data[n:])
}
func (b *scalarLookahead) at(offset int64) (byte, bool) {
	if !b.active || offset < b.start || offset >= b.end {
		return 0, false
	}
	if offset-b.start < int64(len(b.head)) {
		return b.head[offset-b.start], true
	}
	if offset >= b.end-int64(len(b.tail)) {
		return b.tail[offset%int64(len(b.tail))], true
	}
	return 0, false
}

type matchBounds struct {
	from       int64
	start, end int64
	ready, eof bool
}
type scalarMatches struct {
	known      matchBounds
	start, end int64
	ready      bool
}

// findKnown caches the next known-credential interval. Each bounded search counts
// once, before its first read, even on error. Anchored trials count separately.
func (p *Projection) findKnown(ctx context.Context, scalar *projectionScalar) error {
	cache, descriptor := &scalar.matches.known, scalar.descriptor
	if cache.ready {
		return nil
	}
	if cache.from == descriptor.length {
		cache.ready, cache.eof = true, true
		cache.start, cache.end = descriptor.length, descriptor.length
		return nil
	}
	p.lookahead.reset(cache.from)
	p.matchReader.reset(ctx, &p.source, descriptor, cache.from, &p.lookahead)
	scalar.lookaheads, scalar.scanFrom = scalar.lookaheads+1, cache.from
	start, end := p.searchKnown(scalar)
	if p.matchReader.firstError != nil {
		return p.fail("source")
	}
	cache.ready = true
	if start < 0 {
		cache.eof = true
		cache.start, cache.end = descriptor.length, descriptor.length
	} else {
		cache.start, cache.end = start, end
	}
	return nil
}

// nextRedaction caches the scalar's next redaction interval: the next known-credential match,
// joined with each match that starts where the interval ends.
func (p *Projection) nextRedaction(ctx context.Context, scalar *projectionScalar) error {
	m := &scalar.matches
	if m.ready {
		return nil
	}
	if err := p.findKnown(ctx, scalar); err != nil {
		return err
	}
	m.start = m.known.start
	m.end = m.start
	m.ready = true
	if m.start == scalar.descriptor.length {
		return nil
	}
	for !m.known.eof && m.known.start <= m.end {
		m.end = max(m.end, m.known.end)
		m.known.from = m.known.end
		m.known.ready = false
		if err := p.findKnown(ctx, scalar); err != nil {
			return err
		}
	}
	return nil
}
