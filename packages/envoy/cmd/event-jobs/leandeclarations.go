package main

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
)

type leanDeclarationToken struct {
	leanToken
	word string
}

type leanDeclarationScope struct{ name, namespace string }

type leanDeclarations struct {
	list             []sourceDeclaration
	command          []leanDeclarationToken
	brackets         []string
	scopes           []leanDeclarationScope
	namespace        string
	reason           string
	wrapped          bool
	previous         leanDeclarationToken
	count            uint32
	termination      int
	terminationCount uint32
}

func (d *leanDeclarations) read(t leanToken, rest []byte, interpolating bool) {
	if d.reason != "" {
		return
	}
	word := string(t.text)
	switch t.kind {
	case leanEnd:
		d.finish()
		if d.reason == "" && (d.wrapped || interpolating) {
			d.reason = "unfinished Lean command"
		}
		return
	case leanBlank:
		if strings.HasPrefix(word, "/-!") {
			if t.column != 0 || interpolating || d.wrapped {
				d.reject(t, "unsupported Lean module documentation")
			} else {
				d.finish()
				if d.wrapped {
					d.reject(t, "unsupported Lean module documentation")
				}
			}
		}
		return
	}
	if word == "#" {
		word = leanHashName(rest)
	}
	current := leanDeclarationToken{t, word}
	if t.brace && d.previous.kind == leanPrefix && (d.previous.word == "m!" || d.previous.word == "v!") {
		d.reject(t, "unsupported Lean literal prefix")
		return
	}
	if strings.HasPrefix(word, `b"`) || strings.HasPrefix(word, `"`) &&
		d.previous.kind != leanPrefix && d.previous.isName() && leanAdjacent(d.previous, current) {
		d.reject(t, "unsupported Lean literal prefix")
		return
	}
	d.previous = current
	if interpolating {
		if leanUncertainBodyWord(word) || t.kind == leanUncertain || t.kind == leanRaw {
			d.reject(t, "unsupported Lean interpolation")
		}
		if t.kind == leanPlaceholder {
			d.count++
		}
		return
	}
	if t.column == 0 && len(d.command) > 0 {
		if len(d.brackets) != 0 {
			d.reject(t, "column-zero token within Lean delimiters")
			return
		}
		n, ok := leanDeclarationPrefix(d.command)
		if word == "termination_by" && ok && n < len(d.command) && leanDeclarationWord(d.command[n].word) && d.termination == 0 {
			d.termination, d.terminationCount = len(d.command), d.count
		} else if !ok || n != len(d.command) {
			d.finish()
		}
	}
	if d.reason != "" {
		return
	}
	if len(d.command) == 0 && t.column != 0 {
		d.reject(t, "indented Lean command")
		return
	}
	if close := leanClosingDelimiter(t); close != "" {
		d.brackets = append(d.brackets, close)
	} else if leanClosingToken(word) {
		n := len(d.brackets)
		if n == 0 || d.brackets[n-1] != word {
			d.reject(t, "unbalanced Lean delimiters")
			return
		}
		d.brackets = d.brackets[:n-1]
	}
	d.command = append(d.command, current)
	if t.kind == leanPlaceholder {
		d.count++
	}
}

func (d *leanDeclarations) reject(t leanToken, reason string) {
	d.reason = fmt.Sprintf("%s at line %d", reason, t.line+1)
}

func (d *leanDeclarations) finish() {
	if len(d.command) == 0 {
		return
	}
	head := d.command[0]
	switch {
	case len(d.brackets) != 0:
		d.reject(head.leanToken, "unbalanced Lean delimiters")
	case d.termination != 0 && !d.terminationAllowed():
		d.reject(d.command[d.termination].leanToken, "unsupported Lean termination_by")
	case !d.match(d.command):
		d.reject(head.leanToken, "unsupported Lean "+leanCommandDescription(head.word))
	}
	d.command = d.command[:0]
	d.count = 0
	d.termination = 0
}

func (d *leanDeclarations) terminationAllowed() bool {
	measure := d.command[d.termination:]
	return len(measure) > 1 && leanOnOneLine(measure) && d.count == d.terminationCount &&
		!slices.ContainsFunc(measure[1:], func(t leanDeclarationToken) bool {
			return t.word == "termination_by" || t.word == "decreasing_by"
		})
}

