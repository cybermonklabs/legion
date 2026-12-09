package audit

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

const (
	// ProjectionVersion1 freezes the recipe below. A later codec must retain v1
	// dispatch and rules, not reinterpret an archived row with newer rules.
	ProjectionVersion1 uint32 = 1
	// ProjectionFragmentBytes is the immutable v1 byte-fragment recipe. Parts
	// are consecutive bytes, not JSON values; cuts can split UTF-8 or escapes.
	ProjectionFragmentBytes = 4 << 20
)

// ProjectionIdentity is fixed-size identity of the one selected immutable row.
// At is normalized to UTC, with RFC3339Nano's shortest exact fractional second.
type ProjectionIdentity struct {
	SourceGeneration [16]byte
	AuditID          int64
	At               time.Time
}

// ProjectionError reports no source text, including text from a source error.
type ProjectionError struct {
	Code   string
	Offset int64
}

func (e *ProjectionError) Error() string {
	return fmt.Sprintf("audit projection: %s at output byte %d", e.Code, e.Offset)
}

type projectionPolicy uint8

const (
	projectionText projectionPolicy = iota
	projectionKeep
	projectionDetail
	projectionCalls
	projectionCall
	projectionFacts
	// projectionCommand is a command ProjectDetail answers with Redactor.Command: an array of
	// strings and nulls. Its first record.MaxCommandArguments items are each a
	// projectionArgument; every later item is projectionDropped and writes nothing. Under the
	// public event recipe startCommand writes it instead.
	projectionCommand
	projectionArgument
	projectionDropped
)

// projectionRecipe is the recipe a Projection's constructor chose. Its continuation records it,
// and every Window and every replay dispatches on it, never on a bare version number: archive
// version 1 and public event version 1 are both 1.
type projectionRecipe uint8

const (
	recipeArchive1 projectionRecipe = iota + 1
	recipePublicEvent1
)

// This is the field-source table for frozen facts, using the grant-log event
// names. Kept fields are broker/operator data; all unrecognized fields default
// to caller/model text. Detail rules are NEVER copied here: raw is answered by
// its kind's detailShapes table, each rule as ProjectDetail answers it.
var projectionFactsShape = map[string]fieldRule{
	"session": ruleKeep, "person": ruleKeep, "service": ruleKeep, "claimed_service": ruleKeep,
	"secrets": ruleKeep, "state": ruleKeep, "approver": ruleKeep, "decided_by": ruleKeep,
	"lifetime_seconds": ruleKeep, "reason": ruleText, "detail": ruleText,
}

var projectionPrefixes = [...]string{
	`,"xact_id":`, `,"kind":`, `,"enrollment_id":`, `,"request_id":`,
	`,"grant_id":`, `,"actor":`, `,"detail":`, `,"facts":`,
}

type projectionFrame struct {
	kind       SpanKind
	policy     projectionPolicy
	nextPolicy projectionPolicy
	count      int64
	expectKey  bool
}

type projectionScalar struct {
	active     bool
	descriptor scalarDescriptor
	offset     int64
	// emitOffset points inside a regenerated escape, rune, or static marker.
	// No partial caller-text bytes are retained across Window calls.
	emitOffset int
	redact     bool
	number     numberLex
	matches    scalarMatches
	// argument uses offset in the regenerated, JSON-escaped command argument,
	// not in the source scalar. No argument bytes enter the continuation.
	argument bool
	// anchorPiece is the native piece index plus one. Zero means no cached piece.
	// anchorNext holds logical offsets, with -2 unknown and -1 absent, for this scalar.
	anchorPiece int64
	anchorNext  [16]int64
	// lookaheads counts bounded known-shape searches, including failed searches,
	// but not ready-cache or scalar-end returns. trials counts actual anchored
	// regexp calls separately. scanFrom is the last bounded search's origin.
	lookaheads int
	trials     int
	scanFrom   int64
}

