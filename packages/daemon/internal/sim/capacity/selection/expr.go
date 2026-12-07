package selection

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Unheld is a value the record does not hold for an event, with what it is: an expression that
// reads one is not decided, never taken as true, false or empty.
type Unheld struct{ What string }

// Strict is an object whose member the record does not hold reads as no value at all, not as
// null: a job's needs, a modeled job's steps, a workflow's inputs and a leg's matrix. A plain
// map[string]any reads a missing member as null, as GitHub reads one.
type Strict map[string]any

// Lazy is a value computed the first time an expression reads it: a called workflow's input from
// its caller's `with:`, and a needed job's outputs. Memo makes one.
type Lazy func() (any, error)

// Memo is a Lazy that computes its value once.
func Memo(compute func() (any, error)) Lazy {
	var (
		done  bool
		value any
		err   error
	)
	return func() (any, error) {
		if !done {
			value, err = compute()
			done = true
		}
		return value, err
	}
}

// Status is what the status functions read at a job: whether the run is cancelled, whether a job
// it needs failed, and whether every job it needs succeeded (a skipped one did not). Unknown,
// where set, says why the needs' results are not decided, and success() and failure() refuse.
type Status struct {
	Cancelled      bool
	Failed         bool
	NeedsSucceeded bool
	Unknown        string
}

// Scope is all one expression may read: its contexts by name (github, inputs, matrix, needs,
// steps) and its job's status.
type Scope struct {
	Contexts map[string]any
	Status   Status
}

// ReadError is an expression a selection cannot decide, naming the expression and why: a value
// the record does not hold for the event, a value outside the contexts a selection reads, a
// function it does not evaluate, or text that is no expression.
type ReadError struct {
	Expression string
	Reason     string
}

func (e *ReadError) Error() string { return fmt.Sprintf("%q: %s", e.Expression, e.Reason) }

// readablePaths are the context values a selection reads: the job-level reads of the head's
// workflows, and the merge group's base the changes job's generator step reads. `?` is any one
// name, and `**` that path and any below it. A read of any other value is refused by name, so a
// revision that reads something new is incomplete rather than guessed.
var readablePaths = [][]string{
	{"github", "event_name"}, {"github", "run_attempt"}, {"github", "run_id"}, {"github", "ref"},
	{"github", "sha"}, {"github", "repository"},
	{"github", "event", "action"}, {"github", "event", "label", "name"}, {"github", "event", "ref"},
	{"github", "event", "ref_type"}, {"github", "event", "repository", "default_branch"},
	{"github", "event", "changes", "base", "**"}, {"github", "event", "merge_group", "base_sha"},
	{"github", "event", "pull_request", "number"}, {"github", "event", "pull_request", "draft"},
	{"github", "event", "pull_request", "labels", "*", "name"},
	{"github", "event", "pull_request", "head", "repo", "id"}, {"github", "event", "pull_request", "base", "repo", "id"},
	{"github", "event", "pull_request", "changed_files"}, {"github", "event", "pull_request", "additions"},
	{"github", "event", "pull_request", "deletions"},
	{"github", "event", "review", "state"}, {"github", "event", "review", "author_association"},
	{"github", "event", "review", "user", "type"},
	{"github", "event", "workflow_run", "name"}, {"github", "event", "workflow_run", "conclusion"},
	{"github", "event", "workflow_run", "event"}, {"github", "event", "workflow_run", "head_branch"},
	{"github", "event", "workflow_run", "head_repository", "full_name"},
	{"inputs", "?"}, {"matrix", "?"},
	{"needs", "?"}, {"needs", "?", "result"}, {"needs", "?", "outputs"}, {"needs", "?", "outputs", "?"},
	{"steps", "?", "outputs"}, {"steps", "?", "outputs", "?"},
}

func readable(path []string) bool {
	for _, pattern := range readablePaths {
		if pathMatches(pattern, path) {
			return true
		}
	}
	return false
}

