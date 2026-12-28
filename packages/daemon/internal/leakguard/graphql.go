package leakguard

import (
	"strconv"
	"strings"
	"unicode/utf8"
)

const graphQLQuery = "query"

func graphQLRecords(record Record) ([]Record, bool) {
	literals, ok := graphQLStrings(record.Text)
	if !ok {
		return nil, false
	}
	records := make([]Record, 0, len(literals))
	base := cutLabel(record.Label) + ", GraphQL string "
	for k, literal := range literals {
		records = append(records, Record{Label: base + strconv.Itoa(k+1), Text: literal})
	}
	return records, true
}

func queryRecords(record Record) []Record {
	if literals, lexed := graphQLRecords(record); lexed {
		return literals
	}
	return []Record{record}
}

func graphQLStrings(source string) ([]string, bool) {
	var literals []string
	for i := 0; i < len(source); {
		switch {
		case source[i] == '#':
			width, ok := graphQLCommentWidth(source[i:])
			if !ok {
				return nil, false
			}
			i += width
		case source[i] == '"':
			value, length, ok := graphQLString(source[i:])
			if !ok {
				return nil, false
			}
			literals = append(literals, value)
			i += length
		default:
			i++
		}
	}
	return literals, true
}

func graphQLCommentWidth(s string) (int, bool) {
	i := strings.IndexAny(s, "\r\n")
	if i < 0 {
		return len(s), true
	}
	for i < len(s) {
		switch s[i] {
		case '\n':
			return i + 1, true
		case '\r', ' ', '\t', ',':
			i++
		default:
			const bom = "\ufeff"
			if !strings.HasPrefix(s[i:], bom) {
				return 0, false
			}
			i += len(bom)
		}
	}
	return i, true
}

func graphQLString(token string) (string, int, bool) {
	if rest, block := strings.CutPrefix(token, `"""`); block {
		if value, length, ok := graphQLBlockString(rest); ok {
			return value, len(`"""`) + length, true
		}
	}
	value, length, ok := graphQLQuotedString(token[1:])
	return value, len(`"`) + length, ok
}

func graphQLQuotedString(s string) (string, int, bool) {
	var value strings.Builder
	escaped := false
	run := 0
	for i := 0; i < len(s); {
		switch s[i] {
		case '"':
			if !escaped {
				return s[:i], i + 1, true
			}
			value.WriteString(s[run:i])
			return value.String(), i + 1, true
		case '\n', '\r':
			return "", 0, false
		case '\\':
			if i+1 == len(s) {
				return "", 0, false
			}
			value.WriteString(s[run:i])
			escaped = true
			switch one, single := graphQLEscapes[s[i+1]]; {
			case single:
				value.WriteByte(one)
				i += 2
			case s[i+1] == 'u':
				r, length, ok := graphQLUnicode(s[i+2:])
				if !ok {
					return "", 0, false
				}
				value.WriteRune(r)
				i += 2 + length
			default:
				return "", 0, false
			}
			run = i
		default:
			i++
		}
	}
	return "", 0, false
}

var graphQLEscapes = map[byte]byte{
	'"':  '"',
	'\\': '\\',
	'/':  '/',
	'b':  '\b',
	'f':  '\f',
	'n':  '\n',
	'r':  '\r',
	't':  '\t',
}

func graphQLUnicode(s string) (rune, int, bool) {
	if strings.HasPrefix(s, "{") {
		end := strings.IndexByte(s, '}')
		if end < 2 {
			return 0, 0, false
		}
		value, ok := graphQLHex(s[1:end])
		if !ok || !utf8.ValidRune(value) {
			return 0, 0, false
		}
		return value, end + 1, true
	}
	if len(s) < 4 {
		return 0, 0, false
	}
	leading, ok := graphQLHex(s[:4])
	if !ok {
		return 0, 0, false
	}
	if leading < 0xD800 || leading > 0xDFFF {
		return leading, 4, true
	}
	if leading > 0xDBFF || len(s) < 10 || s[4:6] != `\u` {
		return 0, 0, false
	}
	trailing, ok := graphQLHex(s[6:10])
	if !ok || trailing < 0xDC00 || trailing > 0xDFFF {
		return 0, 0, false
	}
	return (leading-0xD800)<<10 + (trailing - 0xDC00) + 0x10000, 10, true
}

func graphQLHex(digits string) (rune, bool) {
	value, err := strconv.ParseUint(digits, 16, 32)
	if err != nil || value > utf8.MaxRune {
		return 0, false
	}
	return rune(value), true
}

func graphQLBlockString(s string) (string, int, bool) {
	closeAt := -1
scan:
	for i := 0; i < len(s); {
		if s[i] != '"' {
			i++
			continue
		}
		end := i + 1
		for end-i < 5 && end < len(s) && s[end] == '"' {
			end++
		}
		switch run := end - i; {
		case run == 3 && i > 0 && s[i-1] == '\\':
			closeAt = i
		case run >= 5:
			i += 2
			fallthrough
		case run >= 3:
			closeAt = i
			break scan
		}
		i = end
	}
	if closeAt < 0 {
		return "", 0, false
	}
	return graphQLBlockValue(s[:closeAt]), closeAt + 3, true
}

func graphQLBlockValue(raw string) string {
	if raw == "" || (raw[0] != ' ' && !strings.Contains(raw, "\n")) {
		return raw
	}
	lines := strings.Split(raw, "\n")
	common := -1
	for _, line := range lines[1:] {
		indent := len(line) - len(strings.TrimLeft(line, " "))
		if indent < len(line) && (common < 0 || indent < common) {
			common = indent
		}
	}
	if common > 0 {
		for i := 1; i < len(lines); i++ {
			lines[i] = lines[i][min(common, len(lines[i])):]
		}
	}
	blank := func(line string) bool { return strings.Trim(line, " \t\r\v\f") == "" }
	for len(lines) > 0 && blank(lines[0]) {
		lines = lines[1:]
	}
	for len(lines) > 0 && blank(lines[len(lines)-1]) {
		lines = lines[:len(lines)-1]
	}
	return strings.Join(lines, "\n")
}