// projectionContinuation is private, process-owned state. There is intentionally
// no marshal/unmarshal API, cursor-bit decoder, or setter accepting this state.
// It binds version, recipe and fixed source identity to this Projection/source object.
// It contains structural ordinal/sequence, scalar offset/length, lexical state,
// match/EOF caches and scan count, output offset and partial-atom offset, but no caller bytes.
type projectionContinuation struct {
	version           uint32
	recipe            projectionRecipe
	identity          ProjectionIdentity
	segment           ProjectionSegment
	ordinal, sequence int64
	stack             []projectionFrame
	rootDone          bool
	prefix            bool
	finished          bool
	literal           string // only static syntax or the generated fixed-size identity
	literalOffset     int
	scalar            projectionScalar
	knownKind         Kind // only an existing detailShapes map key, never source text
	outputOffset      int64
	public            *publicState // the public event codec's positions, nil for the archive
}

// Projection emits one row, identically for inline and fragmented storage.
// NewProjection's object writes the frozen archive recipe below, and NewPublicEvent's
// the public event recipe NewPublicEvent describes, over the same machinery.
//
// Frozen v1 recipe:
//   - fields: source_generation, audit_id, at, xact_id, kind, enrollment_id,
//     request_id, grant_id, actor, detail, facts; all nullable columns are present;
//   - generation/xid are strings; audit_id is an exact decimal integer; UTC at;
//   - source number lexemes are unchanged (no float conversion);
//   - object keys use source JSONB length-then-byte order; array order is unchanged;
//   - encoding/json-compatible escaping: short control escapes, lowercase hex,
//     HTML escapes for <>&, U+2028/U+2029 escapes, other valid UTF-8 unchanged;
//   - keys are never redacted; broker/operator headers are kept; detail and facts.raw
//     answer each key as ProjectDetail does, by the kind's table; facts use the source
//     table above; unknown fields' strings are redacted;
//   - a command that is an array of strings and nulls is its first
//     record.MaxCommandArguments items, each clipped by record.ClipArgument, redacted
//     by Redactor.Command including its rule at the cut, NUL replaced by U+FFFD, and
//     clipped again; a null item is an empty argument; any other command has each
//     string inside it redacted without command clipping;
//   - a native piece or output window boundary is no cut: it never invokes CutText or
//     the rule at a command argument's cut;
//   - knownCredential's actual regexp priority/nonoverlap, union of adjacent
//     intervals, one mark;
//   - ProjectionFragmentBytes consecutive bytes per nonfinal archive fragment.
//
// The source is immutable and replayable for this object's entire lifetime.
// Projection is not safe for concurrent use. It retains O(structural depth) small
// frames, three 16-span native batches and an 8-KiB lookahead workspace, not a
// scalar, row, or payload history. Command arguments use fixed local input and
// JSON-escape scratch; a window that resumes an argument computes it again.
// Known-shape searches retain only a fixed array of anchor offsets and its native
// piece tag in private scalar state.
type Projection struct {
	source       projectionSource
	state        projectionContinuation
	failed       error
	structure    spanBatch
	outputReader scalarReader
	matchReader  scalarReader
	lookahead    scalarLookahead
}

// NewProjection dispatches on the RECORDED codec version, refusing unknown ones.
// The returned object's private continuation is the only way to resume a window.
func NewProjection(version uint32, identity ProjectionIdentity, source ProjectionSpanSource) (*Projection, error) {
	if version != ProjectionVersion1 {
		return nil, &ProjectionError{Code: "version"}
	}
	if source == nil {
		return nil, &ProjectionError{Code: "source"}
	}
	if year := identity.At.UTC().Year(); year < 0 || year > 9999 {
		return nil, &ProjectionError{Code: "timestamp"}
	}
	p := &Projection{source: projectionSource{ProjectionSpanSource: source}}
	var header [192]byte
	buf := append(header[:0], `{"source_generation":"`...)
	buf = SourceGeneration(identity.SourceGeneration).appendTo(buf)
	buf = append(buf, `","audit_id":`...)
	buf = strconv.AppendInt(buf, identity.AuditID, 10)
	buf = append(buf, `,"at":"`...)
	buf = identity.At.UTC().AppendFormat(buf, time.RFC3339Nano)
	buf = append(buf, '"')
	p.state = projectionContinuation{version: version, recipe: recipeArchive1, identity: identity, literal: string(buf), prefix: true}
	return p, nil
}

func (p *Projection) fail(code string) error { return &ProjectionError{code, p.state.outputOffset} }

