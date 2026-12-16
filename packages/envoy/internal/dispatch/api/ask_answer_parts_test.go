package api

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// On the ordinary build an answer part's labels and words read alike, so the part is one run, its
// own text, joins and all; only a label whose stored rendering reads math is read alone, with the
// join beside it drawn as text, and the pieces after it read together again, continuing the part's
// line. A run the part's text stops inside is read as a cut, and a join the text stops in or after
// is read with the run before it, as a cut, so a head that ends at a join is still one run where
// its pieces read alike.
func TestAnAnswerPartReadsAsOneRunWhereItsPiecesReadAlike(t *testing.T) {
	t.Parallel()
	words := "Use $y$"
	answer := model.AskAnswer{User: "bob", Selected: []string{"Pick x^2 now", "No"}, Text: &words}
	native, flat := true, false
	stored := []chosenLabelSource{{Label: "Pick x^2 now", Markdown: "Pick $x^2$ now", Math: &native}, {Label: "No", Markdown: "No", Math: &flat}}
	show := func(runs []answerPartRun) []string {
		shown := make([]string, len(runs))
		for index, run := range runs {
			if run.join != "" {
				shown[index] = fmt.Sprintf("join %q", run.join)
				continue
			}
			shown[index] = fmt.Sprintf("%+v %t %t", run.text, run.cut, run.continues)
		}
		return shown
	}
	for _, read := range []struct {
		name   string
		text   string
		labels []chosenLabelSource
		want   []answerPartRun
	}{
		{"no stored rendering", "Pick x^2 now, No - Use $y$", nil, []answerPartRun{{text: pmdoc.FlatText("Pick x^2 now, No - Use $y$")}}},
		{"a stored formula", "Pick x^2 now, No - Use $y$", stored, []answerPartRun{
			{text: pmdoc.RenderedText("Pick $x^2$ now", true)}, {join: ", "}, {text: pmdoc.RenderedText("No - Use $y$", false), continues: true},
		}},
		{"a head inside the words", "Pick x^2 now, No - Us", stored, []answerPartRun{
			{text: pmdoc.RenderedText("Pick $x^2$ now", true)}, {join: ", "}, {text: pmdoc.RenderedText("No - Us", false), cut: true, continues: true},
		}},
		{"a head inside a join after a formula", "Pick x^2 now,", stored, []answerPartRun{
			{text: pmdoc.RenderedText("Pick $x^2$ now,", true), cut: true},
		}},
		{"a head inside a join", "Pick x^2 now,", nil, []answerPartRun{{text: pmdoc.FlatText("Pick x^2 now,"), cut: true}}},
		{"a head just after a join", "Pick x^2 now, ", nil, []answerPartRun{{text: pmdoc.FlatText("Pick x^2 now, "), cut: true}}},
		{"a head just after the words' join", "Pick x^2 now, No - ", nil, []answerPartRun{{text: pmdoc.FlatText("Pick x^2 now, No - "), cut: true}}},
		{"a head after a formula's join", "Pick x^2 now, No - ", stored, []answerPartRun{
			{text: pmdoc.RenderedText("Pick $x^2$ now", true)}, {join: ", "}, {text: pmdoc.RenderedText("No - ", false), cut: true, continues: true},
		}},
	} {
		pieces, split := refs.AskAnswerPieces(read.text, answer)
		if !split {
			t.Fatalf("%s: %q does not split by its answer", read.name, read.text)
		}
		runs := answerPartRuns(pieces, read.labels)
		same := slices.EqualFunc(runs, read.want, func(got, want answerPartRun) bool {
			return got.join == want.join && got.text == want.text && got.cut == want.cut && got.continues == want.continues
		})
		if !same {
			t.Errorf("%s: answerPartRuns = %q, want %q", read.name, show(runs), show(read.want))
		}
	}
}

// A task-form comment the answerer's words hold is left out at its place in whichever run holds
// the words, counted from the start of that run's markdown: where the words read alone, and where a
// run draws a label from its stored rendering ahead of them, whose bytes are not the part's.
func TestAnAnswerPartsHiddenCommentStandsWhereItsRunHoldsTheWords(t *testing.T) {
	t.Parallel()
	words := "Use $y$\n\n- [x] <!-- -->\n  # KEEP"
	text := "Pick x^2 now - " + words
	read := askAnswerPartRead{text: text, hidden: []int{strings.Index(text, pmdoc.TaskFormComment)}}
	native := true
	stored := []chosenLabelSource{{Label: "Pick x^2 now", Markdown: "Pick $x^2$ now", Math: &native}}
	pieces, split := refs.AskAnswerPieces(text, model.AskAnswer{User: "bob", Selected: []string{"Pick x^2 now"}, Text: &words})
	if !split {
		t.Fatalf("%q does not split by its answer", text)
	}
	runs := answerPartRuns(pieces, stored)
	shared := answerPartRun{
		text:  pmdoc.InputText("Pick $x^2$ now - " + words),
		spans: []answerSpan{{at: len("Pick x^2 now"), from: len("Pick $x^2$ now"), size: len(" - " + words)}},
	}
	for _, run := range []struct {
		name string
		run  answerPartRun
	}{
		{"the words' own run", runs[len(runs)-1]},
		{"a run that draws the label's rendering ahead of the words", shared},
	} {
		want := []int{strings.Index(run.run.text.Markdown(), pmdoc.TaskFormComment)}
		if got := read.hiddenIn(run.run); !slices.Equal(got, want) {
			t.Errorf("%s: hiddenIn(%q) = %v, want %v", run.name, run.run.text.Markdown(), got, want)
		}
	}
}
