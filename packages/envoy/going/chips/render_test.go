package chips

import (
	"encoding/json"
	"os"
	"reflect"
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
	for _, c := range []struct{ name, answer, want string }{
		{
			"left open in a list item, a paragraph after the list",
			"Open work:\n\n1. By status:\n   ```draw\n   {\"kind\":\"chart\"}\n\nDEMO-4 is the oldest.\n\nAsk Ana first.",
			"Open work:\n\n1. By status:\n\nDEMO-4 is the oldest.\n\nAsk Ana first.",
		},
		{
			"left open in a list item, a line right under it",
			"- By status:\n  ```draw\n  {\"kind\":\"chart\"}\nDEMO-4 is the oldest.",
			"- By status:\n\nDEMO-4 is the oldest.",
		},
		{
			"left open in the first of two items",
			"- By status:\n  ```draw\n  {\"kind\":\"chart\"}\n- DEMO-4 is the oldest.",
			"- By status:\n\n- DEMO-4 is the oldest.",
		},
		{
			"left open in a quote",
			"> By status:\n> ```draw\n> {\"kind\":\"chart\"}\nDEMO-4 is the oldest.",
			"> By status:\n\nDEMO-4 is the oldest.",
		},
		{
			"closed in a list item",
			"- By status:\n  ```draw\n  {\"kind\":\"chart\"}\n  ```\n  DEMO-4 is the oldest.",
			"- By status:\n  DEMO-4 is the oldest.",
		},
		{
			"the whole of a list item",
			"By status:\n\n- ```draw\n  {\"kind\":\"chart\"}\n  ```\n- DEMO-4 is the oldest.",
			"By status:\n\n- DEMO-4 is the oldest.",
		},
		{
			"at the head of a list item that goes on",
			"By status:\n\n10. ```draw\n    {\"kind\":\"chart\"}\n    ```\n    DEMO-4 is the oldest.\n11. Ask Ana first.",
			"By status:\n\n10. DEMO-4 is the oldest.\n11. Ask Ana first.",
		},
		{
			"at the head of a wide list item, a paragraph later",
			"-   ```draw\n    {\"kind\":\"chart\"}\n    ```\n\n    DEMO-4 is the oldest.\n\n    Ask Ana first.",
			"-   DEMO-4 is the oldest.\n\n    Ask Ana first.",
		},
		{
			"at the head of a list item, a command after it",
			"10. ```draw\n    {\"kind\":\"chart\"}\n    ```\n\n        make test\n\n    DEMO-4 is the oldest.",
			"10.     make test\n\n    DEMO-4 is the oldest.",
		},
		{
			"two at the head of a list item that goes on",
			"10. ```draw\n    {\"kind\":\"chart\"}\n    ```\n    ```draw\n    {\"kind\":\"metric\"}\n    ```\n    DEMO-4 is the oldest.",
			"10. DEMO-4 is the oldest.",
		},
		{
			"two that are the whole of a list item",
			"- ```draw\n  {\"kind\":\"chart\"}\n  ```\n  ```draw\n  {\"kind\":\"metric\"}\n  ```\n- DEMO-4 is the oldest.",
			"- DEMO-4 is the oldest.",
		},
		{
			"left open in an item of an item that goes on",
			"- 10. ```draw\n      {\"kind\":\"chart\"}\n  DEMO-4 is the oldest.",
			"- DEMO-4 is the oldest.",
		},
		{
			"at the head of a quote in a list item",
			"- > ```draw\n  > {\"kind\":\"chart\"}\n  > ```\n  > DEMO-4 is the oldest.",
			"- > DEMO-4 is the oldest.",
		},
		{
			"two at the head of a list item, the second left open, and one in a quote after it",
			"- ```draw\n  {\"kind\":\"chart\"}\n  ```\n  ```draw\n  {\"kind\":\"metric\"}\n> ```draw\n> {\"kind\":\"chart\"}\n  DEMO-4 is the oldest.",
			"\n\n  DEMO-4 is the oldest.",
		},
		{
			"between a quote whose command is left open and a quote",
			"> ```sh\n> make test\n```draw\n{\"kind\":\"chart\"}\n```\n> DEMO-4 is the oldest.",
			"> ```sh\n> make test\n\n> DEMO-4 is the oldest.",
		},
	} {
		if got := DropCodeBlocks(c.answer, drawOnly); got != c.want {
			t.Errorf("%s: DropCodeBlocks(%q)\n= %q\nwant %q", c.name, c.answer, got, c.want)
		}
	}
	const kept = "Run it:\n\n```sh\nmake test\n```\nand `draw` it."
	if got := DropCodeBlocks(kept, drawOnly); got != kept {
		t.Errorf("DropCodeBlocks(%q) = %q, want it as it came", kept, got)
	}
}
