package main

import (
	"bytes"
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
	leanUncertain
	leanRaw
)

var leanNameKinds = map[string]leanKind{
	"sorry": leanPlaceholder, "admit": leanAdmit, "by": leanTacticStart, "s!": leanPrefix, "m!": leanPrefix, "f!": leanPrefix, "v!": leanRaw,
	"private": leanModifier, "public": leanModifier, "protected": leanModifier, "meta": leanModifier,
	"noncomputable": leanModifier, "unsafe": leanModifier, "partial": leanModifier, "nonrec": leanModifier,
	"raw⟦": leanRaw, "html%": leanRaw, "import": leanUncertain,
	"syntax": leanGrammarCommand, "macro": leanGrammarCommand, "elab": leanGrammarCommand, "notation": leanGrammarCommand,
	"infix": leanGrammarCommand, "infixl": leanGrammarCommand, "infixr": leanGrammarCommand,
	"prefix": leanGrammarCommand, "postfix": leanGrammarCommand, "binder_predicate": leanGrammarCommand,
	"leading_parser": leanRaw, "trailing_parser": leanRaw, "register_parser_alias": leanRaw, "declare_simp_like_tactic": leanRaw,
	"register_simp_attr": leanRaw, "register_sym_simp_attr": leanRaw, "register_grind_attr": leanRaw, "register_label_attr": leanRaw,
}

var leanOperators = []struct {
	text string
	kind leanKind
}{
	{"~~~", leanOther}, {"|>.", leanPipeDot}, {"|||", leanOther}, {"||", leanOther}, {"<|", leanOther}, {"|", leanBar},
	{"<;>", leanTacticStart}, {"...", leanDot}, {"..", leanDot}, {".", leanDot}, {"-", leanMinus},
	{"@[", leanListStart}, {"[", leanListStart}, {",", leanListStart}, {"]'", leanCloseBracket}, {"]", leanCloseBracket},
	{"×'", leanOther}, {"Σ'", leanOther}, {"⊕'", leanOther}, {"#'", leanOther}, {"=>", leanArrow}, {":=", leanDefine},
}

var leanBeforeAQuoteOfTwoReadings = []string{"#", "+1]"}

var leanFormArguments = map[string][]leanKind{
	"println!": nil, "throwError": nil, "dbg_trace": nil, "reportIssue!": nil, "reportDbgIssue!": nil, "reportEMatchIssue!": nil,
	"trace[": {leanName, leanCloseBracket}, "trace_goal[": {leanName, leanCloseBracket}, "Macro.trace[": {leanName, leanCloseBracket},
	"throwErrorAt": {leanName}, "throwNamedError": {leanName}, "throwNamedErrorAt": {leanName, leanName},
	"logNamedError": {leanName}, "logNamedErrorAt": {leanName, leanName},
	"logNamedWarning": {leanName}, "logNamedWarningAt": {leanName, leanName},
}

var leanImportedForms = map[string]bool{
	"m!": true, "throwError": true, "throwErrorAt": true, "trace[": true, "trace_goal[": true,
	"reportIssue!": true, "reportDbgIssue!": true, "reportEMatchIssue!": true,
}

type leanSource struct {
	imports       []string
	count         uint32
	certain       bool
	raw           bool
	rewrites      bool
	needsLean     bool
	interpolators []string
}

func readLean(text []byte, interpolators map[string]bool) leanSource {
	lexer := leanLexer{rest: text, interpolators: interpolators, opensLine: true}
	imports, plain, known := lexer.header()
	source := leanSource{imports: imports, certain: plain && known, raw: !known}
	var grammar leanGrammar
	var arguments []leanKind
	awaiting, formLine, prefixed, unclear, form := false, 0, false, false, ""
	for {
		line, rest := lexer.line, lexer.rest
		isMessage := awaiting && len(arguments) == 0 && line == formLine
		token := lexer.next(prefixed || isMessage)
		if token.kind == leanBlank {
			continue
		}
		grammar.read(token)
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
			source.certain = source.certain && len(lexer.openBraces) == 0 && !source.raw && !source.rewrites && len(source.interpolators) == 0
			return source
		case leanUncertain, leanRaw:
			source.certain = false
		case leanPlaceholder:
			source.count++
		case leanForm:
			awaiting, formLine, arguments, form = true, line, leanFormArguments[string(token.text)], string(token.text)
		case leanPrefix:
			form = string(token.text)
		case leanString:
			source.needsLean = source.needsLean || token.brace && (prefixed || isMessage) && leanImportedForms[form]
			if unclear && token.brace && !prefixed && grammar.command == "" {
				source.certain = false
				source.raw = source.raw || !isMessage && leanInterpolatedWidth(rest) != len(token.text)
			}
		}
		prefixed = token.kind == leanPrefix
	}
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
}

