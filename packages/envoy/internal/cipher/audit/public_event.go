package audit

import (
	"context"
	"encoding/json"
	"io"
	"reflect"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/cipher/record"
)

// PublicEventVersion1 is the public event codec's version: one audit row as the grant-log route
// answers it (store.GrantLogEvent's JSON), written from the bounded spans archive projection v1
// reads. Its constructor is NewPublicEvent. Archive version 1 is 1 too, and each constructor
// selects its own recipe, so neither number ever selects the other's.
const PublicEventVersion1 uint32 = 1

// publicKeyBytes is the longest key the codec reads: a longer one names no facts, session or
// secret member, since each name holds at most 16 ASCII letters and underscores, and the longest
// case fold of one of them, K (U+212A) of k, is 3 bytes.
const publicKeyBytes = 64

// publicIntegerBytes is the longest JSON number an int holds: "-9223372036854775808".
const publicIntegerBytes = 20

// publicRole is how the codec reads one facts member, as encoding/json decodes it into the
// member's Go type.
type publicRole uint8

const (
	// publicKept is a string the broker or an operator wrote, written as stored.
	publicKept publicRole = iota
	// publicText is a string a session or a model wrote, each credential of a known shape
	// replaced, as ReadGrantLog's projection redacts a reason and a detail.
	publicText
	// publicInteger is an int.
	publicInteger
	// publicSession is the FactsSession object.
	publicSession
	// publicSecrets is the []FactsSecret array.
	publicSecrets
)

// The names of audit.Facts' members, in its order, with the role of each, and of a session's and
// a secret's (TestPublicEventNamesAreTheFactsNames).
var (
	publicFactsNames = [...]string{
		"session", "person", "service", "claimed_service", "secrets", "state",
		"approver", "decided_by", "lifetime_seconds", "reason", "detail",
	}
	publicFactsRoles = [len(publicFactsNames)]publicRole{
		publicSession, publicKept, publicKept, publicKept, publicSecrets, publicKept,
		publicKept, publicKept, publicInteger, publicText, publicText,
	}
	publicSessionNames = [...]string{"kind", "session_id", "runtime_id"}
	publicSecretNames  = [...]string{"name", "decision"}
)

// publicFactsOpen is the static syntax before each facts member's value.
var publicFactsOpen = func() (open [len(publicFactsNames)]string) {
	for i, name := range publicFactsNames {
		switch publicFactsRoles[i] {
		case publicKept, publicText:
			open[i] = `,"` + name + `":"`
		case publicInteger:
			open[i] = `,"` + name + `":`
		case publicSession:
			open[i] = `,"` + name + `":{`
		case publicSecrets:
			open[i] = `,"` + name + `":[`
		}
	}
	return open
}()

// publicSessionOpen is the static syntax before each session member's string.
var publicSessionOpen = func() (open [len(publicSessionNames)]string) {
	for i, name := range publicSessionNames {
		open[i] = `,"` + name + `":"`
	}
	return open
}()

// publicSecretOpen[i][0] is the static syntax before secret member i's string, and [1] writes the
// member empty. Member 0's open the secret's object too.
var publicSecretOpen = func() (open [len(publicSecretNames)][2]string) {
	for i, name := range publicSecretNames {
		lead := `,"`
		if i == 0 {
			lead = `,{"`
		}
		open[i] = [2]string{lead + name + `":"`, lead + name + `":""`}
	}
	return open
}()

// The structs the codec asks encoding/json which member a key names (publicName).
var (
	publicFactsProbe   = publicProbe(publicFactsNames[:])
	publicSessionProbe = publicProbe(publicSessionNames[:])
	publicSecretProbe  = publicProbe(publicSecretNames[:])
)

// publicProbe is a struct of one json.RawMessage field for each of names, in order, each named
// in JSON by its name.
func publicProbe(names []string) reflect.Type {
	fields := make([]reflect.StructField, len(names))
	for i, name := range names {
		fields[i] = reflect.StructField{
			Name: "M" + strconv.Itoa(i),
			Type: reflect.TypeFor[json.RawMessage](),
			Tag:  reflect.StructTag(`json:"` + name + `"`),
		}
	}
	return reflect.StructOf(fields)
}

// publicColumnOpen is the static syntax before the value of each column the codec writes only
// where its value is present.
var publicColumnOpen = [projectionSegmentCount]string{
	SegmentEnrollmentID: `,"enrollment_id":`,
	SegmentRequestID:    `,"request_id":`,
	SegmentGrantID:      `,"grant_id":`,
	SegmentDetail:       `,"raw":`,
}