func pathMatches(pattern, path []string) bool {
	for i, want := range pattern {
		if want == "**" {
			return true
		}
		if i >= len(path) || want != "?" && want != path[i] {
			return false
		}
	}
	return len(path) == len(pattern)
}

// Evaluate reads text as a workflow value reads it: text that is one `${{ }}` and nothing else
// is that expression's value, whatever its type, and text holding `${{ }}` among other text is a
// string with each expression's value written in. Text with no `${{` is itself.
func Evaluate(text string, scope *Scope) (any, error) {
	segments, err := splitTemplate(text)
	if err != nil {
		return nil, &ReadError{text, err.Error()}
	}
	if inner, ok := wholeExpression(strings.TrimSpace(text)); ok {
		return evaluateExpression(inner, scope)
	}
	var out strings.Builder
	for _, segment := range segments {
		if !segment.expr {
			out.WriteString(segment.text)
			continue
		}
		value, err := evaluateExpression(segment.text, scope)
		if err != nil {
			return nil, err
		}
		out.WriteString(toString(value))
	}
	return out.String(), nil
}

// EvaluateExpression reads text as an `if:` holds one: one `${{ }}` is its expression, text with
// no `${{` is an expression itself, and anything else is a string.
func EvaluateExpression(text string, scope *Scope) (any, error) {
	trimmed := strings.TrimSpace(text)
	if inner, ok := wholeExpression(trimmed); ok {
		return evaluateExpression(inner, scope)
	}
	if !strings.Contains(trimmed, "${{") {
		return evaluateExpression(trimmed, scope)
	}
	return Evaluate(text, scope)
}

// Condition reads a job's `if:`. A job-level condition that calls no status function is
// GitHub's `success() && (<if>)`, and a job with no `if:` is `success()`.
func Condition(text string, scope *Scope, job bool) (bool, error) {
	trimmed := strings.TrimSpace(text)
	implicit := func(expression string) (bool, error) {
		status := scope.Status
		if status.Cancelled {
			return false, nil
		}
		if status.Unknown != "" {
			return false, &ReadError{expression, status.Unknown}
		}
		if job {
			return status.NeedsSucceeded, nil
		}
		return !status.Failed, nil
	}
	if trimmed == "" {
		return implicit("success()")
	}
	inner, whole := wholeExpression(trimmed)
	if !whole && strings.Contains(trimmed, "${{") {
		value, err := Evaluate(text, scope)
		if err != nil {
			return false, err
		}
		return truthy(value), nil
	}
	if !whole {
		inner = trimmed
	}
	tree, err := parseExpression(inner)
	if err != nil {
		return false, &ReadError{inner, err.Error()}
	}
	if !callsStatus(tree) {
		ok, err := implicit(inner)
		if err != nil || !ok {
			return false, err
		}
	}
	run := &evaluation{scope: scope, text: inner}
	value, err := run.eval(tree)
	if err != nil {
		return false, err
	}
	return truthy(value), nil
}

// Flag reads a boolean workflow value such as `cancel-in-progress`: a YAML boolean as written, or
// an expression's value, where a string reads true only as "true".
func Flag(text, tag string, scope *Scope) (bool, error) {
	if tag == "!!bool" {
		return strings.EqualFold(strings.TrimSpace(text), "true"), nil
	}
	value, err := Evaluate(text, scope)
	if err != nil {
		return false, err
	}
	switch v := value.(type) {
	case bool:
		return v, nil
	case string:
		return strings.EqualFold(strings.TrimSpace(v), "true"), nil
	}
	return truthy(value), nil
}

// Text reads a workflow value that GitHub keeps as a string: a job's name, an output, a group.
func Text(text string, scope *Scope) (string, error) {
	value, err := Evaluate(text, scope)
	if err != nil {
		return "", err
	}
	return toString(value), nil
}

