package bashintercept

import (
	"fmt"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

type regexKind uint8

const (
	rxLiteral regexKind = iota
	rxEscape
	rxDecimalEscape
	rxNamedReference
	rxIdentity
	rxControl
	rxClassSet
	rxClassOpen
	rxClassClose
	rxDash
	rxCaptureOpen
	rxGroupOpen
	rxNamedOpen
	rxModifiersOpen
	rxLookbehindOpen
	rxGroupClose
	rxQuantifier
	rxAssertion
	rxDot
)

type regexToken struct {
	kind regexKind
	text string
	char rune
}

// lexRegex recognizes the non-Unicode JavaScript syntax that needs an explicit translation or
// rejection. The matcher still validates ordinary regexp grammar after translation.
func lexRegex(pattern string) ([]regexToken, error) {
	var tokens []regexToken
	inClass := false
	for pattern != "" {
		ch, n := utf8.DecodeRuneInString(pattern)
		kind := rxLiteral
		switch {
		case ch == '\\':
			tok, size := regexEscape(pattern, inClass)
			tokens = append(tokens, tok)
			pattern = pattern[size:]
			continue
		case inClass && ch == ']':
			kind, inClass = rxClassClose, false
		case inClass && ch == '-':
			kind = rxDash
		case inClass:
		case ch == '[':
			kind, inClass = rxClassOpen, true
		case ch == '(':
			kind = rxCaptureOpen
			if strings.HasPrefix(pattern, "(?") {
				switch {
				case strings.HasPrefix(pattern, "(?:"), strings.HasPrefix(pattern, "(?="), strings.HasPrefix(pattern, "(?!"):
					kind, n = rxGroupOpen, 3
				case strings.HasPrefix(pattern, "(?<="), strings.HasPrefix(pattern, "(?<!"):
					kind, n = rxLookbehindOpen, 4
				case strings.HasPrefix(pattern, "(?<"):
					end := strings.IndexByte(pattern[3:], '>')
					if end < 1 {
						return nil, fmt.Errorf("invalid named group")
					}
					kind, n = rxNamedOpen, end+4
				default:
					n = modifierGroupLen(pattern)
					if n == 0 {
						return nil, fmt.Errorf("unsupported group or inline regex flags")
					}
					kind = rxModifiersOpen
				}
			}
		case ch == ')':
			kind = rxGroupClose
		case ch == '^' || ch == '$':
			kind = rxAssertion
		case ch == '.':
			kind = rxDot
		case ch == '*' || ch == '+' || ch == '?':
			kind = rxQuantifier
		case ch == '{':
			if end := braceQuantifierLen(pattern); end > 0 {
				kind, n = rxQuantifier, end
			}
		}
		tokens = append(tokens, regexToken{kind, pattern[:n], ch})
		pattern = pattern[n:]
	}
	return tokens, nil
}

func regexEscape(pattern string, inClass bool) (regexToken, int) {
	if len(pattern) == 1 {
		return regexToken{rxEscape, pattern, 0}, 1
	}
	ch, size := utf8.DecodeRuneInString(pattern[1:])
	n := size + 1
	kind := rxEscape
	switch ch {
	case 'k':
		kind = rxNamedReference
	case '1', '2', '3', '4', '5', '6', '7', '8', '9':
		if !inClass {
			kind = rxDecimalEscape
		}
	case '-':
		if inClass {
			// regexp2 skips its range-endpoint logic for the spelling \-.
			kind = rxControl
		}
	case 'd', 'D', 's', 'S', 'w', 'W':
		kind = rxClassSet
	case 'b', 'B':
		if !inClass {
			kind = rxAssertion
		} else if ch == 'B' {
			kind = rxIdentity
		}
	case 'c':
		if n < len(pattern) {
			next := pattern[n]
			if isASCIILetter(next) || inClass && (isDigit(next) || next == '_') {
				return regexToken{rxControl, pattern[:n+1], rune(next % 32)}, n + 1
			}
		}
	case 'x', 'u':
		digits := 2
		if ch == 'u' {
			digits = 4
		}
		if len(pattern[n:]) >= digits && strings.IndexFunc(pattern[n:n+digits], func(c rune) bool {
			return !strings.ContainsRune("0123456789abcdefABCDEF", c)
		}) < 0 {
			n += digits
		} else {
			kind = rxIdentity
		}
	case 'A', 'G', 'z', 'Z', 'p', 'P', 'a', 'e':
		kind = rxIdentity
	default:
		if ch >= utf8.RuneSelf {
			kind = rxIdentity
		}
	}
	return regexToken{kind, pattern[:n], ch}, n
}

func modifierGroupLen(pattern string) int {
	i := 2
	for i < len(pattern) && strings.ContainsRune("ims-", rune(pattern[i])) {
		i++
	}
	if i > 2 && i < len(pattern) && pattern[i] == ':' {
		return i + 1
	}
	return 0
}

func braceQuantifierLen(s string) int {
	i := 1
	for i < len(s) && isDigit(s[i]) {
		i++
	}
	if i == 1 {
		return 0
	}
	if i < len(s) && s[i] == ',' {
		i++
		for i < len(s) && isDigit(s[i]) {
			i++
		}
	}
	if i < len(s) && s[i] == '}' {
		return i + 1
	}
	return 0
}

func isDigit(c byte) bool       { return c >= '0' && c <= '9' }
func isASCIILetter(c byte) bool { return c|32 >= 'a' && c|32 <= 'z' }

func hasCapturingGroup(tokens []regexToken) bool {
	for _, tok := range tokens {
		if tok.kind == rxCaptureOpen || tok.kind == rxNamedOpen {
			return true
		}
	}
	return false
}

func classSetRange(tokens []regexToken, i int) bool {
	if tokens[i].kind != rxDash || i == 0 || i+1 == len(tokens) {
		return false
	}
	left, right := tokens[i-1], tokens[i+1]
	if left.kind == rxClassOpen || right.kind == rxClassClose ||
		(i >= 2 && tokens[i-2].kind == rxClassOpen && left.kind == rxLiteral && left.char == '^') {
		return false
	}
	return left.kind == rxClassSet || right.kind == rxClassSet
}

func lazyGroupRepetition(tokens []regexToken, i int) bool {
	if i < 2 || tokens[i].kind != rxQuantifier || tokens[i].char != '?' ||
		tokens[i-1].kind != rxQuantifier || tokens[i-2].kind != rxGroupClose {
		return false
	}
	repetition := tokens[i-1]
	return repetition.char == '*' || repetition.char == '+' ||
		(repetition.char == '{' && strings.ContainsRune(repetition.text, ','))
}

func translateRegex(rule Rule) (string, error) {
	if len(rule.Pattern) > 64*1024 {
		return "", fmt.Errorf("regex pattern exceeds 64 KiB")
	}
	if strings.ContainsAny(rule.Flags, "uv") {
		return "", fmt.Errorf("flags %q use JavaScript Unicode regex syntax that regexp2 cannot reproduce", rule.Flags)
	}
	tokens, err := lexRegex(rule.Pattern)
	if err != nil {
		return "", err
	}
	fold := strings.ContainsRune(rule.Flags, 'i')
	dotAll := strings.ContainsRune(rule.Flags, 's')
	multiline := strings.ContainsRune(rule.Flags, 'm')
	hasCaptures := hasCapturingGroup(tokens)

	const nonLineEnd = `[^\n\r\u2028\u2029]`
	var b strings.Builder
	b.Grow(len(rule.Pattern))
	var groups []regexKind
	inClass, assertion := false, false
	for i, tok := range tokens {
		if fold && (tok.char >= utf8.RuneSelf || tok.kind == rxDecimalEscape ||
			tok.kind == rxEscape && strings.ContainsRune("xu0123456789", tok.char)) {
			return "", fmt.Errorf("flag i cannot reproduce the case folding of %q", tok.text)
		}
		if fold && inClass && tok.kind == rxClassSet && tok.char == 'W' {
			return "", fmt.Errorf(`\W inside a character class is not supported with flag i`)
		}
		if assertion && tok.kind == rxQuantifier {
			return "", fmt.Errorf("quantified assertion")
		}
		// regexp2 can panic or loop on lazy repetitions of groups that match empty.
		if lazyGroupRepetition(tokens, i) {
			return "", fmt.Errorf("a lazy repetition directly after ')' is not supported")
		}
		assertion = tok.kind == rxAssertion
		switch tok.kind {
		case rxClassOpen:
			inClass = true
		case rxClassClose:
			inClass = false
		case rxNamedOpen, rxNamedReference:
			return "", fmt.Errorf("named groups and named references are not supported")
		case rxModifiersOpen:
			return "", fmt.Errorf("inline regex flags are not supported")
		case rxDecimalEscape:
			if hasCaptures {
				return "", fmt.Errorf(`\1–\9 in a pattern with a capturing group is not supported`)
			}
		case rxCaptureOpen, rxGroupOpen, rxLookbehindOpen:
			if len(groups) == 1000 {
				return "", fmt.Errorf("regex group nesting exceeds 1000")
			}
			groups = append(groups, tok.kind)
		case rxGroupClose:
			if len(groups) > 0 {
				assertion = groups[len(groups)-1] == rxLookbehindOpen
				groups = groups[:len(groups)-1]
			}
		case rxDash:
			if classSetRange(tokens, i) {
				return "", fmt.Errorf("a dash next to a character class escape inside a class is not supported")
			}
		case rxQuantifier:
			if tok.char == '{' {
				for bound := range strings.SplitSeq(tok.text[1:len(tok.text)-1], ",") {
					if bound == "" {
						continue
					}
					if _, err := strconv.ParseUint(bound, 10, 16); err != nil {
						return "", fmt.Errorf("regex repetition bound exceeds 65,535")
					}
				}
			}
		case rxLiteral:
			if inClass && tok.char == '[' {
				tok.text = `\[`
			} else if tok.char > 0xffff {
				tok.text = utf16Escapes(tok.char)
			}
		case rxIdentity:
			tok.text = string(tok.char)
			if tok.char > 0xffff {
				tok.text = utf16Escapes(tok.char)
			}
		case rxEscape:
			if tok.char == 'c' {
				tok.text = `\\c`
			}
		case rxControl:
			tok.text = fmt.Sprintf(`\x%02X`, tok.char)
		case rxDot:
			tok.text = nonLineEnd
			if dotAll {
				tok.text = `[\s\S]`
			}
		case rxAssertion:
			switch {
			case tok.char == '^' && multiline:
				tok.text = `(?<!` + nonLineEnd + `)`
			case tok.char == '$' && multiline:
				tok.text = `(?!` + nonLineEnd + `)`
			case tok.char == 'b':
				tok.text = `(?:(?<=\w)(?!\w)|(?<!\w)(?=\w))`
			case tok.char == 'B':
				tok.text = `(?:(?<=\w)(?=\w)|(?<!\w)(?!\w))`
			}
		}
		b.WriteString(tok.text)
	}
	return b.String(), nil
}

func utf16Escapes(ch rune) string {
	hi, lo := utf16.EncodeRune(ch)
	return fmt.Sprintf(`\u%04X\u%04X`, hi, lo)
}
