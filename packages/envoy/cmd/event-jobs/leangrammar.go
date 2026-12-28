package main

import (
	"bytes"
	"strings"
)

var leanRawParsers = map[string]bool{
	"rawIdent": true, "rawIdentFn": true, "rawIdentNoAntiquot": true, "rawCh": true, "rawFn": true, "rawSymbol": true, "rawTermBody": true,
}

var leanParserTypes = map[string]bool{
	"TrailingParser": true, "ParserFn": true, "TokenFn": true, "TokenParserFn": true, "ParserDescr": true, "TrailingParserDescr": true,
}

var leanParserRegistries = [][]byte{
	[]byte("addParser"), []byte("addToken"), []byte("registerParser"), []byte("registerBuiltinParser"), []byte("registerAlias"),
	[]byte("parserExtension"), []byte("ParserExtension"), []byte("parserAliases"), []byte("Html.Syntax"), []byte("Doc.Parser"),
}

var (
	leanTypeStarts     = map[string]bool{":": true, "→": true, ">": true, ":=": true}
	leanCommandAttach  = map[string]bool{"local": true, "scoped": true, "in": true}
	leanGrammarOptions = map[string]bool{"name": true, "priority": true, "kind": true}
	leanOwnAtoms       = map[string]bool{"//": true, "<-": true}
)

type leanGrammar struct {
	raw           bool
	interpolators []string

	command     string
	declaration []leanToken
	last        leanToken
	modifies    bool
	maybeParser bool
}

func (g *leanGrammar) read(token leanToken) {
	if g.maybeParser {
		takesArgument := !token.opensLine && (token.isName() || strings.Contains("(_⟨", string(token.text)) && token.kind == leanOther)
		g.maybeParser, g.raw = false, g.raw || !takesArgument
	}
	if g.command != "" && (token.opensLine || token.kind == leanEnd || token.kind == leanGrammarCommand && token.beginsLine) {
		g.declare(g.command == "syntax")
	}
	switch {
	case token.kind == leanRaw || token.addsParser(g.last):
		g.raw = true
	case token.kind == leanGrammarCommand && !token.inAttribute:
		starts := token.beginsLine && g.last.kind != leanBar || leanCommandAttach[string(g.last.text)]
		if g.last.kind == leanModifier {
			starts = g.modifies
		}
		g.raw = g.raw || !starts || g.command != ""
		g.command, g.declaration = string(token.text), nil
	case g.command != "" && g.command != "syntax" && token.kind == leanArrow:
		g.declare(true)
	case g.command != "":
		g.declaration = append(g.declaration, token)
	case string(leanLastPart(token.text)) == "Parser":
		g.maybeParser = leanTypeStarts[string(g.last.text)]
	}
	if token.kind == leanModifier || token.inAttribute || string(token.text) == "@[" {
		g.modifies = g.modifies || token.beginsLine && g.last.kind != leanBar
	} else {
		g.modifies = false
	}
	g.last = token
}

func (g *leanGrammar) declare(ended bool) {
	command, tokens := g.command, g.declaration
	g.command, g.declaration = "", nil
	abbreviates := command == "syntax" && len(tokens) > 1 && tokens[1].kind == leanDefine
	if n := len(tokens); command == "syntax" && !abbreviates {
		ended = ended && n > 2 && string(tokens[n-2].text) == ":" && tokens[n-1].isName()
	}
	g.raw = g.raw || !ended
	interpolates := false
	for _, token := range tokens {
		switch {
		case token.kind == leanString:
			atom, plain := leanAtom(token)
			g.raw = g.raw || !plain || !leanLexesAlone(atom)
		case string(token.text) == "$":
			g.raw = true
		case string(leanLastPart(token.text)) == "interpolatedStr":
			interpolates = true
		}
	}
	if !interpolates {
		return
	}
	word, exact := leanLeadingWord(tokens)
	if exact {
		g.interpolators = append(g.interpolators, word)
	} else {
		g.raw = true
	}
}

func leanLeadingWord(tokens []leanToken) (word string, exact bool) {
	i := 0
	is := func(text string) bool { return i < len(tokens) && string(tokens[i].text) == text }
	if is(":") {
		for i++; i < len(tokens) && (tokens[i].isName() || leanNameRest(rune(tokens[i].text[0]))); i++ {
		}
	}
	for is("(") && i+2 < len(tokens) && leanGrammarOptions[string(tokens[i+1].text)] && tokens[i+2].kind == leanDefine {
		for i < len(tokens) && !is(")") {
			i++
		}
		i++
	}
	if is("&") {
		i++
	}
	if i >= len(tokens) || tokens[i].kind != leanString {
		return "", false
	}
	atom, plain := leanAtom(tokens[i])
	width, closed := leanNameWidth([]byte(atom))
	return atom, plain && closed && width > 0 && width == len(atom)
}

func leanAtom(token leanToken) (atom string, plain bool) {
	quoted := strings.ReplaceAll(string(token.text), `\\`, "\x00")
	if len(quoted) < 2 || quoted[len(quoted)-1] != '"' || strings.Contains(quoted, `\`) {
		return "", false
	}
	return strings.ReplaceAll(strings.TrimSpace(quoted[1:len(quoted)-1]), "\x00", `\`), true
}

func leanLexesAlone(atom string) bool {
	if leanOwnAtoms[atom] {
		return true
	}
	if atom == "" || strings.Contains(atom, "«") || strings.Contains(atom, "@[") {
		return false
	}
	lexer := leanLexer{rest: []byte(atom)}
	var last leanToken
	for tokens := 0; ; tokens++ {
		token := lexer.next(false)
		switch token.kind {
		case leanEnd:
			end := last.text[len(last.text)-1]
			return tokens == 1 || end != '-' && end != '/' && (last.kind != leanDot || len(last.text) > 1)
		case leanOther, leanName, leanDot, leanPipeDot, leanBar, leanMinus, leanListStart, leanCloseBracket, leanArrow, leanDefine:
			if token.text[0] == '\'' || token.text[0] == '`' {
				return false
			}
		default:
			return false
		}
		last = token
	}
}

func (t leanToken) isName() bool {
	width, closed := leanNameWidth(t.text)
	return closed && width > 0 && width == len(t.text)
}

func (t leanToken) addsParser(last leanToken) bool {
	if t.kind != leanName {
		return false
	}
	name := leanPlainName(t.text)
	if leanParserTypes[string(leanLastPart(name))] {
		return true
	}
	if bytes.HasSuffix(name, []byte("_parser")) && (t.inAttribute || last.kind == leanListStart) && bytes.IndexByte(name, '.') < 0 {
		return true
	}
	for _, registry := range leanParserRegistries {
		if bytes.Contains(name, registry) {
			return true
		}
	}
	return false
}
