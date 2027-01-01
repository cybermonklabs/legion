package githubtest

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

var hubGraphToken = regexp.MustCompile(`^(?:[\s,]+|#[^\r\n]*|"""(?:[^"\\]|\\.|"[^"@]|""[^"])*?"""|"(?:[^"\\]|\\.)*"|\.\.\.|[_A-Za-z][_0-9A-Za-z]*|-?[0-9]+(?:\.[0-9]+)?|[!$():={}\[\]@|&])`)

type hubGraphField struct {
	name, key, fragment string
	args                map[string]any
	fields              []hubGraphField
}

type hubGraphParser struct {
	text      string
	token     string
	vars      map[string]any
	fragments map[string][]hubGraphField
	err       error
}

func (p *hubGraphParser) advance() string {
	old := p.token
	p.token = ""
	for p.text != "" && p.err == nil {
		token := hubGraphToken.FindString(p.text)
		if token == "" {
			p.err = fmt.Errorf("invalid GraphQL source")
			break
		}
		p.text = p.text[len(token):]
		if strings.Trim(token, " \t\r\n,") != "" && !strings.HasPrefix(token, "#") {
			p.token = token
			break
		}
	}
	return old
}

func (p *hubGraphParser) take(token string) bool {
	if p.token != token || p.err != nil {
		return false
	}
	p.advance()
	return true
}

func (p *hubGraphParser) require(token string) {
	if !p.take(token) && p.err == nil {
		p.err = fmt.Errorf("expected %q in GraphQL source", token)
	}
}

func (p *hubGraphParser) name() string {
	t := p.token
	if t == "" || !strings.ContainsRune("_abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", rune(t[0])) {
		if p.err == nil {
			p.err = fmt.Errorf("expected a GraphQL name")
		}
		return ""
	}
	return p.advance()
}

func (p *hubGraphParser) value(depth int) any {
	if depth > 64 {
		p.err = fmt.Errorf("GraphQL input nests too deeply")
		return nil
	}
	switch p.token {
	case "$":
		p.advance()
		return p.vars[p.name()]
	case "{":
		p.advance()
		return p.arguments("}", depth+1)
	case "[":
		p.advance()
		list := []any{}
		for p.token != "" && p.err == nil && !p.take("]") {
			list = append(list, p.value(depth+1))
		}
		return list
	case "null":
		p.advance()
		return nil
	case "true", "false":
		return p.advance() == "true"
	case "":
		p.err = fmt.Errorf("expected a GraphQL value")
		return nil
	}
	t := p.advance()
	if body, ok := strings.CutPrefix(t, `"""`); ok {
		return strings.TrimSuffix(body, `"""`)
	}
	if strings.HasPrefix(t, `"`) {
		value, err := strconv.Unquote(t)
		if err != nil {
			p.err = err
		}
		return value
	}
	if n, err := strconv.Atoi(t); err == nil {
		return n
	}
	return t
}

func (p *hubGraphParser) arguments(end string, depth int) map[string]any {
	args := map[string]any{}
	for p.token != "" && p.err == nil && p.token != end {
		name := p.name()
		p.require(":")
		args[name] = p.value(depth + 1)
	}
	p.require(end)
	return args
}

func (p *hubGraphParser) directives() {
	for p.take("@") {
		p.name()
		if p.take("(") {
			p.arguments(")", 0)
		}
	}
}

func (p *hubGraphParser) selections(depth int) []hubGraphField {
	if depth > 64 {
		p.err = fmt.Errorf("GraphQL selections nest too deeply")
		return nil
	}
	p.require("{")
	var fields []hubGraphField
	for p.token != "" && p.err == nil && p.token != "}" {
		if p.take("...") {
			if p.take("on") {
				p.name()
				p.directives()
				fields = append(fields, p.selections(depth+1)...)
			} else {
				fields = append(fields, hubGraphField{fragment: p.name()})
				p.directives()
			}
			continue
		}
		name := p.name()
		field := hubGraphField{name: name, key: name}
		if p.take(":") {
			field.name = p.name()
		}
		if p.take("(") {
			field.args = p.arguments(")", 0)
		}
		p.directives()
		if p.token == "{" {
			field.fields = p.selections(depth + 1)
		}
		fields = append(fields, field)
	}
	p.require("}")
	return fields
}

func (p *hubGraphParser) readType() {
	for p.take("[") {
		names := p.name()
		if names != "" {
			p.take("!")
		}
		p.require("]")
		p.take("!")
		return
	}
	p.name()
	p.take("!")
}

func hubGraphParse(source, operation string, variables map[string]any) ([]hubGraphField, error) {
	p := &hubGraphParser{text: source, fragments: map[string][]hubGraphField{}}
	p.advance()
	var selected []hubGraphField
	operations := 0
	for p.token != "" && p.err == nil {
		p.vars = make(map[string]any, len(variables))
		for name, value := range variables {
			p.vars[name] = value
		}
		name := ""
		switch p.token {
		case "fragment":
			p.advance()
			name := p.name()
			p.require("on")
			p.name()
			p.directives()
			p.fragments[name] = p.selections(0)
			continue
		case "query", "mutation":
			p.advance()
			if p.token != "{" && p.token != "(" && p.token != "@" {
				name = p.name()
			}
			if p.take("(") {
				for p.err == nil && p.token != "" && p.token != ")" {
					p.require("$")
					variable := p.name()
					p.require(":")
					p.readType()
					if p.take("=") {
						value := p.value(0)
						if _, ok := p.vars[variable]; !ok {
							p.vars[variable] = value
						}
					}
					p.directives()
				}
				p.require(")")
			}
			p.directives()
		case "{":
		default:
			return nil, fmt.Errorf("unrecognized GraphQL operation %q", p.token)
		}
		fields := p.selections(0)
		operations++
		if operation == "" || operation == name {
			selected = fields
		}
	}
	if p.err != nil {
		return nil, p.err
	}
	if len(selected) == 0 || (operation == "" && operations != 1) {
		return nil, fmt.Errorf("GraphQL operation %q was not selected", operation)
	}
	remaining := 10000
	return p.expand(selected, 0, &remaining)
}

func (p *hubGraphParser) expand(fields []hubGraphField, depth int, remaining *int) ([]hubGraphField, error) {
	if depth > 64 || *remaining < len(fields) {
		return nil, fmt.Errorf("GraphQL fragments nest too deeply or expand to too many fields")
	}
	*remaining -= len(fields)
	result := make([]hubGraphField, 0, len(fields))
	for _, field := range fields {
		if field.fragment != "" {
			fragment, ok := p.fragments[field.fragment]
			if !ok {
				return nil, fmt.Errorf("unknown GraphQL fragment %q", field.fragment)
			}
			more, err := p.expand(fragment, depth+1, remaining)
			if err != nil {
				return nil, err
			}
			result = append(result, more...)
			continue
		}
		children, err := p.expand(field.fields, depth+1, remaining)
		if err != nil {
			return nil, err
		}
		field.fields = children
		result = append(result, field)
	}
	return result, nil
}