func (d *leanDeclarations) match(tokens []leanDeclarationToken) bool {
	if tokens[0].word == "noncomputable" && len(tokens) >= 2 && tokens[1].word == "section" {
		return !d.wrapped && leanOnOneLine(tokens) && d.scope("section", tokens[2:])
	}
	n, ok := leanDeclarationPrefix(tokens)
	if !ok || n == len(tokens) {
		return false
	}
	kind := tokens[n].word
	if leanDeclarationWord(kind) && kind != "coinductive" {
		return d.declare(kind, tokens[n+1:])
	}
	if n != 0 {
		return false
	}
	args := tokens[1:]
	if len(args) > 1 && args[len(args)-1].word == "in" && leanOnOneLine(tokens) {
		body := args[:len(args)-1]
		if kind == "open" || kind == "set_option" {
			d.wrapped = kind == "open" && leanNames(body) || kind == "set_option" && leanOption(body)
			return d.wrapped
		}
	}
	if d.wrapped {
		return false
	}
	switch kind {
	case "local":
		return leanStaticTactic(tokens)
	case "variable":
		// A binder can carry its placeholder into a later declaration's type.
		return d.count == 0 && leanVariableBinders(args)
	}
	if !leanOnOneLine(tokens) {
		return false
	}
	switch kind {
	case "namespace", "section", "end":
		return d.scope(kind, args)
	case "open":
		return leanOpen(args)
	case "set_option":
		return leanOption(args)
	case "universe":
		return leanNames(args)
	case "attribute":
		length := leanSimpleAttribute(args, "[")
		return length > 0 && leanNames(args[length:])
	case "#check", "#print", "#reduce", "#eval":
		if len(args) < 2 || args[0].word != kind[1:] || !leanAdjacent(tokens[0], args[0]) {
			return false
		}
		if kind == "#eval" {
			return leanLiteral(args[1:])
		}
		return leanTerms(args[1:], leanTermCommand)
	default:
		return false
	}
}

func leanCommandDescription(word string) string {
	switch {
	case word == "@[" || word == "attribute":
		return "attribute or declaration prefix"
	case leanDeclarationWord(word):
		return "declaration body or name"
	case word == "local":
		return "local command"
	case word == "open" || word == "set_option" || word == "variable" || word == "universe":
		return word + " command"
	case leanHashCommands[word]:
		return "hash command"
	default:
		return "command"
	}
}

func leanPlainHeader(text []byte) bool {
	lexer := leanLexer{rest: text, opensLine: true}
	var line []leanDeclarationToken
	validImport := func() bool {
		return len(line) == 0 || len(line) == 2 && line[0].word == "import" && line[0].column == 0 &&
			line[1].isName() && leanOnOneLine(line)
	}
	for {
		t := lexer.next(false)
		if t.kind == leanEnd {
			return validImport()
		}
		if t.kind == leanBlank {
			continue
		}
		if len(line) > 0 && line[0].line != t.line {
			if !validImport() {
				return false
			}
			line = line[:0]
		}
		line = append(line, leanDeclarationToken{t, string(t.text)})
	}
}

func leanOnOneLine(tokens []leanDeclarationToken) bool {
	return tokens[0].line == tokens[len(tokens)-1].line &&
		!slices.ContainsFunc(tokens, func(t leanDeclarationToken) bool { return bytes.Contains(t.text, []byte("\n")) })
}

func leanAdjacent(a, b leanDeclarationToken) bool {
	return a.line == b.line && a.column+len(a.text) == b.column
}

func leanLiteral(tokens []leanDeclarationToken) bool {
	if len(tokens) == 0 {
		return false
	}
	if len(tokens) == 1 {
		t := tokens[0]
		if t.word == "true" || t.word == "false" || t.kind == leanString && strings.HasSuffix(t.word, `"`) {
			return true
		}
	}
	for i, t := range tokens {
		if len(t.word) != 1 || t.word[0] < '0' || t.word[0] > '9' || i > 0 && !leanAdjacent(tokens[i-1], t) {
			return false
		}
	}
	return true
}

func leanBareName(t leanDeclarationToken) bool {
	return t.kind == leanName && t.isName() && !strings.Contains(t.word, "«") &&
		t.word != "_" && t.word != "in" && t.word != "hiding" && t.word != "renaming" &&
		!leanUncertainBodyWord(t.word)
}

func leanNames(tokens []leanDeclarationToken) bool {
	return len(tokens) > 0 && !slices.ContainsFunc(tokens, func(t leanDeclarationToken) bool { return !leanBareName(t) })
}

