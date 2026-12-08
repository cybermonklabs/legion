package audit

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"time"
)

// EvidenceFormError is evidence outside the schema of version 1 (judge_evidence.go): the record it
// was read from, the path of the member, built from the schema's own member names and an
// element's index, and what is wrong. It never holds a value or a key the input named, so it
// holds no caller text.
type EvidenceFormError struct {
	// Record names the record: an archive row's kind, "log entry N" or "listing.txt".
	Record string
	// Path is the member's path in the record, "" for the record itself.
	Path string
	// Code is what is wrong: "unknown member", "duplicate member", "member in another case",
	// "missing member", "type", "form", "redacted", or a rule between members.
	Code string
}

func (e *EvidenceFormError) Error() string {
	if e.Path == "" {
		return fmt.Sprintf("audit evidence: %s: %s", e.Record, e.Code)
	}
	return fmt.Sprintf("audit evidence: %s: %s: %s", e.Record, e.Path, e.Code)
}

// evidenceChecker is a record whose members are held to a rule together, beside each member's
// form: checkEvidence answers what is wrong, "" for nothing.
type evidenceChecker interface{ checkEvidence() string }

// openObject is an object that holds members the schema does not name, which a reader skips and
// keeps nothing of: a row's detail, a call of request.judged, a log entry and its payload. Every
// other object of the schema is closed, and a member it does not name is a failure.
type openObject interface{ evidenceOpen() }

type nodeKind uint8

const (
	nodeScalar nodeKind = iota
	nodeObject
	nodeArray
)

// evidenceNode is one value of a record's schema, read from a Go type's fields and their json and
// form tags (compileEvidence).
type evidenceNode struct {
	kind nodeKind
	typ  reflect.Type
	// form is a scalar's.
	form evidenceForm
	// pointer is a value held through a pointer: set only where present, and for a scalar the
	// one that takes JSON null, as nil.
	pointer bool
	// members, open and longestKey are an object's.
	members    []evidenceMember
	open       bool
	longestKey int
	// elem is an array's element, an object or a scalar.
	elem *evidenceNode
}

type evidenceMember struct {
	name     string
	field    int
	optional bool
	node     *evidenceNode
}

var (
	openObjectType       = reflect.TypeFor[openObject]()
	sourceGenerationType = reflect.TypeFor[SourceGeneration]()
	timeType             = reflect.TypeFor[time.Time]()
	cursorType           = reflect.TypeFor[Cursor]()
	appliedType          = reflect.TypeFor[Applied]()
)

// compileEvidence is the schema of struct type t: each exported field a member named by its json
// tag, optional where the tag says omitempty or omitzero; a field with a form tag a scalar of that
// form (evidenceForms), or for a list an array of such scalars; a struct, a pointer to one or a
// list of them an object or an array of objects. Any other field is a fault of the schema, and it
// panics, so a test that reads the schema finds it.
func compileEvidence(t reflect.Type) *evidenceNode {
	node := &evidenceNode{kind: nodeObject, typ: t, open: reflect.PointerTo(t).Implements(openObjectType)}
	for i := range t.NumField() {
		field := t.Field(i)
		if !field.IsExported() {
			continue
		}
		name, options, _ := strings.Cut(field.Tag.Get("json"), ",")
		if name == "" || name == "-" {
			panic(fmt.Sprintf("audit: evidence field %s.%s names no member", t.Name(), field.Name))
		}
		optional := strings.Contains(options, "omitempty") || strings.Contains(options, "omitzero")
		node.members = append(node.members, evidenceMember{name: name, field: i, optional: optional, node: compileField(t, field)})
		node.longestKey = max(node.longestKey, len(name))
	}
	if len(node.members) > 64 {
		panic(fmt.Sprintf("audit: evidence record %s has more members than a reader marks", t.Name()))
	}
	return node
}

