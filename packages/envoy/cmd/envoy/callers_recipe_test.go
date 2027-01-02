package main

import (
	"regexp"
	"strings"
)

var makeRule = regexp.MustCompile(`^[^\s#=:][^#=:;]*::?[^=;]*;`)

func recipes(t span, just bool) span {
	text := []byte(t.s)
	continued := false
	for start := 0; start < len(text); {
		end := len(text)
		if j := strings.IndexByte(t.s[start:], '\n'); j >= 0 {
			end = start + j
		}
		line := t.s[start:end]
		prefix := -1
		switch {
		case continued:
			prefix = 0
		case just && (strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t")):
			prefix = len(line) - len(strings.TrimLeft(line, " \t"))
		case !just && strings.HasPrefix(line, "\t"):
			prefix = 1
		case !just:
			if m := makeRule.FindStringIndex(line); m != nil {
				prefix = m[1]
			}
		}
		if prefix < 0 {
			for k := start; k < end; k++ {
				text[k] = ' '
			}
		} else if !continued {
			k := start + prefix
			for k < end && (blank(text[k]) || strings.IndexByte("@+-", text[k]) >= 0) {
				k++
			}
			for j := start; j < k; j++ {
				text[j] = ' '
			}
		}
		continued = prefix >= 0 && strings.HasSuffix(strings.TrimRight(line, " \t\r"), "\\")
		start = end + 1
	}
	return t.with(string(text))
}

func closeMake(s string, open int) int {
	closer := byte(')')
	if s[open] == '{' {
		closer = '}'
	}
	depth := 0
	for k := open; k < len(s); k++ {
		switch s[k] {
		case s[open]:
			depth++
		case closer:
			depth--
			if depth == 0 {
				return k + 1
			}
		case '\n':
			if s[k-1] != '\\' {
				return -1
			}
		}
	}
	return -1
}

func makeVars(t span) span {
	var sb spanBuilder
	s := t.s
	for k := 0; k < len(s); {
		if s[k] != '$' || k+1 >= len(s) {
			sb.add(s[k:k+1], t.at(k))
			k++
			continue
		}
		switch c := s[k+1]; {
		case c == '$':
			sb.add("$", t.at(k))
			k += 2
		case c == '(' || c == '{':
			if end := closeMake(s, k+1); end > 0 {
				sb.add("${_}", t.at(k))
				k = end
				continue
			}
			sb.add("$", t.at(k))
			k++
		case c == '\n' || blank(c):
			sb.add("$", t.at(k))
			k++
		default:
			sb.add("${_}", t.at(k))
			k += 2
		}
	}
	return sb.span()
}

func (r *reader) makefile(t span) {
	s := t.s
	for k := 0; ; {
		j := strings.Index(s[k:], "$(shell")
		if j < 0 {
			break
		}
		open := k + j + 1
		k = open
		end := closeMake(s, open)
		line := s[strings.LastIndexByte(s[:open], '\n')+1 : open]
		if end < 0 || open+6 >= end || !blank(s[open+6]) || strings.HasPrefix(strings.TrimLeft(line, " \t"), "#") {
			continue
		}
		r.shell(makeVars(t.sub(open+6, end-1)), shellCommand, 0)
	}
	r.shell(makeVars(recipes(t, false)), shellCommand, 0)
}