// RedactionSnapshot reports offsets and counts, never scalar bytes. Ready and
// [Start, End) describe the next redaction interval. Lookaheads counts bounded
// known-shape searches, including those ending in a source error. LastLookahead
// is the last search's scalar offset (zero before the first). Trials counts
// anchored regexp calls, including boundary-prefix candidates and failed calls.
// An original-regexp fallback remains part of its one bounded search.
type RedactionSnapshot struct {
	Ready         bool
	Start, End    int64
	Lookaheads    int
	LastLookahead int64
	Trials        int
}

// RedactionState reports the current scalar's RedactionSnapshot. A failed Window leaves it where
// the failure found it, and nothing sets it from outside.
func (p *Projection) RedactionState() RedactionSnapshot {
	s := &p.state.scalar
	return RedactionSnapshot{Ready: s.matches.ready, Start: s.matches.start, End: s.matches.end, Lookaheads: s.lookaheads, LastLookahead: s.scanFrom, Trials: s.trials}
}

// Window fills at most len(dst) bytes and advances its private continuation.
// A source/grammar error permanently fails this projection, clears this entire
// tentative buffer, and returns (0,false,error). Earlier successful windows are
// not a completed logical row. Callers publish no manifest/progress until done.
// No source buffers or caller-text lookahead survive a call. A lookahead miss
// ends a window after progress, then the next call replays using cached bounds.
func (p *Projection) Window(ctx context.Context, dst []byte) (n int, done bool, err error) {
	if p.failed != nil {
		clear(dst)
		return 0, false, p.failed
	}
	if len(dst) == 0 {
		return 0, false, p.fail("buffer")
	}
	defer func() {
		p.structure = spanBatch{}
		p.outputReader = scalarReader{}
		p.matchReader = scalarReader{}
		if p.lookahead.dirty {
			p.lookahead = scalarLookahead{}
		}
		if err != nil {
			clear(dst)
			n = 0
			done = false
			p.failed = err
		} else {
			p.state.outputOffset += int64(n)
		}
	}()
	if ctx.Err() != nil {
		return 0, false, p.fail("source")
	}
	s := &p.state
	switch s.recipe {
	case recipePublicEvent1:
		return p.publicWindow(ctx, dst)
	case recipeArchive1:
	default:
		return 0, false, p.fail("version")
	}
	for n < len(dst) {
		if s.literal != "" {
			wrote := copy(dst[n:], s.literal[s.literalOffset:])
			n += wrote
			s.literalOffset += wrote
			if s.literalOffset < len(s.literal) {
				return n, false, nil
			}
			s.literal = ""
			s.literalOffset = 0
			if n == len(dst) {
				return n, s.finished, nil
			}
		}
		if s.finished {
			return n, true, nil
		}
		if s.scalar.active {
			var replay bool
			n, replay, err = p.writeScalar(ctx, dst, n)
			if err != nil {
				return 0, false, err
			}
			if replay {
				return n, false, nil
			}
			continue
		}
		if s.prefix {
			if s.segment == projectionSegmentCount {
				s.literal = "}"
				s.finished = true
				continue
			}
			s.literal = projectionPrefixes[s.segment]
			s.prefix = false
			continue
		}
		if p.structure.source == nil || p.structure.segment != s.segment {
			p.structure.reset(ctx, &p.source, s.segment, s.ordinal)
		}
		span, readErr := p.structure.read(s.ordinal)
		if readErr != nil {
			return 0, false, p.fail("source")
		}
		if !validProjectionDescriptor(span, s.segment, s.sequence) {
			return 0, false, p.fail("span")
		}
		ordinal := s.ordinal
		s.ordinal++
		s.sequence++
		if err = p.descriptor(ctx, span, ordinal); err != nil {
			return 0, false, err
		}
	}
	return n, s.finished && s.literal == "", nil
}

