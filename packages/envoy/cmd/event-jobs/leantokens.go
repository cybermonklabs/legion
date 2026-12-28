package main

import (
	"bytes"
	_ "embed"
	"slices"
	"strings"
	"sync"
	"unicode/utf8"
)

//go:embed leantokens.txt
var leanTokenList string

var leanTokens = sync.OnceValue(func() map[rune][][]byte {
	tokens := map[rune][][]byte{}
	for line := range strings.Lines(leanTokenList) {
		if token := strings.TrimSpace(line); !strings.HasPrefix(token, "# ") {
			first, _ := utf8.DecodeRuneInString(token)
			tokens[first] = append(tokens[first], []byte(token))
		}
	}
	return tokens
})

func leanTokenIsListed(token string) bool {
	first, _ := utf8.DecodeRuneInString(token)
	return slices.ContainsFunc(leanTokens()[first], func(listed []byte) bool { return string(listed) == token })
}

func (l *leanLexer) crossesLeanToken(first int) bool {
	if l.inLeanToken {
		return false
	}
	start, _ := utf8.DecodeRune(l.rest)
	width := first
	for _, token := range leanTokens()[start] {
		if len(token) > width && bytes.HasPrefix(l.rest, token) {
			width = len(token)
		}
	}
	if width == first {
		return false
	}
	inside := *l
	inside.openBraces, inside.inLeanToken = nil, true
	read := 0
	for read < width {
		read += len(inside.next(false).text)
	}
	return read != width
}

func leanTokenEndsAlone(token string) bool {
	if token == "" || strings.Contains(token, "«") || strings.Contains(token, "@[") {
		return false
	}
	lexer := leanLexer{rest: []byte(token), inLeanToken: true}
	var last leanToken
	for parts := 0; ; parts++ {
		part := lexer.next(false)
		switch part.kind {
		case leanEnd:
			return parts == 1 || !last.isName() && !leanDigit(last.text[0]) && !leanOpensLongerToken(token)
		case leanOther, leanName, leanDot, leanPipeDot, leanBar, leanMinus, leanListStart, leanCloseBracket, leanArrow, leanDefine:
			if part.text[0] == '\'' || part.text[0] == '`' {
				return false
			}
		default:
			return false
		}
		last = part
	}
}

func leanOpensLongerToken(token string) bool {
	opens := func(longer string) bool {
		for width := 1; width < min(len(longer), len(token)); width++ {
			if strings.HasSuffix(token, longer[:width]) {
				return true
			}
		}
		return false
	}
	for _, operator := range leanOperators {
		if operator.kind != leanArrow && operator.kind != leanDefine && opens(operator.text) {
			return true
		}
	}
	return opens("--") || opens("/-")
}
