//go:build testhooks

package search_test

import (
	"context"
	"encoding/json"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
)

type askEndCase struct {
	name    string
	text    string
	inAsk   []string
	outside []string
}

var askEndCases = []askEndCase{
	{"a plain ask", "Before kittiwake\n:::ask{#q}\nShould the plover nest?\n:::\nAfter guillemot",
		[]string{"plover"}, []string{"kittiwake", "guillemot"}},
	{"a question that quotes a fence in code", "Before kittiwake\n:::ask{#q}\nWrite `:::` to close it, kestrel?\n:::\nAfter guillemot",
		[]string{"kestrel"}, []string{"kittiwake", "guillemot"}},
	{"a question that quotes an opening in code", "Before kittiwake\n:::ask{#q}\nWrite `:::ask{#example}` to ask whether the quillwort holds\n:::\nAfter guillemot",
		[]string{"quillwort"}, []string{"kittiwake", "guillemot"}},
	{"a question that escapes an opening", "Before kittiwake\n:::ask{#q}\nWrite \\:::ask{#example} for the marten\n:::\nAfter guillemot",
		[]string{"marten"}, []string{"kittiwake", "guillemot"}},
	{"a question with colons inside a line", "Before kittiwake\n:::ask{#q}\nIs a ratio of 1::: odd for the heron?\n:::\nAfter guillemot",
		[]string{"heron"}, []string{"kittiwake", "guillemot"}},
	{"an attribute that holds colons", "Before kittiwake\n:::ask{#q urgency=\"high\" answer=\"use ::: for the grebe\"}\nWhich form, egret?\n:::\nAfter guillemot",
		[]string{"grebe", "egret"}, []string{"kittiwake", "guillemot"}},
	{"an ask in a footnote", "Before kittiwake[^n]\n\n[^n]: :::ask{#q}\n    Noted `:::` for the whimbrel?\n    :::\n\nAfter guillemot",
		[]string{"whimbrel"}, []string{"kittiwake", "guillemot"}},
	{"line ends of a lone carriage return", "Before kittiwake\r:::ask{#q}\rLone `:::` for the sandpiper?\r:::\rAfter guillemot",
		[]string{"sandpiper"}, []string{"kittiwake", "guillemot"}},
	{"options and an answer state", "Before kittiwake\n:::ask{#q urgency=\"high\" multiple=\"false\" state=\"answered\" answered_by=\"alice\" answered_at=\"2026-09-12T13:20:00Z\"}\nShould we ship the godwit?\n\n- Ship: Release the avocet.\n- Hold: Wait for the curlew.\n:::\nAfter guillemot",
		[]string{"godwit", "avocet", "curlew"}, []string{"kittiwake", "guillemot"}},
	{"two asks", "Before kittiwake\n:::ask{#q}\nOne `:::` for the ibis?\n:::\nBetween puffin\n:::ask{#r}\nTwo for the stilt?\n:::\nAfter guillemot",
		[]string{"ibis", "stilt"}, []string{"kittiwake", "puffin", "guillemot"}},
	{"an ask that opens the text", ":::ask{#q}\nFirst `:::` for the dunlin?\n:::\nAfter guillemot",
		[]string{"dunlin"}, []string{"guillemot"}},
	{"an ask that ends the text", "Before kittiwake\n:::ask{#q}\nLast `:::` for the knot?\n:::",
		[]string{"knot"}, []string{"kittiwake"}},
	{"a longer closing fence", "Before kittiwake\n:::ask{#q}\nA longer close for the ruff?\n:::::\nAfter guillemot",
		[]string{"ruff"}, []string{"kittiwake", "guillemot"}},
	{"an ask in a quote", "Before kittiwake\n\n> :::ask{#q}\n> Quoted `:::` for the turnstone?\n> :::\n\nAfter guillemot",
		[]string{"turnstone"}, []string{"kittiwake", "guillemot"}},
	{"an ask in a list item", "Before kittiwake\n\n- :::ask{#q}\n  Listed `:::` for the phalarope?\n  :::\n\nAfter guillemot",
		[]string{"phalarope"}, []string{"kittiwake", "guillemot"}},
	{"a sentence that quotes an opening", "Write `:::ask{#x}` to open one, says the wren.\nMore of the shrike\n\n:::callout{kind=\"warning\"}\nNote of the rail\n:::\n\nAfter guillemot",
		nil, []string{"wren", "shrike", "rail", "guillemot"}},
	{"an opening in code with no closing line", "Before kittiwake\n\n```\n:::ask{#x}\n```\n\nThe rest of the document about the pipit",
		nil, []string{"kittiwake", "pipit"}},
	{"an opening in code before a block that closes", "Before kittiwake\n\n```\n:::ask{#x}\n```\n\n:::callout{kind=\"warning\"}\nNote of the rail\n:::\n\nAfter guillemot",
		nil, []string{"kittiwake", "rail", "guillemot"}},
	{"a whole ask in code before an ask", "Before kittiwake\n\n~~~\n:::ask{#x}\nAn example for the bunting\n:::\n~~~\n\n:::ask{#q}\nA real `:::` for the linnet?\n:::\n\nAfter guillemot",
		[]string{"linnet"}, []string{"kittiwake", "bunting", "guillemot"}},
	{"a longer fence around a fenced example", "Before kittiwake\n\n````\n```\n:::ask{#x}\n```\n````\n\n:::callout{kind=\"warning\"}\nNote of the rail\n:::\n\nAfter guillemot",
		nil, []string{"kittiwake", "rail", "guillemot"}},
	{"a longer fence that no line closes", "Before kittiwake\n\n````\n```\n:::ask{#x}\nAn example for the bunting\n```\n:::\n\nAfter guillemot",
		nil, []string{"kittiwake", "bunting", "guillemot"}},
	{"a callout after an ask", "Before kittiwake\n:::ask{#q}\nShould the plover nest?\n:::\n\n:::callout{kind=\"warning\"}\nNote of the rail\n:::\n\nAfter guillemot",
		[]string{"plover"}, []string{"kittiwake", "rail", "guillemot"}},
	{"line ends of a carriage return and a line feed", "Before kittiwake\r\n:::ask{#q}\r\nCR `:::` for the redshank?\r\n:::\r\nAfter guillemot",
		[]string{"redshank"}, []string{"kittiwake", "guillemot"}},
	{"a byte order mark", "\uFEFF:::ask{#q}\nMarked `:::` for the greenshank?\n:::\nAfter guillemot",
		[]string{"greenshank"}, []string{"guillemot"}},
	{"a question that quotes a line of colons", "Before kittiwake\n:::ask{#q}\nWhat about this example?\n> :::\nDoes the quillwort hold?\n:::\nAfter guillemot",
		[]string{"quillwort"}, []string{"kittiwake", "guillemot"}},
	{"an ask of four colons around a reading", "Before kittiwake\n::::ask{#q}\nShould the quillwort ship?\n\n:::reading{#g1}\nThe agent reads the sandwort as a yes.\n:::\n::::\nAfter guillemot",
		[]string{"quillwort", "sandwort"}, []string{"kittiwake", "guillemot"}},
	{"an ask of five colons around a reading of four", "Before kittiwake\n:::::ask{#q}\nFive for the teal?\n\n::::reading{#g1}\nThe agent reads the pintail as a no.\n::::\n:::::\nAfter guillemot",
		[]string{"teal", "pintail"}, []string{"kittiwake", "guillemot"}},
	{"an ask of four colons closed by five", "Before kittiwake\n::::ask{#q}\nA longer close for the smew?\n:::::\nAfter guillemot",
		[]string{"smew"}, []string{"kittiwake", "guillemot"}},
	{"an ask in a list item in a quote", "Before kittiwake\n\n> - :::ask{#q}\n>   Listed `:::` for the stint?\n>   :::\n\nAfter guillemot",
		[]string{"stint"}, []string{"kittiwake", "guillemot"}},
	{"a quoted ask before a callout", "Before kittiwake\n\n> :::ask{#q}\n> Quoted for the wigeon?\n> :::\n\n:::callout{kind=\"warning\"}\nNote of the rail\n:::\n\nAfter guillemot",
		[]string{"wigeon"}, []string{"kittiwake", "rail", "guillemot"}},
	{"an ask with no attributes", "Before kittiwake\n:::ask\nShould the plover nest?\n:::\nAfter guillemot",
		[]string{"plover"}, []string{"kittiwake", "guillemot"}},
	{"adjacent asks", "Before kittiwake\n:::ask{#q}\nFirst for the osprey?\n:::\n:::ask{#r}\nSecond for the hobby?\n:::\nAfter guillemot",
		[]string{"osprey", "hobby"}, []string{"kittiwake", "guillemot"}},
	{"a fence with an info string in a question", "Before kittiwake\n:::ask{#q}\nRun this for the merlin?\n\n```sh\n:::\n```\n:::\nAfter guillemot",
		[]string{"merlin"}, []string{"kittiwake", "guillemot"}},
	{"a line of colons in indented code in a question", "Before kittiwake\n:::ask{#q}\nAn example for the snipe:\n\n    :::\n\nDoes the dotterel hold?\n:::\nAfter guillemot",
		[]string{"snipe", "dotterel"}, []string{"kittiwake", "guillemot"}},
	{"a line of colons in a nested quote in a quoted question", "Before kittiwake\n\n> :::ask{#q}\n> An example for the scaup:\n>\n> > :::\n>\n> Does the eider hold?\n> :::\n\nAfter guillemot",
		[]string{"scaup", "eider"}, []string{"kittiwake", "guillemot"}},
	{"an opening in a fence that its quote ends", "Before kittiwake\n\n> ```\n> :::ask{#x}\n\nOutside the quote, the brant\n:::ask{#q}\nShould the scoter stay?\n:::\nAfter guillemot",
		[]string{"scoter"}, []string{"kittiwake", "brant", "guillemot"}},
	{"an opening in a fence that its list item ends", "Before kittiwake\n\n- ```\n  :::ask{#x}\n\nOutside the list, the brant\n:::ask{#q}\nShould the scoter stay?\n:::\nAfter guillemot",
		[]string{"scoter"}, []string{"kittiwake", "brant", "guillemot"}},
	{"an ask that its list item ends", "Before kittiwake\n\n- :::ask{#q}\n  Listed for the gadwall?\n\nAfter guillemot",
		[]string{"gadwall"}, []string{"kittiwake", "guillemot"}},
	{"two readings in an ask of four colons", "Before kittiwake\n::::ask{#q}\nShould the quillwort ship?\n\n:::reading{#g1}\nThe agent reads the sandwort as a yes.\n:::\n\n:::reading{#g2}\nA second reading of the thrift.\n:::\n::::\nAfter guillemot",
		[]string{"quillwort", "sandwort", "thrift"}, []string{"kittiwake", "guillemot"}},
	{"a second reading in a quoted ask of five colons", "Before kittiwake\n\n> :::::ask{#q}\n> Five for the teal?\n>\n> :::reading{#g1}\n> The pintail as a no.\n> :::\n>\n> ::::reading{#g2}\n> The garganey as a yes.\n> ::::\n> :::::\n\nAfter guillemot",
		[]string{"teal", "pintail", "garganey"}, []string{"kittiwake", "guillemot"}},
}