func validProjectionDescriptor(span ProjectionSpan, segment ProjectionSegment, sequence int64) bool {
	if span.Segment != segment || span.Sequence != sequence || span.Piece != -1 || span.Offset != 0 || len(span.Data) != 0 || span.Kind > SpanEndSegment || span.Length < 0 || span.Boolean && span.Kind != SpanBoolean {
		return false
	}
	if span.Kind == SpanKey || span.Kind == SpanString || span.Kind == SpanNumber {
		return span.PieceBytes > 0 && span.PieceBytes <= MaxProjectionPayloadBytes
	}
	return span.Length == 0 && span.PieceBytes == 0
}
func descriptorOf(span ProjectionSpan, ordinal int64) scalarDescriptor {
	return scalarDescriptor{segment: span.Segment, ordinal: ordinal, sequence: span.Sequence, length: span.Length, pieceBytes: span.PieceBytes, kind: span.Kind}
}

func (p *Projection) descriptor(ctx context.Context, span ProjectionSpan, ordinal int64) error {
	s := &p.state
	switch span.Kind {
	case SpanEndSegment:
		if err := p.endSegment(ctx); err != nil {
			return err
		}
		s.segment++
		s.prefix = true
		return nil
	case SpanObjectClose, SpanArrayClose:
		if len(s.stack) == 0 {
			return p.fail("structure")
		}
		frame := s.stack[len(s.stack)-1]
		if span.Kind == SpanObjectClose && (frame.kind != SpanObjectOpen || !frame.expectKey) || span.Kind == SpanArrayClose && frame.kind != SpanArrayOpen {
			return p.fail("structure")
		}
		s.stack = s.stack[:len(s.stack)-1]
		if span.Kind == SpanObjectClose {
			s.literal = "}"
		} else {
			s.literal = "]"
		}
		return nil
	case SpanKey:
		if len(s.stack) == 0 {
			return p.fail("structure")
		}
		frame := &s.stack[len(s.stack)-1]
		if frame.kind != SpanObjectOpen || !frame.expectKey {
			return p.fail("structure")
		}
		policy, err := p.keyPolicy(ctx, descriptorOf(span, ordinal), frame.policy)
		if err != nil {
			return err
		}
		frame.nextPolicy = policy
		frame.expectKey = false
		s.literal = separated(`,"`, frame.count > 0)
		p.lookahead.active = false
		s.scalar = projectionScalar{active: true, descriptor: descriptorOf(span, ordinal)}
		if !advanceSpanOrdinal(&s.ordinal, span.Length, span.PieceBytes) {
			return p.fail("position")
		}
		return nil
	}
	if span.Kind == SpanAbsent && len(s.stack) > 0 {
		return p.fail("structure")
	}
	policy, comma, err := p.beforeValue(span.Kind)
	if err != nil {
		return err
	}
	// The prepass found each item of a command a string or a null; a source that answers
	// otherwise now is refused.
	if (policy == projectionArgument || policy == projectionDropped) && span.Kind != SpanString && span.Kind != SpanNull {
		return p.fail("structure")
	}
	switch span.Kind {
	case SpanObjectOpen, SpanArrayOpen:
		if policy == projectionCommand && s.recipe == recipePublicEvent1 {
			if span.Kind == SpanArrayOpen {
				taken, err := p.startCommand(ctx, span, ordinal, comma)
				if err != nil || taken {
					return err
				}
			}
			policy = projectionText
		}
		if policy == projectionDetail && span.Kind != SpanObjectOpen || policy == projectionCall && span.Kind != SpanObjectOpen || policy == projectionFacts && span.Kind != SpanObjectOpen {
			policy = projectionText
		}
		if policy == projectionCalls || policy == projectionCommand {
			if span.Kind != SpanArrayOpen {
				policy = projectionText
			} else {
				item := SpanObjectOpen
				if policy == projectionCommand {
					item = SpanString
				}
				compatible, err := p.itemsCompatible(ctx, span, ordinal, item)
				if err != nil {
					return err
				}
				if !compatible {
					policy = projectionText
				}
			}
		}
		s.stack = append(s.stack, projectionFrame{kind: span.Kind, policy: policy, expectKey: span.Kind == SpanObjectOpen})
		if span.Kind == SpanObjectOpen {
			s.literal = separated(",{", comma)
		} else {
			s.literal = separated(",[", comma)
		}
	case SpanString, SpanNumber:
		descriptor := descriptorOf(span, ordinal)
		if span.Kind == SpanString && s.segment == SegmentKind && len(s.stack) == 0 {
			var key [64]byte
			if descriptor.length <= int64(len(key)) {
				if err := p.smallScalar(ctx, descriptor, key[:descriptor.length]); err != nil {
					return err
				}
				for known := range detailShapes {
					if string(known) == string(key[:descriptor.length]) {
						s.knownKind = known
						break
					}
				}
			}
		}
		if policy != projectionDropped {
			p.lookahead.active = false
			s.scalar = projectionScalar{active: true, descriptor: descriptor, redact: span.Kind == SpanString && policy != projectionKeep && policy != projectionArgument, argument: policy == projectionArgument}
		}
		if !advanceSpanOrdinal(&s.ordinal, span.Length, span.PieceBytes) {
			return p.fail("position")
		}
		if policy == projectionDropped {
			return nil
		}
		if span.Kind == SpanString {
			s.literal = separated(`,"`, comma)
		} else if comma {
			s.literal = ","
		}
	case SpanBoolean:
		if span.Boolean {
			s.literal = separated(",true", comma)
		} else {
			s.literal = separated(",false", comma)
		}
	case SpanNull, SpanAbsent:
		switch policy {
		case projectionArgument:
			// encoding/json reads a null item of a []string as "", which Command records.
			s.literal = separated(`,""`, comma)
		case projectionDropped:
		default:
			s.literal = separated(",null", comma)
		}
	default:
		return p.fail("structure")
	}
	return nil
}

