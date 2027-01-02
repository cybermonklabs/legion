package chips

import (
	"encoding/json"
	"os"
	"testing"
)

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