func leanOpen(tokens []leanDeclarationToken) bool {
	if len(tokens) >= 4 && leanBareName(tokens[0]) && tokens[1].word == "(" && tokens[len(tokens)-1].word == ")" {
		names := tokens[2 : len(tokens)-1]
		return leanNames(names) && !slices.ContainsFunc(names, func(t leanDeclarationToken) bool {
			return strings.Contains(t.word, ".")
		})
	}
	return leanNames(tokens)
}

func leanOption(tokens []leanDeclarationToken) bool {
	return len(tokens) >= 2 && leanBareName(tokens[0]) && leanLiteral(tokens[1:])
}

func leanDeclarationPrefix(tokens []leanDeclarationToken) (int, bool) {
	i := 0
	if tokens[0].word == "@[" {
		i = leanSimpleAttribute(tokens, "@[")
		if i == 0 {
			return 0, false
		}
	}
	for i < len(tokens) {
		switch tokens[i].word {
		case "private", "protected", "noncomputable", "partial", "unsafe", "nonrec":
			i++
		case "local":
			if i+1 < len(tokens) && tokens[i+1].word == "instance" {
				return i + 1, true
			}
			return i, true
		default:
			return i, true
		}
	}
	return i, true
}

func leanSimpleAttribute(tokens []leanDeclarationToken, opener string) int {
	if len(tokens) < 3 || tokens[0].word != opener {
		return 0
	}
	i := 1
	if tokens[i].word == "local" || tokens[i].word == "-" {
		i++
	}
	if len(tokens) <= i+1 || tokens[i+1].word != "]" {
		return 0
	}
	if tokens[i].word == "simp" ||
		opener == "[" && (i == 1 && (tokens[i].word == "irreducible" || tokens[i].word == "reducible") ||
			tokens[1].word == "local" && (tokens[i].word == "irreducible" || tokens[i].word == "instance")) {
		return i + 2
	}
	return 0
}

func (d *leanDeclarations) scope(kind string, args []leanDeclarationToken) bool {
	name := ""
	if len(args) > 0 {
		if len(args) != 1 || !leanBareName(args[0]) {
			return false
		}
		name = args[0].word
	}
	switch kind {
	case "namespace", "section":
		if kind == "namespace" && name == "" {
			return false
		}
		d.scopes = append(d.scopes, leanDeclarationScope{name: name, namespace: d.namespace})
		if kind == "namespace" {
			d.namespace = leanQualifiedName(d.namespace, name)
		}
	case "end":
		n := len(d.scopes)
		if n == 0 || name != d.scopes[n-1].name {
			return false
		}
		d.namespace, d.scopes = d.scopes[n-1].namespace, d.scopes[:n-1]
	}
	return true
}

func (d *leanDeclarations) declare(kind string, args []leanDeclarationToken) bool {
	if len(args) == 0 || args[len(args)-1].word == "in" {
		return false
	}
	d.wrapped = false
	declaration := sourceDeclaration{Kind: kind, Count: d.count}
	if kind == "instance" && len(args) >= 3 && args[0].word == "(" && args[1].word == "priority" && args[2].word == ":=" {
		end := leanGroupEnd(args)
		if end == 0 || end == len(args) {
			return false
		}
		args = args[end:]
	}
	if kind != "example" {
		if name := args[0]; name.kind == leanName && name.isName() && name.word != "_" && name.word != "where" && !leanUncertainBodyWord(name.word) {
			full := leanQualifiedName(d.namespace, string(leanPlainName(name.text)))
			declaration.Name = &full
			args = args[1:]
		} else if kind != "instance" || !strings.Contains(" ( [ { ⦃ : ", " "+name.word+" ") {
			return false
		}
	}
	if !leanTerms(args, leanTermDeclaration) {
		return false
	}
	d.list = append(d.list, declaration)
	return true
}

func leanUncertainBodyWord(word string) bool {
	switch word {
	case "import", "module", "prelude", "deriving", "recall", "recall?", "end_local_scope", "declare_syntax_cat", "run_elab", "run_meta", "stop", "apply?", "exact?":
		return true
	}
	return leanBoundaryWord(word) || strings.HasPrefix(word, "`") ||
		strings.HasPrefix(word, "#") && len(word) > 1 || leanLastPartIsSorryAx(word)
}

func leanLastPartIsSorryAx(word string) bool {
	return word == "sorryAx" || strings.HasSuffix(word, ".sorryAx") || strings.HasSuffix(word, "«sorryAx»")
}

type leanTermContext uint8

const (
	leanTermCommand leanTermContext = iota
	leanTermDeclaration
	leanTermQuotation
)

