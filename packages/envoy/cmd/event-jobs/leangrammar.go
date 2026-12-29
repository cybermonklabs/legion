package main

import (
	"bytes"
	"slices"
	"strings"
)

var (
	leanTypeStarts     = map[string]bool{":": true, "→": true, ">": true, ":=": true}
	leanCommandAttach  = map[string]bool{"local": true, "scoped": true, "in": true}
	leanGrammarOptions = map[string]bool{"name": true, "priority": true, "kind": true}
)

type leanGrammar struct {
	raw           bool
	rewrites      bool
	interpolators []string

	command     string
	declaration []leanToken
	last        leanToken
	modifies    bool
	parsers     leanParserScope
	startsType  bool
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
	case token.kind == leanRaw || g.parsers.refers(token, g.last, g.command != ""):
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
		g.maybeParser = g.startsType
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

func (g *leanGrammar) fork() leanGrammar {
	fork := *g
	fork.interpolators, fork.declaration = slices.Clip(g.interpolators), slices.Clip(g.declaration)
	fork.parsers.opened, fork.parsers.records = slices.Clip(g.parsers.opened), slices.Clone(g.parsers.records)
	return fork
}

func (g *leanGrammar) matches(other *leanGrammar) bool {
	a, b := &g.parsers, &other.parsers
	return g.raw == other.raw && g.rewrites == other.rewrites && g.command == other.command && slices.Equal(g.interpolators, other.interpolators) &&
		slices.Equal(a.opened, b.opened) && slices.Equal(a.records, b.records) &&
		a.knowsLean == b.knowsLean && a.quoted == b.quoted && a.inAttribute == b.inAttribute
}

func (g *leanGrammar) declare(ended bool) {
	command, tokens := g.command, g.declaration
	g.command, g.declaration = "", nil
	abbreviates := command == "syntax" && len(tokens) > 1 && tokens[1].kind == leanDefine
	if n := len(tokens); command == "syntax" && !abbreviates {
		ended = ended && n > 2 && string(tokens[n-2].text) == ":" && tokens[n-1].isName()
	}
	g.raw = g.raw || !ended || !leanGrammarCloses(tokens)
	interpolates := false
	for _, token := range tokens {
		switch {
		case token.kind == leanString:
			atom, plain := leanAtom(token)
			g.raw = g.raw || !plain || atom == "." || atom == "|>." || !leanTokenIsListed(atom) && !leanTokenEndsAlone(atom)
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

func leanGrammarCloses(tokens []leanToken) bool {
	const group, atomic = 'g', 'a'
	var open []byte
	closes := func(opener byte) bool {
		if len(open) == 0 || open[len(open)-1] != opener {
			return false
		}
		open = open[:len(open)-1]
		return true
	}
	for i, token := range tokens {
		switch {
		case token.kind == leanString:
			atom, _ := leanAtom(token)
			parts := leanLexer{rest: []byte(atom), inLeanToken: true}
			for part := parts.next(false); part.kind != leanEnd; part = parts.next(false) {
				switch mark := part.text[0]; mark {
				case '(', '[', '{':
					open = append(open, mark)
				case ')', ']', '}':
					if !closes(map[byte]byte{')': '(', ']': '[', '}': '{'}[mark]) {
						return false
					}
				}
			}
		case string(token.text) == "(" && i > 0 && string(tokens[i-1].text) == "atomic":
			open = append(open, atomic)
		case string(token.text) == "(":
			open = append(open, group)
		case string(token.text) == ")":
			if at := bytes.LastIndexAny(open, string([]byte{group, atomic})); at >= 0 && open[at] == atomic {
				open = slices.Delete(open, at, at+1)
			} else if !closes(group) {
				return false
			}
		}
	}
	return len(open) == 0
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

func (t leanToken) isName() bool {
	width, closed := leanNameWidth(t.text)
	return closed && width > 0 && width == len(t.text)
}