type leanLexer struct {
	rest         []byte
	line         int
	last         leanKind
	beforeLast   leanKind
	termEnded    bool
	afterField   bool
	afterLoose   bool
	afterHash    bool
	openBraces   []int
	inAttributes int

	opensLine     bool
	linesUsed     int
	interpolators map[string]bool
	inLeanToken   bool
}

func (l *leanLexer) next(interpolated bool) leanToken {
	if len(l.rest) == 0 {
		return leanToken{kind: leanEnd}
	}
	line := l.line
	token := l.read(interpolated)
	if l.crossesLeanToken(len(token.text)) {
		token.kind = leanRaw
	}
	token.opensLine, token.beginsLine, token.inAttribute = l.opensLine, line >= l.linesUsed, l.inAttributes > 0
	l.rest = l.rest[len(token.text):]
	l.opensLine = token.text[len(token.text)-1] == '\n'
	l.line += bytes.Count(token.text, []byte("\n"))
	isDot := token.kind == leanDot && len(token.text) == 1
	l.afterField, l.afterLoose = isDot && l.termEnded || token.kind == leanPipeDot, isDot && !l.termEnded
	l.afterHash = string(token.text) == "#"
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
		documented = documented || leanOpensDoc(token.text)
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
	case ' ', '\n':
		return of(leanBlank, 1)
	case '\r':
		if bytes.HasPrefix(text, []byte("\r\n")) {
			return of(leanBlank, len("\r\n"))
		}
		return of(leanUncertain, 1)
	case '\t':
		return of(leanUncertain, 1)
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
		if width := leanCharacter(text); width > 0 {
			return of(leanOther, width)
		}
		return of(leanUncertain, 1)
	case '0', '1', '2', '3', '4', '5', '6', '7', '8', '9':
		width, valid := l.number()
		if !valid {
			return of(leanUncertain, width)
		}
		return of(leanOther, width)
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
		width, closed := leanBlockComment(text)
		if !closed || leanOpensDoc(text) && leanRefusesBlankIn(text[:width]) {
			return of(leanUncertain, width)
		}
		return of(leanBlank, width)
	}
	if width, closed := leanRawString(text); width > 0 && !l.afterField && !l.afterLoose {
		if !closed {
			return of(leanUncertain, width)
		}
		return of(leanOther, width)
	}
	width, closed := leanNameWidth(text)
	if width == 0 {
		for _, before := range leanBeforeAQuoteOfTwoReadings {
			if after, found := bytes.CutPrefix(text, []byte(before)); found && bytes.HasPrefix(after, []byte("'")) && leanCharacter(after) > 0 {
				return of(leanRaw, len(before))
			}
		}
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
	case kind == leanRaw:
		return of(leanRaw, width)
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
	for i := from; i < len(l.rest); {
		switch l.rest[i] {
		case '"':
			token.text = l.rest[:i+1]
			return token
		case '\\':
			width, valid := leanEscape(l.rest[i:], true)
			if bytes.HasPrefix(l.rest[i:], []byte(`\{`)) {
				token.brace, valid = true, interpolated
			}
			if !valid {
				token.kind = leanUncertain
			}
			i += width
			continue
		case '{':
			token.brace = true
			if interpolated {
				l.openBraces = append(l.openBraces, 0)
				token.text = l.rest[:i+1]
				return token
			}
		}
		i++
	}
	token.kind = leanUncertain
	return token
}

func leanEscape(text []byte, inString bool) (width int, valid bool) {
	const plain = len(`\n`)
	if len(text) < plain {
		return len(text), false
	}
	digits := 0
	switch text[1] {
	case '\\', '"', '\'', 'r', 'n', 't':
	case 'x':
		digits = 2
	case 'u':
		digits = 4
	case '\r', '\n':
		gap := bytes.TrimPrefix(text[1:len(text)-len(bytes.TrimLeft(text[1:], " \t\r\n"))], []byte("\r"))
		return plain, inString && bytes.HasPrefix(gap, []byte("\n")) && bytes.Count(gap, []byte("\n")) == 1
	default:
		return plain, false
	}
	for i := range digits {
		if at := plain + i; at == len(text) || !leanHexDigit(text[at]) {
			return plain, false
		}
	}
	return plain + digits, true
}