func leanTerms(tokens []leanDeclarationToken, context leanTermContext) bool {
	depth := 0
	signature := context == leanTermDeclaration
	for i, t := range tokens {
		if t.word == "by" || depth == 0 && (t.word == ":=" || t.word == "|") {
			signature = false
		}
		stopBinder := signature && t.word == "stop" && i > 0 && i+1 < len(tokens) && tokens[i+1].word == ":" &&
			(tokens[i-1].word == "(" || tokens[i-1].word == "{")
		if t.kind == leanUncertain || t.kind == leanRaw || !stopBinder && leanUncertainBodyWord(t.word) || t.word == "@[" ||
			context == leanTermCommand && depth == 0 && t.word == "in" {
			return false
		}
		if leanClosingDelimiter(t.leanToken) != "" {
			depth++
		} else if leanClosingToken(t.word) {
			depth--
		}
	}
	return true
}

func leanClosingDelimiter(t leanToken) string {
	switch string(t.text) {
	case "(":
		return ")"
	case "[", "@[":
		return "]"
	case "{":
		return "}"
	case "⟨":
		return "⟩"
	case "⦃":
		return "⦄"
	case "⟦":
		return "⟧"
	}
	if t.kind == leanForm && bytes.HasSuffix(t.text, []byte("[")) {
		return "]"
	}
	return ""
}

func leanClosingToken(word string) bool {
	switch word {
	case ")", "]", "}", "⟩", "⦄", "⟧":
		return true
	default:
		return false
	}
}

func leanGroupEnd(tokens []leanDeclarationToken) int {
	if len(tokens) == 0 || leanClosingDelimiter(tokens[0].leanToken) == "" {
		return 0
	}
	depth := 0
	for i, t := range tokens {
		if leanClosingDelimiter(t.leanToken) != "" {
			depth++
		} else if leanClosingToken(t.word) {
			if depth--; depth == 0 {
				return i + 1
			}
		}
	}
	return 0
}

func leanVariableBinders(tokens []leanDeclarationToken) bool {
	if len(tokens) == 0 || !leanTerms(tokens, leanTermCommand) {
		return false
	}
	for len(tokens) > 0 {
		switch tokens[0].word {
		case "(", "[", "{", "⦃":
		default:
			return false
		}
		end := leanGroupEnd(tokens)
		if end == 0 {
			return false
		}
		tokens = tokens[end:]
	}
	return true
}

func leanStaticTactic(tokens []leanDeclarationToken) bool {
	if len(tokens) < 11 || !leanOnOneLine(tokens[:9]) || tokens[1].word != "macro" || tokens[2].kind != leanString ||
		tokens[3].word != ":" || tokens[4].word != "tactic" || tokens[5].word != "=>" ||
		tokens[6].word != "`" || tokens[7].word != "(" || tokens[8].word != "tactic" || tokens[9].word != "|" ||
		!leanAdjacent(tokens[6], tokens[7]) || leanGroupEnd(tokens[7:]) != len(tokens)-7 {
		return false
	}
	atom, plain := leanAtom(tokens[2].leanToken)
	if !plain || !leanStaticTacticAtom(atom) {
		return false
	}
	body := tokens[10 : len(tokens)-1]
	if len(body) == 0 || !leanTerms(body, leanTermQuotation) {
		return false
	}
	needTactic, line := true, body[0].line
	for _, t := range body {
		if strings.ContainsAny(t.word, "$«") || t.word == "sorry" || t.word == "admit" || t.word == atom {
			return false
		}
		if t.line != line {
			needTactic, line = true, t.line
		}
		switch t.word {
		case "by", "·", ";", "<;>":
			needTactic = true
			continue
		}
		if needTactic {
			switch t.word {
			case "(", "all_goals":
			case "constructor", "decide", "exact", "unfold":
				needTactic = false
			default:
				return false
			}
		}
	}
	return !needTactic
}

func leanStaticTacticAtom(atom string) bool {
	if !leanLexesAlone(atom) || leanUncertainBodyWord(atom) {
		return false
	}
	for i, r := range atom {
		if !('A' <= r && r <= 'Z' || 'a' <= r && r <= 'z' || r == '_' || i > 0 && '0' <= r && r <= '9') {
			return false
		}
	}
	switch atom {
	case "constructor", "decide", "exact", "unfold", "all_goals", "simp", "dsimp", "rw", "rfl", "trivial", "intro", "apply", "refine", "first", "skip", "done":
		return false
	}
	return true
}
