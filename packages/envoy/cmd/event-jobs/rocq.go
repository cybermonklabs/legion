package main

import (
	"iter"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

var rocqAssertions = map[string]bool{
	"Theorem": true, "Lemma": true, "Fact": true, "Remark": true, "Corollary": true, "Proposition": true, "Property": true,
}

var rocqDeclarationKinds = map[string]bool{
	"Definition": true, "Let": true, "Fixpoint": true, "CoFixpoint": true, "Inductive": true, "CoInductive": true,
	"Record": true, "Class": true, "Instance": true, "Example": true, "Goal": true, "Axiom": true, "Axioms": true,
	"Parameter": true, "Parameters": true, "Conjecture": true, "Variable": true, "Variables": true,
	"Hypothesis": true, "Hypotheses": true, "Symbol": true, "Symbols": true,
}

var rocqCommandModifiers = map[string]bool{
	"Local": true, "Global": true, "Program": true, "Polymorphic": true, "Monomorphic": true,
	"Cumulative": true, "NonCumulative": true, "Private": true, "Time": true,
}

var rocqOtherCommands = map[string]bool{
	"Require": true, "Import": true, "Export": true, "From": true, "Include": true, "Set": true, "Unset": true,
	"Declare": true, "Existing": true, "Open": true, "Close": true, "Hint": true, "Check": true, "Print": true,
	"About": true, "Eval": true, "Compute": true, "Arguments": true, "Coercion": true, "Canonical": true,
	"Infix": true, "Reserved": true, "Tactic": true, "Notation": true, "Ltac": true, "Ltac2": true,
}

type rocqSource struct {
	count        uint32
	certain      bool
	declarations []sourceDeclaration
}

type rocqDeclarations struct {
	rocqSource
	active    int
	proof     bool
	focus     int
	namespace string
	scopes    []rocqScope
}

type rocqScope struct{ name, namespace string }

type rocqToken struct {
	text       string
	identifier bool
	period     bool
}

func readRocq(text []byte) rocqSource {
	reader := rocqDeclarations{rocqSource: rocqSource{certain: utf8.Valid(text)}, active: -1}
	var sentence []rocqToken
	for rest := string(text); rest != ""; {
		token, width, closed := rocqReadToken(rest)
		reader.certain = reader.certain && closed
		rest = rest[width:]
		switch {
		case token.period:
			reader.sentence(sentence)
			sentence = sentence[:0]
		case token.text != "":
			sentence = append(sentence, token)
		}
	}
	reader.certain = reader.certain && len(sentence) == 0 && len(reader.scopes) == 0 && !reader.proof && reader.focus == 0
	return reader.rocqSource
}

func (r *rocqDeclarations) sentence(tokens []rocqToken) {
	i := r.proofPrefix(tokens)
	at := func(n int) string {
		if n >= len(tokens) {
			return ""
		}
		return tokens[n].text
	}
	for at(i) == "#[" || rocqCommandModifiers[at(i)] {
		if at(i) == "#[" {
			for depth := 1; depth > 0 && i+1 < len(tokens); {
				i++
				switch at(i) {
				case "[", "#[":
					depth++
				case "]":
					depth--
				}
			}
		}
		i++
	}
	if i >= len(tokens) {
		return
	}
	word, next := at(i), at(i+1)
	admits := rocqAdmits(tokens)
	r.count += admits
	if r.proof && !rocqAssertions[word] && !rocqDeclarationKinds[word] {
		r.addToProof(admits)
	}
	switch {
	case rocqAssertions[word] || rocqDeclarationKinds[word]:
		r.certain = r.certain && !r.proof
		start := len(r.declarations)
		r.declare(word, tokens[i+1:])
		if len(r.declarations) != start {
			r.active = start
		}
		switch word {
		case "Axiom", "Axioms", "Parameter", "Parameters", "Conjecture", "Inductive", "CoInductive", "Record", "Class",
			"Variable", "Variables", "Hypothesis", "Hypotheses", "Symbol", "Symbols":
			r.active, r.proof = -1, false
		default:
			r.proof = rocqAssertions[word] || word == "Goal" || !rocqHasBody(tokens[i+1:])
			if !r.proof {
				r.active = -1
			}
		}
	case word == "Module" || word == "Section":
		r.certain = r.certain && !r.proof
		if word == "Module" && (next == "Type" || next == "Import" || next == "Export") {
			next = at(i + 2)
		}
		if !slices.ContainsFunc(tokens[i+1:], func(t rocqToken) bool { return t.text == ":=" }) {
			r.scopes = append(r.scopes, rocqScope{next, r.namespace})
			if word == "Module" {
				r.namespace = strings.TrimPrefix(r.namespace+"."+next, ".")
			}
		}
	case word == "End":
		r.certain = r.certain && !r.proof
		if n := len(r.scopes); n != 0 && r.scopes[n-1].name == next {
			r.namespace, r.scopes = r.scopes[n-1].namespace, r.scopes[:n-1]
		} else {
			r.certain = false
		}
	case word == "Admitted":
		r.count++
		r.addToProof(1)
		r.closeProof()
	case word == "Abort":
		if r.active >= 0 {
			r.declarations = r.declarations[:r.active]
		}
		r.closeProof()
	case word == "Qed" || word == "Defined" || word == "Save":
		if next != "" && r.active >= 0 {
			r.certain = r.certain && tokens[i+1].identifier && len(r.declarations) == r.active+1
			name := strings.TrimPrefix(r.namespace+"."+next, ".")
			r.declarations[r.active].Name = &name
		}
		r.closeProof()
	case word == "Proof":
		r.certain = r.certain && r.proof
		if next != "" && next != "using" && next != "with" {
			r.closeProof()
		}
	case word == "Next" && next == "Obligation" || word == "Obligation":
		r.certain = r.certain && !r.proof
		r.proof = true
	case rocqOtherCommands[word]:
		if word == "Ltac" || word == "Ltac2" {
			for j := i + 1; j < len(tokens); j++ {
				if at(j) == "admit" && (j == i+1 || at(j-1) == "with") {
					r.certain = false
				}
			}
		}
		if word == "Notation" || (word == "Tactic" || word == "Ltac2") && next == "Notation" {
			for _, token := range tokens[i+1:] {
				if strings.HasPrefix(token.text, `"`) {
					literal := strings.Trim(strings.TrimSpace(strings.Trim(token.text, `"`)), "'")
					r.certain = r.certain && literal != "admit"
					break
				}
			}
		}
	}
}

func (r *rocqDeclarations) declare(kind string, tokens []rocqToken) {
	switch kind {
	case "Goal":
		r.declarations = append(r.declarations, sourceDeclaration{Kind: kind, Count: rocqAdmits(tokens)})
	case "Axioms", "Parameters", "Variables", "Hypotheses", "Symbols":
		r.declareAssumptions(kind, tokens)
	case "Fixpoint", "CoFixpoint", "Inductive", "CoInductive":
		r.declareMutual(kind, tokens)
	default:
		if rocqAssertions[kind] {
			r.declareMutual(kind, tokens)
		} else {
			r.declareNamed(kind, tokens)
		}
	}
}

func (r *rocqDeclarations) declareMutual(kind string, tokens []rocqToken) {
	start := 0
	termFix := false
	for i, token := range rocqTopLevel(tokens) {
		switch token.text {
		case "fix", "cofix":
			termFix = true
		case "with":
			if termFix {
				r.certain = false
				return
			}
			r.declareNamed(kind, tokens[start:i])
			start = i + 1
		}
	}
	r.declareNamed(kind, tokens[start:])
}

func (r *rocqDeclarations) declareNamed(kind string, tokens []rocqToken) {
	if len(tokens) == 0 || !tokens[0].identifier {
		r.certain = false
		return
	}
	name := strings.TrimPrefix(r.namespace+"."+tokens[0].text, ".")
	r.declarations = append(r.declarations, sourceDeclaration{Kind: kind, Name: &name, Count: rocqAdmits(tokens)})
}

func (r *rocqDeclarations) declareAssumptions(kind string, tokens []rocqToken) {
	if len(tokens) == 0 {
		r.certain = false
	}
	for len(tokens) != 0 {
		group := tokens
		tokens = nil
		if group[0].text == "(" {
			group = group[1:]
			end := len(group)
			for i, token := range rocqTopLevel(group) {
				if token.text == ")" {
					end = i
					break
				}
			}
			if end == len(group) {
				r.certain = false
				return
			}
			group, tokens = group[:end], group[end+1:]
		}
		names := 0
		for names < len(group) && group[names].identifier {
			names++
		}
		if names == 0 || names+1 >= len(group) || group[names].text != ":" {
			r.certain = false
			return
		}
		count := rocqAdmits(group)
		if names > 1 && count > 0 {
			r.certain = false
			return
		}
		for _, token := range group[:names] {
			name := strings.TrimPrefix(r.namespace+"."+token.text, ".")
			r.declarations = append(r.declarations, sourceDeclaration{Kind: kind, Name: &name, Count: count})
		}
	}
}

func (r *rocqDeclarations) closeProof() {
	r.certain = r.certain && r.proof && r.focus == 0
	r.active, r.proof, r.focus = -1, false, 0
}

func (r *rocqDeclarations) proofPrefix(tokens []rocqToken) int {
	if !r.proof {
		return 0
	}
	i := 0
	for i < len(tokens) {
		switch tokens[i].text {
		case "{":
			r.focus++
		case "}":
			r.certain = r.certain && r.focus > 0
			r.focus = max(0, r.focus-1)
		case "-", "+", "*":
		default:
			if i+1 >= len(tokens) || tokens[i+1].text != ":" ||
				!(tokens[i].text == "all" || tokens[i].text == "!" || tokens[i].text[0] >= '0' && tokens[i].text[0] <= '9') {
				return i
			}
			i++
		}
		i++
	}
	return i
}

func rocqHasBody(tokens []rocqToken) bool {
	for _, token := range rocqTopLevel(tokens) {
		if token.text == ":=" {
			return true
		}
	}
	return false
}

func rocqTopLevel(tokens []rocqToken) iter.Seq2[int, rocqToken] {
	return func(yield func(int, rocqToken) bool) {
		depth, lets, matches := 0, 0, 0
		for i, token := range tokens {
			if depth == 0 && lets == 0 && matches == 0 && !yield(i, token) {
				return
			}
			switch token.text {
			case "(", "[", "{", "#[":
				depth++
			case ")", "]", "}":
				depth = max(depth-1, 0)
			default:
				if depth != 0 {
					continue
				}
				switch token.text {
				case "let":
					if matches == 0 {
						lets++
					}
				case "match":
					matches++
				case "end":
					matches = max(matches-1, 0)
				case "in":
					if matches == 0 {
						lets = max(lets-1, 0)
					}
				}
			}
		}
	}
}

func (r *rocqDeclarations) addToProof(count uint32) {
	if count == 0 || r.active < 0 {
		return
	}
	if r.active+1 != len(r.declarations) {
		r.certain = false
		return
	}
	r.declarations[r.active].Count += count
}

func rocqAdmits(tokens []rocqToken) (count uint32) {
	for _, token := range tokens {
		if token.text == "admit" {
			count++
		}
	}
	return count
}

func rocqReadToken(text string) (token rocqToken, width int, closed bool) {
	r, width := utf8.DecodeRuneInString(text)
	switch {
	case unicode.IsSpace(r):
		return token, width, true
	case strings.HasPrefix(text, "(*"):
		width, closed = rocqCommentWidth(text)
		return token, width, closed
	case r == '"':
		width, closed = rocqStringWidth(text)
	case r == '_' || unicode.IsLetter(r):
		token.identifier = true
		for width < len(text) {
			next, size := utf8.DecodeRuneInString(text[width:])
			if next == '.' {
				first, _ := utf8.DecodeRuneInString(text[width+1:])
				if first != '_' && !unicode.IsLetter(first) {
					break
				}
			} else if next != '_' && next != '\'' && !unicode.IsLetter(next) && !unicode.IsDigit(next) && !unicode.IsMark(next) {
				break
			}
			width += size
		}
		closed = true
	case r == '.':
		next, _ := utf8.DecodeRuneInString(text[1:])
		token.period = len(text) == 1 || unicode.IsSpace(next) || strings.HasPrefix(text[1:], "(*")
		if strings.HasPrefix(text, "..") {
			width = 2
		}
		closed = true
	case r >= '0' && r <= '9':
		for width < len(text) && text[width] >= '0' && text[width] <= '9' {
			width++
		}
		closed = true
	default:
		for _, mark := range []string{":=", "#[", "||"} {
			if strings.HasPrefix(text, mark) {
				width = len(mark)
				break
			}
		}
		closed = true
	}
	token.text = text[:width]
	return token, width, closed
}

func rocqStringWidth(text string) (int, bool) {
	for i := 1; i < len(text); i++ {
		if text[i] == '"' {
			if i+1 == len(text) || text[i+1] != '"' {
				return i + 1, true
			}
			i++
		}
	}
	return len(text), false
}

func rocqCommentWidth(text string) (int, bool) {
	depth := 1
	for i := 2; i < len(text); {
		switch {
		case text[i] == '"':
			width, closed := rocqStringWidth(text[i:])
			if !closed {
				return len(text), false
			}
			i += width
		case strings.HasPrefix(text[i:], "(*"):
			depth++
			i += 2
		case strings.HasPrefix(text[i:], "*)"):
			depth--
			i += 2
			if depth == 0 {
				return i, true
			}
		default:
			i++
		}
	}
	return len(text), false
}
