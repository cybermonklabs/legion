package main

import (
	"bytes"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

type leanKind int

const (
	leanOther leanKind = iota
	leanEnd
	leanBlank
	leanDot
	leanPipeDot
	leanBar
	leanMinus
	leanListStart
	leanModifier
	leanTacticStart
	leanCloseBracket
	leanString
	leanName
	leanAdmit
	leanPlaceholder
	leanPrefix
	leanForm
	leanArrow
	leanDefine
	leanGrammarCommand
	leanAttributeRegistration
	leanUncertain
	leanRaw
)

var leanNameKinds = map[string]leanKind{
	"sorry": leanPlaceholder, "admit": leanAdmit, "by": leanTacticStart, "s!": leanPrefix, "m!": leanPrefix, "f!": leanPrefix, "v!": leanPrefix,
	"private": leanModifier, "public": leanModifier, "protected": leanModifier, "meta": leanModifier,
	"noncomputable": leanModifier, "unsafe": leanModifier, "partial": leanModifier, "nonrec": leanModifier,
	"raw⟦": leanRaw, "html%": leanRaw, "import": leanUncertain,
	"syntax": leanGrammarCommand, "macro": leanGrammarCommand, "elab": leanGrammarCommand, "notation": leanGrammarCommand,
	"infix": leanGrammarCommand, "infixl": leanGrammarCommand, "infixr": leanGrammarCommand,
	"prefix": leanGrammarCommand, "postfix": leanGrammarCommand, "binder_predicate": leanGrammarCommand,
	"leading_parser": leanRaw, "trailing_parser": leanRaw, "register_parser_alias": leanRaw, "declare_simp_like_tactic": leanRaw,
	"register_simp_attr": leanAttributeRegistration, "register_sym_simp_attr": leanAttributeRegistration,
	"register_grind_attr": leanAttributeRegistration, "register_label_attr": leanAttributeRegistration,
}

var leanOperators = []struct {
	text string
	kind leanKind
}{
	{"|>.", leanPipeDot}, {"|||", leanOther}, {"||", leanOther}, {"<|", leanOther}, {"|", leanBar},
	{"<;>", leanTacticStart}, {"...", leanDot}, {"..", leanDot}, {".", leanDot}, {"-", leanMinus},
	{"@[", leanListStart}, {"[", leanListStart}, {",", leanListStart}, {"]", leanCloseBracket}, {"=>", leanArrow}, {":=", leanDefine},
}

var leanFormArguments = map[string][]leanKind{
	"println!": nil, "throwError": nil, "dbg_trace": nil, "reportIssue!": nil, "reportDbgIssue!": nil, "reportEMatchIssue!": nil,
	"trace[": {leanName, leanCloseBracket}, "trace_goal[": {leanName, leanCloseBracket}, "Macro.trace[": {leanName, leanCloseBracket},
	"throwErrorAt": {leanName}, "throwNamedError": {leanName}, "throwNamedErrorAt": {leanName, leanName},
	"logNamedError": {leanName}, "logNamedErrorAt": {leanName, leanName},
	"logNamedWarning": {leanName}, "logNamedWarningAt": {leanName, leanName},
}

type sourceDeclaration struct {
	Kind  string  `json:"kind"`
	Name  *string `json:"name"`
	Count uint32  `json:"count"`
}

type leanSource struct {
	imports       []string
	count         uint32
	certain       bool
	raw           bool
	rewrites      bool
	interpolators []string
	declarations  []sourceDeclaration
	parserTypes   leanParserTypes
	quotedParsers leanQuotationParsers
	namedParsers  leanQuotationParsers
}

func readLean(text []byte, interpolators map[string]bool) leanSource {
	source := readLeanDeclarations(text, interpolators)
	source.resolveParsers(leanScope{})
	return source
}

func readLeanDeclarations(text []byte, interpolators map[string]bool) leanSource {
	var declarations leanDeclarations
	source := scanLean(text, interpolators, &declarations)
	source.declarations = declarations.list
	source.certain = source.certain && !declarations.uncertain
	return source
}

func (s *leanSource) resolveParsers(scope leanScope) {
	s.raw = s.raw || s.parserTypes.mayBeRaw(scope.parserTypes, true) || s.quotedParsers&scope.namedParsers != 0
	s.certain = s.certain && !s.raw
}

func scanLean(text []byte, interpolators map[string]bool, declarations *leanDeclarations) leanSource {
	lexer := leanLexer{rest: text, interpolators: interpolators, opensLine: true}
	imports, plain, known := lexer.header()
	source := leanSource{imports: imports, certain: plain && known, raw: !known}
	var catalog leanDeclarations
	reader := declarations
	if bytes.Contains(text, []byte("Parser")) {
		if reader == nil {
			reader = &catalog
			reader.catalogOnly = true
		}
		reader.parserTypes = &source.parserTypes
	}
	var grammar leanGrammar
	var arguments []leanKind
	awaiting, formLine, prefixed, unclear := false, 0, false, false
	for {
		line, rest := lexer.line, lexer.rest
		isMessage := awaiting && len(arguments) == 0 && line == formLine
		inInterpolation := len(lexer.openBraces) > 0
		token := lexer.next(prefixed || isMessage)
		if token.kind == leanBlank {
			continue
		}
		grammar.read(token, lexer.rest)
		if grammar.parserType != "" && lexer.parserTakesArgument() {
			grammar.parserType = ""
		}
		if reader != nil && !inInterpolation {
			if reader.parserTypes != nil {
				reader.observeParserType(token, lexer.rest, &grammar)
			}
			reader.read(token, lexer.rest)
		} else if grammar.parserType != "" {
			source.raw = true
		}
		switch {
		case !awaiting:
		case len(arguments) > 0 && token.kind == arguments[0]:
			arguments = arguments[1:]
		default:
			awaiting = false
			unclear = unclear || !isMessage || token.kind != leanString
		}
		switch token.kind {
		case leanEnd:
			source.raw, source.rewrites, source.interpolators = source.raw || grammar.raw, grammar.rewrites, grammar.interpolators
			source.quotedParsers, source.namedParsers = grammar.quotedParsers, grammar.namedParsers
			source.raw = source.raw || source.quotedParsers&source.namedParsers != 0
			if reader != nil && reader.parserTypes != nil {
				source.parserTypes.incomplete = reader.uncertain || !plain || !known
			}
			source.certain = source.certain && !source.raw && !source.rewrites && len(source.interpolators) == 0
			return source
		case leanUncertain, leanRaw:
			source.certain = false
		case leanPlaceholder:
			source.count++
			if declarations != nil {
				declarations.addPlaceholder()
			}
		case leanForm:
			awaiting, formLine, arguments = true, line, leanFormArguments[string(token.text)]
		case leanString:
			if unclear && token.brace && !prefixed && grammar.command == "" {
				source.certain = false
				source.raw = source.raw || !isMessage && leanInterpolatedWidth(rest) != len(token.text)
			}
		}
		prefixed = token.kind == leanPrefix
	}
}

var leanDeclarationKinds = map[string]bool{
	"theorem": true, "def": true, "abbrev": true, "instance": true, "example": true,
	"axiom": true, "opaque": true, "structure": true, "inductive": true, "class": true, "coinductive": true,
}

var leanOtherCommands = map[string]bool{
	"attribute": true, "variable": true, "universe": true, "include": true, "omit": true,
	"export": true, "initialize": true, "builtin_initialize": true, "register_option": true,
	"macro_rules": true, "elab_rules": true, "add_decl_doc": true, "run_cmd": true,
	"unlock_limits": true, "assert_not_exists": true, "assert_not_imported": true,
	"deprecated_syntax": true, "deprecated_module": true, "init_quot": true, "docs_to_verso": true,
	"register_tactic_tag": true, "tactic_extension": true, "recommended_spelling": true,
	"gen_injective_theorems%": true, "register_error_explanation": true,
}

type leanDeclarationScope struct {
	name        string
	namespace   string
	requiresEnd bool
}

type leanDeclarations struct {
	list           []sourceDeclaration
	active         *sourceDeclaration
	scopes         []leanDeclarationScope
	namespace      string
	pending        string
	column         int
	brackets       int
	prefix         bool
	nonDeclaration bool
	uncertain      bool
	catalogOnly    bool
	current        sourceDeclaration
	parserTypes    *leanParserTypes
	parserMentions map[string]bool
	parserOpened   bool
	parserExported bool
	parserHidden   bool
}

func (d *leanDeclarations) read(t leanToken, rest []byte) {
	word := string(t.text)
	if t.kind == leanEnd {
		d.readName(t, "")
		for _, scope := range d.scopes {
			d.uncertain = d.uncertain || scope.requiresEnd
		}
		return
	}
	inside := d.brackets > 0
	switch word {
	case "(", "[", "@[", "{", "⟨", "⦃", "⟦":
		d.brackets++
	case ")", "]", "}", "⟩", "⦄", "⟧":
		d.brackets = max(d.brackets-1, 0)
	default:
		if t.kind == leanForm && strings.HasSuffix(word, "[") {
			d.brackets++
		}
	}
	if inside {
		if d.pending == "instance binder" {
			d.pending = ""
			if word == "priority" {
				d.pending = "instance"
			}
		}
		if t.kind == leanModifier && word == "]" && d.brackets == 0 && t.inAttribute {
			d.prefix = true
		}
		return
	}
	if d.readName(t, word) {
		return
	}
	if d.active == nil && word == "in" && t.kind == leanName {
		d.prefix = true
		return
	}
	head := d.prefix || t.beginsLine && (d.active == nil || t.column <= d.column)
	named := t.kind == leanName
	declaration := named && (leanDeclarationKinds[word] || head && word == "lemma")
	scope := named && (word == "namespace" || word == "section" || word == "end" || word == "mutual" || word == "with_weak_namespace")
	modifier := head && (word == "@[" || t.kind == leanModifier || named && (word == "local" || word == "scoped"))
	directive := false
	if word == "#" {
		width, closed := leanNameWidth(rest)
		directive = width > 0 && closed
	}
	command := named && (leanOtherCommands[word] || head && (word == "open" || word == "set_option")) ||
		directive || t.kind == leanGrammarCommand || t.kind == leanAttributeRegistration
	if !modifier && !declaration && !scope && !command {
		if named && t.beginsLine && t.column <= d.column && word != "where" && word != "termination_by" && word != "decreasing_by" {
			d.active, d.nonDeclaration = nil, false
		}
		return
	}
	if t.beginsLine && !d.prefix {
		d.column = t.column
	}
	d.prefix = false
	switch {
	case modifier:
		d.active, d.prefix, d.nonDeclaration = nil, true, false
	case declaration:
		if d.catalogOnly {
			d.current = sourceDeclaration{Kind: word}
			d.active = &d.current
		} else {
			d.list = append(d.list, sourceDeclaration{Kind: word})
			d.active = &d.list[len(d.list)-1]
		}
		d.nonDeclaration = false
		if word != "example" {
			d.pending = word
		}
	case scope:
		d.active, d.nonDeclaration = nil, false
		d.parserHidden = false
		if word == "with_weak_namespace" {
			d.uncertain = true
		} else if word == "mutual" {
			d.scopes = append(d.scopes, leanDeclarationScope{namespace: d.namespace, requiresEnd: true})
		} else {
			d.pending = word
		}
	case command:
		d.active, d.nonDeclaration = nil, true
		d.parserHidden = false
	}
}

func (d *leanDeclarations) addPlaceholder() {
	if d.active != nil {
		d.active.Count++
	} else if !d.nonDeclaration {
		d.uncertain = true
	}
}

func (d *leanDeclarations) readName(t leanToken, word string) bool {
	pending := d.pending
	if pending == "" {
		return false
	}
	d.pending = ""
	name := ""
	scopeName := pending == "namespace" || pending == "section" || pending == "end"
	if t.kind == leanName && t.isName() && word != "_" && word != "where" &&
		!leanDeclarationKinds[word] && !leanOtherCommands[word] && word != "namespace" &&
		word != "section" && word != "end" && word != "mutual" &&
		!(t.beginsLine && (scopeName || word == "lemma")) {
		name = string(leanPlainName(t.text))
	}
	switch pending {
	case "namespace", "section":
		d.scopes = append(d.scopes, leanDeclarationScope{name: name, namespace: d.namespace})
		if pending == "namespace" {
			d.uncertain = d.uncertain || name == ""
			d.namespace = leanQualifiedName(d.namespace, name)
		}
	case "end":
		if n := len(d.scopes); n > 0 {
			scope := d.scopes[n-1]
			d.uncertain = d.uncertain || name != "" && name != scope.name
			d.namespace, d.scopes = scope.namespace, d.scopes[:n-1]
		} else {
			d.uncertain = true
		}
	default:
		if pending == "instance" && word == "(" {
			d.pending = "instance binder"
		}
		if name != "" {
			parserName := d.parserTypes != nil && (name == "Parser" || strings.HasSuffix(name, ".Parser"))
			if !d.catalogOnly || strings.Contains(name, ".") || parserName {
				full := leanQualifiedName(d.namespace, name)
				if parserName {
					isType := pending == "inductive" || pending == "structure" || pending == "class"
					d.parserTypes.bind(full, isType && !d.parserHidden)
				}
				d.active.Name = &full
			}
		} else if pending != "instance" {
			d.uncertain = true
		}
		d.parserHidden = false
	}
	return name != ""
}

func leanQualifiedName(namespace, name string) string {
	if root, ok := strings.CutPrefix(name, "_root_."); ok {
		return root
	}
	if namespace == "" {
		return name
	}
	return namespace + "." + name
}

func leanInterpolatedWidth(text []byte) int {
	lexer := leanLexer{rest: text}
	prefixed := true
	for token := lexer.next(true); token.kind != leanEnd; token = lexer.next(prefixed) {
		if len(lexer.openBraces) == 0 {
			return len(text) - len(lexer.rest)
		}
		if token.kind == leanString && token.brace && !prefixed {
			return 0
		}
		if token.kind != leanBlank {
			prefixed = token.kind == leanPrefix
		}
	}
	return 0
}

type leanToken struct {
	kind        leanKind
	text        []byte
	brace       bool
	opensLine   bool
	beginsLine  bool
	inAttribute bool
	column      int
}

type leanLexer struct {
	rest         []byte
	line         int
	column       int
	last         leanKind
	beforeLast   leanKind
	termEnded    bool
	afterField   bool
	afterLoose   bool
	openBraces   []int
	inAttributes int

	opensLine     bool
	linesUsed     int
	interpolators map[string]bool
}

func (l *leanLexer) next(interpolated bool) leanToken {
	if len(l.rest) == 0 {
		return leanToken{kind: leanEnd}
	}
	line := l.line
	token := l.read(interpolated)
	token.opensLine, token.beginsLine, token.inAttribute = l.opensLine, line >= l.linesUsed, l.inAttributes > 0
	token.column = l.column
	l.rest = l.rest[len(token.text):]
	l.opensLine = token.text[len(token.text)-1] == '\n'
	newlines := bytes.Count(token.text, []byte("\n"))
	l.line += newlines
	if newlines == 0 {
		l.column += len(token.text)
	} else {
		l.column = len(token.text) - bytes.LastIndexByte(token.text, '\n') - 1
	}
	isDot := token.kind == leanDot && len(token.text) == 1
	l.afterField, l.afterLoose = isDot && l.termEnded || token.kind == leanPipeDot, isDot && !l.termEnded
	last, _ := utf8.DecodeLastRune(token.text)
	l.termEnded = leanNameRest(last) || strings.ContainsRune(`)]}⟩"`, last)
	if last == '[' && (l.inAttributes > 0 || token.text[0] == '@') {
		l.inAttributes++
	}
	if token.kind == leanCloseBracket && l.inAttributes > 0 {
		if l.inAttributes--; l.inAttributes == 0 {
			token.kind = leanModifier
		}
	}
	if token.kind != leanBlank {
		l.last, l.beforeLast, l.linesUsed = token.kind, l.last, l.line+1
	}
	return token
}

func (l leanLexer) parserTakesArgument() bool {
	// Keep the original distinction between a bare Parser and an application.
	l.openBraces = slices.Clone(l.openBraces)
	for token := l.next(false); ; token = l.next(false) {
		if token.kind == leanBlank {
			continue
		}
		return !token.opensLine && (token.isName() || token.kind == leanOther && strings.Contains("(_⟨", string(token.text)))
	}
}

func (l *leanLexer) header() (imports []string, plain, known bool) {
	first, last := true, -1
	plain = true
	for {
		start := *l
		word, line, documented := l.word()
		if !documented && (first && word == "module" || len(imports) == 0 && word == "prelude") {
			first, plain = false, false
			continue
		}
		if first = false; !documented && (word == "module" || word == "prelude") {
			return imports, false, false
		}
		modified := false
		for !documented && (word == "public" || word == "meta") {
			modified = true
			word, _, documented = l.word()
		}
		if documented || word != "import" {
			*l = start
			return imports, plain, line != last
		}
		name, _, documented := l.word()
		if name == "all" {
			modified = true
			name, _, documented = l.word()
		}
		if width, closed := leanNameWidth([]byte(name)); documented || !closed || width == 0 || width != len(name) {
			return imports, false, false
		}
		imports, plain, last = append(imports, string(leanPlainName([]byte(name)))), plain && !modified, l.line
	}
}

func (l *leanLexer) word() (word string, line int, documented bool) {
	for {
		line = l.line
		token := l.next(false)
		if token.kind != leanBlank {
			return string(token.text), line, documented
		}
		documented = documented || bytes.HasPrefix(token.text, []byte("/--")) || bytes.HasPrefix(token.text, []byte("/-!"))
	}
}

func (l *leanLexer) mayBeRawName() bool {
	return l.afterField || l.afterLoose || l.last == leanBar || l.last == leanModifier ||
		l.last == leanMinus && (l.beforeLast == leanListStart || l.beforeLast == leanBar)
}

func (l *leanLexer) read(interpolated bool) leanToken {
	text, level := l.rest, len(l.openBraces)-1
	of := func(kind leanKind, width int) leanToken { return leanToken{kind: kind, text: text[:width]} }
	switch text[0] {
	case ' ', '\t', '\r', '\n':
		return of(leanBlank, 1)
	case '"':
		return l.readString(leanString, 1, interpolated)
	case '{':
		if level >= 0 {
			l.openBraces[level]++
		}
		return of(leanOther, 1)
	case '}':
		if level >= 0 && l.openBraces[level] == 0 {
			l.openBraces = l.openBraces[:level]
			return l.readString(leanOther, 1, true)
		}
		if level >= 0 {
			l.openBraces[level]--
		}
		return of(leanOther, 1)
	case '\'':
		return of(leanOther, leanCharacter(text))
	case '`':
		ticks := len(text) - len(bytes.TrimLeft(text, "`"))
		width, closed := leanNameWidth(text[ticks:])
		if !closed {
			return of(leanUncertain, ticks+width)
		}
		return of(leanOther, ticks+width)
	}
	if bytes.HasPrefix(text, []byte("--")) {
		return of(leanBlank, until(text, "\n"))
	}
	if bytes.HasPrefix(text, []byte("/-")) {
		return of(leanBlank, leanBlockComment(text))
	}
	if bytes.HasPrefix(text, []byte(`b"`)) {
		return l.readString(leanOther, 2, false)
	}
	if width := leanRawString(text); width > 0 {
		return of(leanOther, width)
	}
	width, closed := leanNameWidth(text)
	if width == 0 {
		for _, operator := range leanOperators {
			if !bytes.HasPrefix(text, []byte(operator.text)) {
				continue
			}
			if operator.kind == leanTacticStart && l.mayBeRawName() {
				return of(leanUncertain, len(operator.text))
			}
			return of(operator.kind, len(operator.text))
		}
		_, width = utf8.DecodeRune(text)
		return of(leanOther, width)
	}
	kind, width := leanNameKind(text, width)
	switch {
	case !closed:
		return of(leanUncertain, width)
	case kind == leanRaw || kind == leanAttributeRegistration:
		return of(kind, width)
	case l.afterField:
		return of(leanOther, width)
	case kind == leanGrammarCommand && !l.afterLoose:
		return of(kind, width)
	case kind != leanName && kind != leanModifier && l.mayBeRawName():
		return of(leanUncertain, width)
	case l.afterLoose:
		return of(leanOther, width)
	case kind == leanAdmit && l.last == leanTacticStart:
		return of(leanPlaceholder, width)
	case kind == leanAdmit, kind == leanName && l.interpolators[string(text[:width])]:
		return of(leanUncertain, width)
	}
	return of(kind, width)
}

func leanNameKind(text []byte, width int) (leanKind, int) {
	if bytes.HasSuffix(leanLastPart(text[:width]), []byte("rawIdent")) {
		return leanRaw, width
	}
	_, mark := utf8.DecodeRune(text[width:])
	for _, end := range []int{width, width + mark} {
		if kind, special := leanNameKinds[string(text[:end])]; special {
			return kind, end
		}
		if _, form := leanFormArguments[string(text[:end])]; form {
			return leanForm, end
		}
	}
	return leanName, width
}

func (l *leanLexer) readString(kind leanKind, from int, interpolated bool) leanToken {
	token := leanToken{kind: kind, text: l.rest}
	for i := from; i < len(l.rest); i++ {
		switch l.rest[i] {
		case '"':
			token.text = l.rest[:i+1]
			return token
		case '\\':
			i++
			token.brace = token.brace || bytes.HasPrefix(l.rest[i:], []byte("{"))
		case '{':
			token.brace = true
			if interpolated {
				l.openBraces = append(l.openBraces, 0)
				token.text = l.rest[:i+1]
				return token
			}
		}
	}
	return token
}

func until(text []byte, end string) int {
	if i := bytes.Index(text, []byte(end)); i >= 0 {
		return i + len(end)
	}
	return len(text)
}

func leanBlockComment(text []byte) int {
	depth, i := 1, len("/-")
	if bytes.HasPrefix(text, []byte("/--")) {
		i = len("/--")
	}
	for i+1 < len(text) {
		switch string(text[i : i+2]) {
		case "/-":
			depth++
			i += 2
		case "-/":
			depth--
			i += 2
			if depth == 0 {
				return i
			}
		default:
			i++
		}
	}
	return len(text)
}

func leanRawString(text []byte) int {
	if text[0] != 'r' {
		return 0
	}
	quote := len(text) - len(bytes.TrimLeft(text[1:], "#"))
	if quote == len(text) || text[quote] != '"' {
		return 0
	}
	return quote + 1 + until(text[quote+1:], `"`+strings.Repeat("#", quote-1))
}

const leanLongestEscape = len(`u03b1`)

func leanCharacter(text []byte) int {
	if bytes.HasPrefix(text, []byte("''")) {
		return 2
	}
	if bytes.HasPrefix(text, []byte(`'\`)) && len(text) > 3 {
		escape := text[3:min(len(text), len(`'\`)+leanLongestEscape+1)]
		if end := bytes.IndexByte(escape, '\''); end >= 0 {
			return 3 + end + 1
		}
		return 1
	}
	_, size := utf8.DecodeRune(text[1:])
	if 1+size < len(text) && text[1+size] == '\'' {
		return size + 2
	}
	return 1
}

func leanNameWidth(text []byte) (width int, closed bool) {
	width, closed = leanNamePart(text)
	for width > 0 && closed && width < len(text) && text[width] == '.' {
		part, partClosed := leanNamePart(text[width+1:])
		if part == 0 {
			break
		}
		width, closed = width+1+part, partClosed
	}
	return width, closed
}

func leanPlainName(name []byte) []byte {
	if !bytes.Contains(name, []byte("«")) {
		return name
	}
	parts := leanNameParts(string(name))
	for i, part := range parts {
		if width, _ := leanNamePart([]byte(part)); width == 0 || width != len(part) || strings.HasPrefix(part, "«") {
			parts[i] = "«" + part + "»"
		}
	}
	return []byte(strings.Join(parts, "."))
}

func leanLastPart(name []byte) []byte {
	name = leanPlainName(name)
	return name[bytes.LastIndexByte(name, '.')+1:]
}

func leanNamePart(text []byte) (width int, closed bool) {
	if bytes.HasPrefix(text, []byte("«")) {
		width = until(text, "»")
		return width, bytes.HasSuffix(text[:width], []byte("»"))
	}
	for width < len(text) {
		r, size := utf8.DecodeRune(text[width:])
		if !leanNameStart(r) && (width == 0 || !leanNameRest(r)) {
			break
		}
		width += size
	}
	return width, true
}

func leanNameStart(r rune) bool {
	return 'a' <= r && r <= 'z' || 'A' <= r && r <= 'Z' || r == '_' || unicode.Is(leanLetterLike, r)
}

func leanNameRest(r rune) bool {
	return '0' <= r && r <= '9' || r == '\'' || r == '!' || r == '?' || unicode.Is(leanSubscript, r)
}

var leanLetterLike = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x00c0, Hi: 0x00d6, Stride: 1},
		{Lo: 0x00d8, Hi: 0x00f6, Stride: 1},
		{Lo: 0x00f8, Hi: 0x017f, Stride: 1},
		{Lo: 0x0391, Hi: 0x039f, Stride: 1},
		{Lo: 0x03a1, Hi: 0x03a2, Stride: 1},
		{Lo: 0x03a4, Hi: 0x03a9, Stride: 1},
		{Lo: 0x03b1, Hi: 0x03ba, Stride: 1},
		{Lo: 0x03bc, Hi: 0x03fb, Stride: 1},
		{Lo: 0x1f00, Hi: 0x1ffe, Stride: 1},
		{Lo: 0x2100, Hi: 0x214f, Stride: 1},
	},
	R32: []unicode.Range32{{Lo: 0x1d49c, Hi: 0x1d59f, Stride: 1}},
}

var leanSubscript = &unicode.RangeTable{
	R16: []unicode.Range16{
		{Lo: 0x1d62, Hi: 0x1d6a, Stride: 1},
		{Lo: 0x2080, Hi: 0x2089, Stride: 1},
		{Lo: 0x2090, Hi: 0x209c, Stride: 1},
		{Lo: 0x2c7c, Hi: 0x2c7c, Stride: 1},
	},
}