func wholeExpression(text string) (string, bool) {
	if !strings.HasPrefix(text, "${{") || !strings.HasSuffix(text, "}}") {
		return "", false
	}
	segments, err := splitTemplate(text)
	if err != nil || len(segments) != 1 || !segments[0].expr {
		return "", false
	}
	return segments[0].text, true
}

type segment struct {
	text string
	expr bool
}

// splitTemplate cuts text into its literal runs and its `${{ }}` expressions, ending an
// expression at the first `}}` outside a quoted string.
func splitTemplate(text string) ([]segment, error) {
	var out []segment
	for {
		start := strings.Index(text, "${{")
		if start < 0 {
			if text != "" {
				out = append(out, segment{text: text})
			}
			return out, nil
		}
		if start > 0 {
			out = append(out, segment{text: text[:start]})
		}
		rest := text[start+3:]
		end, quoted := -1, false
		for i := range len(rest) {
			if rest[i] == '\'' {
				quoted = !quoted
				continue
			}
			if !quoted && strings.HasPrefix(rest[i:], "}}") {
				end = i
				break
			}
		}
		if end < 0 {
			return nil, errors.New("a `${{` with no `}}` after it")
		}
		out = append(out, segment{text: rest[:end], expr: true})
		text = rest[end+2:]
	}
}

func evaluateExpression(text string, scope *Scope) (any, error) {
	tree, err := parseExpression(text)
	if err != nil {
		return nil, &ReadError{strings.TrimSpace(text), err.Error()}
	}
	run := &evaluation{scope: scope, text: strings.TrimSpace(text)}
	value, err := run.eval(tree)
	if err != nil {
		return nil, err
	}
	return run.deep(value, "the value")
}

type token struct {
	kind  byte // 's' string, 'n' number, 'i' name, 'o' operator
	text  string
	value any
}

var numberToken = regexp.MustCompile(`^-?(?:0[xX][0-9a-fA-F]+|(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?)`)

func isNameStart(c byte) bool { return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func isNamePart(c byte) bool { return isNameStart(c) || c == '-' || c >= '0' && c <= '9' }

func lex(text string) ([]token, error) {
	var out []token
	for i := 0; i < len(text); {
		c := text[i]
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
		case c == '\'':
			var b strings.Builder
			j := i + 1
			for {
				if j >= len(text) {
					return nil, errors.New("a string with no closing quote")
				}
				if text[j] == '\'' {
					if j+1 < len(text) && text[j+1] == '\'' {
						b.WriteByte('\'')
						j += 2
						continue
					}
					break
				}
				b.WriteByte(text[j])
				j++
			}
			out = append(out, token{kind: 's', text: text[i : j+1], value: b.String()})
			i = j + 1
		case c >= '0' && c <= '9' || c == '-' && i+1 < len(text) && (text[i+1] >= '0' && text[i+1] <= '9' || text[i+1] == '.'):
			literal := numberToken.FindString(text[i:])
			if literal == "" {
				return nil, fmt.Errorf("no number at %q", text[i:])
			}
			value, err := parseNumber(literal)
			if err != nil {
				return nil, err
			}
			out = append(out, token{kind: 'n', text: literal, value: value})
			i += len(literal)
		case isNameStart(c):
			j := i + 1
			for j < len(text) && isNamePart(text[j]) {
				j++
			}
			out = append(out, token{kind: 'i', text: text[i:j]})
			i = j
		default:
			if i+1 < len(text) {
				switch two := text[i : i+2]; two {
				case "==", "!=", "<=", ">=", "&&", "||":
					out = append(out, token{kind: 'o', text: two})
					i += 2
					continue
				}
			}
			switch c {
			case '(', ')', '[', ']', ',', '.', '!', '<', '>', '*':
				out = append(out, token{kind: 'o', text: string(c)})
				i++
			default:
				return nil, fmt.Errorf("an unexpected %q", string(c))
			}
		}
	}
	return out, nil
}

