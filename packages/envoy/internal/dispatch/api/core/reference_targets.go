package core

import (
	"context"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// BlockText is the Markdown of one block: of a Document's block where Document is set, or of an item
// of its own. Prefix is what the block's containers put before each of its lines after the first.
type BlockText struct {
	Text     string
	Document bool
	Prefix   string
}

// BlockTextContents answers for each text what its block shows: what stands inside a typed block, and
// the whole text of any other. One call of codec reads the texts that look like a typed block, and the
// error is that of codec where it gives no answer.
func BlockTextContents(ctx context.Context, codec doctext.Codec, texts []BlockText) ([]string, error) {
	contents := make([]string, len(texts))
	var typed []int
	var inner []string
	var pieces []doctext.Piece
	for index, text := range texts {
		whole := WithoutPrefix(text.Text, text.Prefix)
		contents[index] = whole
		if content, looksTyped := typedBlockContent(whole, text.Document); looksTyped {
			typed, inner = append(typed, index), append(inner, content)
			pieces = append(pieces, doctext.Piece{Markdown: whole, Source: doctext.Stored, Place: doctext.Whole})
		}
	}
	if len(pieces) == 0 {
		return contents, nil
	}
	readings, err := codec.Read(ctx, pieces)
	if err != nil {
		return nil, err
	}
	for at, reading := range readings {
		if reading.Refused == nil && len(reading.Blocks) == 1 && pmdoc.IsTypedBlock(reading.Blocks[0].Type) {
			contents[typed[at]] = inner[at]
		}
	}
	return contents, nil
}

func typedBlockContent(whole string, document bool) (string, bool) {
	opening, rest, _ := strings.Cut(whole, "\n")
	columns := 0
	if !document {
		columns = len(opening) - len(strings.TrimLeft(opening, " "))
	}
	if columns > 3 {
		return "", false
	}
	if _, _, typed := pmdoc.ParseTypedDirectiveOpen(strings.TrimRight(opening[columns:], "\r")); !typed {
		return "", false
	}
	inner, closing := "", rest
	if end := strings.LastIndexByte(rest, '\n'); end >= 0 {
		inner, closing = rest[:end+1], rest[end+1:]
	}
	fence := strings.TrimLeft(closing, " \t")
	if colons := strings.TrimRight(fence, " \t\r"); colons == "" || strings.Trim(colons, ":") != "" {
		return "", false
	}
	content := withoutBlankEnds(columnsOff(inner, columns))
	if first, _, _ := strings.Cut(content, "\n"); strings.TrimRight(first, " \t") == "---" {
		content = "***" + content[len("---"):]
	}
	return pmdoc.PieceMarkdown(content), true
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