func compileField(t reflect.Type, field reflect.StructField) *evidenceNode {
	if name, ok := field.Tag.Lookup("form"); ok {
		form, known := evidenceForms[name]
		if !known {
			panic(fmt.Sprintf("audit: evidence field %s.%s names the form %q, which is none", t.Name(), field.Name, name))
		}
		scalar := &evidenceNode{kind: nodeScalar, typ: field.Type, form: form, pointer: field.Type.Kind() == reflect.Pointer}
		if field.Type.Kind() == reflect.Slice {
			scalar.typ = field.Type.Elem()
			return &evidenceNode{kind: nodeArray, typ: field.Type, elem: scalar}
		}
		return scalar
	}
	switch typ := field.Type; {
	case typ.Kind() == reflect.Struct:
		return compileEvidence(typ)
	case typ.Kind() == reflect.Pointer && typ.Elem().Kind() == reflect.Struct:
		node := compileEvidence(typ.Elem())
		node.pointer = true
		return node
	case typ.Kind() == reflect.Slice && typ.Elem().Kind() == reflect.Struct:
		return &evidenceNode{kind: nodeArray, typ: typ, elem: compileEvidence(typ.Elem())}
	}
	panic(fmt.Sprintf("audit: evidence field %s.%s has no form", t.Name(), field.Name))
}

// keyBound and rawBound are the most bytes a reader keeps of a key of node and of a scalar of it,
// as JSON writes them: quotes, and at most six bytes for each byte of decoded text (\u0000). A
// scalar of an unbounded form is unboundedScalar: the reader keeps all of it.
func (n *evidenceNode) keyBound() int { return 2 + 6*n.longestKey }
func (n *evidenceNode) rawBound() int {
	if n.form.unbounded {
		return unboundedScalar
	}
	return 2 + 6*n.form.max
}

// unboundedScalar is rawBound of a scalar of an unbounded form.
const unboundedScalar = -1

// setter sets one field of a record from a scalar's form, false where the field is of no type
// the form sets.
type setter struct{ v reflect.Value }

func (s setter) setString(text string) bool {
	if s.v.Kind() != reflect.String {
		return false
	}
	s.v.SetString(text)
	return true
}

func (s setter) setInt(v int64) bool {
	switch s.v.Kind() {
	case reflect.Int, reflect.Int64:
		if s.v.OverflowInt(v) {
			return false
		}
		s.v.SetInt(v)
		return true
	}
	return false
}

func (s setter) setBool(b bool) bool {
	if s.v.Kind() != reflect.Bool {
		return false
	}
	s.v.SetBool(b)
	return true
}

func (s setter) setUUID(generation SourceGeneration, text string) bool {
	if s.v.Type() == sourceGenerationType {
		s.v.Set(reflect.ValueOf(generation))
		return true
	}
	return s.setString(text)
}

func (s setter) setTime(at time.Time) bool { return s.set(timeType, reflect.ValueOf(at)) }
func (s setter) setCursor(c Cursor) bool   { return s.set(cursorType, reflect.ValueOf(c)) }
func (s setter) setApplied(a Applied) bool { return s.set(appliedType, reflect.ValueOf(a)) }
func (s setter) set(typ reflect.Type, v reflect.Value) bool {
	if s.v.Type() != typ {
		return false
	}
	s.v.Set(v)
	return true
}

// Frame states of an object: the member whose value comes next, none, or a member skipped.
const (
	pendingNone = -1
	pendingSkip = -2
)

type evidenceFrame struct {
	node *evidenceNode
	// value is the object's struct, or the array's slice, each settable.
	value reflect.Value
	// label is the member or the element that holds the value, for an error's path.
	label   string
	seen    uint64
	pending int
	count   int
}

