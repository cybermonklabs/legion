package going

import (
	"fmt"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

func plainAnswerProblem(markdown string) error {
	root, err := pmdoc.ReadSyntax(markdown)
	if err != nil {
		return err
	}
	var problem error
	pmdoc.WalkSyntax(root, func(node *pmdoc.SyntaxNode) bool {
		switch node.Type {
		case "root", "paragraph", "text":
		default:
			problem = fmt.Errorf("answer reads as %s, not literal text", node.Type)
		}
		return problem == nil
	})
	return problem
}

// Paragraph parsing trims edge whitespace. Read words separately and copy each intervening
// whitespace rune so the text comparison still detects trimming, joining and changed line endings.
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
	plainText(t, got)
	return literalAnswer(t, got) == decoded(want)
}

func TestFilterLiteralReadbackRejectsUnescapedConstructs(t *testing.T) {
	for _, input := range []string{"[a](b)", "*a*", "<b>", "![a](b)", "`a`", "**a**", "~~a~~", "[a]: b", "https://example.com"} {
		if err := plainAnswerProblem(input); err == nil {
			t.Errorf("unescaped control %q passed literal readback", input)
		}
	}
	for _, input := range []string{`\[a](b)`, `\*a\*`, `\<b>`, "commas, periods. stay literal"} {
		if err := plainAnswerProblem(input); err != nil {
			t.Errorf("literal %q: %v", input, err)
		}
	}
}

func TestFilterReadsHTMLInlineAcrossChunkBoundaries(t *testing.T) {
	for _, size := range []int{1, 3, 1000} {
		emitted := drive(t, nil, pieces("<b> words</b> here. ", size)...)
		if got := literalAnswer(t, emitted.text()); got != " words here. " {
			t.Errorf("size %d: %q", size, got)
		}
		plainText(t, emitted.text())
		if got := emitted.dropped(t); got != 2 {
			t.Errorf("size %d drops=%d, want2", size, got)
		}
	}
}
