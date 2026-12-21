package bashintercept

import (
	"strings"
	"unicode"
)

// Segment preserves shell syntax and marks stages whose input cannot be replaced by a file tool.
type Segment struct {
	Text       string
	PipedStdin bool
}

// Segments splits flat shell commands. For compound syntax the scanner does not understand,
// such as substitutions or heredocs, callers must still check the complete command.
func Segments(command string) []Segment {
	var segments []Segment
	var start int
	var quote byte
	atWordStart, piped := true, false
	push := func(end int) bool {
		text := strings.TrimFunc(command[start:end], jsSpace)
		if text == "" {
			return false
		}
		segments = append(segments, Segment{Text: text, PipedStdin: piped})
		return true
	}

	for i := 0; i < len(command); i++ {
		ch := command[i]
		var prev, next byte
		if i != 0 {
			prev = command[i-1]
		}
		if i+1 < len(command) {
			next = command[i+1]
		}

		switch quote {
		case '\'':
			if ch == quote {
				quote = 0
			}
			continue
		case '"':
			switch {
			case ch == '\\':
				if i+1 == len(command) {
					return nil
				}
				i++
			case ch == quote:
				quote = 0
			case ch == '`' || ch == '$' && next == '(':
				return nil
			}
			continue
		}

		switch {
		case ch == '\'' || ch == '"':
			quote, atWordStart = ch, false
		case ch == '\\':
			if i+1 == len(command) {
				return nil
			}
			i++
			atWordStart = false
		case ch == '`', ch == '(', ch == ')', ch == '$' && next == '{', ch == '<' && next == '<',
			(ch == '{' || ch == '}') && atWordStart && (i+1 == len(command) || strings.ContainsRune(" \t\n;", rune(next))):
			return nil
		case ch == '#' && atWordStart:
			pushed := push(i)
			newline := strings.IndexByte(command[i+1:], '\n')
			if newline < 0 {
				return segments
			}
			i += newline + 1
			start, atWordStart = i+1, true
			if pushed {
				piped = false
			}
		case ch == '|' && prev == '>', ch == '&' && (prev == '>' || prev == '<' || next == '>'):
			atWordStart = false
		case ch == '\n', ch == ';', ch == '|', ch == '&':
			pushed := push(i)
			doubled := (ch == '|' || ch == '&') && next == ch
			if doubled || ch == '|' && next == '&' {
				i++
			}
			// Blank and comment-only continuation lines must not clear a pending pipe.
			if pushed || ch != '\n' {
				piped = ch == '|' && !doubled
			}
			start, atWordStart = i+1, true
		default:
			atWordStart = ch == ' ' || ch == '\t'
		}
	}
	if quote != 0 {
		return nil
	}
	push(len(command))
	return segments
}

func jsSpace(r rune) bool {
	// The ECMAScript trim set includes BOM but excludes NEL (U+0085).
	return r == '\ufeff' || r != '\u0085' && unicode.IsSpace(r)
}

// leadingCdRest returns the command after a plain cd, without allocating a path the hook never uses.
func leadingCdRest(command string) (string, bool) {
	if !strings.HasPrefix(command, "cd") || len(command) < 3 || command[2] != ' ' && command[2] != '\t' {
		return "", false
	}
	i := 3
	for i < len(command) && (command[i] == ' ' || command[i] == '\t') {
		i++
	}
	var quote byte
	hasPath := false
	for ; i < len(command); i++ {
		ch := command[i]
		if quote == 0 && strings.ContainsRune(" \t\n\r&|;<>()", rune(ch)) {
			break
		}
		if quote != 0 && ch == quote {
			quote = 0
			continue
		}
		if quote == 0 && (ch == '\'' || ch == '"') {
			quote = ch
			continue
		}
		if quote != '\'' && ch == '\\' && i+1 < len(command) {
			next := command[i+1]
			if next == '\r' || next == '\n' {
				return "", false
			}
			if quote == 0 || strings.ContainsRune("\"\\$`", rune(next)) {
				i++
				ch = next
			}
		}
		if strings.ContainsRune("$`(", rune(ch)) {
			return "", false
		}
		hasPath = true
	}
	if quote != 0 || !hasPath {
		return "", false
	}
	for i < len(command) && (command[i] == ' ' || command[i] == '\t') {
		i++
	}
	rest := command[i:]
	switch {
	case strings.HasPrefix(rest, "&&"):
		rest = rest[2:]
	case strings.HasPrefix(rest, ";") && !strings.HasPrefix(rest, ";;") && !strings.HasPrefix(rest, ";&"):
		rest = rest[1:]
	default:
		return "", false
	}
	return strings.TrimLeft(rest, " \t"), true
}
