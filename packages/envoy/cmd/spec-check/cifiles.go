package main

import (
	"bytes"
	"fmt"
	"maps"
	"regexp"
	"slices"
)

var commandName = []byte("spec-check")

var compareCall = regexp.MustCompile(regexp.QuoteMeta(string(commandName)) + `(?:[^\w\s,\[(-][^\s,\[(]*)?[\s,\[(]+compare`)

func ciFilesThatCompare(files map[string][]byte) []string {
	var named []string
	for _, path := range slices.Sorted(maps.Keys(files)) {
		for _, line := range textHits(files[path]) {
			named = append(named, fmt.Sprintf("%s:%d", path, line))
		}
	}
	return named
}

func textHits(content []byte) []int {
	hits := placesIn(content, false)
	if bytes.Contains(content, []byte("\\\n")) || bytes.Contains(content, []byte("\\\r\n")) {
		hits = append(hits, placesIn(content, true)...)
	}
	slices.Sort(hits)
	return slices.Compact(hits)
}

func placesIn(content []byte, indentation bool) []int {
	kept := make([]byte, 0, len(content))
	at := make([]int32, 0, len(content))
	for i := 0; i < len(content); {
		if j := joined(content, i, indentation); j > i {
			i = j
			continue
		}
		switch c := content[i]; {
		case c == '\\' || c == '\'' || c == '"':
		case c == '$' && quoteAfter(content, i+1, indentation):
		default:
			kept, at = append(kept, c), append(at, int32(i))
		}
		i++
	}
	var hits []int
	line, counted := 1, 0
	for _, match := range compareCall.FindAllIndex(kept, -1) {
		start := nameStart(content, kept, at, match)
		if start < 0 || !compareEnds(content, int(at[match[1]-1])+1) {
			continue
		}
		from := int(at[start])
		line += bytes.Count(content[counted:from], []byte{'\n'})
		hits, counted = append(hits, line), from
	}
	return hits
}

func nameStart(content, kept []byte, at []int32, match []int) int {
	for start := match[0]; ; {
		from := at[start]
		before := from == 0 || !wordByte(content[from-1]) || from >= 2 && content[from-2] == '\\' && spaceEscape(content[from-1])
		if before && (start == match[0] || !wordByte(kept[start+len(commandName)])) {
			return start
		}
		next := bytes.Index(kept[start+1:match[1]], commandName)
		if next < 0 {
			return -1
		}
		start += 1 + next
	}
}

func compareEnds(content []byte, after int) bool {
	escape := after < len(content) && content[after] == '\\'
	if escape {
		after++
	}
	if after == len(content) {
		return true
	}
	switch c := content[after]; {
	case escape && spaceEscape(c):
		return true
	case c == '\'' || c == '"':
		return after+1 == len(content) || !nameByte(content[after+1])
	default:
		return !wordByte(c) && c != '.' && c != '/'
	}
}

func spaceEscape(c byte) bool {
	return c == 'n' || c == 't' || c == 'r'
}

func wordByte(c byte) bool {
	return c == '-' || nameByte(c)
}

func nameByte(c byte) bool {
	return c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

func quoteAfter(content []byte, i int, indentation bool) bool {
	for i = joined(content, i, indentation); i < len(content) && content[i] == '\\'; i = joined(content, i+1, indentation) {
	}
	return i < len(content) && (content[i] == '\'' || content[i] == '"')
}

func joined(content []byte, i int, indentation bool) int {
	for i < len(content) && content[i] == '\\' {
		j := i + 1
		if j < len(content) && content[j] == '\r' {
			j++
		}
		if j == len(content) || content[j] != '\n' {
			break
		}
		for i = j + 1; indentation && i < len(content) && (content[i] == ' ' || content[i] == '\t'); i++ {
		}
	}
	return i
}