func parseNumber(literal string) (float64, error) {
	negative := strings.HasPrefix(literal, "-")
	digits := strings.TrimPrefix(literal, "-")
	if strings.HasPrefix(digits, "0x") || strings.HasPrefix(digits, "0X") {
		n, err := strconv.ParseInt(digits[2:], 16, 64)
		if err != nil {
			return 0, err
		}
		if negative {
			n = -n
		}
		return float64(n), nil
	}
	return strconv.ParseFloat(literal, 64)
}

type node any

type literalNode struct{ value any }

// referenceNode is a context read: its context and each member, filter or index after it.
type referenceNode struct {
	root  string
	parts []accessPart
}

// accessNode reads members of a computed value, such as fromJSON(...).name.
type accessNode struct {
	x     node
	parts []accessPart
}

type accessPart struct {
	name  string
	star  bool
	index node
}

type callNode struct {
	name string
	args []node
}

type notNode struct{ x node }

type binaryNode struct {
	op   string
	l, r node
}

type parser struct {
	tokens []token
	at     int
}

func parseExpression(text string) (node, error) {
	tokens, err := lex(text)
	if err != nil {
		return nil, err
	}
	if len(tokens) == 0 {
		return nil, errors.New("an empty expression")
	}
	p := &parser{tokens: tokens}
	tree, err := p.or()
	if err != nil {
		return nil, err
	}
	if p.at != len(p.tokens) {
		return nil, fmt.Errorf("an unexpected %q", p.tokens[p.at].text)
	}
	return tree, nil
}

func (p *parser) isOp(op string) bool {
	return p.at < len(p.tokens) && p.tokens[p.at].kind == 'o' && p.tokens[p.at].text == op
}

func (p *parser) binary(ops []string, next func() (node, error)) (node, error) {
	left, err := next()
	if err != nil {
		return nil, err
	}
	for p.at < len(p.tokens) && p.tokens[p.at].kind == 'o' && slices.Contains(ops, p.tokens[p.at].text) {
		op := p.tokens[p.at].text
		p.at++
		right, err := next()
		if err != nil {
			return nil, err
		}
		left = binaryNode{op: op, l: left, r: right}
	}
	return left, nil
}

func (p *parser) or() (node, error) { return p.binary([]string{"||"}, p.and) }

func (p *parser) and() (node, error) { return p.binary([]string{"&&"}, p.equality) }

func (p *parser) equality() (node, error) { return p.binary([]string{"==", "!="}, p.comparison) }

func (p *parser) comparison() (node, error) {
	return p.binary([]string{"<", "<=", ">", ">="}, p.unary)
}

func (p *parser) unary() (node, error) {
	if p.isOp("!") {
		p.at++
		x, err := p.unary()
		if err != nil {
			return nil, err
		}
		return notNode{x: x}, nil
	}
	return p.postfix()
}

func (p *parser) postfix() (node, error) {
	x, err := p.primary()
	if err != nil {
		return nil, err
	}
	var parts []accessPart
	for {
		switch {
		case p.isOp("."):
			p.at++
			if p.at >= len(p.tokens) {
				return nil, errors.New("a `.` with nothing after it")
			}
			t := p.tokens[p.at]
			p.at++
			switch {
			case t.kind == 'o' && t.text == "*":
				parts = append(parts, accessPart{star: true})
			case t.kind == 'i':
				parts = append(parts, accessPart{name: t.text})
			default:
				return nil, fmt.Errorf("an unexpected %q after `.`", t.text)
			}
		case p.isOp("["):
			p.at++
			if p.isOp("*") {
				p.at++
				if !p.isOp("]") {
					return nil, errors.New("a `[*` with no `]`")
				}
				p.at++
				parts = append(parts, accessPart{star: true})
				continue
			}
			index, err := p.or()
			if err != nil {
				return nil, err
			}
			if !p.isOp("]") {
				return nil, errors.New("a `[` with no `]`")
			}
			p.at++
			parts = append(parts, accessPart{index: index})
		default:
			if len(parts) == 0 {
				return x, nil
			}
			if reference, ok := x.(referenceNode); ok {
				reference.parts = append(reference.parts, parts...)
				return reference, nil
			}
			return accessNode{x: x, parts: parts}, nil
		}
	}
}

