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
	decreasing       int
	decreasingCount  uint32
	derives          bool
	mutual           bool
	mutualColumn     int
	mutualMembers    int
	macros           map[string]string
}

func (d *leanDeclarations) read(t leanToken, rest []byte, interpolating bool) {
	if d.reason != "" {
		return
	}
	word := string(t.text)
	switch t.kind {
	case leanEnd:
		d.finish()
		if d.reason == "" && (d.wrapped || d.mutual || interpolating) {
			d.reason = "unfinished Lean command"
		}
		return
	case leanBlank:
		if strings.HasPrefix(word, "/-!") {
			if t.column != 0 || interpolating || d.wrapped || d.mutual {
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
		if leanUncertainBodyWord(word) || strings.HasPrefix(word, "#") || t.kind == leanUncertain || t.kind == leanRaw {
			d.reject(t, "unsupported Lean interpolation")
		}
		if t.kind == leanPlaceholder {
			d.count++
		}
		return
	}
	if t.beginsLine && len(d.command) > 0 {
		first := d.command[0]
		if first.word == "mutual" || t.column == 0 || d.mutual && t.column <= d.mutualColumn {
			d.boundary(current, rest)
		}
	}
	if d.reason != "" {
		return
	}
	if len(d.command) == 0 && t.column != 0 {
		if !d.mutual || d.mutualColumn != 0 && t.column != d.mutualColumn {
			d.reject(t, "indented Lean command")
			return
		}
		d.mutualColumn = t.column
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

func (d *leanDeclarations) boundary(next leanDeclarationToken, rest []byte) {
	i, prefix := leanDeclarationPrefix(d.command)
	kind := ""
	if prefix && i < len(d.command) {
		kind = d.command[i].word
	}
	if n := len(d.brackets); n != 0 {
		if n == 1 && next.word == d.brackets[0] &&
			(next.word == ")" && kind == "open" || next.word == "}" && leanDeclarationWord(kind)) {
			return
		}
		d.reject(next.leanToken, "column-zero token within Lean delimiters")
		return
	}
	if leanDeclarationWord(kind) && d.decreasing == 0 {
		switch next.word {
		case "termination_by":
			if d.termination == 0 {
				d.termination, d.terminationCount = len(d.command), d.count
				return
			}
		case "decreasing_by":
			d.decreasing, d.decreasingCount = len(d.command), d.count
			return
		case "deriving":
			lexer := leanLexer{rest: rest}
			word, _, _ := lexer.word()
			if leanDerivableDeclaration(kind) && word != "instance" {
				return
			}
		case "where":
			if leanDerivableDeclaration(kind) || kind == "class" {
				return
			}
		}
	}
	if !prefix || i != len(d.command) {
		d.finish()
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
	case d.decreasing != 0 && len(d.command) == d.decreasing+1:
		d.reject(d.command[d.decreasing].leanToken, "unsupported Lean decreasing_by")
	case !d.match(d.command):
		d.reject(head.leanToken, "unsupported Lean "+leanCommandDescription(head.word))
	}
	d.command = d.command[:0]
	d.count = 0
	d.termination, d.decreasing = 0, 0
}

func (d *leanDeclarations) terminationAllowed() bool {
	measure, count := d.command[d.termination:], d.count
	if d.decreasing != 0 {
		measure, count = d.command[d.termination:d.decreasing], d.decreasingCount
	}
	return len(measure) > 1 && leanOnOneLine(measure) && count == d.terminationCount &&
		!slices.ContainsFunc(measure[1:], func(t leanDeclarationToken) bool {
			return t.word == "termination_by" || t.word == "decreasing_by"
		})
}

func (d *leanDeclarations) match(tokens []leanDeclarationToken) bool {
	if tokens[0].word == "noncomputable" && len(tokens) >= 2 && tokens[1].word == "section" {
		return !d.wrapped && !d.mutual && leanOnOneLine(tokens) && d.scope("section", tokens[2:])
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
	if d.mutual {
		if kind != "end" || len(tokens) != 1 || tokens[0].column != 0 || d.mutualMembers == 0 {
			return false
		}
		d.mutual, d.mutualColumn, d.mutualMembers = false, 0, 0
		return true
	}
	args := tokens[1:]
	if len(args) > 1 && args[len(args)-1].word == "in" {
		body := args[:len(args)-1]
		switch kind {
		case "open":
			d.wrapped = d.count == 0 && leanOpen(body)
		case "set_option":
			d.wrapped = leanOnOneLine(tokens) && leanOption(body)
		case "omit":
			d.wrapped = leanOnOneLine(tokens) && leanOmit(body, d.count)
		case "attribute":
			d.wrapped = leanOnOneLine(tokens) && len(body) == 5 &&
				body[1].word == "local" && body[2].word == "irreducible" &&
				leanSimpleAttribute(body, "[") == 4 && leanBareName(body[4])
		default:
			return false
		}
		return d.wrapped
	}
	if d.wrapped {
		return false
	}
	switch kind {
	case "open":
		return d.count == 0 && leanOpen(args)
	case "macro", "local", "scoped", "notation":
		return kind == "local" && leanStaticTactic(tokens) || d.staticMacro(tokens)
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
	case "mutual":
		d.mutual = len(args) == 0
		return d.mutual
	case "export":
		return leanSelection(args)
	case "include":
		return leanNames(args)
	case "deriving":
		if len(args) < 4 || args[0].word != "instance" || args[len(args)-2].word != "for" ||
			!leanBareName(args[len(args)-1]) || !leanDerivingClasses(args[1:len(args)-2]) || d.count != 0 {
			return false
		}
		d.derives = true
		return true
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
	if len(tokens) == 0 {
		return false
	}
	if tokens[0].word == "scoped" {
		return leanOnOneLine(tokens) && leanNames(tokens[1:])
	}
	if len(tokens) >= 3 && tokens[1].word == "hiding" {
		return leanOnOneLine(tokens) && leanBareName(tokens[0]) && leanNames(tokens[2:])
	}
	if leanSelection(tokens) {
		return true
	}
	return leanOnOneLine(tokens) && leanNames(tokens)
}

func leanSelection(tokens []leanDeclarationToken) bool {
	return len(tokens) >= 4 && leanBareName(tokens[0]) && tokens[1].word == "(" &&
		tokens[len(tokens)-1].word == ")" && leanNames(tokens[2:len(tokens)-1])
}

func leanOmit(tokens []leanDeclarationToken, count uint32) bool {
	return count == 0 && len(tokens) > 2 && tokens[0].word == "[" &&
		leanGroupEnd(tokens) == len(tokens) && leanTerms(tokens, leanTermCommand)
}

func leanDerivableDeclaration(kind string) bool {
	return kind == "structure" || kind == "inductive"
}

var leanCoreDeriving = map[string]bool{
	"BEq": true, "DecidableEq": true, "FromJson": true, "Hashable": true,
	"Inhabited": true, "LawfulBEq": true, "Lean.FromJson": true, "Lean.Server.RpcEncodable": true,
	"Lean.ToExpr": true, "Lean.ToJson": true, "Lean.TypeName": true, "Nonempty": true,
	"Ord": true, "ReflBEq": true, "Repr": true, "RpcEncodable": true, "SizeOf": true,
	"ToExpr": true, "ToJson": true, "TypeName": true,
}

func leanDerivingClasses(tokens []leanDeclarationToken) bool {
	if len(tokens)%2 != 1 {
		return false
	}
	for i, token := range tokens {
		if i%2 == 0 && !leanCoreDeriving[token.word] || i%2 == 1 && token.word != "," {
			return false
		}
	}
	return true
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
		i == 1 && (tokens[i].word == "irreducible" || tokens[i].word == "instance_reducible" ||
			opener == "[" && tokens[i].word == "reducible") ||
		opener == "[" && tokens[1].word == "local" && (tokens[i].word == "irreducible" || tokens[i].word == "instance") {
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
	if d.mutual {
		if d.command[0].column != d.mutualColumn || d.mutualColumn == 0 || d.wrapped ||
			kind != "def" && kind != "theorem" && kind != "lemma" && kind != "inductive" {
			return false
		}
		d.mutualMembers++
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
		if name := args[0]; name.kind == leanName && name.isName() && name.word != "_" && name.word != "where" &&
			(name.word == "stop" || !leanUncertainBodyWord(name.word)) {
			full := leanQualifiedName(d.namespace, string(leanPlainName(name.text)))
			declaration.Name = &full
			args = args[1:]
		} else if kind != "instance" || !strings.Contains(" ( [ { ⦃ : ", " "+name.word+" ") {
			return false
		}
	}
	if leanDerivableDeclaration(kind) {
		for i, token := range args {
			if token.word != "deriving" {
				continue
			}
			if !leanOnOneLine(args[i:]) || !leanDerivingClasses(args[i+1:]) {
				return false
			}
			d.derives, args = true, args[:i]
			break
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
	head, _, _ := strings.Cut(word, ".")
	return leanBoundaryWord(word) || leanHashCommands[head] || strings.HasPrefix(word, "`") || leanLastPartIsSorryAx(word)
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
		stopName := context != leanTermQuotation && t.word == "stop" && leanStopName(tokens, i, signature)
		field := context != leanTermQuotation && i > 0 && t.kind == leanOther && t.isName() &&
			tokens[i-1].word == "." && leanAdjacent(tokens[i-1], t) && !leanLastPartIsSorryAx(t.word)
		if t.kind == leanUncertain || t.kind == leanRaw || !stopName && !field && leanUncertainBodyWord(t.word) || t.word == "@[" ||
			context == leanTermCommand && depth == 0 && t.word == "in" ||
			context == leanTermQuotation && strings.HasPrefix(t.word, "#") && len(t.word) > 1 {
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

func leanStopName(tokens []leanDeclarationToken, i int, signature bool) bool {
	if i == 0 || tokens[i].beginsLine {
		return false
	}
	typed := i+1 < len(tokens) && tokens[i].line == tokens[i+1].line && tokens[i+1].word == ":"
	switch tokens[i-1].word {
	case "by", ";", "<;>", "·", "|", "=>":
		return false
	case "(", "{", "⦃", "[":
		return signature && typed
	case "have", "let", "fun", "λ", "obtain", "case":
		return true
	}
	return typed || i+1 < len(tokens) && tokens[i].line == tokens[i+1].line && tokens[i+1].word == ":="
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

func (d *leanDeclarations) staticMacro(tokens []leanDeclarationToken) bool {
	if d.count != 0 {
		return false
	}
	if tokens[0].word == "local" || tokens[0].word == "scoped" {
		tokens = tokens[1:]
	}
	if len(tokens) < 4 || tokens[0].word != "macro" && tokens[0].word != "notation" || tokens[1].kind != leanString {
		return false
	}
	atom, plain := leanAtom(tokens[1].leanToken)
	if _, exists := d.macros[atom]; exists || !plain || !leanStaticTacticAtom(atom) || atom == "id" {
		return false
	}
	arrow := slices.IndexFunc(tokens, func(t leanDeclarationToken) bool { return t.word == "=>" })
	if arrow < 2 || arrow == len(tokens)-1 {
		return false
	}
	head, expression := tokens[2:arrow], tokens[arrow+1:]
	notation := tokens[0].word == "notation"
	category := "term"
	if !notation {
		n := len(head)
		if n < 2 || head[n-2].word != ":" {
			return false
		}
		category, head = head[n-1].word, head[:n-2]
		if category != "term" && category != "tactic" || len(expression) < 4 ||
			expression[0].word != "`" || expression[1].word != "(" || !leanAdjacent(expression[0], expression[1]) ||
			leanGroupEnd(expression[1:]) != len(expression)-1 {
			return false
		}
		expression = expression[2 : len(expression)-1]
		if len(expression) >= 2 && expression[0].word == category && expression[1].word == "|" {
			expression = expression[2:]
		} else if category == "tactic" {
			return false
		}
	}
	parameters, valid := leanStaticParameters(head, notation)
	if !valid {
		return false
	}
	unary := ""
	if category == "term" && len(parameters) == 1 && parameters[head[0].word] == "term" &&
		(notation && len(head) == 1 || !notation && len(head) == 3) {
		unary = "term"
	}
	if category == "tactic" && len(expression) > 0 && expression[0].word == "exact" {
		category, expression = "term", expression[1:]
	}
	if rest, ok := d.staticExpression(expression, category, parameters, notation); !ok || len(rest) != 0 || len(parameters) != 0 {
		return false
	}
	if d.macros == nil {
		d.macros = make(map[string]string)
	}
	d.macros[atom] = unary
	return true
}

func leanStaticParameters(head []leanDeclarationToken, notation bool) (map[string]string, bool) {
	parameters := make(map[string]string)
	for len(head) > 0 {
		if head[0].kind == leanString {
			atom, plain := leanAtom(head[0].leanToken)
			if !plain || !slices.Contains([]string{",", "[", "]", "(", ")"}, atom) {
				return nil, false
			}
			head = head[1:]
			continue
		}
		name := head[0].word
		if !leanBareName(head[0]) || strings.Contains(name, ".") || parameters[name] != "" {
			return nil, false
		}
		if notation {
			parameters[name], head = "term", head[1:]
			continue
		}
		if len(head) < 3 || head[1].word != ":" {
			return nil, false
		}
		switch head[2].word {
		case "term", "tactic", "ident", "num":
			parameters[name], head = head[2].word, head[3:]
		default:
			return nil, false
		}
	}
	return parameters, true
}

func (d *leanDeclarations) staticExpression(tokens []leanDeclarationToken, category string, parameters map[string]string, notation bool) ([]leanDeclarationToken, bool) {
	if len(tokens) == 0 {
		return nil, false
	}
	word := tokens[0].word
	if !notation && word == "$" {
		if len(tokens) < 2 || !leanAdjacent(tokens[0], tokens[1]) {
			return nil, false
		}
		tokens, word = tokens[1:], tokens[1].word
	} else if !notation || parameters[word] == "" {
		if word == "(" {
			end := leanGroupEnd(tokens)
			if end < 3 {
				return nil, false
			}
			rest, ok := d.staticExpression(tokens[1:end-1], category, parameters, notation)
			return tokens[end:], ok && len(rest) == 0
		}
		if category == "term" && word == "True.intro" {
			return tokens[1:], true
		}
		if category == "term" && (word == "id" || d.macros[word] == "term") {
			return d.staticExpression(tokens[1:], category, parameters, notation)
		}
		return nil, false
	}
	kind := parameters[word]
	if kind != category && !(category == "term" && (kind == "ident" || kind == "num")) {
		return nil, false
	}
	delete(parameters, word)
	return tokens[1:], true
}
