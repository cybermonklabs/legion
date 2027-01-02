package pmdoc

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
)

type directiveLikeTextFixture struct {
	Contexts map[string]string `json:"contexts"`
	Rows     []struct {
		Context string `json:"context"`
		Text    string `json:"text"`
		Browser string `json:"browser"`
		Go      string `json:"go"`
	} `json:"rows"`
	Readings []struct {
		Markdown string `json:"markdown"`
		Refused  bool   `json:"refused"`
	} `json:"readings"`
}

func readDirectiveLikeTextFixture(t *testing.T) directiveLikeTextFixture {
	t.Helper()
	raw, err := os.ReadFile("testdata/directive-like-text.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture directiveLikeTextFixture
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	return fixture
}

const directiveLikeTextPlace = "PLACE"

func TestDirectiveLikeTextReadsBackFromEitherWriter(t *testing.T) {
	t.Parallel()
	fixture := readDirectiveLikeTextFixture(t)
	if len(fixture.Rows) == 0 {
		t.Fatal("testdata/directive-like-text.json holds no row")
	}
	for _, row := range fixture.Rows {
		t.Run(row.Context+"/"+row.Text, func(t *testing.T) {
			t.Parallel()
			context, ok := fixture.Contexts[row.Context]
			if !ok {
				t.Fatalf("no context %q", row.Context)
			}
			doc, err := Parse(context)
			if err != nil {
				t.Fatalf("Parse(%q) = %v", context, err)
			}
			if placed := placeDirectiveLikeText(doc, row.Text); placed != 1 {
				t.Fatalf("context %q holds %d texts holding %q, want 1", context, placed, directiveLikeTextPlace)
			}
			if written := mustRender(t, doc); written != row.Go {
				t.Errorf("Render wrote %q, want %q", written, row.Go)
			}
			for _, writer := range []struct{ name, markdown string }{{"Go", row.Go}, {"browser", row.Browser}} {
				back, err := Parse(writer.markdown)
				if err != nil {
					t.Errorf("Parse of the %s writer's %q = %v", writer.name, writer.markdown, err)
					continue
				}
				if !back.Equal(doc) {
					t.Errorf("Parse of the %s writer's %q = %q, want the document written", writer.name, writer.markdown, mustRender(t, back))
				}
			}
		})
	}
}

func TestDirectiveLikeReadingsAgree(t *testing.T) {
	t.Parallel()
	fixture := readDirectiveLikeTextFixture(t)
	if len(fixture.Readings) == 0 {
		t.Fatal("testdata/directive-like-text.json holds no reading")
	}
	for _, reading := range fixture.Readings {
		_, err := Parse(lineending.ToLF(reading.Markdown))
		if refused := err != nil; refused != reading.Refused {
			t.Errorf("Parse(lineending.ToLF(%q)) = %v, want refused %t", reading.Markdown, err, reading.Refused)
		}
	}
}

func placeDirectiveLikeText(doc *Node, text string) int {
	placed := 0
	Walk(doc, func(node *Node) bool {
		if node.Type == "text" && strings.Contains(node.Text, directiveLikeTextPlace) {
			node.Text = strings.Replace(node.Text, directiveLikeTextPlace, text, 1)
			placed++
		}
		return true
	})
	return placed
}
