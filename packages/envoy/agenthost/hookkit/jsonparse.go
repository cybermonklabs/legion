package hookkit

import (
	"errors"
	"fmt"
	"unicode/utf8"
)

// jscError is the message JavaScriptCore's JSON.parse gives for raw, which encoding/json refused.
func jscError(raw []byte) error {
	p := &jscParser{raw: raw}
	p.next()
	if p.err == "" {
		p.value()
	}
	if p.err == "" {
		p.err = "Unable to parse JSON string"
	}
	return errors.New("JSON Parse error: " + p.err)
}

type tokKind int

const (
	tokEnd tokKind = iota
	tokLBrace
	tokRBrace
	tokLBracket
	tokRBracket
	tokColon
	tokComma
	tokString
	tokNumber
	tokLiteral
	tokIdentifier
	tokError
)

type jscToken struct {
	kind tokKind
	text string
}

type jscParser struct {
	raw []byte
	at  int
	tok jscToken
	err string
}

func (p *jscParser) fail(message string) {
	if p.err == "" {
		p.err = message
	}
}

func isJSONSpace(c byte) bool { return c == ' ' || c == '\t' || c == '\n' || c == '\r' }

func isIdentStart(c byte) bool {
	return c == '_' || c == '$' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isIdentPart(c byte) bool { return isIdentStart(c) || (c >= '0' && c <= '9') }

func isHex(c byte) bool {
	return (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
}

func (p *jscParser) next() {
	for p.at < len(p.raw) && isJSONSpace(p.raw[p.at]) {
		p.at++
	}
	if p.at >= len(p.raw) {
		p.tok = jscToken{kind: tokEnd}
		return
	}
	c := p.raw[p.at]
	single := map[byte]tokKind{'{': tokLBrace, '}': tokRBrace, '[': tokLBracket, ']': tokRBracket, ':': tokColon, ',': tokComma}
	if kind, ok := single[c]; ok {
		p.at++
		p.tok = jscToken{kind: kind, text: string(c)}
		return
	}
	switch {
	case c == '"':
		p.lexString()
	case c == '-' || (c >= '0' && c <= '9'):
		p.lexNumber()
	case isIdentStart(c):
		start := p.at
		for p.at < len(p.raw) && isIdentPart(p.raw[p.at]) {
			p.at++
		}
		word := string(p.raw[start:p.at])
		if word == "true" || word == "false" || word == "null" {
			p.tok = jscToken{kind: tokLiteral, text: word}
		} else {
			p.tok = jscToken{kind: tokIdentifier, text: word}
		}
	default:
		p.tok = jscToken{kind: tokError}
		r, _ := utf8.DecodeRune(p.raw[p.at:])
		p.fail(fmt.Sprintf("Unrecognized token '%s'", string(r)))
	}
}

func (p *jscParser) lexString() {
	p.at++
	for p.at < len(p.raw) {
		c := p.raw[p.at]
		switch {
		case c == '"':
			p.at++
			p.tok = jscToken{kind: tokString}
			return
		case c == '\\':
			p.at++
			if p.at >= len(p.raw) {
				p.tok = jscToken{kind: tokError}
				p.fail("Unterminated string")
				return
			}
			e := p.raw[p.at]
			switch e {
			case '"', '\\', '/', 'b', 'f', 'n', 'r', 't':
				p.at++
			case 'u':
				if p.at+4 >= len(p.raw) {
					p.tok = jscToken{kind: tokError}
					p.fail(`"\u" must be followed by 4 hex digits`)
					return
				}
				for i := 1; i <= 4; i++ {
					if !isHex(p.raw[p.at+i]) {
						p.tok = jscToken{kind: tokError}
						p.fail(`"\u" must be followed by 4 hex digits`)
						return
					}
				}
				p.at += 5
			default:
				p.tok = jscToken{kind: tokError}
				p.fail("Invalid escape character " + string(rune(e)))
				return
			}
		case c < 0x20:
			p.tok = jscToken{kind: tokError}
			p.fail("Unterminated string")
			return
		default:
			p.at++
		}
	}
	p.tok = jscToken{kind: tokError}
	p.fail("Unterminated string")
}

func (p *jscParser) digits() int {
	start := p.at
	for p.at < len(p.raw) && p.raw[p.at] >= '0' && p.raw[p.at] <= '9' {
		p.at++
	}
	return p.at - start
}

func (p *jscParser) lexNumber() {
	if p.raw[p.at] == '-' {
		p.at++
	}
	switch {
	case p.at < len(p.raw) && p.raw[p.at] == '0':
		p.at++
	case p.digits() == 0:
		p.tok = jscToken{kind: tokError}
		p.fail("Invalid number")
		return
	}
	if p.at < len(p.raw) && p.raw[p.at] == '.' {
		p.at++
		if p.digits() == 0 {
			p.tok = jscToken{kind: tokError}
			p.fail("Invalid digits after decimal point")
			return
		}
	}
	if p.at < len(p.raw) && (p.raw[p.at] == 'e' || p.raw[p.at] == 'E') {
		p.at++
		if p.at < len(p.raw) && (p.raw[p.at] == '+' || p.raw[p.at] == '-') {
			p.at++
		}
		if p.digits() == 0 {
			p.tok = jscToken{kind: tokError}
			p.fail("Exponent symbols should be followed by an optional '+' or '-' and then by at least one number")
			return
		}
	}
	p.tok = jscToken{kind: tokNumber}
}

func (p *jscParser) unexpected() {
	switch p.tok.kind {
	case tokEnd:
		p.fail("Unexpected EOF")
	case tokIdentifier:
		p.fail(fmt.Sprintf("Unexpected identifier %q", p.tok.text))
	case tokError:
	default:
		p.fail(fmt.Sprintf("Unexpected token '%s'", p.tok.text))
	}
}

func (p *jscParser) value() {
	if p.err != "" {
		return
	}
	switch p.tok.kind {
	case tokString, tokNumber, tokLiteral:
		p.next()
	case tokLBracket:
		p.array()
	case tokLBrace:
		p.object()
	default:
		p.unexpected()
	}
}

func (p *jscParser) array() {
	p.next()
	if p.tok.kind == tokRBracket {
		p.next()
		return
	}
	for p.err == "" {
		p.value()
		if p.err != "" {
			return
		}
		switch p.tok.kind {
		case tokRBracket:
			p.next()
			return
		case tokComma:
			p.next()
			if p.tok.kind == tokRBracket {
				p.fail("Unexpected comma at the end of array expression")
				return
			}
		case tokError:
			return
		default:
			p.fail("Expected ']'")
			return
		}
	}
}

func (p *jscParser) object() {
	p.next()
	if p.tok.kind == tokRBrace {
		p.next()
		return
	}
	first := true
	for p.err == "" {
		if p.tok.kind != tokString {
			if p.tok.kind == tokError {
				return
			}
			if first {
				p.fail("Expected '}'")
			} else {
				p.fail("Property name must be a string literal")
			}
			return
		}
		first = false
		p.next()
		if p.tok.kind != tokColon {
			if p.tok.kind != tokError {
				p.fail("Expected ':' before value in object property definition")
			}
			return
		}
		p.next()
		p.value()
		if p.err != "" {
			return
		}
		switch p.tok.kind {
		case tokRBrace:
			p.next()
			return
		case tokComma:
			p.next()
		case tokError:
			return
		default:
			p.fail("Expected '}'")
			return
		}
	}
}
