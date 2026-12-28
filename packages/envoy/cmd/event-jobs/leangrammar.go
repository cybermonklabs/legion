package main

import (
	"bytes"
	"strings"
)

var (
	leanTypeStarts     = map[string]bool{":": true, "→": true, ">": true, ":=": true}
	leanCommandAttach  = map[string]bool{"local": true, "scoped": true, "in": true}
	leanGrammarOptions = map[string]bool{"name": true, "priority": true, "kind": true}
	leanOwnAtoms       = map[string]bool{"//": true, "<-": true}
)

type leanQuotationParsers uint8

var leanQuotationParserNames = map[string]leanQuotationParsers{
	"app":       1 << 0,
	"paren":     1 << 1,
	"simpLemma": 1 << 2,
}

type leanGrammar struct {
	raw           bool
	rewrites      bool
	interpolators []string

	command       string
	declaration   []leanToken
	last          leanToken
	modifies      bool
	parsers       leanParserScope
	startsType    bool
	parserType    string
	quotationOpen bool
	quotedParsers leanQuotationParsers
	namedParsers  leanQuotationParsers
}

func (g *leanGrammar) read(token leanToken, rest []byte) {
	atQuotationStart := g.quotationOpen
	g.quotationOpen = string(token.text) == "(" && !token.beginsLine &&
		token.column == g.last.column+len(g.last.text) && (string(g.last.text) == "`" || string(g.last.text) == "``")
	g.parserType = ""
	if g.last.kind == leanAttributeRegistration {
		if !token.beginsLine && token.isName() && !bytes.Contains(token.text, []byte("«")) {
			g.rewrites = g.rewrites || g.rewritesPlaceholder(token)
			g.raw = g.raw || !leanAttributeAtomsAreSafe(string(g.last.text), string(token.text))
			g.last = token
			return
		}
		g.raw = true
	}
	if g.command != "" && (token.opensLine || token.kind == leanEnd || token.kind == leanGrammarCommand && token.beginsLine) {
		g.declare(g.command == "syntax")
	}
	switch {
	case g.parsers.refers(token, g.last, rest, g.command != "") || token.kind == leanRaw:
		var parser leanQuotationParsers
		if atQuotationStart {
			parser = g.parserQuotationCategory(token, rest)
		}
		g.quotedParsers |= parser
		g.raw = g.raw || parser == 0
	case (token.kind == leanGrammarCommand || token.kind == leanAttributeRegistration) && !token.inAttribute:
		starts := token.beginsLine && g.last.kind != leanBar || leanCommandAttach[string(g.last.text)]
		if g.last.kind == leanModifier {
			starts = g.modifies
		}
		g.raw = g.raw || !starts || g.command != ""
		if token.kind == leanGrammarCommand {
			g.command, g.declaration = string(token.text), nil
		}
	case token.kind == leanAttributeRegistration:
		g.raw = true
	case g.command != "" && g.command != "syntax" && token.kind == leanArrow:
		g.declare(true)
	case g.command != "":
		g.declaration = append(g.declaration, token)
	case g.startsType && token.kind == leanName && string(leanLastPart(token.text)) == "Parser":
		g.parserType = string(leanPlainName(token.text))
	}
	g.startsType = leanTypeStarts[string(token.text)] || g.startsType && string(token.text) == "("
	g.rewrites = g.rewrites || g.rewritesPlaceholder(token)
	if token.kind == leanModifier || token.inAttribute || string(token.text) == "@[" {
		g.modifies = g.modifies || token.beginsLine && g.last.kind != leanBar
	} else {
		g.modifies = false
	}
	g.last = token
}

func (g *leanGrammar) parserQuotationCategory(token leanToken, rest []byte) leanQuotationParsers {
	if token.kind != leanName || g.rewritesPlaceholder(token) {
		return 0
	}
	name := strings.TrimPrefix(string(leanPlainName(token.text)), "_root_.")
	// These toolchain parsers use the ordinary token table. A repository
	// syntax declaration with the same final name can shadow them.
	switch name {
	case "Lean.Parser.Term.app", "Lean.Parser.Term.paren", "Lean.Parser.Tactic.simpLemma":
	default:
		return 0
	}
	lexer := leanLexer{rest: rest}
	separator, _, _ := lexer.word()
	if separator != "|" || bytes.HasPrefix(lexer.rest, []byte(">")) {
		return 0
	}
	return leanQuotationParserNames[string(leanLastPart([]byte(name)))]
}

func (g *leanGrammar) declare(ended bool) {
	command, tokens := g.command, g.declaration
	g.command, g.declaration = "", nil
	abbreviates := command == "syntax" && len(tokens) > 1 && tokens[1].kind == leanDefine
	if abbreviates {
		g.recordQuotationParserName(tokens[0])
	}
	if n := len(tokens); command == "syntax" && !abbreviates {
		ended = ended && n > 2 && string(tokens[n-2].text) == ":" && tokens[n-1].isName()
	}
	g.raw = g.raw || !ended
	interpolates := false
	for i, token := range tokens {
		if i > 0 && i+2 < len(tokens) && string(tokens[i-1].text) == "(" &&
			string(token.text) == "name" && tokens[i+1].kind == leanDefine {
			g.recordQuotationParserName(tokens[i+2])
		}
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

func (g *leanGrammar) recordQuotationParserName(token leanToken) {
	if token.isName() {
		g.namedParsers |= leanQuotationParserNames[string(leanLastPart(leanPlainName(token.text)))]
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

func leanAttributeAtomsAreSafe(command, name string) bool {
	if !leanLexesAlone(name) {
		return false
	}
	switch command {
	case "register_simp_attr":
		switch name {
		case "simp":
			return leanLexesAlone("simprocAttr")
		case "seval":
			return leanLexesAlone("sevalprocAttr")
		default:
			return leanLexesAlone(name + "_proc")
		}
	case "register_grind_attr":
		return leanLexesAlone(name+"!") && leanLexesAlone(name+"?") && leanLexesAlone(name+"!?")
	}
	return true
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
