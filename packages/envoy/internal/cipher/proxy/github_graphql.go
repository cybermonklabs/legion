// packages/envoy/internal/cipher/proxy/github_graphql.go
// The reading of a GitHub GraphQL document the keyed writes need (github_keyed_class.go): which
// operation a request runs and whether it is a mutation, the fields that mutation selects with
// their arguments, the text of each field's selection, and where each string literal of the
// document is, so that a comment's body written inline can carry its key's marker. It is the
// lexical grammar of the GraphQL specification (October 2021, section 2.1) and as much of its
// executable grammar as those questions read: operations, fields, aliases, arguments, values,
// selection sets, fragment spreads, inline fragments and directives. Type definitions, which no
// request GitHub's API takes holds, are not read.
package proxy

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"
)

// errGraphQLSyntax is a document this reader does not read as GraphQL.
var errGraphQLSyntax = errors.New("the GraphQL document does not parse")

// graphqlTokenKind is the kind of one token: a punctuator, a name, a number, a string or a block
// string.
type graphqlTokenKind byte

const (
	graphqlPunct graphqlTokenKind = iota
	graphqlName
	graphqlNumber
	graphqlString
	graphqlBlockString
)

// graphqlToken is one token of a document: its kind, its text as the document wrote it, where that
// text starts and ends (byte offsets), and for a string or a block string the value it holds.
type graphqlToken struct {
	kind       graphqlTokenKind
	text       string
	start, end int
	value      string
}

// lexGraphQL reads doc into its tokens, leaving out what the grammar ignores: white space, line
// ends, commas, comments and a byte order mark.
func lexGraphQL(doc string) ([]graphqlToken, error) {
	var tokens []graphqlToken
	for i := 0; i < len(doc); {
		c := doc[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == ',':
			i++
		case strings.HasPrefix(doc[i:], "\uFEFF"):
			i += len("\uFEFF")
		case c == '#':
			for i < len(doc) && doc[i] != '\n' && doc[i] != '\r' {
				i++
			}
		case strings.HasPrefix(doc[i:], "..."):
			tokens = append(tokens, graphqlToken{kind: graphqlPunct, text: "...", start: i, end: i + 3})
			i += 3
		case strings.IndexByte("!$&()[]{}:=@|", c) >= 0:
			tokens = append(tokens, graphqlToken{kind: graphqlPunct, text: doc[i : i+1], start: i, end: i + 1})
			i++
		case c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z':
			j := i + 1
			for j < len(doc) && (doc[j] == '_' || doc[j] >= '0' && doc[j] <= '9' || doc[j] >= 'A' && doc[j] <= 'Z' || doc[j] >= 'a' && doc[j] <= 'z') {
				j++
			}
			tokens = append(tokens, graphqlToken{kind: graphqlName, text: doc[i:j], start: i, end: j})
			i = j
		case c == '-' || c >= '0' && c <= '9':
			j := i + 1
			for j < len(doc) && strings.IndexByte("0123456789.eE+-", doc[j]) >= 0 {
				j++
			}
			tokens = append(tokens, graphqlToken{kind: graphqlNumber, text: doc[i:j], start: i, end: j})
			i = j
		case strings.HasPrefix(doc[i:], `"""`):
			value, end, err := lexBlockString(doc, i)
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, graphqlToken{kind: graphqlBlockString, text: doc[i:end], start: i, end: end, value: value})
			i = end
		case c == '"':
			value, end, err := lexString(doc, i)
			if err != nil {
				return nil, err
			}
			tokens = append(tokens, graphqlToken{kind: graphqlString, text: doc[i:end], start: i, end: end, value: value})
			i = end
		default:
			return nil, errGraphQLSyntax
		}
	}
	return tokens, nil
}

// lexString reads the string that opens at doc[start], a '"', and answers its value and the offset
// after its closing quote. A line end inside it, an escape the grammar has not, and a string never
// closed are refused.
func lexString(doc string, start int) (string, int, error) {
	var value strings.Builder
	for i := start + 1; i < len(doc); {
		switch c := doc[i]; c {
		case '"':
			return value.String(), i + 1, nil
		case '\n', '\r':
			return "", 0, errGraphQLSyntax
		case '\\':
			if i+1 >= len(doc) {
				return "", 0, errGraphQLSyntax
			}
			switch e := doc[i+1]; e {
			case '"', '\\', '/':
				value.WriteByte(e)
			case 'b':
				value.WriteByte('\b')
			case 'f':
				value.WriteByte('\f')
			case 'n':
				value.WriteByte('\n')
			case 'r':
				value.WriteByte('\r')
			case 't':
				value.WriteByte('\t')
			case 'u':
				r, width, ok := lexUnicodeEscape(doc[i+2:])
				if !ok {
					return "", 0, errGraphQLSyntax
				}
				value.WriteRune(r)
				i += width
			default:
				return "", 0, errGraphQLSyntax
			}
			i += 2
		default:
			value.WriteByte(c)
			i++
		}
	}
	return "", 0, errGraphQLSyntax
}