// endSegment checks that the segment's value is whole and that its end is its last span, and
// moves to the start of a segment's spans.
func (p *Projection) endSegment(ctx context.Context) error {
	s := &p.state
	if !s.rootDone || len(s.stack) != 0 {
		return p.fail("structure")
	}
	var extra [1]ProjectionSpan
	n, err := p.source.ReadSpans(ctx, SpanPosition{s.segment, s.ordinal}, extra[:])
	if n != 0 || err != io.EOF {
		return p.fail("segment_end")
	}
	s.ordinal = 0
	s.sequence = 0
	s.rootDone = false
	return nil
}

// separated is commaLiteral, a static literal that starts with a comma, as written after a
// sibling value, or the same literal without its comma, as written first.
func separated(commaLiteral string, comma bool) string {
	if comma {
		return commaLiteral
	}
	return commaLiteral[1:]
}

func (p *Projection) beforeValue(kind SpanKind) (projectionPolicy, bool, error) {
	s := &p.state
	if len(s.stack) == 0 {
		if s.rootDone {
			return 0, false, p.fail("structure")
		}
		if s.segment < SegmentDetail && kind != SpanString && kind != SpanNull && kind != SpanAbsent {
			return 0, false, p.fail("header")
		}
		if (s.segment == SegmentKind || s.segment == SegmentActor) && kind != SpanString {
			return 0, false, p.fail("header")
		}
		s.rootDone = true
		switch s.segment {
		case SegmentDetail:
			return projectionDetail, false, nil
		case SegmentFacts:
			return projectionFacts, false, nil
		default:
			return projectionKeep, false, nil
		}
	}
	frame := &s.stack[len(s.stack)-1]
	if frame.kind == SpanObjectOpen {
		if frame.expectKey {
			return 0, false, p.fail("structure")
		}
		frame.expectKey = true
		frame.count++
		return frame.nextPolicy, false, nil
	}
	comma := frame.count > 0
	frame.count++
	if frame.policy == projectionCalls {
		return projectionCall, comma, nil
	}
	if frame.policy == projectionCommand {
		if frame.count > record.MaxCommandArguments {
			return projectionDropped, false, nil
		}
		return projectionArgument, comma, nil
	}
	if frame.policy == projectionKeep {
		return projectionKeep, comma, nil
	}
	return projectionText, comma, nil
}

