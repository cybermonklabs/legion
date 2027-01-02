package core

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func BlockTextContent(whole string, document bool, prefix string) string {
	whole = WithoutPrefix(whole, prefix)
	opening, rest, _ := strings.Cut(whole, "\n")
	columns := 0
	if !document {
		columns = len(opening) - len(strings.TrimLeft(opening, " "))
	}
	if columns > 3 {
		return whole
	}
	if _, _, typed := pmdoc.ParseTypedDirectiveOpen(strings.TrimRight(opening[columns:], "\r")); !typed {
		return whole
	}
	inner, closing := "", rest
	if end := strings.LastIndexByte(rest, '\n'); end >= 0 {
		inner, closing = rest[:end+1], rest[end+1:]
	}
	fence := strings.TrimLeft(closing, " \t")
	if colons := strings.TrimRight(fence, " \t\r"); colons == "" || strings.Trim(colons, ":") != "" {
		return whole
	}
	parse := pmdoc.ParseBoundedRendering
	if document {
		parse = pmdoc.ParseRendering
	}
	tree, err := parse(whole)
	if err != nil || len(tree.Children) != 1 || !pmdoc.IsTypedBlock(tree.Children[0].Type) {
		return whole
	}
	content := withoutBlankEnds(columnsOff(inner, columns))
	if first, _, _ := strings.Cut(content, "\n"); strings.TrimRight(first, " \t") == "---" {
		content = "***" + content[len("---"):]
	}
	return pmdoc.PieceMarkdown(content)
}

func columnsOff(lines string, columns int) string {
	if columns == 0 {
		return lines
	}
	var written strings.Builder
	written.Grow(len(lines))
	for line := range strings.Lines(lines) {
		at, column := BlankRun(line, 0, 0)
		WriteSpaces(&written, column-columns)
		quote := column-columns <= 3
		for {
			marker := ContainerMarker(line[at:])
			if marker == 0 {
				break
			}
			quote = quote && line[at] == '>'
			written.WriteString(line[at : at+marker])
			at, column = at+marker, column+marker
			end, reached := BlankRun(line, at, column)
			if !quote && (end == len(line) || line[end] == '\n' || line[end] == '\r') {
				break
			}
			quote = quote && reached-column <= 4
			WriteSpaces(&written, reached-column)
			at, column = end, reached
		}
		written.WriteString(line[at:])
	}
	return written.String()
}

func BlankRun(line string, at, column int) (end, reached int) {
	for ; at < len(line) && (line[at] == ' ' || line[at] == '\t'); at++ {
		if line[at] == '\t' {
			column += 4 - column%4
		} else {
			column++
		}
	}
	return at, column
}

func WriteSpaces(written *strings.Builder, count int) {
	for ; count > 0; count-- {
		written.WriteByte(' ')
	}
}

func ContainerMarker(rest string) int {
	if rest == "" {
		return 0
	}
	length := 1
	switch rest[0] {
	case '>':
		return 1
	case '-', '*', '+':
	default:
		digits := 0
		for digits < len(rest) && digits < 9 && '0' <= rest[digits] && rest[digits] <= '9' {
			digits++
		}
		if digits == 0 || digits == len(rest) || (rest[digits] != '.' && rest[digits] != ')') {
			return 0
		}
		length = digits + 1
	}
	if length < len(rest) && rest[length] != ' ' && rest[length] != '\t' && rest[length] != '\r' && rest[length] != '\n' {
		return 0
	}
	return length
}

func withoutBlankEnds(lines string) string {
	from, to, at := -1, 0, 0
	for line := range strings.Lines(lines) {
		if strings.Trim(line, " \t\r\n") != "" {
			if from < 0 {
				from = at
			}
			to = at + len(line)
		}
		at += len(line)
	}
	if from < 0 {
		return ""
	}
	return lines[from:to]
}
