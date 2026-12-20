// packages/envoy/internal/cipher/proxy/github_graphql.go
// The structure of a GitHub GraphQL document that the keyed writes need (github_keyed_class.go):
// which operation a request runs and whether it is a mutation, the fields that mutation selects
// with their arguments, the text of each field's selection, and which token is each string
// literal of the document, so that a comment's body written inline can carry its key's marker. It
// reads the tokens of the call's one parse (githubGraphQL, graphQLTokens), as much of GraphQL's
// executable grammar (October 2021, section 2) as those questions need: operations, fields,
// aliases, arguments, values, selection sets, fragment spreads, inline fragments and directives.
// Type definitions, which no request GitHub's API takes holds, are not read.
package proxy

import (
	"errors"
	"strings"
)

// errGraphQLSyntax is a document this reader does not read as GraphQL.
var errGraphQLSyntax = errors.New("the GraphQL document does not parse")

// graphqlMaxDepth bounds how deep selection sets and values nest before a document is read as one
// that does not parse (an unmarked write): each level is a frame of the reader's own, and a body
// of a mebibyte of "{" or "[" would otherwise take half a million of them.
const graphqlMaxDepth = 64

// blockStringValue is the specification's BlockStringValue of raw, a block string's text with
// its escaped `\"""` read as `"""` (graphQLTokens): its common indent, and its blank first and
// last lines, removed.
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

// graphqlDocument is a document's operations as parseGraphQL read them, with the request's one
// parse they were read from.
type graphqlDocument struct {
	graphql    githubGraphQL
	operations []graphqlOperation
}

// parseGraphQL reads the operations of graphql's document, a request the call's one parse read
// (graphql.read). A fragment definition is read and left out.
func parseGraphQL(graphql githubGraphQL) (*graphqlDocument, error) {
	p := &graphqlParser{tokens: graphql.tokens, document: graphql.document}
	d := &graphqlDocument{graphql: graphql}
	for !p.done() {
		switch t := p.peek(); {
		case p.is("{"):
			selection, err := p.selection()
			if err != nil {
				return nil, err
			}
			d.operations = append(d.operations, graphqlOperation{kind: "query", selection: selection})
		case t.kind == 'n' && (t.text == "query" || t.text == "mutation" || t.text == "subscription"):
			p.next()
			op := graphqlOperation{kind: t.text}
			if n := p.peek(); n.kind == 'n' {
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
			selection, err := p.selection()
			if err != nil {
				return nil, err
			}
			op.selection = selection
			d.operations = append(d.operations, op)
		case t.kind == 'n' && t.text == "fragment":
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
	tokens   []graphQLToken
	document string
	at       int
	// depth is how many selection sets and list or object values the reader is inside.
	depth int
}

// enter takes one level of nesting, or refuses the document past graphqlMaxDepth; leave gives it
// back.
func (p *graphqlParser) enter() error {
	if p.depth++; p.depth > graphqlMaxDepth {
		return errGraphQLSyntax
	}
	return nil
}

func (p *graphqlParser) leave() { p.depth-- }

func (p *graphqlParser) done() bool { return p.at >= len(p.tokens) }

func (p *graphqlParser) peek() graphQLToken {
	if p.done() {
		return graphQLToken{kind: 'p'}
	}
	return p.tokens[p.at]
}

func (p *graphqlParser) next() graphQLToken {
	t := p.peek()
	p.at++
	return t
}

// is says whether the next token is the punctuator text.
func (p *graphqlParser) is(text string) bool {
	t := p.peek()
	return !p.done() && t.kind == 'p' && t.text == text
}

// expect takes the punctuator text, or refuses the document.
func (p *graphqlParser) expect(text string) (graphQLToken, error) {
	if !p.is(text) {
		return graphQLToken{}, errGraphQLSyntax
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
		if t.kind != 'p' {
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
		if p.peek().kind != 'n' {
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

// selection reads one selection set. A fragment spread or an inline fragment is read past and
// marks the set as holding one: graphQLTokens reads "..." and what follows it with no space
// ("...on", "...Name") as one token.
func (p *graphqlParser) selection() (*graphqlSelection, error) {
	if err := p.enter(); err != nil {
		return nil, err
	}
	defer p.leave()
	open, err := p.expect("{")
	if err != nil {
		return nil, err
	}
	s := &graphqlSelection{start: open.start}
	for !p.is("}") {
		if p.done() {
			return nil, errGraphQLSyntax
		}
		if t := p.peek(); t.kind == 'o' && strings.HasPrefix(t.text, "...") {
			p.next()
			s.spread = true
			switch {
			case t.text == "..." && p.peek().kind == 'n' && p.peek().text == "on":
				p.next()
				p.next()
			case t.text == "..." && p.peek().kind == 'n':
				p.next()
			case t.text == "...on":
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
	if t.kind != 'n' {
		return graphqlField{}, errGraphQLSyntax
	}
	f := graphqlField{name: t.text}
	if p.is(":") {
		p.next()
		n := p.next()
		if n.kind != 'n' {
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
		if p.done() {
			return nil, errGraphQLSyntax
		}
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
	if name.kind != 'n' {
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

// value reads one value. A string's value is its token's text (graphQLTokens decodes its escapes),
// and a block string's is that text's BlockStringValue.
func (p *graphqlParser) value() (graphqlValue, error) {
	if err := p.enter(); err != nil {
		return graphqlValue{}, err
	}
	defer p.leave()
	if p.done() {
		return graphqlValue{}, errGraphQLSyntax
	}
	index := p.at
	t := p.next()
	switch {
	case t.kind == 'p' && t.text == "$":
		n := p.next()
		if n.kind != 'n' {
			return graphqlValue{}, errGraphQLSyntax
		}
		return graphqlValue{kind: '$', name: n.text}, nil
	case t.kind == 's':
		str := t.text
		if strings.HasPrefix(p.document[t.start:], `"""`) {
			str = blockStringValue(t.text)
		}
		return graphqlValue{kind: 's', str: str, token: index}, nil
	case t.kind == 'p' && t.text == "[":
		v := graphqlValue{kind: 'l'}
		for !p.is("]") {
			if p.done() {
				return graphqlValue{}, errGraphQLSyntax
			}
			item, err := p.value()
			if err != nil {
				return graphqlValue{}, err
			}
			v.items = append(v.items, item)
		}
		p.next()
		return v, nil
	case t.kind == 'p' && t.text == "{":
		v := graphqlValue{kind: 'o'}
		for !p.is("}") {
			if p.done() {
				return graphqlValue{}, errGraphQLSyntax
			}
			field, err := p.argument()
			if err != nil {
				return graphqlValue{}, err
			}
			v.fields = append(v.fields, field)
		}
		p.next()
		return v, nil
	case t.kind == 'n' || t.kind == 'o':
		return graphqlValue{kind: 'x'}, nil
	}
	return graphqlValue{}, errGraphQLSyntax
}