// publicNextSegment is the segment the codec reads after each: kind, actor and the three ids in
// their member order, then the facts, then the detail. It never reads the xact_id.
var publicNextSegment = [projectionSegmentCount]ProjectionSegment{
	SegmentKind:         SegmentActor,
	SegmentActor:        SegmentEnrollmentID,
	SegmentEnrollmentID: SegmentRequestID,
	SegmentRequestID:    SegmentGrantID,
	SegmentGrantID:      SegmentFacts,
	SegmentFacts:        SegmentDetail,
	SegmentDetail:       projectionSegmentCount,
}

// publicValue is where the value one member decodes from stands: key is the ordinal of the key
// that names it, -1 for none, and value is the value's descriptor. zero is an integer's 0.
type publicValue struct {
	key   int64
	value scalarDescriptor
	zero  bool
}

// publicFacts is the facts prepass's answer and the facts members' progress: positions and
// counts, no caller bytes.
type publicFacts struct {
	// members holds each string's and the integer's winning value, and the winning secrets array
	// or null.
	members [len(publicFactsNames)]publicValue
	// session holds each session member's winning string, and sessionKey the last key naming the
	// session whose value is an object, where the session is written.
	session    [len(publicSessionNames)]publicValue
	sessionKey int64
	// secrets is the winning array's length. chain is the key of the first array that array is
	// decoded over: encoding/json decodes an array into the backing array of the one before it,
	// so element i takes its members from element i of every array since the last null or empty
	// one, in stored order. chainArrays counts those arrays, the winning one's included.
	secrets              int64
	chain, chainSequence int64
	chainArrays          int64
	// order holds the count members written, by where they stand, and sessionOrder the
	// sessionCount session members written, likewise.
	order        [len(publicFactsNames)]uint8
	count        int
	sessionOrder [len(publicSessionNames)]uint8
	sessionCount int
	// next is the member being written, and part the step inside it. For the secrets, element
	// is the secret being written, cursor the winning array's next element and secret where
	// each member of the current secret decodes from.
	next, part             int
	element                int64
	cursor, cursorSequence int64
	secret                 [len(publicSecretNames)]publicValue
}

// publicCommand is a command's progress: positions and offsets, never the argument's bytes, which
// each Window call recomputes from the source.
type publicCommand struct {
	active bool
	// open is whether the current argument's opening quote is written.
	open bool
	// count is the array's elements, and index the arguments written.
	count, index int64
	// at is the current element's descriptor, and end the span just past the array's close.
	at, sequence     int64
	end, endSequence int64
	// offset is how much of the current argument's projection is written, and emitOffset how
	// much of the escape it stands in.
	offset, emitOffset int
}

// publicState is the public event codec's part of a continuation.
type publicState struct {
	// generation and frozen are the static `,"source_generation":"…"` and
	// `,"facts_frozen_at":"…"` the constructor generated, frozen empty for none.
	generation, frozen string
	factsActive        bool
	facts              publicFacts
	command            publicCommand
	// position records the last output-producing site, not speculative parser progress.
	position PublicPosition
}

