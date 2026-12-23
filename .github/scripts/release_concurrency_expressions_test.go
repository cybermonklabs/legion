package release_test

import (
	"encoding/json"
	"fmt"
	"math"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

type object = map[string]any

var (
	exprLex         = regexp.MustCompile(`^(?:('(?:[^']|'')*')|(-?(?:0[xX][0-9a-fA-F]+|[0-9]+(?:\.[0-9]+)?(?:[eE][+-]?[0-9]+)?))|([A-Za-z_][A-Za-z0-9_-]*)|(==|!=|&&|\|\||<=|>=|[!<>()\[\],.]))`)
	modelledContext = regexp.MustCompile(`(?i)^(?:github\.(?:event_name|ref|ref_name|sha|run_id|repository|workflow|actor|token|event\.(?:action|context|state|sha|sender\.id|repository\.default_branch|workflow_run\.(?:id|path|event|head_branch|head_sha|conclusion|head_repository\.full_name)))|vars\.LEGION_FULL_SUITE_(?:STATUS_ACTOR_ID|CUTOVER_SHA|RECEIPT_ORIGIN)|inputs\.[\w-]+|(?:needs|steps|jobs)\.[\w-]+\.(?:result|outcome|outputs(?:\.[\w-]+)?))$`)
	numericText     = regexp.MustCompile(`^[+-]?(?:[0-9]+(?:\.[0-9]*)?|\.[0-9]+)(?:[eE][+-]?[0-9]+)?$`)
	formatPart      = regexp.MustCompile(`\{\{|\}\}|\{([0-9]+)\}|[{}]`)
)

type exprToken struct {
	kind int
	text string
}

type evaluator struct {
	context           object
	failed, cancelled bool
}

type exprParser struct {
	evaluator
	tokens     []exprToken
	at         int
	err        error
	usesStatus bool
}

func (e evaluator) evaluate(text string) (any, bool, error) {
	p := exprParser{evaluator: e}
	for rest := strings.TrimSpace(text); rest != ""; {
		m := exprLex.FindStringSubmatch(rest)
		if m == nil {
			return nil, false, fmt.Errorf("cannot tokenize %q", rest)
		}
		for kind, value := range m[1:] {
			if value != "" {
				p.tokens = append(p.tokens, exprToken{kind + 1, value})
				break
			}
		}
		rest = strings.TrimSpace(rest[len(m[0]):])
	}
	value := p.expression(1)
	if p.peek() != "" {
		p.refuse("unexpected token %q", p.peek())
	}
	return value, p.usesStatus, p.err
}

func (p *exprParser) refuse(format string, args ...any) {
	if p.err == nil {
		p.err = fmt.Errorf(format, args...)
	}
}

func (p *exprParser) peek() string {
	if p.at == len(p.tokens) {
		return ""
	}
	return p.tokens[p.at].text
}

func (p *exprParser) take() exprToken {
	if p.at == len(p.tokens) {
		p.refuse("unexpected end of expression")
		return exprToken{}
	}
	tok := p.tokens[p.at]
	p.at++
	return tok
}

func (p *exprParser) expect(text string) {
	if tok := p.take(); tok.text != text {
		p.refuse("expected %q, got %q", text, tok.text)
	}
}

var precedence = map[string]int{"||": 1, "&&": 2, "==": 3, "!=": 3, "<": 4, "<=": 4, ">": 4, ">=": 4}

func (p *exprParser) expression(minimum int) any {
	left := p.primary()
	for p.err == nil && precedence[p.peek()] >= minimum {
		op := p.take().text
		// Read both operands so an unmodelled reference cannot hide behind a fixture value.
		right := p.expression(precedence[op] + 1)
		switch op {
		case "||":
			if !truthy(left) {
				left = right
			}
		case "&&":
			if truthy(left) {
				left = right
			}
		case "==":
			left = expressionEqual(left, right)
		case "!=":
			left = !expressionEqual(left, right)
		default:
			left = ordered(left, right, op)
		}
	}
	return left
}

func (p *exprParser) primary() any {
	tok := p.take()
	if tok.text == "!" {
		return !truthy(p.primary())
	}
	var value any
	switch {
	case tok.text == "(":
		value = p.expression(1)
		p.expect(")")
	case tok.kind == 1:
		value = strings.ReplaceAll(tok.text[1:len(tok.text)-1], "''", "'")
	case tok.kind == 2:
		value = number(tok.text)
	case tok.kind == 3:
		switch name := strings.ToLower(tok.text); name {
		case "true":
			value = true
		case "false":
			value = false
		case "null":
			value = nil
		default:
			if p.peek() == "(" {
				value = p.call(name)
			} else {
				return p.reference(name)
			}
		}
	default:
		p.refuse("unexpected token %q", tok.text)
	}
	for p.err == nil && (p.peek() == "." || p.peek() == "[") {
		value, _ = property(value, p.index())
	}
	return value
}

func (p *exprParser) index() any {
	if p.take().text == "." {
		key := p.take()
		if key.kind != 3 {
			p.refuse("expected property name, got %q", key.text)
		}
		return key.text
	}
	key := p.expression(1)
	p.expect("]")
	return key
}

func (p *exprParser) reference(root string) any {
	parts := []string{root}
	for p.err == nil && (p.peek() == "." || p.peek() == "[") {
		key, ok := p.index().(string)
		if !ok || key == "" || strings.Contains(key, ".") {
			p.refuse("invalid property of context %s: %q", root, key)
		}
		parts = append(parts, key)
	}
	path := strings.Join(parts, ".")
	if !modelledContext.MatchString(path) {
		p.refuse("unmodelled context %s", path)
		return nil
	}
	var value any = p.context
	for i, key := range parts {
		v, ok := property(value, key)
		if !ok {
			if i == 3 && len(parts) == 4 && strings.EqualFold(parts[2], "outputs") {
				return ""
			}
			p.refuse("unmodelled context value %s", path)
			return nil
		}
		value = v
	}
	return value
}

func property(value, key any) (any, bool) {
	switch value := value.(type) {
	case object:
		name := expressionText(key)
		if v, ok := value[name]; ok {
			return v, true
		}
		for k, v := range value {
			if strings.EqualFold(k, name) {
				return v, true
			}
		}
	case []any:
		if i, ok := key.(float64); ok && i >= 0 && i < float64(len(value)) {
			return value[int(i)], true
		}
	}
	return nil, false
}

func (p *exprParser) call(name string) any {
	p.expect("(")
	var args []any
	if p.peek() != ")" {
		for {
			args = append(args, p.expression(1))
			if p.err != nil || p.peek() != "," {
				break
			}
			p.take()
		}
	}
	p.expect(")")
	switch name {
	case "always", "success", "failure", "cancelled":
		if len(args) == 0 {
			p.usesStatus = true
			return name == "always" || name == "success" && !p.failed && !p.cancelled || name == "failure" && p.failed || name == "cancelled" && p.cancelled
		}
	case "contains", "startswith":
		if len(args) == 2 {
			if values, ok := args[0].([]any); ok && name == "contains" {
				for _, v := range values {
					if expressionEqual(v, args[1]) {
						return true
					}
				}
				return false
			}
			if collection(args[0]) || collection(args[1]) {
				return false
			}
			a, b := strings.ToLower(expressionText(args[0])), strings.ToLower(expressionText(args[1]))
			if name == "contains" {
				return strings.Contains(a, b)
			}
			return strings.HasPrefix(a, b)
		}
	case "fromjson":
		if len(args) == 1 {
			var value any
			if err := json.Unmarshal([]byte(expressionText(args[0])), &value); err != nil {
				p.refuse("fromJSON: %v", err)
			}
			return value
		}
	case "tojson":
		if len(args) == 1 {
			data, err := json.MarshalIndent(args[0], "", "  ")
			if err != nil {
				p.refuse("toJSON: %v", err)
			}
			return string(data)
		}
	case "format":
		if len(args) > 0 {
			return formatPart.ReplaceAllStringFunc(expressionText(args[0]), func(part string) string {
				if part == "{{" || part == "}}" {
					return part[:1]
				}
				if len(part) > 2 {
					if i, err := strconv.Atoi(part[1 : len(part)-1]); err == nil && i < len(args)-1 {
						return expressionText(args[i+1])
					}
				}
				p.refuse("format: invalid placeholder %q", part)
				return ""
			})
		}
	}
	p.refuse("unmodelled function %s with %d arguments", name, len(args))
	return nil
}

func number(value any) float64 {
	switch value := value.(type) {
	case nil:
		return 0
	case bool:
		if value {
			return 1
		}
		return 0
	case int:
		return float64(value)
	case int64:
		return float64(value)
	case float64:
		return value
	case string:
		s := strings.TrimSpace(value)
		if s == "" {
			return 0
		}
		if numericText.MatchString(s) || s == "Infinity" || s == "-Infinity" {
			n, _ := strconv.ParseFloat(s, 64)
			return n
		}
		sign := float64(1)
		if strings.HasPrefix(s, "-") {
			sign = -1
			s = s[1:]
		}
		if len(s) > 2 && (s[:2] == "0x" || s[:2] == "0X" || s[:2] == "0o") {
			base := 16
			if s[1] == 'o' {
				base = 8
			}
			if n, err := strconv.ParseUint(s[2:], base, 32); err == nil {
				return sign * float64(int32(n))
			}
		}
	}
	return math.NaN()
}

func truthy(value any) bool {
	switch v := value.(type) {
	case string:
		return v != ""
	case object, []any:
		return true
	default:
		n := number(v)
		return n != 0 && !math.IsNaN(n)
	}
}

func collection(v any) bool {
	switch v.(type) {
	case object, []any:
		return true
	}
	return false
}

func expressionEqual(a, b any) bool {
	if collection(a) || collection(b) {
		return reflect.TypeOf(a) == reflect.TypeOf(b) && reflect.ValueOf(a).UnsafePointer() == reflect.ValueOf(b).UnsafePointer()
	}
	if s, ok := a.(string); ok {
		if t, ok := b.(string); ok {
			return strings.EqualFold(s, t)
		}
	}
	return number(a) == number(b)
}

func ordered(a, b any, op string) bool {
	if s, ok := a.(string); ok {
		if t, ok := b.(string); ok {
			return ordered(strings.Compare(strings.ToLower(s), strings.ToLower(t)), 0, op)
		}
	}
	x, y := number(a), number(b)
	switch op {
	case "<":
		return x < y
	case "<=":
		return x <= y
	case ">":
		return x > y
	default:
		return x >= y
	}
}

func expressionText(v any) string {
	if v == nil {
		return ""
	}
	if n, ok := v.(float64); ok {
		if math.Trunc(n) == n {
			return strconv.FormatFloat(n, 'f', 0, 64)
		}
		return strconv.FormatFloat(n, 'g', -1, 64)
	}
	return fmt.Sprint(v)
}

func expressionEnd(text string) int {
	quoted := false
	for i := 0; i+1 < len(text); i++ {
		if text[i] == '\'' {
			quoted = !quoted
		}
		if !quoted && text[i:i+2] == "}}" {
			return i
		}
	}
	return -1
}

func interpolate(t *testing.T, raw any, e evaluator) any {
	t.Helper()
	text, ok := raw.(string)
	if !ok {
		return raw
	}
	var out strings.Builder
	for rest := text; ; {
		at := strings.Index(rest, "${{")
		if at < 0 {
			out.WriteString(rest)
			return out.String()
		}
		body := rest[at+3:]
		end := expressionEnd(body)
		if end < 0 {
			t.Fatalf("unclosed expression in %q", text)
		}
		value, _, err := e.evaluate(body[:end])
		if err != nil {
			t.Fatalf("expression in %q: %v", text, err)
		}
		if rest == text && strings.TrimSpace(rest[:at]) == "" && strings.TrimSpace(body[end+2:]) == "" {
			return value
		}
		out.WriteString(rest[:at])
		out.WriteString(expressionText(value))
		rest = body[end+2:]
	}
}

func condition(t *testing.T, raw any, e evaluator) bool {
	t.Helper()
	defaultStatus := !e.failed && !e.cancelled
	switch raw := raw.(type) {
	case nil:
		return defaultStatus
	case bool:
		return defaultStatus && raw
	case string:
		text := strings.TrimSpace(raw)
		if strings.HasPrefix(text, "${{") && strings.HasSuffix(text, "}}") {
			text = text[3 : len(text)-2]
		}
		value, status, err := e.evaluate(text)
		if err != nil {
			t.Fatalf("condition %q: %v", raw, err)
		}
		return (defaultStatus || status) && truthy(value)
	default:
		t.Fatalf("invalid if condition %v", raw)
		return false
	}
}

func checkReplayExpressions(t *testing.T) {
	e := evaluator{context: object{
		"github": object{"ref": "refs/heads/main", "run_id": "42"},
		"steps":  object{"pin": object{"outputs": object{}}},
	}, failed: true}
	for _, tc := range []struct {
		expression string
		expected   any
	}{
		{`github['REF'] == 'REFS/HEADS/MAIN' && format('release-{{{0}}}', github.run_id) || 'nope'`, "release-{42}"},
		{`fromJSON(toJSON(fromJSON('[{"name":"Build"}]')))[0].name`, "Build"},
		{`contains(fromJSON('["Build","Test"]'), 'test') && startsWith(123, '12')`, true},
		{`false == '0' && 2 >= '2' && 'b' > 'A' && steps.pin.outputs.release_sha == ''`, true},
		{`always() && failure() && !success() && !cancelled()`, true},
	} {
		got, _, err := e.evaluate(tc.expression)
		if err != nil {
			t.Fatalf("%s: %v", tc.expression, err)
		}
		want(t, tc.expression, got, tc.expected)
	}
	for _, tc := range []struct{ expression, diagnostic string }{
		{`true || mystery()`, "unmodelled function mystery"},
		{`false && github.event.issue.number`, "unmodelled context"},
		{`github['event_name']`, "unmodelled context value"},
		{`github.ref ==`, "unexpected end"},
		{`fromJSON('x')`, "fromJSON:"},
		{`format('{1}', 'one')`, "invalid placeholder"},
	} {
		_, _, err := e.evaluate(tc.expression)
		if err == nil || !strings.Contains(err.Error(), tc.diagnostic) {
			t.Errorf("%s: got %v, want %s", tc.expression, err, tc.diagnostic)
		}
	}
	want(t, "embedded expressions", interpolate(t, `prefix-${{ 'it''s }}' }}-${{ github.run_id }}`, e), any("prefix-it's }}-42"))
	want(t, "implicit success condition", condition(t, `true`, e), false)
	want(t, "explicit cancellation condition", condition(t, `cancelled()`, evaluator{cancelled: true}), true)
	defaults := workflowInputs(t, map[string]inputSpec{
		"label": {Type: "string"}, "publish": {Type: "boolean", Default: true},
		"skip": {Type: "boolean"}, "attempt": {Type: "number"},
	}, nil, nil)
	want(t, "default label", defaults["label"], any(""))
	want(t, "explicit boolean default", defaults["publish"], any(true))
	want(t, "implicit boolean default", defaults["skip"], any(false))
	want(t, "implicit number default", defaults["attempt"], any(0))
}