func (l *leanLexer) number() (width int, valid bool) {
	if l.afterField || l.afterLoose {
		return len(l.rest) - len(bytes.TrimLeft(l.rest, "0123456789")), l.rest[0] != '0'
	}
	width, valid = leanNumber(l.rest)
	if !valid && l.afterHash {
		if digits, ends := leanDigits(l.rest, leanHexDigit); ends {
			return digits, true
		}
	}
	return width, valid
}

func leanNumber(text []byte) (width int, valid bool) {
	if len(text) > 1 && text[0] == '0' {
		const prefix = len("0x")
		for _, base := range []struct {
			letters string
			isDigit func(byte) bool
		}{{"bB", func(c byte) bool { return c == '0' || c == '1' }}, {"oO", func(c byte) bool { return '0' <= c && c <= '7' }}, {"xX", leanHexDigit}} {
			if strings.IndexByte(base.letters, text[1]) >= 0 {
				width, valid = leanDigits(text[prefix:], base.isDigit)
				return prefix + width, valid
			}
		}
	}
	width, valid = leanDigits(text, leanDigit)
	if !valid || bytes.HasPrefix(text[width:], []byte("..")) {
		return width, valid
	}
	whole, bareDot := width, false
	if bytes.HasPrefix(text[width:], []byte(".")) {
		width++
		bareDot = width == len(text) || !leanDigit(text[width])
		if !bareDot {
			decimals, valid := leanDigits(text[width:], leanDigit)
			if width += decimals; !valid {
				return width, false
			}
		}
	}
	if width < len(text) && (text[width] == 'e' || text[width] == 'E') {
		width++
		if width < len(text) && (text[width] == '-' || text[width] == '+') {
			width++
		}
		if width == len(text) || !leanDigit(text[width]) {
			return width, false
		}
		exponent, valid := leanDigits(text[width:], leanDigit)
		return width + exponent, valid
	}
	if name, _ := leanNameWidth(text[width:]); bareDot && name > 0 {
		return whole, bytes.HasPrefix(bytes.TrimLeft(text[width+name:], " \r\n"), []byte(":="))
	}
	return width, true
}

func leanDigits(text []byte, isDigit func(byte) bool) (width int, valid bool) {
	for width < len(text) && (text[width] == '_' || isDigit(text[width])) {
		width++
	}
	return width, width > 0 && text[width-1] != '_'
}

func leanDigit(c byte) bool {
	return '0' <= c && c <= '9'
}

func leanHexDigit(c byte) bool {
	return leanDigit(c) || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

func until(text []byte, end string) int {
	if i := bytes.Index(text, []byte(end)); i >= 0 {
		return i + len(end)
	}
	return len(text)
}

func leanBlockComment(text []byte) (width int, closed bool) {
	for depth, i := 1, len("/--"); i+1 < len(text); {
		switch string(text[i : i+2]) {
		case "/-":
			depth++
			i += 2
		case "-/":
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

func leanOpensDoc(text []byte) bool {
	return bytes.HasPrefix(text, []byte("/--")) || bytes.HasPrefix(text, []byte("/-!"))
}

func leanRefusesBlankIn(doc []byte) bool {
	lexer := leanLexer{rest: doc[len("/--"):]}
	for !leanOpensDoc(lexer.rest) {
		token := lexer.next(false)
		if token.kind != leanBlank {
			return len(token.text) > 0 && strings.IndexByte("\t\r", token.text[0]) >= 0
		}
	}
	return false
}

func leanRawString(text []byte) (width int, closed bool) {
	if text[0] != 'r' {
		return 0, false
	}
	quote := len(text) - len(bytes.TrimLeft(text[1:], "#"))
	if quote == len(text) || text[quote] != '"' {
		return 0, false
	}
	end := `"` + strings.Repeat("#", quote-1)
	width = quote + 1 + until(text[quote+1:], end)
	return width, bytes.HasSuffix(text[quote+1:width], []byte(end))
}

func leanCharacter(text []byte) int {
	held := text[1:]
	_, width := utf8.DecodeRune(held)
	switch {
	case bytes.HasPrefix(held, []byte("'")):
		return 0
	case bytes.HasPrefix(held, []byte("\r\n")):
		width = len("\r\n")
	case bytes.HasPrefix(held, []byte(`\`)):
		escape, valid := leanEscape(held, false)
		if !valid {
			return 0
		}
		width = escape
	}
	if width == 0 || !bytes.HasPrefix(held[width:], []byte("'")) {
		return 0
	}
	return len("'") + width + len("'")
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