func (p *parser) primary() (node, error) {
	if p.at >= len(p.tokens) {
		return nil, errors.New("an expression that ends early")
	}
	t := p.tokens[p.at]
	p.at++
	switch t.kind {
	case 's', 'n':
		return literalNode{value: t.value}, nil
	case 'i':
		switch t.text {
		case "true":
			return literalNode{value: true}, nil
		case "false":
			return literalNode{value: false}, nil
		case "null":
			return literalNode{value: nil}, nil
		}
		if p.isOp("(") {
			p.at++
			var args []node
			if !p.isOp(")") {
				for {
					arg, err := p.or()
					if err != nil {
						return nil, err
					}
					args = append(args, arg)
					if !p.isOp(",") {
						break
					}
					p.at++
				}
			}
			if !p.isOp(")") {
				return nil, fmt.Errorf("the call %s( has no `)`", t.text)
			}
			p.at++
			return callNode{name: strings.ToLower(t.text), args: args}, nil
		}
		return referenceNode{root: strings.ToLower(t.text)}, nil
	case 'o':
		if t.text == "(" {
			x, err := p.or()
			if err != nil {
				return nil, err
			}
			if !p.isOp(")") {
				return nil, errors.New("a `(` with no `)`")
			}
			p.at++
			return x, nil
		}
	}
	return nil, fmt.Errorf("an unexpected %q", t.text)
}

// callsStatus says whether an expression calls a status function anywhere.
func callsStatus(n node) bool {
	switch x := n.(type) {
	case callNode:
		if slices.Contains([]string{"always", "success", "failure", "cancelled"}, x.name) {
			return true
		}
		return slices.ContainsFunc(x.args, callsStatus)
	case notNode:
		return callsStatus(x.x)
	case binaryNode:
		return callsStatus(x.l) || callsStatus(x.r)
	case accessNode:
		return callsStatus(x.x)
	}
	return false
}

type evaluation struct {
	scope *Scope
	text  string
}

func (e *evaluation) refuse(reason string) error { return &ReadError{e.text, reason} }

func (e *evaluation) eval(n node) (any, error) {
	switch x := n.(type) {
	case literalNode:
		return x.value, nil
	case notNode:
		value, err := e.eval(x.x)
		if err != nil {
			return nil, err
		}
		return !truthy(value), nil
	case binaryNode:
		left, err := e.eval(x.l)
		if err != nil {
			return nil, err
		}
		switch x.op {
		case "&&":
			if !truthy(left) {
				return left, nil
			}
			return e.eval(x.r)
		case "||":
			if truthy(left) {
				return left, nil
			}
			return e.eval(x.r)
		}
		right, err := e.eval(x.r)
		if err != nil {
			return nil, err
		}
		switch x.op {
		case "==":
			return looseEqual(left, right), nil
		case "!=":
			return !looseEqual(left, right), nil
		}
		return compare(x.op, left, right), nil
	case referenceNode:
		return e.reference(x)
	case accessNode:
		value, err := e.eval(x.x)
		if err != nil {
			return nil, err
		}
		return e.access(value, x.parts, "a computed value")
	case callNode:
		return e.call(x)
	}
	return nil, e.refuse(fmt.Sprintf("no evaluation of %T", n))
}

