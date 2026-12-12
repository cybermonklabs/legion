package window

import (
	"bytes"
	"encoding"
	"encoding/binary"
	"encoding/json"
	"encoding/json/jsontext"
	jsonv2 "encoding/json/v2"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// This file holds the fast reading of a window file's JSON text, the text Write writes, straight
// into the window's own types: a run of one seed of a four-day window spent about as long
// decoding the window with json/v2 as running it. It reads the text the way Read's json/v2
// decoding does, under the options decodeJSONv2 names, and gives up wherever the text holds
// anything that decoding could read otherwise or refuse: a member no field names, a name that
// matches only by case, a name given twice, a number with a fraction or an exponent where a whole
// number stands, a time in any form but UTC, invalid UTF-8, or a fault of the JSON itself.
// decodeJSON then decodes the same text with json/v2, so a window either reads the same both ways
// or reads by json/v2 alone.

// A decodeKind is how the fast reading reads one Go type.
type decodeKind uint8

const (
	decodeString decodeKind = iota
	decodeBool
	decodeInt
	decodeUint
	decodeFloat
	decodeTime
	// decodeText is a type whose pointer reads itself from a JSON string
	// (encoding.TextUnmarshaler), as Duration does.
	decodeText
	decodePointer
	decodeSlice
	decodeMap
	decodeStruct
	// decodeDeltaSets is the window's path sets as the file holds them: each set's
	// differences, which the reading sums (deltaSet).
	decodeDeltaSets
)

// A decodePlan is how the fast reading reads one Go type: its kind, the plan of what a
// pointer points at or of each element of a slice or value of a map, the members of a
// struct by the names the JSON text gives them, and its place among the plans of a window,
// which names the scratch a slice of its type reads its elements into (decoder.elements).
type decodePlan struct {
	kind   decodeKind
	typ    reflect.Type
	elem   *decodePlan
	fields []decodeField
	id     int
}

// A decodeField is one member of a struct: its name in the JSON text, the name quoted and
// followed by its colon as the writer spells them, the place of its field, and the plan of the
// field's type.
type decodeField struct {
	name  string
	key   string
	index int
	plan  *decodePlan
}

var (
	timeType           = reflect.TypeFor[time.Time]()
	stringType         = reflect.TypeFor[string]()
	textReaderType     = reflect.TypeFor[encoding.TextUnmarshaler]()
	jsonReaderType     = reflect.TypeFor[json.Unmarshaler]()
	jsonFromReaderType = reflect.TypeFor[jsonv2.UnmarshalerFrom]()
)

// windowPlans is the plan of a Window and how many plans it holds, the plans of the types it
// holds among them.
type windowPlans struct {
	root  *decodePlan
	count int
}

// windowPlan is the plan of a Window, made once: ok is false where some type of the window is
// one the fast reading does not read, and every file is then read by json/v2 alone.
var windowPlan = sync.OnceValues(func() (windowPlans, bool) {
	plans := map[reflect.Type]*decodePlan{}
	plan, ok := planOf(reflect.TypeFor[Window](), plans)
	if !ok {
		return windowPlans{}, false
	}
	// The file holds the path sets as differences (fileWindow), under the window's own name.
	for i := range plan.fields {
		if plan.fields[i].name == "pathSets" {
			plan.fields[i].plan = &decodePlan{kind: decodeDeltaSets, id: len(plans)}
		}
	}
	return windowPlans{root: plan, count: len(plans) + 1}, true
})

// planOf is the plan of t, made from the plans already made of the types t holds, and false
// for a type json/v2 reads in a way the fast reading does not: one that reads itself from
// JSON, an interface, an array, a struct with an embedded field or a member named only by its
// Go name, or a map whose keys are not plain strings.
func planOf(t reflect.Type, plans map[reflect.Type]*decodePlan) (*decodePlan, bool) {
	if plan, made := plans[t]; made {
		return plan, true
	}
	plan := &decodePlan{typ: t, id: len(plans)}
	plans[t] = plan
	pointer := reflect.PointerTo(t)
	switch {
	case t == timeType:
		plan.kind = decodeTime
		return plan, true
	case pointer.Implements(jsonFromReaderType) || pointer.Implements(jsonReaderType):
		return nil, false
	case pointer.Implements(textReaderType):
		plan.kind = decodeText
		return plan, true
	}
	var ok bool
	switch t.Kind() {
	case reflect.String:
		plan.kind = decodeString
	case reflect.Bool:
		plan.kind = decodeBool
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		plan.kind = decodeInt
	case reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		plan.kind = decodeUint
	case reflect.Float32, reflect.Float64:
		plan.kind = decodeFloat
	case reflect.Pointer:
		plan.kind = decodePointer
		plan.elem, ok = planOf(t.Elem(), plans)
		return plan, ok
	case reflect.Slice:
		plan.kind = decodeSlice
		plan.elem, ok = planOf(t.Elem(), plans)
		return plan, ok
	case reflect.Map:
		if t.Key() != stringType {
			return nil, false
		}
		plan.kind = decodeMap
		plan.elem, ok = planOf(t.Elem(), plans)
		return plan, ok
	case reflect.Struct:
		plan.kind = decodeStruct
		return plan, plan.readFields(plans)
	default:
		return nil, false
	}
	return plan, true
}

// readFields makes the plan of each member of the struct plan is of, and says whether the fast
// reading reads every one of them: each exported field is named by its json tag, with no
// option but omitempty and omitzero, and no two share a name. A struct of more members than
// the reading counts in one word is read by json/v2.
func (plan *decodePlan) readFields(plans map[reflect.Type]*decodePlan) bool {
	t := plan.typ
	for i := range t.NumField() {
		field := t.Field(i)
		if field.Anonymous {
			return false
		}
		if !field.IsExported() {
			continue
		}
		tag := field.Tag.Get("json")
		if tag == "-" {
			continue
		}
		name, options, _ := strings.Cut(tag, ",")
		for option := range strings.SplitSeq(options, ",") {
			if option != "" && option != "omitempty" && option != "omitzero" {
				return false
			}
		}
		if name == "" || plan.field([]byte(name), 0) >= 0 {
			return false
		}
		fieldPlan, ok := planOf(field.Type, plans)
		if !ok {
			return false
		}
		plan.fields = append(plan.fields, decodeField{name: name, key: `"` + name + `":`, index: i, plan: fieldPlan})
	}
	return len(plan.fields) <= 64
}

// field is the place among the struct's members of the one named name, -1 where none is. The
// writer writes the members in their order, so the search starts after the member read last.
func (plan *decodePlan) field(name []byte, next int) int {
	for i := range plan.fields {
		at := next + i
		if at >= len(plan.fields) {
			at -= len(plan.fields)
		}
		if plan.fields[at].name == string(name) {
			return at
		}
	}
	return -1
}

// decoder is one fast reading of a window file's JSON text: the text, the place it has read
// to, the short strings it read last (shared), which a later reading of the same string shares,
// and the scratch an escaped string is unquoted into. elements is, by the plan of each slice
// type, the slice its elements are read into before they are copied into one of their own
// length, and inUse says that slice holds the elements of an array still being read.
type decoder struct {
	data     []byte
	at       int
	shared   *[sharedSlots]string
	scratch  []byte
	elements []reflect.Value
	inUse    []bool
}

// internBound is the length up to which the reading shares a string it has read before: the
// words a window repeats (roles, phases, kinds, states, keys, commits) are short, and a long
// string is mostly one of its own. sharedSlots is how many such strings it holds at once, each
// in the slot a hash of its bytes names, the last read of that slot.
const (
	internBound = 48
	sharedBits  = 12
	sharedSlots = 1 << sharedBits
)

// decodeWindow reads data, the JSON text of a window file, into a window as Read's json/v2
// decoding of the file would, with the path sets summed from their differences, and answers
// false where the text holds anything the fast reading leaves to json/v2.
func decodeWindow(data []byte) (Window, bool) {
	plans, ok := windowPlan()
	if !ok {
		return Window{}, false
	}
	d := &decoder{data: data, shared: new([sharedSlots]string),
		elements: make([]reflect.Value, plans.count), inUse: make([]bool, plans.count)}
	var w Window
	if d.peek() != '{' || !d.object(plans.root, reflect.ValueOf(&w).Elem()) {
		return Window{}, false
	}
	d.space()
	if d.at != len(d.data) {
		return Window{}, false
	}
	return w, true
}

// space moves past the white space JSON allows between tokens.
func (d *decoder) space() {
	for d.at < len(d.data) {
		switch d.data[d.at] {
		case ' ', '\t', '\n', '\r':
			d.at++
		default:
			return
		}
	}
}

// peek is the next byte after white space, 0 at the end of the text. Every byte of white space
// stands at or below the space, so a byte above it is the next one as it stands.
func (d *decoder) peek() byte {
	if d.at < len(d.data) {
		if c := d.data[d.at]; c > ' ' {
			return c
		}
	}
	d.space()
	if d.at < len(d.data) {
		return d.data[d.at]
	}
	return 0
}

// literal moves past word, which the text must spell next.
func (d *decoder) literal(word string) bool {
	if len(d.data)-d.at < len(word) || string(d.data[d.at:d.at+len(word)]) != word {
		return false
	}
	d.at += len(word)
	return true
}

// next moves past the comma that separates two members or elements, or the bracket that
// closes them, and says whether another follows.
func (d *decoder) next(closing byte) (more, ok bool) {
	switch d.peek() {
	case ',':
		d.at++
		return true, true
	case closing:
		d.at++
		return false, true
	}
	return false, false
}

const (
	lowBits  = 0x0101010101010101
	highBits = 0x8080808080808080
)

// plainWord says whether each of the eight bytes of x stands in a JSON string as it is
// (plainByte): none is a quote, a backslash or a control character, and none has its high bit
// set. A word with one such byte is read a byte at a time.
func plainWord(x uint64) bool {
	quote := x ^ ('"' * lowBits)
	escape := x ^ ('\\' * lowBits)
	return ((quote-lowBits)&^quote|(escape-lowBits)&^escape|(x-' '*lowBits)&^x|x)&highBits == 0
}

// plainByte holds the bytes a JSON string holds as they stand: none that ends it, escapes, is
// a control character or begins a character of more than one byte.
var plainByte = func() (plain [256]bool) {
	for c := 0x20; c < 0x80; c++ {
		plain[c] = c != '"' && c != '\\'
	}
	return plain
}()

// text reads a JSON string and answers what it holds: the text's own bytes where it holds no
// escape, and otherwise its unquoted bytes in the decoder's scratch, which the next string
// read reuses.
func (d *decoder) text() ([]byte, bool) {
	if d.peek() != '"' {
		return nil, false
	}
	start := d.at + 1
	at := start
	ascii := true
	for {
		for at+8 <= len(d.data) && plainWord(binary.LittleEndian.Uint64(d.data[at:])) {
			at += 8
		}
		for at < len(d.data) && plainByte[d.data[at]] {
			at++
		}
		if at >= len(d.data) {
			return nil, false
		}
		switch c := d.data[at]; {
		case c == '"':
			d.at = at + 1
			s := d.data[start:at]
			if !ascii && !utf8.Valid(s) {
				return nil, false
			}
			return s, true
		case c == '\\':
			return d.escaped(start)
		case c < 0x20:
			return nil, false
		default:
			ascii = false
			at++
		}
	}
}

// escaped reads a JSON string that begins at start, the byte after its opening quote, and
// holds an escape, unquoted as json/v2 unquotes it.
func (d *decoder) escaped(start int) ([]byte, bool) {
	at := start
	for at < len(d.data) && d.data[at] != '"' {
		if d.data[at] == '\\' {
			at++
		}
		at++
	}
	if at >= len(d.data) {
		return nil, false
	}
	unquoted, err := jsontext.AppendUnquote(d.scratch[:0], d.data[start-1:at+1])
	if err != nil {
		return nil, false
	}
	d.scratch = unquoted
	d.at = at + 1
	return unquoted, true
}

// str is s as a string: the one read last in the slot of s where it is the same string, so
// that the words a window repeats are held once, and a string of its own otherwise.
func (d *decoder) str(s []byte) string {
	if len(s) == 0 || len(s) > internBound {
		return string(s)
	}
	var hash uint64
	if len(s) >= 8 {
		hash = binary.LittleEndian.Uint64(s) ^ binary.LittleEndian.Uint64(s[len(s)-8:])*0x9e3779b97f4a7c15
	} else {
		for _, c := range s {
			hash = hash<<8 | uint64(c)
		}
	}
	slot := ((hash ^ uint64(len(s))) * 0x9e3779b97f4a7c15) >> (64 - sharedBits)
	if held := d.shared[slot]; held == string(s) {
		return held
	}
	held := string(s)
	d.shared[slot] = held
	return held
}

// number reads a JSON number and answers its text.
func (d *decoder) number() ([]byte, bool) {
	start := d.at
	at := start
	if at < len(d.data) && d.data[at] == '-' {
		at++
	}
	digits := at
	for at < len(d.data) && d.data[at] >= '0' && d.data[at] <= '9' {
		at++
	}
	if at == digits || (at-digits > 1 && d.data[digits] == '0') {
		return nil, false
	}
	if at < len(d.data) && d.data[at] == '.' {
		at++
		fraction := at
		for at < len(d.data) && d.data[at] >= '0' && d.data[at] <= '9' {
			at++
		}
		if at == fraction {
			return nil, false
		}
	}
	if at < len(d.data) && (d.data[at] == 'e' || d.data[at] == 'E') {
		at++
		if at < len(d.data) && (d.data[at] == '+' || d.data[at] == '-') {
			at++
		}
		exponent := at
		for at < len(d.data) && d.data[at] >= '0' && d.data[at] <= '9' {
			at++
		}
		if at == exponent {
			return nil, false
		}
	}
	d.at = at
	return d.data[start:at], true
}

// whole reads a JSON number that is a whole number of at most 18 digits, which every int64
// holds, with its sign.
func (d *decoder) whole() (n int64, negative, ok bool) {
	at := d.at
	if at < len(d.data) && d.data[at] == '-' {
		negative = true
		at++
	}
	start := at
	for at < len(d.data) {
		c := d.data[at]
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int64(c-'0')
		at++
	}
	if digits := at - start; digits == 0 || digits > 18 || (digits > 1 && d.data[start] == '0') {
		return 0, false, false
	}
	if at < len(d.data) && (d.data[at] == '.' || d.data[at] == 'e' || d.data[at] == 'E') {
		return 0, false, false
	}
	d.at = at
	if negative {
		n = -n
	}
	return n, negative, true
}

// value reads the next JSON value into v, of the type plan is of. v holds its zero value, which
// a JSON null leaves it at, as json/v2 leaves or sets a fresh value at null.
func (d *decoder) value(plan *decodePlan, v reflect.Value) bool {
	c := d.peek()
	if c == 'n' {
		return plan.kind != decodeText && d.literal("null")
	}
	switch plan.kind {
	case decodeString:
		s, ok := d.text()
		if !ok {
			return false
		}
		v.SetString(d.str(s))
	case decodeBool:
		switch {
		case d.literal("true"):
			v.SetBool(true)
		case d.literal("false"):
		default:
			return false
		}
	case decodeInt:
		n, _, ok := d.whole()
		if !ok || v.OverflowInt(n) {
			return false
		}
		v.SetInt(n)
	case decodeUint:
		n, negative, ok := d.whole()
		if !ok || negative || v.OverflowUint(uint64(n)) {
			return false
		}
		v.SetUint(uint64(n))
	case decodeFloat:
		text, ok := d.number()
		if !ok {
			return false
		}
		f, err := strconv.ParseFloat(string(text), plan.typ.Bits())
		if err != nil || v.OverflowFloat(f) {
			return false
		}
		v.SetFloat(f)
	case decodeTime:
		s, ok := d.text()
		if !ok {
			return false
		}
		moment, ok := utcMoment(s)
		if !ok {
			return false
		}
		if held, ok := reflect.TypeAssert[*time.Time](v.Addr()); ok {
			*held = moment
		}
	case decodeText:
		s, ok := d.text()
		if !ok {
			return false
		}
		reader, ok := reflect.TypeAssert[encoding.TextUnmarshaler](v.Addr())
		if !ok || reader.UnmarshalText(s) != nil {
			return false
		}
	case decodePointer:
		held := reflect.New(plan.typ.Elem())
		if !d.value(plan.elem, held.Elem()) {
			return false
		}
		v.Set(held)
	case decodeSlice:
		return c == '[' && d.slice(plan, v)
	case decodeMap:
		return c == '{' && d.mapOf(plan, v)
	case decodeStruct:
		return c == '{' && d.object(plan, v)
	case decodeDeltaSets:
		return c == '[' && d.deltaSets(v)
	default:
		return false
	}
	return true
}

// object reads a JSON object into the struct v, of the type plan is of.
func (d *decoder) object(plan *decodePlan, v reflect.Value) bool {
	d.at++
	if d.peek() == '}' {
		d.at++
		return true
	}
	var seen uint64
	next := 0
	for {
		at := d.member(plan, next)
		if at < 0 || seen&(1<<at) != 0 {
			return false
		}
		seen |= 1 << at
		next = at + 1
		field := &plan.fields[at]
		if !d.value(field.plan, v.Field(field.index)) {
			return false
		}
		more, ok := d.next('}')
		if !ok {
			return false
		}
		if !more {
			return true
		}
	}
}

// member reads the name of a member of a struct of plan's type and the colon after it, and
// answers the place of the field it names, -1 where it names none. A name spelled as the
// writer spells it is matched with no reading of its own, the member after the one read last
// first (next).
func (d *decoder) member(plan *decodePlan, next int) int {
	if rest := d.data[d.at:]; len(rest) > 0 && rest[0] == '"' {
		for i := range plan.fields {
			at := next + i
			if at >= len(plan.fields) {
				at -= len(plan.fields)
			}
			if key := plan.fields[at].key; len(rest) >= len(key) && string(rest[:len(key)]) == key {
				d.at += len(key)
				return at
			}
		}
	}
	name, ok := d.text()
	if !ok {
		return -1
	}
	at := plan.field(name, next)
	if at < 0 || d.peek() != ':' {
		return -1
	}
	d.at++
	return at
}

// slice reads a JSON array into the slice v, of the type plan is of: an empty array is an empty
// slice, not a nil one. The elements are read into the decoder's scratch slice of that type
// and copied into a slice of their own length, so a slice is made once. An array of a type
// whose scratch holds an array still being read, which no window's types nest, is left to
// json/v2.
func (d *decoder) slice(plan *decodePlan, v reflect.Value) bool {
	d.at++
	if d.peek() == ']' {
		d.at++
		v.Set(reflect.MakeSlice(plan.typ, 0, 0))
		return true
	}
	if d.inUse[plan.id] {
		return false
	}
	d.inUse[plan.id] = true
	elements := d.elements[plan.id]
	if !elements.IsValid() {
		elements = reflect.MakeSlice(plan.typ, 64, 64)
		d.elements[plan.id] = elements
	}
	n := 0
	for {
		if n == elements.Len() {
			grown := reflect.MakeSlice(plan.typ, 2*n, 2*n)
			reflect.Copy(grown, elements)
			elements = grown
			d.elements[plan.id] = grown
		}
		element := elements.Index(n)
		element.SetZero()
		if !d.value(plan.elem, element) {
			return false
		}
		n++
		more, ok := d.next(']')
		if !ok {
			return false
		}
		if !more {
			break
		}
	}
	read := reflect.MakeSlice(plan.typ, n, n)
	reflect.Copy(read, elements.Slice(0, n))
	v.Set(read)
	d.inUse[plan.id] = false
	return true
}

// mapOf reads a JSON object into the map v, of the type plan is of. A name given twice is left
// to json/v2.
func (d *decoder) mapOf(plan *decodePlan, v reflect.Value) bool {
	d.at++
	held := reflect.MakeMap(plan.typ)
	v.Set(held)
	if d.peek() == '}' {
		d.at++
		return true
	}
	for {
		name, ok := d.text()
		if !ok {
			return false
		}
		key := reflect.ValueOf(d.str(name))
		if held.MapIndex(key).IsValid() || d.peek() != ':' {
			return false
		}
		d.at++
		value := reflect.New(plan.elem.typ).Elem()
		if !d.value(plan.elem, value) {
			return false
		}
		held.SetMapIndex(key, value)
		more, ok := d.next('}')
		if !ok {
			return false
		}
		if !more {
			return true
		}
	}
}

// deltaSets reads the path sets of a window file into v, a window's [][]int, as fileWindow's
// reading and plainSets give them: each set's differences summed into its indices, a null set
// nil and an empty one empty, and no sets at all nil.
func (d *decoder) deltaSets(v reflect.Value) bool {
	d.at++
	var sets [][]int
	if d.peek() == ']' {
		d.at++
		return true
	}
	for {
		var set []int
		switch d.peek() {
		case 'n':
			if !d.literal("null") {
				return false
			}
		case '[':
			d.at++
			if d.peek() == ']' {
				d.at++
				set = []int{}
				break
			}
			// A set holds numbers alone, so its first closing bracket ends it, and it holds one
			// number more than commas. A set spelled as the writer spells it is read in one
			// walk of its text (plainSet).
			count, end := 1, bytes.IndexByte(d.data[d.at:], ']')
			if end > 0 {
				body := d.data[d.at : d.at+end]
				count += bytes.Count(body, []byte{','})
				if plain, ok := plainSet(body, make([]int, 0, count)); ok {
					set = plain
					d.at += end + 1
					break
				}
			}
			set = make([]int, 0, count)
			for {
				d.peek()
				n, _, ok := d.whole()
				if !ok || int64(int(n)) != n {
					return false
				}
				index := int(n)
				if len(set) > 0 {
					index += set[len(set)-1]
				}
				set = append(set, index)
				more, ok := d.next(']')
				if !ok {
					return false
				}
				if !more {
					break
				}
			}
		default:
			return false
		}
		sets = append(sets, set)
		more, ok := d.next(']')
		if !ok {
			return false
		}
		if !more {
			v.Set(reflect.ValueOf(sets))
			return true
		}
	}
}

// plainSet appends to set the indices of a path set spelled as the writer spells it, body being
// the text between its brackets: whole numbers of at most 18 digits (9 where an int holds 32
// bits) with no leading zero, between commas and with no space, each the difference from the
// index before it. It answers false for any other spelling, which the reading of each number
// on its own reads (deltaSets).
func plainSet(body []byte, set []int) ([]int, bool) {
	most := 18
	if strconv.IntSize == 32 {
		most = 9
	}
	index := 0
	for at := 0; ; at++ {
		negative := at < len(body) && body[at] == '-'
		if negative {
			at++
		}
		start, n := at, 0
		for ; at < len(body); at++ {
			digit := body[at] - '0'
			if digit > 9 {
				break
			}
			n = n*10 + int(digit)
		}
		if digits := at - start; digits == 0 || digits > most || (digits > 1 && body[start] == '0') {
			return set, false
		}
		if negative {
			n = -n
		}
		index += n
		set = append(set, index)
		if at == len(body) {
			return set, true
		}
		if body[at] != ',' {
			return set, false
		}
	}
}

// utcMoment reads s as time.Time reads the RFC 3339 text of a moment in UTC
// (2006-01-02T15:04:05Z, with a fraction of a second of at most nine digits), and answers
// false for text in any other form.
func utcMoment(s []byte) (time.Time, bool) {
	if len(s) < len("2006-01-02T15:04:05Z") || s[len(s)-1] != 'Z' ||
		s[4] != '-' || s[7] != '-' || s[10] != 'T' || s[13] != ':' || s[16] != ':' {
		return time.Time{}, false
	}
	digits := func(from, to int) (int, bool) {
		n := 0
		for _, c := range s[from:to] {
			if c < '0' || c > '9' {
				return 0, false
			}
			n = n*10 + int(c-'0')
		}
		return n, true
	}
	year, okYear := digits(0, 4)
	month, okMonth := digits(5, 7)
	day, okDay := digits(8, 10)
	hour, okHour := digits(11, 13)
	minute, okMinute := digits(14, 16)
	second, okSecond := digits(17, 19)
	if !okYear || !okMonth || !okDay || !okHour || !okMinute || !okSecond ||
		month < 1 || month > 12 || day < 1 || day > daysIn(month, year) || hour > 23 || minute > 59 || second > 59 {
		return time.Time{}, false
	}
	nanos := 0
	if rest := s[19 : len(s)-1]; len(rest) > 0 {
		if len(rest) < 2 || len(rest) > 10 || rest[0] != '.' {
			return time.Time{}, false
		}
		fraction, ok := digits(20, len(s)-1)
		if !ok {
			return time.Time{}, false
		}
		for range 10 - len(rest) {
			fraction *= 10
		}
		nanos = fraction
	}
	return time.Date(year, time.Month(month), day, hour, minute, second, nanos, time.UTC), true
}

// daysIn is the number of days of the month in the year.
func daysIn(month, year int) int {
	switch month {
	case 2:
		if year%4 == 0 && (year%100 != 0 || year%400 == 0) {
			return 29
		}
		return 28
	case 4, 6, 9, 11:
		return 30
	}
	return 31
}
