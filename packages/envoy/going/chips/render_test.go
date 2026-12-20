package chips

//ci:reads packages/contracts/fixtures/rendered-answers.json os.ReadFile (../../../contracts/fixtures/rendered-answers.json): TestRenderAnswerRendersEachAnswerOfTheFixtureAsTheBarDrawsIt holds RenderAnswer to the text the web's MarkdownBody draws

import (
	"encoding/json"
	"os"
	"reflect"
	"testing"
)

// TestRenderAnswerRendersEachAnswerOfTheFixtureAsTheBarDrawsIt:
// packages/contracts/fixtures/rendered-answers.json holds answers with the issues and project
// documents they link and the rendered text each produces, and RenderAnswer writes each as the
// fixture says, so a change to it fails this test until the fixture agrees.
func TestRenderAnswerRendersEachAnswerOfTheFixtureAsTheBarDrawsIt(t *testing.T) {
	raw, err := os.ReadFile("../../../contracts/fixtures/rendered-answers.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Issues []struct {
			Key    string `json:"key"`
			Status string `json:"status"`
			Title  string `json:"title"`
		} `json:"issues"`
		Documents []struct {
			Owner string `json:"owner"`
			Slug  string `json:"slug"`
			Name  string `json:"name"`
		} `json:"documents"`
		Answers []struct {
			Name     string `json:"name"`
			Markdown string `json:"markdown"`
			Rendered string `json:"rendered"`
		} `json:"answers"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Answers) == 0 {
		t.Fatal("the fixture holds no answers")
	}
	items := held{
		issues:    map[string][2]string{},
		documents: map[[2]string]string{},
	}
	for _, issue := range fixture.Issues {
		items.issues[issue.Key] = [2]string{issue.Status, issue.Title}
	}
	for _, doc := range fixture.Documents {
		items.documents[[2]string{doc.Owner, doc.Slug}] = doc.Name
	}
	for _, answer := range fixture.Answers {
		t.Run(answer.Name, func(t *testing.T) {
			if got := RenderAnswer(answer.Markdown, items); got != answer.Rendered {
				t.Errorf("RenderAnswer(%q)\n= %q\nwant %q", answer.Markdown, got, answer.Rendered)
			}
		})
	}
}

// TestDropCodeBlocksTakesOutTheBlocksItIsToldTo: a fenced code block that drop names is taken out
// with its fences, an unclosed one to the end of the answer, and drop is given each block's info
// string and its body. Every other block and all other text stay byte for byte, and an answer
// with no block to take out is answered as it came.
func TestDropCodeBlocksTakesOutTheBlocksItIsToldTo(t *testing.T) {
	type block struct{ info, body string }
	var given []block
	drawOnly := func(info, body string) bool {
		given = append(given, block{info, body})
		return info == "draw"
	}
	const answer = "DEMO's issues, grouped by status:\n\n```draw\n{\"kind\":\"chart\"}\n```\n\nThe query:\n\n  ~~~~ sql\nselect 1;\n~~~~\n"
	if got, want := DropCodeBlocks(answer, drawOnly), "DEMO's issues, grouped by status:\n\n\nThe query:\n\n  ~~~~ sql\nselect 1;\n~~~~\n"; got != want {
		t.Errorf("DropCodeBlocks(%q)\n= %q\nwant %q", answer, got, want)
	}
	if want := []block{{"draw", "{\"kind\":\"chart\"}\n"}, {"sql", "select 1;\n"}}; !reflect.DeepEqual(given, want) {
		t.Errorf("drop was given the blocks %q, want %q", given, want)
	}
	const unclosed = "Here it is:\n```draw\n{\"kind\":\"metric\"}"
	if got, want := DropCodeBlocks(unclosed, drawOnly), "Here it is:\n"; got != want {
		t.Errorf("DropCodeBlocks(%q) = %q, want %q", unclosed, got, want)
	}
	const kept = "Run it:\n\n```sh\nmake test\n```\nand `draw` it."
	if got := DropCodeBlocks(kept, drawOnly); got != kept {
		t.Errorf("DropCodeBlocks(%q) = %q, want it as it came", kept, got)
	}
}