func askEndTexts(t *testing.T) []askEndCase {
	t.Helper()
	texts := slices.Clone(askEndCases)
	raw, err := os.ReadFile("../../../pmdoc/testdata/ask-block-scanner.json")
	if err != nil {
		t.Fatal(err)
	}
	var scanner []struct {
		Name  string   `json:"name"`
		Lines []string `json:"lines"`
	}
	if err := json.Unmarshal(raw, &scanner); err != nil || len(scanner) == 0 {
		t.Fatalf("read the block scanner corpus: %v (%d rows)", err, len(scanner))
	}
	for _, row := range scanner {
		texts = append(texts, askEndCase{name: "block scanner corpus: " + row.Name, text: strings.Join(row.Lines, "\n")})
	}
	if raw, err = os.ReadFile("../../../text/testdata/cases/fences.json"); err != nil {
		t.Fatal(err)
	}
	var fences []struct {
		Name string `json:"name"`
		Text string `json:"text"`
	}
	if err := json.Unmarshal(raw, &fences); err != nil || len(fences) == 0 {
		t.Fatalf("read the fence corpus: %v (%d rows)", err, len(fences))
	}
	seen := map[string]bool{}
	for _, row := range fences {
		if !seen[row.Text] {
			seen[row.Text] = true
			texts = append(texts, askEndCase{name: "fence corpus: " + row.Name, text: row.Text})
		}
	}
	return texts
}