// evidenceDecoder reads one object of a schema from the events of a JSON reader (jsonstream.go's
// scanner): each key, each value's first byte, each kept scalar, and each end of an object or an
// array. It keeps each member of the schema in its form and nothing else: a member an open object
// does not name, at any depth, is skipped by counting its containers alone. After its first
// failure it keeps nothing more and only counts containers, so the reader goes on to the input's
// end and its grammar decides alone whether the input is JSON.
type evidenceDecoder struct {
	record string
	frames []evidenceFrame
	// open is the containers open since begin, the object begun included: 0 before begin and
	// after its end.
	open int
	// skip is the containers open inside a value the schema keeps nothing of.
	skip         int
	scalarNode   *evidenceNode
	scalarTarget reflect.Value
	scalarLabel  string
	failed       *EvidenceFormError
	ended        bool
}

// begin starts reading the object a reader has just opened into dst, a settable struct of root's
// type, under label.
func (d *evidenceDecoder) begin(record string, root *evidenceNode, dst reflect.Value, label string) {
	d.record = record
	d.frames = append(d.frames[:0], evidenceFrame{node: root, value: dst, label: label, pending: pendingNone})
	d.open = 1
}

// done reports whether the object begun has ended with no failure.
func (d *evidenceDecoder) done() bool { return d.ended && d.failed == nil }

func (d *evidenceDecoder) active() bool { return d.open > 0 && d.failed == nil && d.skip == 0 }

// keyBound is how much of the next key the reader keeps: 0 for a key the schema reads nothing of.
func (d *evidenceDecoder) keyBound() int {
	if !d.active() {
		return 0
	}
	return d.frames[len(d.frames)-1].node.keyBound()
}

// key is the key the reader read, whole false for one longer than keyBound, which names no member.
func (d *evidenceDecoder) key(name string, whole bool) {
	if !d.active() {
		return
	}
	f := &d.frames[len(d.frames)-1]
	if whole {
		for i, m := range f.node.members {
			if m.name != name {
				continue
			}
			if f.seen&(1<<i) != 0 {
				d.fail(m.name, "duplicate member")
				return
			}
			f.seen |= 1 << i
			f.pending = i
			return
		}
		for _, m := range f.node.members {
			if strings.EqualFold(m.name, name) {
				d.fail(m.name, "member in another case")
				return
			}
		}
	}
	if f.node.open {
		f.pending = pendingSkip
		return
	}
	d.fail("", "unknown member")
}

// value is the next value's first byte: it opens an object or an array, or starts a scalar, which
// the reader keeps up to the bound value answers, unboundedScalar for one it keeps whole, and 0
// for one the schema keeps nothing of.
func (d *evidenceDecoder) value(b byte) int {
	if d.open == 0 {
		return 0
	}
	container := b == '{' || b == '['
	if !d.active() {
		if container {
			d.open++
			if d.failed == nil {
				d.skip++
			}
		}
		return 0
	}
	f := &d.frames[len(d.frames)-1]
	var node *evidenceNode
	var target reflect.Value
	var label string
	if f.node.kind == nodeArray {
		node, label = f.node.elem, "["+strconv.Itoa(f.count)+"]"
		f.count++
		f.value.Set(reflect.Append(f.value, reflect.Zero(f.value.Type().Elem())))
		target = f.value.Index(f.value.Len() - 1)
	} else {
		pending := f.pending
		f.pending = pendingNone
		if pending < 0 {
			if container {
				d.open++
				d.skip++
			}
			return 0
		}
		m := &f.node.members[pending]
		node, label, target = m.node, m.name, f.value.Field(m.field)
	}
	if container {
		d.open++
	}
	switch {
	case node.kind == nodeScalar && !container:
		d.scalarNode, d.scalarTarget, d.scalarLabel = node, target, label
		return node.rawBound()
	case node.kind == nodeObject && b == '{':
		if node.pointer {
			held := reflect.New(node.typ)
			target.Set(held)
			target = held.Elem()
		}
		d.frames = append(d.frames, evidenceFrame{node: node, value: target, label: label, pending: pendingNone})
	case node.kind == nodeArray && b == '[':
		target.Set(reflect.MakeSlice(node.typ, 0, 0))
		d.frames = append(d.frames, evidenceFrame{node: node, value: target, label: label, pending: pendingNone})
	default:
		d.fail(label, "type")
	}
	return 0
}