func (e *evaluation) reference(n referenceNode) (any, error) {
	path := []string{n.root}
	for _, part := range n.parts {
		switch {
		case part.star:
			path = append(path, "*")
		case part.index != nil:
			literal, isLiteral := part.index.(literalNode)
			name, isName := literal.value.(string)
			if !isLiteral || !isName {
				return nil, e.refuse(n.root + " is read through an index the selection cannot read before it runs")
			}
			path = append(path, strings.ToLower(name))
		default:
			path = append(path, strings.ToLower(part.name))
		}
	}
	if !readable(path) {
		return nil, e.refuse(strings.Join(path, ".") + " is outside the values a selection reads")
	}
	root, held := lookup(e.scope.Contexts, n.root)
	if !held {
		return nil, e.refuse("the record holds no " + n.root + " context here")
	}
	return e.access(root, n.parts, n.root)
}

// settle reads a Lazy value and refuses an Unheld one, naming where it was read.
func (e *evaluation) settle(value any, at string) (any, error) {
	for {
		switch x := value.(type) {
		case Lazy:
			got, err := x()
			if err != nil {
				return nil, err
			}
			value = got
		case Unheld:
			return nil, e.refuse(fmt.Sprintf("the record does not hold %s (%s)", at, x.What))
		default:
			return value, nil
		}
	}
}

func (e *evaluation) access(value any, parts []accessPart, at string) (any, error) {
	value, err := e.settle(value, at)
	if err != nil {
		return nil, err
	}
	for i, part := range parts {
		if part.star {
			var items []any
			switch x := value.(type) {
			case []any:
				items = x
			case map[string]any:
				for _, key := range sortedKeys(x) {
					items = append(items, x[key])
				}
			case Strict:
				for _, key := range sortedKeys(map[string]any(x)) {
					items = append(items, x[key])
				}
			default:
				return []any{}, nil
			}
			out := make([]any, 0, len(items))
			for _, item := range items {
				got, err := e.access(item, parts[i+1:], at+".*")
				if err != nil {
					return nil, err
				}
				if got != nil {
					out = append(out, got)
				}
			}
			return out, nil
		}
		name := part.name
		if part.index != nil {
			index, err := e.eval(part.index)
			if err != nil {
				return nil, err
			}
			if array, ok := value.([]any); ok {
				f, isNumber := index.(float64)
				if !isNumber || f != math.Trunc(f) || f < 0 || int(f) >= len(array) {
					value = nil
					continue
				}
				at = fmt.Sprintf("%s[%d]", at, int(f))
				if value, err = e.settle(array[int(f)], at); err != nil {
					return nil, err
				}
				continue
			}
			name = toString(index)
		}
		at += "." + name
		switch x := value.(type) {
		case map[string]any:
			got, held := lookup(x, name)
			if !held {
				value = nil
				continue
			}
			value = got
		case Strict:
			got, held := lookup(map[string]any(x), name)
			if !held {
				return nil, e.refuse("the record does not hold " + at)
			}
			value = got
		default:
			value = nil
			continue
		}
		if value, err = e.settle(value, at); err != nil {
			return nil, err
		}
	}
	return value, nil
}

// deep is value with every Lazy member read and every Unheld one refused, as a function that
// reads a whole object or array needs it.
func (e *evaluation) deep(value any, at string) (any, error) {
	value, err := e.settle(value, at)
	if err != nil {
		return nil, err
	}
	switch x := value.(type) {
	case []any:
		out := make([]any, len(x))
		for i, item := range x {
			if out[i], err = e.deep(item, at); err != nil {
				return nil, err
			}
		}
		return out, nil
	case map[string]any:
		return e.deepObject(x, at)
	case Strict:
		return e.deepObject(map[string]any(x), at)
	}
	return value, nil
}

func (e *evaluation) deepObject(object map[string]any, at string) (any, error) {
	out := make(map[string]any, len(object))
	for key, item := range object {
		got, err := e.deep(item, at+"."+key)
		if err != nil {
			return nil, err
		}
		out[key] = got
	}
	return out, nil
}