// NewPublicEvent returns the public event codec's projection, under the recorded codec version,
// of one stored audit row whose facts a backfill froze at factsFrozenAt (zero for a row's own
// facts): the object store.ReadGrantLog answers for the row, member for member. It refuses any
// version but PublicEventVersion1, a nil source, and an at or a non-zero factsFrozenAt outside
// years 0 to 9999 or not a whole microsecond. A projection of a stored row names credentials of a
// known shape alone, so the codec redacts with the zero Redactor.
//
// Public event version 1:
//   - members, each only where present: id (not 0), at (not zero), kind and actor (always),
//     enrollment_id, request_id and grant_id (a string of length > 0) and source_generation;
//     then the facts members; then facts_frozen_at (factsFrozenAt not zero); then raw (a detail
//     that is not SQL NULL);
//   - at and facts_frozen_at in UTC with RFC3339Nano's shortest exact fraction;
//   - facts as encoding/json decodes them into audit.Facts with the grant log's secrets: a key
//     names the member the library matches it to, a later string or number replaces an earlier
//     one and null replaces nothing, objects merge, a later array decodes over the elements of
//     the one before it, null or an empty array resets it, and a wrong type or an integer that
//     is no int is an error; each member is written under its name where the key whose value it
//     keeps stands, in stored JSONB order, and only where non-zero: a string not empty, an
//     integer not 0, a session with a non-empty member (written in stored order), any secrets
//     array (each secret's name and decision always, "" where they hold nothing);
//   - a facts member's reason and detail with each credential of a known shape replaced;
//   - raw as ProjectDetail answers it, in stored key order, a grant.used command that is an array
//     of strings and nulls as Redactor.Command records it and any other one by the text rule;
//   - archive v1's escaping and number lexemes.
func NewPublicEvent(version uint32, identity ProjectionIdentity, factsFrozenAt time.Time, source ProjectionSpanSource) (*Projection, error) {
	if version != PublicEventVersion1 {
		return nil, &ProjectionError{Code: "version"}
	}
	if source == nil {
		return nil, &ProjectionError{Code: "source"}
	}
	if !publicInstant(identity.At) || !factsFrozenAt.IsZero() && !publicInstant(factsFrozenAt) {
		return nil, &ProjectionError{Code: "timestamp"}
	}
	var header [96]byte
	buf := append(header[:0], '{')
	if identity.AuditID != 0 {
		buf = append(buf, `"id":`...)
		buf = strconv.AppendInt(buf, identity.AuditID, 10)
		buf = append(buf, ',')
	}
	if !identity.At.IsZero() {
		buf = append(buf, `"at":"`...)
		buf = identity.At.UTC().AppendFormat(buf, time.RFC3339Nano)
		buf = append(buf, `",`...)
	}
	buf = append(buf, `"kind":`...)
	var text [64]byte
	generation := append(text[:0], `,"source_generation":"`...)
	generation = append(SourceGeneration(identity.SourceGeneration).appendTo(generation), '"')
	public := &publicState{generation: string(generation)}
	if !factsFrozenAt.IsZero() {
		frozen := append(text[:0], `,"facts_frozen_at":"`...)
		frozen = append(factsFrozenAt.UTC().AppendFormat(frozen, time.RFC3339Nano), '"')
		public.frozen = string(frozen)
	}
	p := &Projection{source: projectionSource{ProjectionSpanSource: source}}
	p.state = projectionContinuation{
		version: version, recipe: recipePublicEvent1, identity: identity,
		segment: SegmentKind, literal: string(buf), public: public,
	}
	return p, nil
}

// publicInstant reports whether t is in years 0 to 9999 and a whole microsecond, which is what
// PostgreSQL's timestamptz holds.
func publicInstant(t time.Time) bool {
	year := t.UTC().Year()
	return year >= 0 && year <= 9999 && t.Nanosecond()%int(time.Microsecond) == 0
}