func askFreeText(markdown string) (string, bool) {
	blocks, err := pmdoc.VersionSource(markdown)
	if err != nil {
		return "", false
	}
	var kept strings.Builder
	at := 0
	for _, block := range blocks {
		if block.Type == "ask" && block.Typed != nil && block.Typed.From >= at {
			kept.WriteString(markdown[at:block.Typed.From])
			at = block.Typed.To
		}
	}
	kept.WriteString(markdown[at:])
	return kept.String(), true
}

func storedForm(markdown string) (string, bool) {
	tree, _, _, err := pmdoc.ParseWritten(markdown, nil)
	if err != nil {
		return "", false
	}
	tree = pmdoc.StripAnchorMarks(tree)
	pmdoc.StripServerOwnedAttrs(tree)
	stored, err := pmdoc.Render(tree)
	return stored, err == nil
}

var mainAskRule = regexp.MustCompile(`(?s):::ask\{.*?:::`)

// TestASearchedTextLeavesOutEachAskAsTheStoredTextParserReadsIt holds search_document_text to the
// reader of stored text, on each text as written and as a write stores it: it must take out exactly
// the source of each ask that the reader reads. A text the reader refuses is never stored as a
// document, so it sets no rule. Main's rule, which ended an ask at the next three colons, reads
// most of the cases otherwise, which shows the comparison can fail.
func TestASearchedTextLeavesOutEachAskAsTheStoredTextParserReadsIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	read, differ := 0, 0
	for i, c := range askEndTexts(t) {
		if _, ok := askFreeText(c.text); !ok && i < len(askEndCases) {
			t.Errorf("%s: the reader of stored text refuses the text, so the case holds the function to nothing", c.name)
		}
		forms := [][2]string{{"as written", c.text}}
		if stored, ok := storedForm(c.text); ok {
			forms = append(forms, [2]string{"as stored", stored})
		}
		for _, form := range forms {
			want, ok := askFreeText(form[1])
			if !ok {
				continue
			}
			read++
			got, expected := searchedAndExpected(t, database.Pool, form[1], want)
			if got != expected {
				t.Errorf("%s, %s: search_document_text reads %q, want %q, the text without each ask the reader of stored text reads", c.name, form[0], got, expected)
			}
			if _, mainReads := searchedAndExpected(t, database.Pool, form[1], mainAskRule.ReplaceAllString(form[1], "")); mainReads != expected {
				differ++
			}
		}
	}
	t.Logf("the reader of stored text read %d of the texts, and main's rule reads %d of them otherwise", read, differ)
	if read < 150 {
		t.Errorf("the reader of stored text read %d of the texts, want 150 or more", read)
	}
	if differ < 50 {
		t.Errorf("main's rule reads %d of the texts otherwise than the reader of stored text, want 50 or more: the comparison cannot fail", differ)
	}
}

