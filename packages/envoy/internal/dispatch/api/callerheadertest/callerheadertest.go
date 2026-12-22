// Package callerheadertest holds a built or mounted Dispatch's Dispatch-Caller header
// (dispatch://INFRA-7293, R2) to the standard rather than to whatever the server's own serializer
// writes: Difference reads the header's values as an RFC 9651 Dictionary, with a parser written
// here, and says how they fail to name the caller GET /api/v2/me answers for the same credential.
// Two packages read the header so: internal/dispatch/routes, whose test serves every mounted route,
// and cmd/dispatch, whose test boots the built server. It is an ordinary package rather than a
// _test.go file because Go cannot share test-only code across packages
// (internal/dispatch/accesslog/accesslogtest says the same).
//
// cmd/dispatch's lists_built_test.go also runs in the base tree of INFRA-7293, where this package
// is copied with that test and listseed's package, so it imports the standard library alone and
// nothing the base lacks.
package callerheadertest

import (
	"encoding/base64"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// Header is the header an answer names its caller in, Dispatch-Caller.
const Header = "Dispatch-Caller"

// sfKind is the type of one bare item of a Structured Field (RFC 9651, section 3.3).
type sfKind int

const (
	sfInteger sfKind = iota
	sfDecimal
	sfString
	sfToken
	sfByteSequence
	sfBoolean
	sfDate
	sfDisplayString
)

func (kind sfKind) String() string {
	return [...]string{"integer", "decimal", "string", "token", "byte sequence", "boolean", "date", "display string"}[kind]
}

// sfBare is one bare item: its kind, and the value of that kind. An integer and a date are
// integer, a string, a token and a display string text (a display string's decoded), a byte
// sequence bytes and a boolean boolean.
type sfBare struct {
	kind    sfKind
	integer int64
	decimal float64
	text    string
	bytes   []byte
	boolean bool
}

// sfParameter is one parameter of an item or an inner list, in the order the field wrote them.
type sfParameter struct {
	key   string
	value sfBare
}

// sfItem is one item: a bare item and its parameters.
type sfItem struct {
	bare       sfBare
	parameters []sfParameter
}

// sfMember is one member's value of a Dictionary: an item, or an inner list of items (inner),
// with the parameters of the item or of the list.
type sfMember struct {
	inner      bool
	item       sfBare
	items      []sfItem
	parameters []sfParameter
}

// sfEntry is one member of a Dictionary, under its key, in the order the field wrote them. A key
// written twice is two entries here: RFC 9651 keeps the last, and the test refuses the field.
type sfEntry struct {
	key    string
	member sfMember
}

// sfParser reads one field value from field[at:].
type sfParser struct {
	field string
	at    int
}

// parseSFDictionary parses field as an RFC 9651 Dictionary (sections 4.2 and 4.2.2), failing on
// anything the RFC fails parsing on.
func parseSFDictionary(field string) ([]sfEntry, error) {
	p := &sfParser{field: field}
	p.skipSpaces()
	var entries []sfEntry
	for !p.done() {
		key, err := p.key()
		if err != nil {
			return nil, err
		}
		var member sfMember
		if p.peek() == '=' {
			p.at++
			if member, err = p.itemOrInnerList(); err != nil {
				return nil, fmt.Errorf("member %q: %w", key, err)
			}
		} else {
			member.item = sfBare{kind: sfBoolean, boolean: true}
			if member.parameters, err = p.parameters(); err != nil {
				return nil, fmt.Errorf("member %q: %w", key, err)
			}
		}
		entries = append(entries, sfEntry{key: key, member: member})
		p.skipWhitespace()
		if p.done() {
			return entries, nil
		}
		if p.peek() != ',' {
			return nil, fmt.Errorf("after member %q, %q where a comma or the end belongs", key, p.rest())
		}
		p.at++
		p.skipWhitespace()
		if p.done() {
			return nil, errors.New("a comma ends the dictionary")
		}
	}
	return entries, nil
}

func (p *sfParser) done() bool   { return p.at >= len(p.field) }
func (p *sfParser) rest() string { return p.field[p.at:] }

// peek is the byte at the parser's place, 0 at the end.
func (p *sfParser) peek() byte {
	if p.done() {
		return 0
	}
	return p.field[p.at]
}

func (p *sfParser) skipSpaces() {
	for p.peek() == ' ' {
		p.at++
	}
}

// skipWhitespace skips OWS, spaces and tabs, as a list or dictionary does between members.
func (p *sfParser) skipWhitespace() {
	for p.peek() == ' ' || p.peek() == '\t' {
		p.at++
	}
}

func sfLowerAlpha(c byte) bool { return c >= 'a' && c <= 'z' }
func sfAlpha(c byte) bool      { return sfLowerAlpha(c) || c >= 'A' && c <= 'Z' }
func sfDigit(c byte) bool      { return c >= '0' && c <= '9' }

// sfTokenChar is tchar (RFC 9110), and ':' and '/', the characters of a token past its first.
func sfTokenChar(c byte) bool {
	return sfAlpha(c) || sfDigit(c) || strings.IndexByte("!#$%&'*+-.^_`|~:/", c) >= 0
}

// key parses a key (section 4.2.3.3).
func (p *sfParser) key() (string, error) {
	start := p.at
	if c := p.peek(); !sfLowerAlpha(c) && c != '*' {
		return "", fmt.Errorf("%q where a key belongs", p.rest())
	}
	for c := p.peek(); sfLowerAlpha(c) || sfDigit(c) || strings.IndexByte("_-.*", c) >= 0; c = p.peek() {
		p.at++
	}
	return p.field[start:p.at], nil
}

// itemOrInnerList parses a member's value (section 4.2.1.1).
func (p *sfParser) itemOrInnerList() (sfMember, error) {
	if p.peek() == '(' {
		return p.innerList()
	}
	item, err := p.item()
	return sfMember{item: item.bare, parameters: item.parameters}, err
}

// innerList parses an Inner List (section 4.2.1.2).
func (p *sfParser) innerList() (sfMember, error) {
	p.at++
	member := sfMember{inner: true, items: []sfItem{}}
	for !p.done() {
		p.skipSpaces()
		if p.peek() == ')' {
			p.at++
			parameters, err := p.parameters()
			member.parameters = parameters
			return member, err
		}
		item, err := p.item()
		if err != nil {
			return member, err
		}
		member.items = append(member.items, item)
		if c := p.peek(); c != ' ' && c != ')' {
			return member, fmt.Errorf("%q where a space or the inner list's end belongs", p.rest())
		}
	}
	return member, errors.New("an inner list with no end")
}

// item parses an Item (section 4.2.3).
func (p *sfParser) item() (sfItem, error) {
	bare, err := p.bareItem()
	if err != nil {
		return sfItem{}, err
	}
	parameters, err := p.parameters()
	return sfItem{bare: bare, parameters: parameters}, err
}

// parameters parses Parameters (section 4.2.3.2).
func (p *sfParser) parameters() ([]sfParameter, error) {
	var parameters []sfParameter
	for p.peek() == ';' {
		p.at++
		p.skipSpaces()
		key, err := p.key()
		if err != nil {
			return nil, err
		}
		value := sfBare{kind: sfBoolean, boolean: true}
		if p.peek() == '=' {
			p.at++
			if value, err = p.bareItem(); err != nil {
				return nil, fmt.Errorf("parameter %q: %w", key, err)
			}
		}
		parameters = append(parameters, sfParameter{key: key, value: value})
	}
	return parameters, nil
}

// bareItem parses a Bare Item (section 4.2.3.1).
func (p *sfParser) bareItem() (sfBare, error) {
	switch c := p.peek(); {
	case c == '-' || sfDigit(c):
		return p.number()
	case c == '"':
		text, err := p.quoted()
		return sfBare{kind: sfString, text: text}, err
	case c == '*' || sfAlpha(c):
		start := p.at
		for p.at++; sfTokenChar(p.peek()); p.at++ {
		}
		return sfBare{kind: sfToken, text: p.field[start:p.at]}, nil
	case c == ':':
		return p.byteSequence()
	case c == '?':
		return p.boolean()
	case c == '@':
		p.at++
		date, err := p.number()
		if err == nil && date.kind != sfInteger {
			err = errors.New("a date that is no integer")
		}
		return sfBare{kind: sfDate, integer: date.integer}, err
	case c == '%':
		return p.displayString()
	}
	return sfBare{}, fmt.Errorf("%q where a bare item belongs", p.rest())
}

// number parses an Integer or a Decimal (section 4.2.4).
func (p *sfParser) number() (sfBare, error) {
	start := p.at
	if p.peek() == '-' {
		p.at++
	}
	if !sfDigit(p.peek()) {
		return sfBare{}, fmt.Errorf("%q where a number's digits belong", p.rest())
	}
	digits, point := 0, -1
	for ; sfDigit(p.peek()) || (p.peek() == '.' && point < 0); p.at++ {
		if p.peek() == '.' {
			if digits > 12 {
				return sfBare{}, errors.New("a decimal of more than 12 integer digits")
			}
			point = digits
			continue
		}
		digits++
		if point < 0 && digits > 15 {
			return sfBare{}, errors.New("an integer of more than 15 digits")
		}
	}
	text := p.field[start:p.at]
	if point < 0 {
		integer, err := strconv.ParseInt(text, 10, 64)
		return sfBare{kind: sfInteger, integer: integer}, err
	}
	if fraction := digits - point; fraction == 0 || fraction > 3 {
		return sfBare{}, fmt.Errorf("the decimal %q has %d fraction digits, want 1 to 3", text, fraction)
	}
	decimal, err := strconv.ParseFloat(text, 64)
	return sfBare{kind: sfDecimal, decimal: decimal}, err
}

// quoted parses a String (section 4.2.5): printable ASCII between double quotes, a backslash
// escaping only a double quote or a backslash.
func (p *sfParser) quoted() (string, error) {
	p.at++
	var text strings.Builder
	for !p.done() {
		c := p.field[p.at]
		p.at++
		switch {
		case c == '\\':
			if next := p.peek(); next != '"' && next != '\\' {
				return "", fmt.Errorf("a backslash before %q in a string", next)
			}
			text.WriteByte(p.field[p.at])
			p.at++
		case c == '"':
			return text.String(), nil
		case c < 0x20 || c > 0x7e:
			return "", fmt.Errorf("the byte %#x in a string", c)
		default:
			text.WriteByte(c)
		}
	}
	return "", errors.New("a string with no closing quote")
}

// byteSequence parses a Byte Sequence (section 4.2.7).
func (p *sfParser) byteSequence() (sfBare, error) {
	p.at++
	end := strings.IndexByte(p.rest(), ':')
	if end < 0 {
		return sfBare{}, errors.New("a byte sequence with no closing colon")
	}
	encoded := p.rest()[:end]
	p.at += end + 1
	decoded, err := base64.StdEncoding.DecodeString(encoded)
	return sfBare{kind: sfByteSequence, bytes: decoded}, err
}

// boolean parses a Boolean (section 4.2.8).
func (p *sfParser) boolean() (sfBare, error) {
	p.at++
	switch p.peek() {
	case '1', '0':
		value := p.peek() == '1'
		p.at++
		return sfBare{kind: sfBoolean, boolean: value}, nil
	}
	return sfBare{}, fmt.Errorf("%q where a boolean's 0 or 1 belongs", p.rest())
}

// displayString parses a Display String (section 4.2.10): %"…" holding printable ASCII but '%'
// and '"', and each other byte as '%' and two lower-case hex digits, the whole UTF-8.
func (p *sfParser) displayString() (sfBare, error) {
	p.at++
	if p.peek() != '"' {
		return sfBare{}, fmt.Errorf("%q where a display string's opening quote belongs", p.rest())
	}
	p.at++
	var decoded []byte
	for !p.done() {
		c := p.field[p.at]
		p.at++
		switch {
		case c == '"':
			if !utf8.Valid(decoded) {
				return sfBare{}, errors.New("a display string that is not UTF-8")
			}
			return sfBare{kind: sfDisplayString, text: string(decoded)}, nil
		case c == '%':
			if p.at+2 > len(p.field) || strings.Trim(p.field[p.at:p.at+2], "0123456789abcdef") != "" {
				return sfBare{}, fmt.Errorf("%q where a display string's two lower-case hex digits belong", p.rest())
			}
			octet, _ := strconv.ParseUint(p.field[p.at:p.at+2], 16, 8)
			decoded = append(decoded, byte(octet))
			p.at += 2
		case c < 0x20 || c > 0x7e:
			return sfBare{}, fmt.Errorf("the byte %#x in a display string", c)
		default:
			decoded = append(decoded, c)
		}
	}
	return sfBare{}, errors.New("a display string with no closing quote")
}

// asciiPrintable is whether text is printable ASCII alone, which an sf-string carries; any other
// text the header writes as a Display String.
func asciiPrintable(text string) bool {
	for index := range len(text) {
		if text[index] < 0x20 || text[index] > 0x7e {
			return false
		}
	}
	return true
}

// sfStringDifference says how bare fails to be the text value of a member of GET /api/v2/me's
// answer: an sf-string where value is printable ASCII, a Display String otherwise, holding value.
func sfStringDifference(bare sfBare, value string) string {
	want := sfString
	if !asciiPrintable(value) {
		want = sfDisplayString
	}
	if bare.kind != want || bare.text != value {
		return fmt.Sprintf("is the %s %q, want the %s %q", bare.kind, bare.text, want, value)
	}
	return ""
}

// notInHeader is the member GET /api/v2/me answers that Dispatch-Caller leaves out: member_kind, the
// membership of the person the credential acts for, which is neither the credential's identity nor
// its cut and which the server reads from the request's viewer for GET /api/v2/me and GET
// /api/v1/whoami, and not for the header.
const notInHeader = "member_kind"

// Difference says how the Dispatch-Caller values of an answer's header fail to name the caller
// GET /api/v2/me answered as me, its JSON decoded, and "" where they name it. The field is one
// line holding an RFC 9651 Dictionary whose members are me's identity and cut, every member of me
// but notInHeader, each key once and with no parameter: a member whose JSON value is null or
// absent is left out, a string is an sf-string or, where it is not printable ASCII, a Display
// String, an array of strings an Inner List of them (() for an empty one), and a boolean a Boolean.
func Difference(values []string, me map[string]any) string {
	if len(values) != 1 {
		return fmt.Sprintf("the answer carries %d %s lines %q, want one", len(values), Header, values)
	}
	entries, err := parseSFDictionary(values[0])
	if err != nil {
		return fmt.Sprintf("%s %q is no RFC 9651 Dictionary: %v", Header, values[0], err)
	}
	var problems []string
	seen := map[string]bool{}
	for _, entry := range entries {
		if seen[entry.key] {
			problems = append(problems, fmt.Sprintf("names %q twice", entry.key))
			continue
		}
		seen[entry.key] = true
		if entry.key == notInHeader {
			problems = append(problems, fmt.Sprintf("names %q, which the header leaves out", entry.key))
			continue
		}
		if problem := callerMemberDifference(entry.member, me[entry.key]); problem != "" {
			problems = append(problems, fmt.Sprintf("member %q %s", entry.key, problem))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(me)) {
		if value := me[key]; value != nil && !seen[key] && key != notInHeader {
			problems = append(problems, fmt.Sprintf("leaves out %q, which GET /api/v2/me answers %v", key, value))
		}
	}
	if len(problems) == 0 {
		return ""
	}
	return fmt.Sprintf("%s %q %s", Header, values[0], strings.Join(problems, "; "))
}

// callerMemberDifference says how member fails to be value, the JSON value GET /api/v2/me answers
// under the member's key, as Difference reads them.
func callerMemberDifference(member sfMember, value any) string {
	if len(member.parameters) > 0 {
		return fmt.Sprintf("carries %d parameters, want none", len(member.parameters))
	}
	switch value := value.(type) {
	case nil:
		return "is no member of GET /api/v2/me's answer, or one it answers null"
	case string:
		if member.inner {
			return fmt.Sprintf("is an inner list, want the text %q", value)
		}
		return sfStringDifference(member.item, value)
	case bool:
		if member.inner || member.item.kind != sfBoolean || member.item.boolean != value {
			return fmt.Sprintf("is not the boolean %t", value)
		}
		return ""
	case []any:
		if !member.inner || len(member.items) != len(value) {
			return fmt.Sprintf("is not an inner list of the %d items %v", len(value), value)
		}
		for index, want := range value {
			text, ok := want.(string)
			if !ok {
				return fmt.Sprintf("GET /api/v2/me answers the item %v, which is no text", want)
			}
			item := member.items[index]
			if len(item.parameters) > 0 {
				return fmt.Sprintf("item %d carries parameters", index)
			}
			if problem := sfStringDifference(item.bare, text); problem != "" {
				return fmt.Sprintf("item %d %s", index, problem)
			}
		}
		return ""
	}
	return fmt.Sprintf("GET /api/v2/me answers %v (%T), which this test writes no member for", value, value)
}