// scalar is the kept scalar value started, as JSON wrote it; whole is false where it was longer
// than value's bound, and so outside its form.
func (d *evidenceDecoder) scalar(raw []byte, whole bool) {
	node, target, label := d.scalarNode, d.scalarTarget, d.scalarLabel
	d.scalarNode, d.scalarTarget = nil, reflect.Value{}
	if node == nil || d.failed != nil {
		return
	}
	var tok scalarToken
	switch {
	case !whole && raw[0] == '"' && node.form.wordsOnly:
		tok = scalarToken{kind: '"'}
	case !whole:
		d.fail(label, "form")
		return
	case raw[0] == '"':
		tok.kind = '"'
		if json.Unmarshal(raw, &tok.text) != nil {
			d.fail(label, "form")
			return
		}
	case raw[0] == 't' || raw[0] == 'f' || raw[0] == 'n':
		tok.kind = raw[0]
	default:
		tok = scalarToken{kind: '0', text: string(raw)}
	}
	if tok.kind == 'n' && node.pointer {
		return
	}
	if node.pointer {
		held := reflect.New(node.typ.Elem())
		target.Set(held)
		target = held.Elem()
	}
	// A string the shared redactor would change is a credential's shape or the redactor's own
	// mark, which no form holds: a form that keeps only words of its own keeps no such string.
	if tok.kind == '"' && !node.form.wordsOnly && knownShapes(tok.text) != tok.text {
		d.fail(label, "redacted")
		return
	}
	if !node.form.read(setter{target}, tok) {
		d.fail(label, "form")
	}
}

// end is the end of the innermost open object or array.
func (d *evidenceDecoder) end() {
	if d.open == 0 {
		return
	}
	d.open--
	if d.open == 0 {
		d.ended = true
	}
	if d.failed != nil {
		return
	}
	if d.skip > 0 {
		d.skip--
		return
	}
	f := &d.frames[len(d.frames)-1]
	if f.node.kind == nodeObject {
		for i, m := range f.node.members {
			if !m.optional && f.seen&(1<<i) == 0 {
				d.fail(m.name, "missing member")
				return
			}
		}
	}
	if check, ok := f.value.Addr().Interface().(evidenceChecker); ok {
		if code := check.checkEvidence(); code != "" {
			d.fail("", code)
			return
		}
	}
	d.frames = d.frames[:len(d.frames)-1]
}

// fail keeps the first failure, at member of the innermost open value ("" for the value itself).
func (d *evidenceDecoder) fail(member, code string) {
	if d.failed != nil {
		return
	}
	var path strings.Builder
	write := func(label string) {
		if label == "" {
			return
		}
		if path.Len() > 0 && !strings.HasPrefix(label, "[") {
			path.WriteByte('.')
		}
		path.WriteString(label)
	}
	for _, f := range d.frames {
		write(f.label)
	}
	write(member)
	d.failed = &EvidenceFormError{Record: d.record, Path: path.String(), Code: code}
	d.frames = d.frames[:0]
}

// decodeEvidenceObject reads data, one JSON object, into dst, a pointer to a struct of root's type,
// with the scanner of jsonstream.go (insignificant whitespace allowed), and answers the first
// failure of its schema, or of its grammar as code "json".
func decodeEvidenceObject(data []byte, root *evidenceNode, dst any, record, label string) *EvidenceFormError {
	capture := &evidenceCapture{}
	capture.decoder.begin(record, root, reflect.ValueOf(dst).Elem(), label)
	if scanProjectionJSON(bytes.NewReader(data), nil, capture) != nil {
		return &EvidenceFormError{Record: record, Path: label, Code: "json"}
	}
	if capture.decoder.failed != nil {
		return capture.decoder.failed
	}
	if !capture.decoder.done() {
		return &EvidenceFormError{Record: record, Path: label, Code: "json"}
	}
	return nil
}