func searchedAndExpected(t *testing.T, pool *store.Pool, markdown, want string) (string, string) {
	t.Helper()
	var got, expected string
	if err := pool.QueryRow(context.Background(), `select search_document_text($1), search_text($2)`, markdown, want).Scan(&got, &expected); err != nil {
		t.Fatalf("convert %q: %v", markdown, err)
	}
	return got, expected
}

// TestEachAskEndCaseIsReadAsItsNameSays holds the cases to what they are named for: the reader of
// stored text reads each word of inAsk in an ask alone and each word of outside outside every ask.
func TestEachAskEndCaseIsReadAsItsNameSays(t *testing.T) {
	t.Parallel()
	for _, c := range askEndCases {
		t.Run(c.name, func(t *testing.T) {
			blocks, err := pmdoc.VersionSource(c.text)
			if err != nil {
				t.Fatalf("the reader of stored text refuses the text: %v", err)
			}
			var in strings.Builder
			for _, block := range blocks {
				if block.Type == "ask" && block.Typed != nil {
					in.WriteString(c.text[block.Typed.From:block.Typed.To])
					in.WriteByte(' ')
				}
			}
			out, _ := askFreeText(c.text)
			for _, word := range c.inAsk {
				if !strings.Contains(in.String(), word) || strings.Contains(out, word) {
					t.Errorf("the reader does not read %q in an ask alone; in an ask %q, outside %q", word, in.String(), out)
				}
			}
			for _, word := range c.outside {
				if strings.Contains(in.String(), word) || !strings.Contains(out, word) {
					t.Errorf("the reader does not read %q outside every ask; in an ask %q, outside %q", word, in.String(), out)
				}
			}
		})
	}
}