func (e *evaluation) call(n callNode) (any, error) {
	switch n.name {
	case "always", "success", "failure", "cancelled":
		if len(n.args) != 0 {
			return nil, e.refuse(n.name + "() takes no argument")
		}
		status := e.scope.Status
		switch n.name {
		case "always":
			return true, nil
		case "cancelled":
			return status.Cancelled, nil
		}
		if status.Unknown != "" && !status.Cancelled {
			return nil, e.refuse(status.Unknown)
		}
		if n.name == "success" {
			return !status.Cancelled && status.NeedsSucceeded, nil
		}
		return status.Failed, nil
	}
	args := make([]any, len(n.args))
	for i, arg := range n.args {
		value, err := e.eval(arg)
		if err != nil {
			return nil, err
		}
		args[i] = value
	}
	arity := func(least, most int) error {
		if len(args) < least || len(args) > most {
			return e.refuse(fmt.Sprintf("%s takes %d to %d arguments, not %d", n.name, least, most, len(args)))
		}
		return nil
	}
	switch n.name {
	case "contains":
		if err := arity(2, 2); err != nil {
			return nil, err
		}
		if array, ok := args[0].([]any); ok {
			for _, item := range array {
				value, err := e.settle(item, "an array member")
				if err != nil {
					return nil, err
				}
				if looseEqual(value, args[1]) {
					return true, nil
				}
			}
			return false, nil
		}
		return strings.Contains(strings.ToLower(toString(args[0])), strings.ToLower(toString(args[1]))), nil
	case "startswith", "endswith":
		if err := arity(2, 2); err != nil {
			return nil, err
		}
		subject, affix := strings.ToLower(toString(args[0])), strings.ToLower(toString(args[1]))
		if n.name == "startswith" {
			return strings.HasPrefix(subject, affix), nil
		}
		return strings.HasSuffix(subject, affix), nil
	case "format":
		if err := arity(1, math.MaxInt); err != nil {
			return nil, err
		}
		text, err := format(toString(args[0]), args[1:])
		if err != nil {
			return nil, e.refuse(err.Error())
		}
		return text, nil
	case "join":
		if err := arity(1, 2); err != nil {
			return nil, err
		}
		separator := ","
		if len(args) == 2 {
			separator = toString(args[1])
		}
		array, ok := args[0].([]any)
		if !ok {
			return toString(args[0]), nil
		}
		parts := make([]string, len(array))
		for i, item := range array {
			value, err := e.settle(item, "an array member")
			if err != nil {
				return nil, err
			}
			parts[i] = toString(value)
		}
		return strings.Join(parts, separator), nil
	case "tojson":
		if err := arity(1, 1); err != nil {
			return nil, err
		}
		value, err := e.deep(args[0], "the value toJSON writes")
		if err != nil {
			return nil, err
		}
		var out bytes.Buffer
		encoder := json.NewEncoder(&out)
		encoder.SetEscapeHTML(false)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(value); err != nil {
			return nil, e.refuse("toJSON: " + err.Error())
		}
		return strings.TrimSuffix(out.String(), "\n"), nil
	case "fromjson":
		if err := arity(1, 1); err != nil {
			return nil, err
		}
		var value any
		if err := json.Unmarshal([]byte(toString(args[0])), &value); err != nil {
			return nil, e.refuse("fromJSON reads no JSON: " + err.Error())
		}
		return value, nil
	}
	return nil, e.refuse("the function " + n.name + " is not one a selection evaluates")
}

