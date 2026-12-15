package api

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// On the ordinary build an answer part's labels and words read alike, so the part is one run, its
// own text, joins and all; only a label whose stored rendering reads math is read alone, with the
// join beside it drawn as text, and the pieces after it read together again. A run the part's text
// stops inside is read as a cut, and a join the text stops in or after is read with the run before
// it, as a cut, so a head that ends at a join is still one run where its pieces read alike.
func TestAnAnswerPartReadsAsOneRunWhereItsPiecesReadAlike(t *testing.T) {
	t.Parallel()
	words := "Use $y$"
	answer := model.AskAnswer{User: "bob", Selected: []string{"Pick x^2 now", "No"}, Text: &words}
	native, flat := true, false
	stored := []chosenLabelSource{{Label: "Pick x^2 now", Markdown: "Pick $x^2$ now", Math: &native}, {Label: "No", Markdown: "No", Math: &flat}}
	show := func(runs []answerPartRun) []string {
		shown := make([]string, len(runs))
		for index, run := range runs {
			shown[index] = fmt.Sprintf("%q %q %t %t", run.join, run.markdown, run.read.Grammar() == pmdoc.DisplayRenderingGrammar(true), run.cut)
		}
		return shown
	}
	for _, read := range []struct {
		name   string
		text   string
		labels []chosenLabelSource
		want   []answerPartRun
	}{
		{"no stored rendering", "Pick x^2 now, No - Use $y$", nil, []answerPartRun{{markdown: "Pick x^2 now, No - Use $y$"}}},
		{"a stored formula", "Pick x^2 now, No - Use $y$", stored, []answerPartRun{
			{markdown: "Pick $x^2$ now", read: pmdoc.RenderingRead{Rendered: true, Math: true}}, {join: ", "}, {markdown: "No - Use $y$"},
		}},
		{"a head inside the words", "Pick x^2 now, No - Us", stored, []answerPartRun{
			{markdown: "Pick $x^2$ now", read: pmdoc.RenderingRead{Rendered: true, Math: true}}, {join: ", "}, {markdown: "No - Us", cut: true},
		}},
		{"a head inside a join after a formula", "Pick x^2 now,", stored, []answerPartRun{
			{markdown: "Pick $x^2$ now,", read: pmdoc.RenderingRead{Rendered: true, Math: true}, cut: true},
		}},
		{"a head inside a join", "Pick x^2 now,", nil, []answerPartRun{{markdown: "Pick x^2 now,", cut: true}}},
		{"a head just after a join", "Pick x^2 now, ", nil, []answerPartRun{{markdown: "Pick x^2 now, ", cut: true}}},
		{"a head just after the words' join", "Pick x^2 now, No - ", nil, []answerPartRun{{markdown: "Pick x^2 now, No - ", cut: true}}},
		{"a head after a formula's join", "Pick x^2 now, No - ", stored, []answerPartRun{
			{markdown: "Pick $x^2$ now", read: pmdoc.RenderingRead{Rendered: true, Math: true}}, {join: ", "}, {markdown: "No - ", cut: true},
		}},
	} {
		pieces, split := refs.AskAnswerPieces(read.text, answer)
		if !split {
			t.Fatalf("%s: %q does not split by its answer", read.name, read.text)
		}
		if runs := answerPartRuns(pieces, read.labels); !slices.Equal(show(runs), show(read.want)) {
			t.Errorf("%s: answerPartRuns = %q, want %q", read.name, show(runs), show(read.want))
		}
	}
}