// TestATextCutShortLeavesOutTheAskThatTheCutLeavesOpen: search_document_text with at_cut true reads a
// text that a bound cut, so it takes out an ask the cut leaves open to the end, in a quote or not,
// whatever its colons and line ends, and an opening line the cut ends in; code stays code. Read as a
// whole text, an ask the cut leaves open at the document's level keeps its words, as the reader of
// stored text refuses it, while one in a container ends with the text. A text within the bound is
// read as it is.
func TestATextCutShortLeavesOutTheAskThatTheCutLeavesOpen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	question := "Does the quillwort hold " + strings.Repeat("quillwort ", 40)
	cases := []struct {
		name, text, keeps, leaves string
		inContainer               bool
	}{
		{"an ask", "Before kittiwake\n:::ask{#q urgency=\"med\"}\n" + question, "kittiwake", "quillwort", false},
		{"an ask of four colons", "Before kittiwake\n::::ask{#q urgency=\"med\"}\nWhat?\n:::\n" + question, "kittiwake", "quillwort", false},
		{"an ask of six colons", "Before kittiwake\n::::::ask{#q urgency=\"med\"}\nWhat?\n::::\n" + question, "kittiwake", "quillwort", false},
		{"an ask in a quote", "Before kittiwake\n\n> :::ask{#q urgency=\"med\"}\n> " + question, "kittiwake", "quillwort", true},
		{"an ask in a list item in a quote", "Before kittiwake\n\n> - :::ask{#q urgency=\"med\"}\n>   " + question, "kittiwake", "quillwort", true},
		{"an ask in a list item", "Before kittiwake\n\n- :::ask{#q urgency=\"med\"}\n  " + question, "kittiwake", "quillwort", true},
		{"an ask in a footnote", "Before kittiwake[^n]\n\n[^n]: :::ask{#q urgency=\"med\"}\n    " + question, "kittiwake", "quillwort", true},
		{"an ask that holds a fence", "Before kittiwake\n:::ask{#q urgency=\"med\"}\nWhat?\n\n```\n" + question, "kittiwake", "quillwort", false},
		{"an opening cut in its attributes", "Before kittiwake\n:::ask{#q urgency=\"med\" note=\"" + question, "kittiwake", "quillwort", false},
		{"line ends of a carriage return and a line feed", "Before kittiwake\r\n:::ask{#q urgency=\"med\"}\r\n" + question + "\r\nand the tail", "kittiwake", "quillwort", false},
		{"line ends of a lone carriage return", "Before kittiwake\r:::ask{#q urgency=\"med\"}\r" + question, "kittiwake", "quillwort", false},
		{"a byte order mark", "\uFEFF:::ask{#q urgency=\"med\"}\n" + question, "", "quillwort", false},
		{"an ask after one that closes", "Before kittiwake\n:::ask{#a}\nFirst for the plover?\n:::\nBetween guillemot\n:::ask{#q urgency=\"med\"}\n" + question, "guillemot", "quillwort", false},
		{"an opening in code", "Before kittiwake\n\n```\n:::ask{#x}\n" + question, "quillwort", "", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			chars := utf8.RuneCountInString(c.text) - 20
			var cut, open, whole, full string
			if err := database.Pool.QueryRow(ctx, `
				select search_document_text(left($1, $2), length($1) > $2), search_document_text(left($1, $2)),
				       search_document_text(left($1, $3), length($1) > $3), search_document_text($1)`,
				c.text, chars, utf8.RuneCountInString(c.text)).Scan(&cut, &open, &whole, &full); err != nil {
				t.Fatalf("cut the text: %v", err)
			}
			if !strings.Contains(cut, c.keeps) {
				t.Errorf("the cut text reads %q, want %q in it", cut, c.keeps)
			}
			if c.leaves != "" && (strings.Contains(cut, c.leaves) || strings.Contains(cut, "urgency")) {
				t.Errorf("the cut text reads %q, want nothing of the ask", cut)
			}
			if c.leaves != "" && !c.inContainer && !strings.Contains(open, c.leaves) {
				t.Errorf("the text cut and read as whole reads %q, so the ask shows no need of at_cut", open)
			}
			if whole != full {
				t.Errorf("a bound of the text's length reads %q, want %q, the text read whole", whole, full)
			}
		})
	}
}