func (p *Projection) smallScalar(ctx context.Context, descriptor scalarDescriptor, out []byte) error {
	p.outputReader.reset(ctx, &p.source, descriptor, 0, nil)
	for i := range out {
		b, err := p.outputReader.readByte()
		if err != nil {
			return p.fail("source")
		}
		out[i] = b
	}
	return nil
}
func (p *Projection) keyPolicy(ctx context.Context, descriptor scalarDescriptor, policy projectionPolicy) (projectionPolicy, error) {
	if policy == projectionKeep {
		return projectionKeep, nil
	}
	var shape map[string]fieldRule
	switch policy {
	case projectionDetail:
		shape = detailShapes[p.state.knownKind]
	case projectionCall:
		shape = judgedCallShape
	case projectionFacts:
		shape = projectionFactsShape
	default:
		return projectionText, nil
	}
	var key [64]byte
	if descriptor.length > int64(len(key)) {
		return projectionText, nil
	}
	if err := p.smallScalar(ctx, descriptor, key[:descriptor.length]); err != nil {
		return 0, err
	}
	if policy == projectionFacts && string(key[:descriptor.length]) == "raw" {
		return projectionDetail, nil
	}
	switch shape[string(key[:descriptor.length])] {
	case ruleKeep:
		return projectionKeep, nil
	case ruleCalls:
		return projectionCalls, nil
	case ruleCommand:
		return projectionCommand, nil
	default:
		return projectionText, nil
	}
}

// ProjectDetail applies a list's rule only to an array whose items are each of one
// kind or null: judged calls are objects, and a command's arguments are strings, of
// which encoding/json reads a null as "". This descriptor-only prepass preserves its
// fallback for other legacy values without collecting payloads in the prepass.
func (p *Projection) itemsCompatible(ctx context.Context, open ProjectionSpan, ordinal int64, item SpanKind) (bool, error) {
	var batch spanBatch
	batch.reset(ctx, &p.source, open.Segment, ordinal+1)
	depth := 1
	sequence := open.Sequence + 1
	at := ordinal + 1
	compatible := true
	for depth > 0 {
		span, err := batch.read(at)
		if err != nil {
			return false, p.fail("source")
		}
		if !validProjectionDescriptor(span, open.Segment, sequence) {
			return false, p.fail("span")
		}
		sequence++
		at++
		if depth == 1 && span.Kind != item && span.Kind != SpanNull && span.Kind != SpanArrayClose {
			compatible = false
		}
		switch span.Kind {
		case SpanObjectOpen, SpanArrayOpen:
			depth++
		case SpanObjectClose, SpanArrayClose:
			depth--
		case SpanEndSegment:
			return false, p.fail("structure")
		case SpanString, SpanKey, SpanNumber:
			if !advanceSpanOrdinal(&at, span.Length, span.PieceBytes) {
				return false, p.fail("position")
			}
		}
	}
	return compatible, nil
}

func (p *Projection) writeScalar(ctx context.Context, dst []byte, n int) (int, bool, error) {
	s := &p.state.scalar
	if s.argument {
		return p.writeArgument(ctx, dst, n)
	}
	if s.redact {
		if err := p.nextRedaction(ctx, s); err != nil {
			return 0, false, err
		}
		if s.offset == s.matches.start && s.offset < s.descriptor.length {
			wrote := copy(dst[n:], redactedMark[s.emitOffset:])
			n += wrote
			s.emitOffset += wrote
			if s.emitOffset == len(redactedMark) {
				s.emitOffset = 0
				s.offset = s.matches.end
				s.matches.ready = false
			}
			return n, false, nil
		}
	}
	if s.offset == s.descriptor.length {
		if s.descriptor.kind == SpanNumber && !s.number.complete() {
			return 0, false, p.fail("number")
		}
		s.active = false
		switch s.descriptor.kind {
		case SpanString:
			p.state.literal = `"`
		case SpanKey:
			p.state.literal = `":`
		}
		return n, false, nil
	}
	if s.descriptor.kind == SpanNumber {
		b, ok, err := p.scalarByte(ctx, s.descriptor, s.offset, n > 0)
		if err != nil {
			return 0, false, err
		}
		if !ok {
			return n, true, nil
		}
		if !s.number.feed(b) {
			return 0, false, p.fail("number")
		}
		dst[n] = b
		s.offset++
		return n + 1, false, nil
	}
	rn, width, replay, err := p.scalarRune(ctx, s.descriptor, s.offset, n > 0)
	if err != nil {
		return 0, false, err
	}
	if replay {
		return n, true, nil
	}
	var escaped [6]byte
	atom := escapeProjectionRune(escaped[:0], rn)
	wrote := copy(dst[n:], atom[s.emitOffset:])
	n += wrote
	s.emitOffset += wrote
	if s.emitOffset == len(atom) {
		s.emitOffset = 0
		s.offset += int64(width)
	}
	return n, false, nil
}

