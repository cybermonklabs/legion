package going

import (
	"fmt"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// literalProblem reads answer once as a document. Definitions are removed by the reader's inline
// link step, so the read-back text must still equal want; block structure may collapse
// whitespace, while answerSpacing checks whitespace verbatim.
func literalProblem(answer, want string) error {
	if answerSpacing(answer) != answerSpacing(want) {
		return fmt.Errorf("whitespace or word boundaries differ from %q", want)
	}
	root, err := pmdoc.ReadSyntax(answer)
	if err != nil {
		return err
	}
	var text strings.Builder
	var problem error
	pmdoc.WalkSyntax(root, func(node *pmdoc.SyntaxNode) bool {
		switch node.Type {
		case "root":
		case "paragraph":
			text.WriteByte(' ')
		case "text":
			text.WriteString(*node.Value)
		default:
			problem = fmt.Errorf("answer reads as %s, not literal text", node.Type)
		}
		return problem == nil
	})
	if problem != nil {
		return problem
	}
	if got, expected := strings.Join(strings.Fields(text.String()), " "), strings.Join(strings.Fields(want), " "); got != expected {
		return fmt.Errorf("answer reads as %q, want %q", got, expected)
	}
	return nil
}

func answerSpacing(text string) string {
	var spacing strings.Builder
	word := false
	for _, char := range text {
		if unicode.IsSpace(char) {
			spacing.WriteRune(char)
			word = false
		} else if !word {
			spacing.WriteByte(0)
			word = true
		}
	}
	return spacing.String()
}

func plainAnswerProblem(answer string) error {
	return literalProblem(answer, decoded(answer))
}

func literalAnswer(t *testing.T, markdown string) string {
	t.Helper()
	var literal strings.Builder
	for at := 0; at < len(markdown); {
		char, size := utf8.DecodeRuneInString(markdown[at:])
		if unicode.IsSpace(char) {
			literal.WriteString(markdown[at : at+size])
			at += size
			continue
		}
		end := at + size
		for end < len(markdown) {
			char, size = utf8.DecodeRuneInString(markdown[end:])
			if unicode.IsSpace(char) {
				break
			}
			end += size
		}
		root, err := pmdoc.ReadInlineSyntax(markdown[at:end])
		if err != nil {
			t.Fatal(err)
		}
		literal.WriteString(pmdoc.SyntaxText(root))
		at = end
	}
	return literal.String()
}

func sameAnswer(t *testing.T, got, want string) bool {
	t.Helper()
	if err := literalProblem(got, decoded(want)); err != nil {
		t.Errorf("answer %q: %v", got, err)
		return false
	}
	return true
}

func TestFilterLiteralReadbackRejectsUnescapedConstructs(t *testing.T) {
	for _, input := range []string{"[a](b)", "*a*", "<b>", "![a](b)", "`a`", "**a**", "~~a~~", "[a]: b", "https://example.com"} {
		if err := literalProblem(input, input); err == nil {
			t.Errorf("unescaped control %q passed literal readback", input)
		}
	}
	for _, row := range []struct{ answer, literal string }{
		{`\[a](b)`, "[a](b)"}, {`\*a\*`, "*a*"}, {`\<b>`, "<b>"}, {`\[a]: b`, "[a]: b"},
		{"commas, periods. stay literal", "commas, periods. stay literal"},
	} {
		if err := literalProblem(row.answer, row.literal); err != nil {
			t.Errorf("literal %q: %v", row.answer, err)
		}
	}
}

func TestFilterReadsHTMLInlineAcrossChunkBoundaries(t *testing.T) {
	var want string
	for _, size := range []int{1, 3, 1000} {
		emitted := drive(t, nil, pieces("<b> words</b> here. ", size)...)
		if err := literalProblem(emitted.text(), " words here. "); err != nil {
			t.Errorf("size %d: %v", size, err)
		}
		if want == "" {
			want = emitted.text()
		} else if emitted.text() != want {
			t.Errorf("size %d emitted %q, want the bytes of every other chunking, %q", size, emitted.text(), want)
		}
		if got := emitted.dropped(t); got != 2 {
			t.Errorf("size %d drops=%d, want2", size, got)
		}
	}
}