// lexUnicodeEscape reads what follows a \u: four hex digits, a surrogate pair of two such escapes,
// or a braced code point, and answers the rune and how many bytes it took.
func lexUnicodeEscape(s string) (rune, int, bool) {
	if strings.HasPrefix(s, "{") {
		end := strings.IndexByte(s, '}')
		if end < 2 {
			return 0, 0, false
		}
		n, err := strconv.ParseUint(s[1:end], 16, 32)
		if err != nil || !utf8.ValidRune(rune(n)) {
			return 0, 0, false
		}
		return rune(n), end + 1, true
	}
	if len(s) < 4 {
		return 0, 0, false
	}
	n, err := strconv.ParseUint(s[:4], 16, 32)
	if err != nil {
		return 0, 0, false
	}
	high := rune(n)
	if high >= 0xD800 && high <= 0xDBFF && len(s) >= 10 && s[4] == '\\' && s[5] == 'u' {
		if low, err := strconv.ParseUint(s[6:10], 16, 32); err == nil && low >= 0xDC00 && low <= 0xDFFF {
			return (high-0xD800)<<10 + (rune(low) - 0xDC00) + 0x10000, 10, true
		}
	}
	if high >= 0xD800 && high <= 0xDFFF {
		return 0, 0, false
	}
	return high, 4, true
}

// lexBlockString reads the block string that opens at doc[start], `"""`, and answers its value, as
// the grammar's BlockStringValue makes it (common indent and blank first and last lines removed),
// and the offset after its closing `"""`.
func lexBlockString(doc string, start int) (string, int, error) {
	var raw strings.Builder
	for i := start + 3; i < len(doc); {
		switch {
		case strings.HasPrefix(doc[i:], `\"""`):
			raw.WriteString(`"""`)
			i += 4
		case strings.HasPrefix(doc[i:], `"""`):
			return blockStringValue(raw.String()), i + 3, nil
		default:
			raw.WriteByte(doc[i])
			i++
		}
	}
	return "", 0, errGraphQLSyntax
}

