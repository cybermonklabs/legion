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

type leanGrammar struct {
	raw           bool
	rewrites      bool
	interpolators []string
	commands      []leanCommandGrammar

	command     string
	declaration []leanToken
	last        leanToken
	modifies    bool
	parsers     leanParserScope
	startsType  bool
	maybeParser bool
	rules       bool
	ruleColumn  int
	rulePattern bool
}

func (g *leanGrammar) read(token leanToken, rest []byte) {
	if g.last.kind == leanAttributeRegistration {
		if !token.beginsLine && token.isName() && !bytes.Contains(token.text, []byte("«")) {
			g.rewrites = g.rewrites || g.rewritesPlaceholder(token)
			g.raw = g.raw || !leanAttributeAtomsAreSafe(string(g.last.text), string(token.text))
			g.last = token
			return
		}
		g.raw = true
	}
	if g.maybeParser {
		takesArgument := !token.opensLine && (token.isName() || strings.Contains("(_⟨", string(token.text)) && token.kind == leanOther)
		g.maybeParser, g.raw = false, g.raw || !takesArgument
	}
	if g.command != "" && (token.opensLine || token.kind == leanEnd || token.kind == leanGrammarCommand && token.beginsLine) {
		g.declare(g.command == "syntax")
	}
	switch {
	case g.parsers.refers(token, g.last, g.command != "") || token.kind == leanRaw:
		g.raw = true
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
	case string(leanLastPart(token.text)) == "Parser":
		g.maybeParser = g.startsType
	}
	g.startsType = leanTypeStarts[string(token.text)] || g.startsType && string(token.text) == "("
	g.rewrites = g.rewrites || g.rewritesPlaceholder(token)
	g.readRules(token, rest)
	if token.kind == leanModifier || token.inAttribute || string(token.text) == "@[" {
		g.modifies = g.modifies || token.beginsLine && g.last.kind != leanBar
	} else {
		g.modifies = false
	}
	g.last = token
}

func (g *leanGrammar) readRules(token leanToken, rest []byte) {
	word := string(token.text)
	switch {
	case token.kind == leanName && (word == "macro_rules" || word == "elab_rules") && g.parsers.quoted == 0:
		g.rules, g.ruleColumn, g.rulePattern = true, token.column, false
	case !g.rules:
	case g.parsers.quoted == 0 && token.kind == leanBar:
		g.rulePattern = true
	case token.beginsLine && token.column <= g.ruleColumn && g.parsers.quoted == 0:
		g.rules, g.rulePattern = false, false
	case g.parsers.quoted == 0 && token.kind == leanArrow:
		g.rulePattern = false
	case !g.rulePattern && string(g.last.text) == ":" && leanCommandCategory(token) && g.parsers.quoted == 0:
		g.commands = append(g.commands, leanCommandGrammar{})
	case g.rulePattern && token.kind == leanString:
		atom, _ := leanAtom(token)
		g.raw = g.raw || leanBoundaryWord(atom)
	case g.rulePattern && g.parsers.quoted > 0 && string(g.last.text) == "(":
		if leanCommandCategory(token) || leanBoundaryWord(word) || word == "#" && leanHashCommands[leanHashName(rest)] {
			g.commands = append(g.commands, leanCommandGrammar{})
		}
	}
}

func leanCommandCategory(token leanToken) bool {
	return token.isName() && strings.TrimPrefix(string(leanPlainName(token.text)), "_root_.") == "command"
}

func (g *leanGrammar) declare(ended bool) {
	command, tokens := g.command, g.declaration
	g.command, g.declaration = "", nil
	abbreviates := command == "syntax" && len(tokens) > 1 && tokens[1].kind == leanDefine
	if n := len(tokens); command == "syntax" && !abbreviates {
		ended = ended && n > 2 && string(tokens[n-2].text) == ":" && tokens[n-1].isName()
	}
	g.raw = g.raw || !ended
	n := len(tokens)
	customCommand := (command == "syntax" || command == "macro" || command == "elab") &&
		n >= 2 && string(tokens[n-2].text) == ":" && leanCommandCategory(tokens[n-1])
	if customCommand {
		g.commands = append(g.commands, leanCommandGrammar{atom: leanLeadingCommandAtom(tokens[:n-2])})
	}
	interpolates := false
	for _, token := range tokens {
		switch {
		case token.kind == leanString:
			atom, plain := leanAtom(token)
			g.raw = g.raw || !plain || !leanLexesAlone(atom) || !customCommand && leanBoundaryWord(atom)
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

func leanGrammarHead(tokens []leanToken) []leanToken {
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
	return tokens[min(i, len(tokens)):]
}

func leanLeadingAtom(tokens []leanToken) (atom string, plain bool) {
	head := leanGrammarHead(tokens)
	if len(head) == 0 || head[0].kind != leanString {
		return "", false
	}
	return leanAtom(head[0])
}

func leanLeadingCommandAtom(tokens []leanToken) string {
	head := leanGrammarHead(tokens)
	groups := 0
	// Declaration modifiers and the group combinator consume no mandatory token.
	for len(head) > 0 {
		switch {
		case head[0].kind == leanString:
			atom, plain := leanAtom(head[0])
			if !plain || !leanCommandAtomRequired(head[1:], groups) {
				return ""
			}
			name := strings.TrimPrefix(atom, "#")
			width, closed := leanNameWidth([]byte(name))
			if closed && width > 0 && width == len(name) && !strings.Contains(name, "«") {
				return atom
			}
			return ""
		case string(head[0].text) == "declModifiers":
			head = head[1:]
		case len(head) > 1 && string(head[0].text) == "group" && string(head[1].text) == "(":
			head = head[2:]
			groups++
		case len(head) > 2 && head[0].isName() && string(head[1].text) == ":" &&
			(head[2].kind == leanString || string(head[2].text) == "declModifiers"):
			head = head[2:]
		default:
			return ""
		}
	}
	return ""
}

func leanCommandAtomRequired(tokens []leanToken, groups int) bool {
	depth, canQuantify := 0, true
	for _, token := range tokens {
		switch string(token.text) {
		case "?", "*":
			if canQuantify {
				return false
			}
		case "<|", "|":
			if depth <= 0 {
				return false
			}
		case "(", "[", "{", "@[":
			depth++
		case ")", "]", "}":
			depth--
			if depth < 0 && depth >= -groups {
				canQuantify = true
				continue
			}
		}
		canQuantify = false
	}
	return true
}

func leanLeadingWord(tokens []leanToken) (word string, exact bool) {
	atom, plain := leanLeadingAtom(tokens)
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