// format is GitHub's format(): `{N}` is the N-th value as text, `{{` and `}}` a brace each.
func format(template string, values []any) (string, error) {
	var out strings.Builder
	for i := 0; i < len(template); {
		c := template[i]
		switch {
		case c == '{' && i+1 < len(template) && template[i+1] == '{':
			out.WriteByte('{')
			i += 2
		case c == '}' && i+1 < len(template) && template[i+1] == '}':
			out.WriteByte('}')
			i += 2
		case c == '{':
			end := strings.IndexByte(template[i:], '}')
			if end < 0 {
				return "", fmt.Errorf("format of %q holds a `{` with no `}`", template)
			}
			n, err := strconv.Atoi(template[i+1 : i+end])
			if err != nil || n < 0 || n >= len(values) {
				return "", fmt.Errorf("format of %q names %q, which is none of its %d values", template, template[i:i+end+1], len(values))
			}
			out.WriteString(toString(values[n]))
			i += end + 1
		case c == '}':
			return "", fmt.Errorf("format of %q holds a lone `}`", template)
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String(), nil
}

func lookup(object map[string]any, name string) (any, bool) {
	if value, held := object[name]; held {
		return value, true
	}
	for _, key := range sortedKeys(object) {
		if strings.EqualFold(key, name) {
			return object[key], true
		}
	}
	return nil, false
}

func sortedKeys(object map[string]any) []string {
	keys := make([]string, 0, len(object))
	for key := range object {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func truthy(value any) bool {
	switch x := value.(type) {
	case nil:
		return false
	case bool:
		return x
	case float64:
		return x != 0 && !math.IsNaN(x)
	case string:
		return x != ""
	}
	return true
}

func toNumber(value any) float64 {
	switch x := value.(type) {
	case nil:
		return 0
	case bool:
		if x {
			return 1
		}
		return 0
	case float64:
		return x
	case string:
		text := strings.TrimSpace(x)
		if text == "" {
			return 0
		}
		if !numberToken.MatchString(text) || numberToken.FindString(text) != text {
			return math.NaN()
		}
		f, err := parseNumber(text)
		if err != nil {
			return math.NaN()
		}
		return f
	}
	return math.NaN()
}

// toString is a value as GitHub writes it into text: null as nothing, a boolean as true or
// false, a whole number without a fraction.
func toString(value any) string {
	switch x := value.(type) {
	case nil:
		return ""
	case bool:
		if x {
			return "true"
		}
		return "false"
	case float64:
		if math.IsNaN(x) {
			return "NaN"
		}
		if math.IsInf(x, 0) {
			if x > 0 {
				return "Infinity"
			}
			return "-Infinity"
		}
		return strconv.FormatFloat(x, 'f', -1, 64)
	case string:
		return x
	case []any:
		return "Array"
	case map[string]any, Strict:
		return "Object"
	}
	return fmt.Sprint(value)
}

func composite(value any) bool {
	switch value.(type) {
	case []any, map[string]any, Strict:
		return true
	}
	return false
}

// looseEqual is GitHub's ==: values of one type compare as themselves, strings ignoring case,
// an object or an array only with itself, and values of two types as numbers.
func looseEqual(a, b any) bool {
	if composite(a) || composite(b) {
		va, vb := reflect.ValueOf(a), reflect.ValueOf(b)
		return va.Kind() == vb.Kind() && va.Pointer() == vb.Pointer() && va.Len() == vb.Len()
	}
	switch x := a.(type) {
	case nil:
		if b == nil {
			return true
		}
	case bool:
		if y, ok := b.(bool); ok {
			return x == y
		}
	case float64:
		if y, ok := b.(float64); ok {
			return x == y
		}
	case string:
		if y, ok := b.(string); ok {
			return strings.EqualFold(x, y)
		}
	}
	p, q := toNumber(a), toNumber(b)
	return !math.IsNaN(p) && !math.IsNaN(q) && p == q
}

func compare(op string, a, b any) bool {
	order := 0
	x, xString := a.(string)
	y, yString := b.(string)
	if xString && yString {
		order = strings.Compare(strings.ToLower(x), strings.ToLower(y))
	} else {
		p, q := toNumber(a), toNumber(b)
		if math.IsNaN(p) || math.IsNaN(q) {
			return false
		}
		switch {
		case p < q:
			order = -1
		case p > q:
			order = 1
		}
	}
	switch op {
	case "<":
		return order < 0
	case "<=":
		return order <= 0
	case ">":
		return order > 0
	}
	return order >= 0
}