// publicWindow is Window under the public event recipe.
func (p *Projection) publicWindow(ctx context.Context, dst []byte) (int, bool, error) {
	s := &p.state
	n := 0
	for n < len(dst) {
		if s.literal != "" {
			wrote := copy(dst[n:], s.literal[s.literalOffset:])
			n += wrote
			s.literalOffset += wrote
			if wrote > 0 {
				s.public.position = PublicPosition{Segment: s.segment, Ordinal: s.ordinal}
				if s.scalar.active {
					s.public.position.Ordinal = s.scalar.descriptor.ordinal
				} else if s.public.command.active {
					s.public.position.Ordinal = s.public.command.at
				}
			}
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
		var err error
		switch {
		case s.scalar.active:
			var replay bool
			before := n
			n, replay, err = p.writeScalar(ctx, dst, n)
			if err == nil && n > before {
				s.public.position = PublicPosition{Segment: s.scalar.descriptor.segment,
					Ordinal: s.scalar.descriptor.ordinal, ScalarOffset: s.scalar.offset}
			}
			if err == nil && replay {
				return n, false, nil
			}
		case s.public.command.active:
			n, err = p.writeCommand(ctx, dst, n)
		case s.public.factsActive:
			err = p.publicFactsStep(ctx)
		default:
			err = p.publicStep(ctx)
		}
		if err != nil {
			return 0, false, err
		}
	}
	return n, s.finished && s.literal == "", nil
}

// publicStep takes the next structural step outside the facts: a member's opening, the facts
// prepass, or one descriptor of a column or the detail.
func (p *Projection) publicStep(ctx context.Context) error {
	s := &p.state
	switch {
	case s.segment == projectionSegmentCount:
		s.literal = "}"
		s.finished = true
		return nil
	case s.prefix && s.segment == SegmentActor:
		s.literal = `,"actor":`
		s.prefix = false
		return nil
	case s.prefix && s.segment == SegmentFacts:
		if err := p.publicFactsPrepass(ctx); err != nil {
			return err
		}
		s.prefix = false
		s.public.factsActive = true
		return nil
	}
	if p.structure.source == nil || p.structure.segment != s.segment {
		p.structure.reset(ctx, &p.source, s.segment, s.ordinal)
	}
	span, err := p.structure.read(s.ordinal)
	if err != nil {
		return p.fail("source")
	}
	if !validProjectionDescriptor(span, s.segment, s.sequence) {
		return p.fail("span")
	}
	if s.prefix {
		// The column's value decides whether its member is written at all. A written one opens
		// its member and reads the same descriptor again as the value it is.
		s.prefix = false
		if span.Kind == SpanString && span.Length > 0 || s.segment == SegmentDetail && span.Kind != SpanAbsent {
			s.literal = publicColumnOpen[s.segment]
			return nil
		}
		// An omitted one is SQL NULL, JSON null or "" (a string of no pieces), and any other
		// value is beforeValue's error.
		s.ordinal++
		s.sequence++
		_, _, err := p.beforeValue(span.Kind)
		return err
	}
	ordinal := s.ordinal
	s.ordinal++
	s.sequence++
	if span.Kind == SpanEndSegment {
		if err := p.endSegment(ctx); err != nil {
			return err
		}
		s.segment = publicNextSegment[s.segment]
		s.prefix = true
		if s.segment == SegmentFacts {
			s.literal = s.public.generation
		}
		return nil
	}
	return p.descriptor(ctx, span, ordinal)
}

// publicScalar starts writing the scalar at descriptor, redacted where redact says.
func (p *Projection) publicScalar(descriptor scalarDescriptor, redact bool) {
	p.lookahead.active = false
	p.state.scalar = projectionScalar{active: true, descriptor: descriptor, redact: redact}
}

// publicWalk reads one segment's descriptors in order, each held to the stream's next sequence,
// and skips each scalar's payload pieces: the descriptor walk of a public prepass. It retains
// one native batch.
type publicWalk struct {
	p            *Projection
	batch        spanBatch
	at, sequence int64
}

func (w *publicWalk) reset(ctx context.Context, p *Projection, segment ProjectionSegment, at, sequence int64) {
	w.p, w.at, w.sequence = p, at, sequence
	w.batch.reset(ctx, &p.source, segment, at)
}

// next is the next descriptor and its scalar descriptor.
func (w *publicWalk) next() (ProjectionSpan, scalarDescriptor, error) {
	span, err := w.batch.read(w.at)
	if err != nil {
		return ProjectionSpan{}, scalarDescriptor{}, w.p.fail("source")
	}
	if !validProjectionDescriptor(span, w.batch.segment, w.sequence) {
		return ProjectionSpan{}, scalarDescriptor{}, w.p.fail("span")
	}
	descriptor := descriptorOf(span, w.at)
	w.at++
	w.sequence++
	if span.Kind == SpanKey || span.Kind == SpanString || span.Kind == SpanNumber {
		if !advanceSpanOrdinal(&w.at, span.Length, span.PieceBytes) {
			return ProjectionSpan{}, scalarDescriptor{}, w.p.fail("position")
		}
	}
	return span, descriptor, nil
}

// publicSkipFrame is one open object or array of a value skip reads: whether it is an object,
// and whether that object's next descriptor must be a key or its close.
type publicSkipFrame struct {
	object, expectKey bool
}

// skip reads the rest of the value first starts, as encoding/json skips a key no member names:
// nothing more for a scalar, and every descriptor to the close of an object or an array, held to
// the grammar Projection.descriptor holds what it writes to: each close matches its open, an
// object alternates key and value and closes only where a key is due, an array holds no key,
// and no SQL NULL or segment end stands inside. Its stack of open frames, O(depth), lives only
// for the call; it reads no scalar bytes.
func (w *publicWalk) skip(first ProjectionSpan) error {
	var frames [16]publicSkipFrame
	stack := frames[:0]
	for span := first; ; {
		value := true
		if depth := len(stack); depth > 0 {
			top := &stack[depth-1]
			switch {
			case top.object && top.expectKey:
				switch span.Kind {
				case SpanKey:
					top.expectKey, value = false, false
				case SpanObjectClose:
					stack, value = stack[:depth-1], false
				default:
					return w.p.fail("structure")
				}
			case top.object:
				top.expectKey = true
			case span.Kind == SpanArrayClose:
				stack, value = stack[:depth-1], false
			}
		}
		if value {
			switch span.Kind {
			case SpanObjectOpen:
				stack = append(stack, publicSkipFrame{object: true, expectKey: true})
			case SpanArrayOpen:
				stack = append(stack, publicSkipFrame{})
			case SpanString, SpanNumber, SpanBoolean, SpanNull:
			default:
				return w.p.fail("structure")
			}
		}
		if len(stack) == 0 {
			return nil
		}
		var err error
		if span, _, err = w.next(); err != nil {
			return err
		}
	}
}

// publicName answers which of names the key at descriptor names as encoding/json matches a key to
// a struct field: its index, or -1 for none. A key byte-equal to a name is that name. The library
// itself matches any other key of at most publicKeyBytes bytes, through probe, a struct with one
// json.RawMessage field for each of names; a longer key names none.
func (p *Projection) publicName(ctx context.Context, descriptor scalarDescriptor, names []string, probe reflect.Type) (int, error) {
	if descriptor.length > publicKeyBytes {
		return -1, nil
	}
	var key [publicKeyBytes]byte
	text := key[:descriptor.length]
	if err := p.smallScalar(ctx, descriptor, text); err != nil {
		return 0, err
	}
	for i, name := range names {
		if string(text) == name {
			return i, nil
		}
	}
	if !utf8.Valid(text) {
		return 0, p.fail("utf8")
	}
	var buf [len(`{"":0}`) + 6*publicKeyBytes]byte
	doc := append(buf[:0], `{"`...)
	for len(text) > 0 {
		r, width := utf8.DecodeRune(text)
		doc = escapeProjectionRune(doc, r)
		text = text[width:]
	}
	doc = append(doc, `":0}`...)
	fields := reflect.New(probe)
	if json.Unmarshal(doc, fields.Interface()) != nil {
		return -1, nil
	}
	for i := range names {
		if fields.Elem().Field(i).Len() > 0 {
			return i, nil
		}
	}
	return -1, nil
}

// publicFactsPrepass reads the whole facts segment once, before any facts member is written:
// it holds each member's value to the type encoding/json decodes it into, and keeps where the
// value each member decodes from stands, and the order the members are written in. A descriptor
// walk, it buffers no more than a key and an integer's lexeme at a time.
func (p *Projection) publicFactsPrepass(ctx context.Context) error {
	f := &p.state.public.facts
	*f = publicFacts{sessionKey: -1}
	for i := range f.members {
		f.members[i].key = -1
	}
	for i := range f.session {
		f.session[i].key = -1
	}
	var w publicWalk
	w.reset(ctx, p, SegmentFacts, 0, 0)
	root, _, err := w.next()
	if err != nil {
		return err
	}
	switch root.Kind {
	case SpanAbsent:
		return p.fail("facts_missing")
	case SpanNull:
	case SpanObjectOpen:
		if err := p.publicFactsObject(ctx, &w); err != nil {
			return err
		}
	case SpanString, SpanNumber, SpanBoolean, SpanArrayOpen:
		return p.fail("facts")
	default:
		return p.fail("structure")
	}
	end, _, err := w.next()
	if err != nil {
		return err
	}
	if end.Kind != SpanEndSegment {
		return p.fail("structure")
	}
	var extra [1]ProjectionSpan
	if n, err := p.source.ReadSpans(ctx, SpanPosition{SegmentFacts, w.at}, extra[:]); n != 0 || err != io.EOF {
		return p.fail("segment_end")
	}
	for i, value := range f.session {
		if value.key >= 0 && value.value.length > 0 {
			f.sessionCount = insertOrdered(f.sessionOrder[:], f.sessionCount, uint8(i), func(j uint8) int64 { return f.session[j].key })
		}
	}
	for member, value := range f.members {
		var present bool
		switch publicFactsRoles[member] {
		case publicKept, publicText:
			present = value.key >= 0 && value.value.length > 0
		case publicInteger:
			present = value.key >= 0 && !value.zero
		case publicSession:
			present = f.sessionKey >= 0 && f.sessionCount > 0
		case publicSecrets:
			present = value.key >= 0 && value.value.kind == SpanArrayOpen
		}
		if present {
			f.count = insertOrdered(f.order[:], f.count, uint8(member), f.position)
		}
	}
	return nil
}

// position is where facts member stands: the key whose value it keeps.
func (f *publicFacts) position(member uint8) int64 {
	if publicFactsRoles[member] == publicSession {
		return f.sessionKey
	}
	return f.members[member].key
}

// insertOrdered inserts item into the first count items of order, which position keeps
// ascending, and answers the new count.
func insertOrdered(order []uint8, count int, item uint8, position func(uint8) int64) int {
	at := count
	for at > 0 && position(order[at-1]) > position(item) {
		order[at] = order[at-1]
		at--
	}
	order[at] = item
	return count + 1
}

// publicFactsObject reads the facts object's members after its open, through its close.
func (p *Projection) publicFactsObject(ctx context.Context, w *publicWalk) error {
	f := &p.state.public.facts
	for {
		key, keyAt, err := w.next()
		if err != nil {
			return err
		}
		if key.Kind == SpanObjectClose {
			return nil
		}
		if key.Kind != SpanKey {
			return p.fail("structure")
		}
		member, err := p.publicName(ctx, keyAt, publicFactsNames[:], publicFactsProbe)
		if err != nil {
			return err
		}
		value, valueAt, err := w.next()
		if err != nil {
			return err
		}
		if member < 0 {
			if err := w.skip(value); err != nil {
				return err
			}
			continue
		}
		role := publicFactsRoles[member]
		if value.Kind == SpanNull {
			// Null leaves earlier string, integer and session values unchanged and clears
			// the secrets slice.
			if role == publicSecrets {
				f.members[member] = publicValue{key: keyAt.ordinal, value: valueAt}
				f.chainArrays = 0
			}
			continue
		}
		switch role {
		case publicKept, publicText:
			if value.Kind != SpanString {
				return p.fail("facts")
			}
			f.members[member] = publicValue{key: keyAt.ordinal, value: valueAt}
		case publicInteger:
			if value.Kind != SpanNumber {
				return p.fail("facts")
			}
			zero, err := p.publicInteger(ctx, valueAt)
			if err != nil {
				return err
			}
			f.members[member] = publicValue{key: keyAt.ordinal, value: valueAt, zero: zero}
		case publicSession:
			if value.Kind != SpanObjectOpen {
				return p.fail("facts")
			}
			if err := p.publicObject(ctx, w, publicSessionNames[:], publicSessionProbe, f.session[:]); err != nil {
				return err
			}
			f.sessionKey = keyAt.ordinal
		case publicSecrets:
			if value.Kind != SpanArrayOpen {
				return p.fail("facts")
			}
			length, err := p.publicSecretsArray(ctx, w)
			if err != nil {
				return err
			}
			f.members[member] = publicValue{key: keyAt.ordinal, value: valueAt}
			f.secrets = length
			switch {
			case length == 0:
				f.chainArrays = 0
			case f.chainArrays == 0:
				f.chain, f.chainSequence, f.chainArrays = keyAt.ordinal, keyAt.sequence, 1
			default:
				f.chainArrays++
			}
		}
	}
}

// publicInteger reads the number at descriptor as encoding/json reads it into an int, a decode
// error for a lexeme that is none, and reports whether it is 0.
func (p *Projection) publicInteger(ctx context.Context, descriptor scalarDescriptor) (bool, error) {
	if descriptor.length > publicIntegerBytes {
		return false, p.fail("facts")
	}
	var lexeme [publicIntegerBytes]byte
	digits := lexeme[:descriptor.length]
	if err := p.smallScalar(ctx, descriptor, digits); err != nil {
		return false, err
	}
	var grammar numberLex
	for _, b := range digits {
		if !grammar.feed(b) {
			return false, p.fail("number")
		}
	}
	if !grammar.complete() {
		return false, p.fail("number")
	}
	value, err := strconv.ParseInt(string(digits), 10, strconv.IntSize)
	if err != nil {
		return false, p.fail("facts")
	}
	return value == 0, nil
}

// publicObject reads one object's members after its open, through its close, as encoding/json
// decodes it into an existing struct of string fields named names: a member names reads a
// string, which replaces its slot of into, or null, which replaces nothing; any other key is
// skipped.
func (p *Projection) publicObject(ctx context.Context, w *publicWalk, names []string, probe reflect.Type, into []publicValue) error {
	for {
		key, keyAt, err := w.next()
		if err != nil {
			return err
		}
		if key.Kind == SpanObjectClose {
			return nil
		}
		if key.Kind != SpanKey {
			return p.fail("structure")
		}
		member, err := p.publicName(ctx, keyAt, names, probe)
		if err != nil {
			return err
		}
		value, valueAt, err := w.next()
		if err != nil {
			return err
		}
		switch {
		case member < 0:
			if err := w.skip(value); err != nil {
				return err
			}
		case value.Kind == SpanString:
			into[member] = publicValue{key: keyAt.ordinal, value: valueAt}
		case value.Kind != SpanNull:
			return p.fail("facts")
		}
	}
}

// publicSecretsArray reads a secrets array's elements after its open, through its close, each
// null or a secret object, and answers how many it holds.
func (p *Projection) publicSecretsArray(ctx context.Context, w *publicWalk) (int64, error) {
	var length int64
	var scratch [len(publicSecretNames)]publicValue
	for {
		element, _, err := w.next()
		if err != nil {
			return 0, err
		}
		switch element.Kind {
		case SpanArrayClose:
			return length, nil
		case SpanNull:
		case SpanObjectOpen:
			if err := p.publicObject(ctx, w, publicSecretNames[:], publicSecretProbe, scratch[:]); err != nil {
				return 0, err
			}
		case SpanString, SpanNumber, SpanBoolean, SpanArrayOpen:
			return 0, p.fail("facts")
		default:
			return 0, p.fail("structure")
		}
		length++
	}
}

// publicFactsStep writes the next step of the facts members the prepass found, in their order.
func (p *Projection) publicFactsStep(ctx context.Context) error {
	s := &p.state
	f := &s.public.facts
	if f.next == f.count {
		s.public.factsActive = false
		s.segment, s.ordinal, s.sequence, s.rootDone, s.prefix = SegmentDetail, 0, 0, false, true
		s.literal = s.public.frozen
		return nil
	}
	member := int(f.order[f.next])
	switch publicFactsRoles[member] {
	case publicSession:
		switch {
		case f.part == 0:
			s.literal = publicFactsOpen[member]
		case f.part > f.sessionCount:
			s.literal = "}"
			f.part, f.next = 0, f.next+1
			return nil
		default:
			i := f.sessionOrder[f.part-1]
			p.publicScalar(f.session[i].value, false)
			s.literal = separated(publicSessionOpen[i], f.part > 1)
		}
		f.part++
	case publicSecrets:
		return p.publicSecretsStep(ctx, member)
	default:
		p.publicScalar(f.members[member].value, publicFactsRoles[member] == publicText)
		s.literal = publicFactsOpen[member]
		f.next++
	}
	return nil
}

// publicSecretsStep writes the next step of the secrets: its open, each secret's members, each
// secret's close, and the array's close.
func (p *Projection) publicSecretsStep(ctx context.Context, member int) error {
	s := &p.state
	f := &s.public.facts
	switch {
	case f.part == 0:
		array := f.members[member].value
		s.literal = publicFactsOpen[member]
		f.element, f.cursor, f.cursorSequence, f.part = 0, array.ordinal+1, array.sequence+1, 1
	case f.part == 1 && f.element == f.secrets:
		s.literal = "]"
		f.part, f.next = 0, f.next+1
	case f.part <= len(f.secret):
		i := f.part - 1
		if i == 0 {
			if err := p.publicSecretElement(ctx, member); err != nil {
				return err
			}
		}
		open := publicSecretOpen[i][1]
		if value := f.secret[i]; value.key >= 0 {
			p.publicScalar(value.value, false)
			open = publicSecretOpen[i][0]
		}
		if i == 0 {
			open = separated(open, f.element > 0)
		}
		s.literal = open
		f.part++
	default:
		s.literal = "}"
		f.element++
		f.part = 1
	}
	return nil
}

// publicSecretElement finds where each member of the current secret decodes from: element
// f.element of each array of the chain before the winning one, in stored order, then the winning
// array's, whose cursor it moves past that element.
func (p *Projection) publicSecretElement(ctx context.Context, member int) error {
	f := &p.state.public.facts
	for i := range f.secret {
		f.secret[i] = publicValue{key: -1}
	}
	var w publicWalk
	if f.chainArrays > 1 {
		w.reset(ctx, p, SegmentFacts, f.chain, f.chainSequence)
		for {
			key, keyAt, err := w.next()
			if err != nil {
				return err
			}
			if keyAt.ordinal == f.members[member].key {
				break
			}
			if key.Kind != SpanKey {
				return p.fail("structure")
			}
			name, err := p.publicName(ctx, keyAt, publicFactsNames[:], publicFactsProbe)
			if err != nil {
				return err
			}
			value, _, err := w.next()
			if err != nil {
				return err
			}
			if name != member || value.Kind != SpanArrayOpen {
				if err := w.skip(value); err != nil {
					return err
				}
				continue
			}
			for index := int64(0); ; index++ {
				element, _, err := w.next()
				if err != nil {
					return err
				}
				if element.Kind == SpanArrayClose {
					break
				}
				if index == f.element {
					err = p.publicSecret(ctx, &w, element)
				} else {
					err = w.skip(element)
				}
				if err != nil {
					return err
				}
			}
		}
	}
	w.reset(ctx, p, SegmentFacts, f.cursor, f.cursorSequence)
	element, _, err := w.next()
	if err != nil {
		return err
	}
	if err := p.publicSecret(ctx, &w, element); err != nil {
		return err
	}
	f.cursor, f.cursorSequence = w.at, w.sequence
	return nil
}

// publicSecret decodes one secrets element into the current secret: null changes nothing, and an
// object its string members.
func (p *Projection) publicSecret(ctx context.Context, w *publicWalk, element ProjectionSpan) error {
	switch element.Kind {
	case SpanNull:
		return nil
	case SpanObjectOpen:
		return p.publicObject(ctx, w, publicSecretNames[:], publicSecretProbe, p.state.public.facts.secret[:])
	}
	return p.fail("facts")
}

// startCommand takes over a grant.used command, the array open opens at ordinal, when the whole
// array decodes as projectCommand's []string: every element, not only the first
// record.MaxCommandArguments, a string or null. It answers false, having written nothing, for any
// other array, which takes the text rule as projectCommand's fallback to projectLeaves does. Its
// prepass is a descriptor walk that buffers nothing.
func (p *Projection) startCommand(ctx context.Context, open ProjectionSpan, ordinal int64, comma bool) (bool, error) {
	var w publicWalk
	w.reset(ctx, p, open.Segment, ordinal+1, open.Sequence+1)
	var count int64
	for {
		span, _, err := w.next()
		if err != nil {
			return false, err
		}
		switch span.Kind {
		case SpanString, SpanNull:
			count++
			continue
		case SpanArrayClose:
			p.state.public.command = publicCommand{
				active: true, count: count, at: ordinal + 1, sequence: open.Sequence + 1,
				end: w.at, endSequence: w.sequence,
			}
			p.state.literal = separated(",[", comma)
			return true, nil
		}
		return false, nil
	}
}

// writeCommand writes the next step of a command: an argument's opening quote, as much of its
// projection as dst holds, or the array's close. Each argument is projected as Redactor.Command
// records it, from at most its first record.MaxCommandArgumentBytes+1 bytes, which is all
// record.ClipArgument reads; a null one is "". The projection is recomputed from the source in
// each Window call that writes it, so no caller byte outlives the call.
func (p *Projection) writeCommand(ctx context.Context, dst []byte, n int) (int, error) {
	before := n
	s := &p.state
	c := &s.public.command
	if !c.open {
		if c.index == min(c.count, record.MaxCommandArguments) {
			s.literal = "]"
			s.ordinal, s.sequence = c.end, c.endSequence
			*c = publicCommand{}
			return n, nil
		}
		s.literal = separated(`,"`, c.index > 0)
		c.open = true
		return n, nil
	}
	var w publicWalk
	w.reset(ctx, p, s.segment, c.at, c.sequence)
	span, descriptor, err := w.next()
	if err != nil {
		return 0, err
	}
	var text string
	switch span.Kind {
	case SpanString:
		var arg [record.MaxCommandArgumentBytes + 1]byte
		prefix := arg[:min(descriptor.length, int64(len(arg)))]
		if err := p.smallScalar(ctx, descriptor, prefix); err != nil {
			return 0, err
		}
		text = redactCommand([]string{string(prefix)}, nil, redactArgument)[0]
	case SpanNull:
	default:
		return 0, p.fail("structure")
	}
	for c.offset < len(text) && n < len(dst) {
		r, width := utf8.DecodeRuneInString(text[c.offset:])
		if r == utf8.RuneError && width == 1 {
			return 0, p.fail("utf8")
		}
		var escaped [6]byte
		atom := escapeProjectionRune(escaped[:0], r)
		wrote := copy(dst[n:], atom[c.emitOffset:])
		n += wrote
		c.emitOffset += wrote
		if c.emitOffset == len(atom) {
			c.emitOffset = 0
			c.offset += width
		}
	}
	if n > before {
		s.public.position = PublicPosition{Segment: s.segment, Ordinal: c.at, ScalarOffset: int64(c.offset)}
	}
	if c.offset == len(text) {
		s.literal = `"`
		c.open, c.index, c.offset = false, c.index+1, 0
		c.at, c.sequence = w.at, w.sequence
	}
	return n, nil
}
