package record

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchbody"
)

func TestCloseWaitDocumentKeepsEachCheckIdInOneCodeSpan(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	wait, err := json.Marshal(StoredWait{Entered: since,
		Checks: []WaitCheck{
			{ID: "c-after", When: "after_merge", Answer: "no_result", Since: since},
			{ID: "a`b c", When: "after_merge", Answer: "no_result", Since: since},
			{ID: "x``y", When: "after_merge", Answer: "no_result", Since: since},
			{ID: "`edge", When: "after_merge", Answer: "no_result", Since: since},
		}})
	if err != nil {
		t.Fatal(err)
	}
	document, err := CloseWaitDocument(Issue{Key: "LEGION-208", CloseWait: wait})
	if err != nil {
		t.Fatalf("render close-wait.md: %v", err)
	}
	for _, want := range []string{"- `c-after` (`after_merge`)", "- ``a`b c`` (`after_merge`)", "- ```x``y``` (`after_merge`)", "- `` `edge `` (`after_merge`)"} {
		if !strings.Contains(document, want) {
			t.Errorf("close-wait.md holds no %q:\n%s", want, document)
		}
	}
}

func TestCloseWaitDocumentRendersDispatchsWordsAsText(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	wait, err := json.Marshal(StoredWait{Entered: since,
		Checks: []WaitCheck{{ID: "c-after", When: "after`merge", Answer: "no", Reason: "see [this](https://evil.example) **now**", Since: since}},
		Unread: &WaitUnread{Cause: "the read failed: [click](https://evil.example)\n- c-x: ``` fenced", Since: since}})
	if err != nil {
		t.Fatal(err)
	}
	document, err := CloseWaitDocument(Issue{Key: "LEGION-208", CloseWait: wait})
	if err != nil {
		t.Fatalf("render close-wait.md: %v", err)
	}
	for _, want := range []string{
		"- `c-after` (``after`merge``): `no`, `see [this](https://evil.example) **now**`, since",
		"The newest read of the checks does not count, since " + waitTime(since) + ":\n\n    the read failed: [click](https://evil.example)\n    - c-x: ``` fenced\n\n",
	} {
		if !strings.Contains(document, want) {
			t.Errorf("close-wait.md holds no %q:\n%s", want, document)
		}
	}
}

func TestCloseWaitDocumentNormalizesLineEndingsLikeDispatch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, normalized, block string
	}{
		{"CRLF", "first\r\n## Closed", "first\n## Closed", "\n    first\n    ## Closed\n\n"},
		{"lone CR", "first\r## Closed", "first\n## Closed", "\n    first\n    ## Closed\n\n"},
		{"mixed", "first\r\n## Closed\rmiddle\nlast", "first\n## Closed\nmiddle\nlast", "\n    first\n    ## Closed\n    middle\n    last\n\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			render := func(cause string) string {
				wait, err := json.Marshal(StoredWait{Unread: &WaitUnread{Cause: cause}})
				if err != nil {
					t.Fatal(err)
				}
				doc, err := CloseWaitDocument(Issue{Key: "LEGION-208", CloseWait: wait})
				if err != nil {
					t.Fatal(err)
				}
				return doc
			}
			normalized := dispatchbody.LineFeeds(tc.input)
			if normalized != tc.normalized {
				t.Fatalf("Dispatch normalizes to %q, want %q", normalized, tc.normalized)
			}
			got, want := render(tc.input), render(normalized)
			if got != want {
				t.Fatalf("record renders %q, want the same document as Dispatch-normalized input: %q", got, want)
			}
			if !strings.Contains(got, tc.block) {
				t.Errorf("record renders %q, want indented text %q", got, tc.block)
			}
		})
	}
}