// writeArgument recomputes only the prefix ClipArgument can keep, plus the byte
// at its cut, then uses the same command rule as ProjectDetail. Redactor.Command
// bounds its result to MaxCommandArgumentBytes; each byte needs at most six JSON
// escape bytes. Only the encoded output offset survives a window, not this input,
// the recorded argument or its encoded bytes.
func (p *Projection) writeArgument(ctx context.Context, dst []byte, n int) (int, bool, error) {
	s := &p.state.scalar
	var head [record.MaxCommandArgumentBytes + 1]byte
	read := head[:min(s.descriptor.length, int64(len(head)))]
	if err := p.smallScalar(ctx, s.descriptor, read); err != nil {
		return 0, false, err
	}
	arg := record.ClipArgument(string(read))
	if !utf8.ValidString(arg) {
		return 0, false, p.fail("utf8")
	}
	text := Redactor{}.Command([]string{arg}).Args()[0]
	var escaped [6 * record.MaxCommandArgumentBytes]byte
	encoded := escaped[:0]
	for _, rn := range text {
		encoded = escapeProjectionRune(encoded, rn)
	}
	wrote := copy(dst[n:], encoded[s.offset:])
	s.offset += int64(wrote)
	if s.offset == int64(len(encoded)) {
		s.active = false
		p.state.literal = `"`
	}
	return n + wrote, false, nil
}

func (p *Projection) scalarByte(ctx context.Context, descriptor scalarDescriptor, offset int64, progressed bool) (byte, bool, error) {
	if p.lookahead.active {
		if b, ok := p.lookahead.at(offset); ok {
			return b, true, nil
		}
		if progressed {
			return 0, false, nil
		}
		// No emitted progress: replay locally rather than return an empty window.
		p.lookahead.active = false
	}
	if p.outputReader.batch.source == nil || p.outputReader.descriptor != descriptor || p.outputReader.position != offset {
		p.outputReader.reset(ctx, &p.source, descriptor, offset, nil)
	}
	b, err := p.outputReader.readByte()
	if err != nil {
		return 0, false, p.fail("source")
	}
	return b, true, nil
}
func (p *Projection) scalarRune(ctx context.Context, descriptor scalarDescriptor, offset int64, progressed bool) (rune, int, bool, error) {
	b, ok, err := p.scalarByte(ctx, descriptor, offset, progressed)
	if err != nil {
		return 0, 0, false, err
	}
	if !ok {
		return 0, 0, true, nil
	}
	if b < utf8.RuneSelf {
		return rune(b), 1, false, nil
	}
	width := utf8SequenceWidth(b)
	if width == 0 || offset+int64(width) > descriptor.length {
		return 0, 0, false, p.fail("utf8")
	}
	var data [utf8.UTFMax]byte
	data[0] = b
	for i := 1; i < width; i++ {
		data[i], ok, err = p.scalarByte(ctx, descriptor, offset+int64(i), progressed)
		if err != nil {
			return 0, 0, false, err
		}
		if !ok {
			return 0, 0, true, nil
		}
	}
	rn, n := utf8.DecodeRune(data[:width])
	if rn == utf8.RuneError && n == 1 {
		return 0, 0, false, p.fail("utf8")
	}
	return rn, width, false, nil
}
func escapeProjectionRune(dst []byte, r rune) []byte {
	switch r {
	case '"', '\\':
		return append(dst, '\\', byte(r))
	case '\b':
		return append(dst, '\\', 'b')
	case '\f':
		return append(dst, '\\', 'f')
	case '\n':
		return append(dst, '\\', 'n')
	case '\r':
		return append(dst, '\\', 'r')
	case '\t':
		return append(dst, '\\', 't')
	case '\u2028':
		return append(dst, `\u2028`...)
	case '\u2029':
		return append(dst, `\u2029`...)
	}
	if r < 0x20 || r == '<' || r == '>' || r == '&' {
		const digits = "0123456789abcdef"
		return append(dst, '\\', 'u', '0', '0', digits[byte(r)>>4], digits[byte(r)&15])
	}
	return utf8.AppendRune(dst, r)
}