// blockStringValue is the specification's BlockStringValue of raw.
func blockStringValue(raw string) string {
	lines := strings.Split(strings.ReplaceAll(strings.ReplaceAll(raw, "\r\n", "\n"), "\r", "\n"), "\n")
	common := -1
	for _, line := range lines[1:] {
		indent := len(line) - len(strings.TrimLeft(line, " \t"))
		if indent < len(line) && (common < 0 || indent < common) {
			common = indent
		}
	}
	if common > 0 {
		for i := 1; i < len(lines); i++ {
			if len(lines[i]) >= common {
				lines[i] = lines[i][common:]
			} else {
				lines[i] = ""
			}
		}
	}
	for len(lines) > 0 && strings.TrimLeft(lines[0], " \t") == "" {
		lines = lines[1:]
	}
	for len(lines) > 0 && strings.TrimLeft(lines[len(lines)-1], " \t") == "" {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}

// graphqlValue is one value of a document: a variable ($name), a string (its value, and the index
// of its token, so its text can be replaced), an object (its fields in order), a list, or any other
// scalar (a number, a boolean, null or an enum), which nothing here reads.
type graphqlValue struct {
	kind   byte // '$' variable, 's' string, 'o' object, 'l' list, 'x' any other
	name   string
	str    string
	token  int
	fields []graphqlArgument
	items  []graphqlValue
}

// graphqlArgument is one argument of a field, or one field of an object value: its name and value.
type graphqlArgument struct {
	name  string
	value graphqlValue
}

// graphqlField is one field of a selection set: its alias ("" where none), its name, its arguments
// and its own selection set (nil for a leaf).
type graphqlField struct {
	alias, name string
	args        []graphqlArgument
	selection   *graphqlSelection
}

// key is the name the field's value is answered under: its alias, else its name.
func (f graphqlField) key() string {
	if f.alias != "" {
		return f.alias
	}
	return f.name
}

// arg is the value of the field's argument name, and whether it has one.
func (f graphqlField) arg(name string) (graphqlValue, bool) {
	for _, a := range f.args {
		if a.name == name {
			return a.value, true
		}
	}
	return graphqlValue{}, false
}

// graphqlSelection is one selection set: its fields, whether it also holds a fragment spread or an
// inline fragment (spread), and its text's offsets, from its "{" to after its "}".
type graphqlSelection struct {
	fields     []graphqlField
	spread     bool
	start, end int
}

// graphqlOperation is one operation of a document: its type (query, mutation or subscription; a
// bare selection set is a query) and name, and its selection set.
type graphqlOperation struct {
	kind, name string
	selection  *graphqlSelection
}

// graphqlDocument is a document as parseGraphQL read it: its text, its tokens and its operations.
type graphqlDocument struct {
	text       string
	tokens     []graphqlToken
	operations []graphqlOperation
}

// parseGraphQL reads doc's operations. A fragment definition is read and left out.
func parseGraphQL(doc string) (*graphqlDocument, error) {
	tokens, err := lexGraphQL(doc)
	if err != nil {
		return nil, err
	}
	p := &graphqlParser{tokens: tokens}
	d := &graphqlDocument{text: doc, tokens: tokens}
	for !p.done() {
		switch t := p.peek(); {
		case t.kind == graphqlPunct && t.text == "{":
			selection, err := p.selection()
			if err != nil {
				return nil, err
			}
			d.operations = append(d.operations, graphqlOperation{kind: "query", selection: selection})
		case t.kind == graphqlName && (t.text == "query" || t.text == "mutation" || t.text == "subscription"):
			p.next()
			op := graphqlOperation{kind: t.text}
			if n := p.peek(); n.kind == graphqlName {
				op.name = n.text
				p.next()
			}
			if p.is("(") {
				if err := p.skipBalanced("(", ")"); err != nil {
					return nil, err
				}
			}
			if err := p.directives(); err != nil {
				return nil, err
			}
			if op.selection, err = p.selection(); err != nil {
				return nil, err
			}
			d.operations = append(d.operations, op)
		case t.kind == graphqlName && t.text == "fragment":
			p.next()
			for !p.done() && !p.is("{") {
				p.next()
			}
			if _, err := p.selection(); err != nil {
				return nil, err
			}
		default:
			return nil, errGraphQLSyntax
		}
	}
	if len(d.operations) == 0 {
		return nil, errGraphQLSyntax
	}
	return d, nil
}

// operation is the operation a request runs: the one named name, or the document's one operation
// where name is "", as GitHub runs a request (GraphQL over HTTP: operationName).
func (d *graphqlDocument) operation(name string) (graphqlOperation, bool) {
	if name == "" {
		if len(d.operations) == 1 {
			return d.operations[0], true
		}
		return graphqlOperation{}, false
	}
	for _, op := range d.operations {
		if op.name == name {
			return op, true
		}
	}
	return graphqlOperation{}, false
}

// graphqlParser walks a document's tokens.
type graphqlParser struct {
	tokens []graphqlToken
	at     int
}

func (p *graphqlParser) done() bool { return p.at >= len(p.tokens) }

func (p *graphqlParser) peek() graphqlToken {
	if p.done() {
		return graphqlToken{kind: graphqlPunct}
	}
	return p.tokens[p.at]
}

func (p *graphqlParser) next() graphqlToken {
	t := p.peek()
	p.at++
	return t
}

// is says whether the next token is the punctuator text.
func (p *graphqlParser) is(text string) bool {
	t := p.peek()
	return !p.done() && t.kind == graphqlPunct && t.text == text
}

// expect takes the punctuator text, or refuses the document.
func (p *graphqlParser) expect(text string) (graphqlToken, error) {
	if !p.is(text) {
		return graphqlToken{}, errGraphQLSyntax
	}
	return p.next(), nil
}

// skipBalanced takes everything from the open punctuator to its matching close.
func (p *graphqlParser) skipBalanced(open, close string) error {
	if _, err := p.expect(open); err != nil {
		return err
	}
	for depth := 1; depth > 0; {
		if p.done() {
			return errGraphQLSyntax
		}
		t := p.next()
		if t.kind != graphqlPunct {
			continue
		}
		switch t.text {
		case open:
			depth++
		case close:
			depth--
		}
	}
	return nil
}

// directives takes any directives (@name, with arguments) where they may stand.
func (p *graphqlParser) directives() error {
	for p.is("@") {
		p.next()
		if p.peek().kind != graphqlName {
			return errGraphQLSyntax
		}
		p.next()
		if p.is("(") {
			if _, err := p.arguments(); err != nil {
				return err
			}
		}
	}
	return nil
}

// selection reads one selection set.
func (p *graphqlParser) selection() (*graphqlSelection, error) {
	open, err := p.expect("{")
	if err != nil {
		return nil, err
	}
	s := &graphqlSelection{start: open.start}
	for !p.is("}") {
		if p.done() {
			return nil, errGraphQLSyntax
		}
		if p.is("...") {
			p.next()
			s.spread = true
			if t := p.peek(); t.kind == graphqlName && t.text == "on" {
				p.next()
				p.next()
			} else if t.kind == graphqlName {
				p.next()
			}
			if err := p.directives(); err != nil {
				return nil, err
			}
			if p.is("{") {
				if _, err := p.selection(); err != nil {
					return nil, err
				}
			}
			continue
		}
		field, err := p.field()
		if err != nil {
			return nil, err
		}
		s.fields = append(s.fields, field)
	}
	s.end = p.next().end
	return s, nil
}

// field reads one field: alias, name, arguments, directives and selection set.
func (p *graphqlParser) field() (graphqlField, error) {
	t := p.next()
	if t.kind != graphqlName {
		return graphqlField{}, errGraphQLSyntax
	}
	f := graphqlField{name: t.text}
	if p.is(":") {
		p.next()
		n := p.next()
		if n.kind != graphqlName {
			return graphqlField{}, errGraphQLSyntax
		}
		f.alias, f.name = f.name, n.text
	}
	if p.is("(") {
		args, err := p.arguments()
		if err != nil {
			return graphqlField{}, err
		}
		f.args = args
	}
	if err := p.directives(); err != nil {
		return graphqlField{}, err
	}
	if p.is("{") {
		selection, err := p.selection()
		if err != nil {
			return graphqlField{}, err
		}
		f.selection = selection
	}
	return f, nil
}

// arguments reads "(name: value ...)".
func (p *graphqlParser) arguments() ([]graphqlArgument, error) {
	if _, err := p.expect("("); err != nil {
		return nil, err
	}
	var args []graphqlArgument
	for !p.is(")") {
		arg, err := p.argument()
		if err != nil {
			return nil, err
		}
		args = append(args, arg)
	}
	p.next()
	return args, nil
}

// argument reads "name: value".
func (p *graphqlParser) argument() (graphqlArgument, error) {
	name := p.next()
	if name.kind != graphqlName {
		return graphqlArgument{}, errGraphQLSyntax
	}
	if _, err := p.expect(":"); err != nil {
		return graphqlArgument{}, err
	}
	value, err := p.value()
	if err != nil {
		return graphqlArgument{}, err
	}
	return graphqlArgument{name: name.text, value: value}, nil
}

// value reads one value.
func (p *graphqlParser) value() (graphqlValue, error) {
	if p.done() {
		return graphqlValue{}, errGraphQLSyntax
	}
	index := p.at
	t := p.next()
	switch {
	case t.kind == graphqlPunct && t.text == "$":
		n := p.next()
		if n.kind != graphqlName {
			return graphqlValue{}, errGraphQLSyntax
		}
		return graphqlValue{kind: '$', name: n.text}, nil
	case t.kind == graphqlString || t.kind == graphqlBlockString:
		return graphqlValue{kind: 's', str: t.value, token: index}, nil
	case t.kind == graphqlPunct && t.text == "[":
		v := graphqlValue{kind: 'l'}
		for !p.is("]") {
			item, err := p.value()
			if err != nil {
				return graphqlValue{}, err
			}
			v.items = append(v.items, item)
		}
		p.next()
		return v, nil
	case t.kind == graphqlPunct && t.text == "{":
		v := graphqlValue{kind: 'o'}
		for !p.is("}") {
			field, err := p.argument()
			if err != nil {
				return graphqlValue{}, err
			}
			v.fields = append(v.fields, field)
		}
		p.next()
		return v, nil
	case t.kind == graphqlName || t.kind == graphqlNumber:
		return graphqlValue{kind: 'x'}, nil
	}
	return graphqlValue{}, errGraphQLSyntax
}
