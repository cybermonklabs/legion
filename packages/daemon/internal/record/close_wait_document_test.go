package record

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchbody"
)

// A check id, a check's when, answer or reason is its whole text under one inlineCode mark,
// never Markdown a caller reads to decide a span's extent. Dispatch's serializer chooses the
// delimiters, so a backtick in an id cannot end its span and an edge space is its text too.
func TestCloseWaitDocumentKeepsEachCheckIdInOneCodeSpan(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	wait, err := json.Marshal(StoredWait{Entered: since,
		Checks: []WaitCheck{
			{ID: "c-after", When: "after_merge", Answer: "no_result", Since: since},
			{ID: "a`b c", When: "after_merge", Answer: "no_result", Since: since},
		},
		Unapproved: &WaitUnapproved{Checks: []string{"x``y", "`edge"}, Since: since}})
	if err != nil {
		t.Fatal(err)
	}
	document, err := CloseWaitDocument(Issue{Key: "LEGION-208", CloseWait: wait})
	if err != nil {
		t.Fatalf("build close-wait.md: %v", err)
	}
	for _, want := range []string{"c-after", "a`b c", "x``y", "`edge"} {
		assertWaitCode(t, document, want)
	}
}

func assertWaitCode(t *testing.T, node dispatchbody.Node, text string) {
	t.Helper()
	found := 0
	var walk func(dispatchbody.Node)
	walk = func(node dispatchbody.Node) {
		if node.Type == "text" && node.Text == text && reflect.DeepEqual(node.Marks, []dispatchbody.Mark{{Type: "inlineCode"}}) {
			found++
		}
		for _, child := range node.Content {
			walk(child)
		}
	}
	walk(node)
	if found != 1 {
		t.Errorf("close-wait.md holds %d inlineCode nodes for %q, want one: %+v", found, text, node)
	}
}

// Every word close-wait.md takes from Dispatch is text: a check's when, its answer and its reason
// each under an inlineCode mark, and the reason a read does not count as one code block. A link,
// emphasis or a backtick in them is no node or mark: the tree carries it as the text it is.
// The daemon's own words around them stay plain.
func TestCloseWaitDocumentRendersDispatchsWordsAsText(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	const reason = "see [this](https://evil.example) **now**"
	const cause = "the read failed: [click](https://evil.example)\n- c-x: ``` fenced"
	wait, err := json.Marshal(StoredWait{Entered: since,
		Checks: []WaitCheck{{ID: "c-after", When: "after`merge", Answer: "no", Reason: reason, Since: since}},
		Unread: &WaitUnread{Cause: cause, Since: since}})
	if err != nil {
		t.Fatal(err)
	}
	document, err := CloseWaitDocument(Issue{Key: "LEGION-208", CloseWait: wait})
	if err != nil {
		t.Fatalf("build close-wait.md: %v", err)
	}
	for _, text := range []string{"c-after", "after`merge", "no", reason} {
		assertWaitCode(t, document, text)
	}
	found := false
	for _, node := range document.Content {
		if node.Type == "code_block" && reflect.DeepEqual(node.Content, []dispatchbody.Node{{Type: "text", Text: cause}}) {
			found = true
		}
	}
	if !found {
		t.Errorf("close-wait.md holds no code block of cause %q: %+v", cause, document)
	}
	if !strings.Contains(document.PlainText(), "The newest read of the checks does not count, since "+waitTime(since)+":") {
		t.Errorf("close-wait.md lacks the daemon's words around its cause: %+v", document)
	}
}
