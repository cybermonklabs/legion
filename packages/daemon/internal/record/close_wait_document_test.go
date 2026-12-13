package record

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/texts"
)

// A check's block id is any text Dispatch takes but a control character, a backtick among them, so
// close-wait.md renders each id as one code span whose fence is longer than every run of backticks
// inside it, padded with a space where the id starts or ends with one. Fenced by a single
// backtick, an id holding one ended its span early and the rest of it read as markdown. The
// control is a plain id, which keeps its single-backtick span.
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
		t.Fatalf("render close-wait.md: %v", err)
	}
	for _, want := range []string{"- `c-after` (`after_merge`)", "- ``a`b c`` (`after_merge`)", "- ```x``y```\n", "- `` `edge ``\n"} {
		if !strings.Contains(document, want) {
			t.Errorf("close-wait.md holds no %q:\n%s", want, document)
		}
	}
}

// Every word close-wait.md takes from Dispatch renders as text, never as markdown: a check's `when`,
// its answer and its reason each in a code span, and the reason a read does not count, which keeps
// Dispatch's own words and a list of them, as an indented code block (writeAgentText, the
// document's rule for text of more than one line it does not write itself). Written raw, a reason
// or a cause holding a link, emphasis or a backtick rendered as markup in the issue's own document.
// The control is the daemon's own words around them, which stay plain.
func TestCloseWaitDocumentRendersDispatchsWordsAsText(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	wait, err := json.Marshal(StoredWait{Entered: since,
		Checks: []WaitCheck{{ID: "c-after", When: "after`merge", Answer: "no", Reason: "see [this](https://evil.example) **now**", Since: since}},
		Unread: &WaitUnread{Cause: texts.UnreadReadFailed, ReadError: "[click](https://evil.example)\n- c-x: ``` fenced", Since: since}})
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

// close-wait.md writes, for a person, the sentence it wrote of why the read does not count, built
// now from the cause's word and its fields (WaitUnread.Sentence): the read's error after "the read
// failed: ", and the merge commit and a line for each check Dispatch said something of after "no
// basis of the read names the merge commit". A wait an earlier release stored holds that release's
// sentence in its cause; it decodes with the word its start gives, and the document writes the
// sentence as that release did. Before, the document wrote the cause as it was, so a cause of one
// word wrote that word and lost the read's error and Dispatch's words.
func TestCloseWaitDocumentWritesTheSentenceOfEachUnreadCause(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	const merge = "6666666666666666666666666666666666666666"
	for _, tc := range []struct {
		name     string
		unread   WaitUnread
		cause    string
		sentence string
	}{
		{"no read", WaitUnread{Cause: texts.UnreadNoRead}, texts.UnreadNoRead, "no read of the checks since the merge"},
		{"a failed read", WaitUnread{Cause: texts.UnreadReadFailed, ReadError: "502 Bad Gateway\n\"upstream\""}, texts.UnreadReadFailed,
			"the read failed: 502 Bad Gateway\n\"upstream\""},
		{"a read before the entry", WaitUnread{Cause: texts.UnreadReadBeforeEntry}, texts.UnreadReadBeforeEntry,
			"the read began before the entry into verifying"},
		{"an answer that does not decode", WaitUnread{Cause: texts.UnreadUndecodable}, texts.UnreadUndecodable, "the read's answer does not decode"},
		{"no basis, nothing said", WaitUnread{Cause: texts.UnreadNoBasis, MergeCommit: merge}, texts.UnreadNoBasis,
			"no basis of the read names the merge commit " + merge},
		{"no basis, two checks said", WaitUnread{Cause: texts.UnreadNoBasis, MergeCommit: merge,
			Said: []WaitSaid{{Check: "c-after", Text: "not_merged"}, {Check: "c-subject", Text: "no \"subject\""}}}, texts.UnreadNoBasis,
			"no basis of the read names the merge commit " + merge + ". Dispatch said:\n- c-after: not_merged\n- c-subject: no \"subject\""},
		{"an earlier release's sentence", WaitUnread{Cause: "the read failed: 502 Bad Gateway"}, texts.UnreadReadFailed,
			"the read failed: 502 Bad Gateway"},
		{"main's later no-basis sentence", WaitUnread{Cause: "the read has a check whose basis does not count for recorded merge commit " + merge},
			texts.UnreadNoBasis, "the read has a check whose basis does not count for recorded merge commit " + merge},
		{"an earlier release's sentence of no word", WaitUnread{Cause: "a read before the newest entry into verifying"},
			texts.UnreadEarlierRelease, "a read before the newest entry into verifying"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.unread.Since = since
			wait, err := json.Marshal(StoredWait{Entered: since, Unread: &tc.unread})
			if err != nil {
				t.Fatal(err)
			}
			var stored StoredWait
			if err := json.Unmarshal(wait, &stored); err != nil {
				t.Fatal(err)
			}
			if stored.Unread.Cause != tc.cause || stored.Unread.Sentence() != tc.sentence || !stored.Unread.Since.Equal(since) {
				t.Fatalf("the unread read decodes as %#v with the sentence %q, want the cause %q and %q", stored.Unread,
					stored.Unread.Sentence(), tc.cause, tc.sentence)
			}
			document, err := CloseWaitDocument(Issue{Key: "LEGION-208", CloseWait: wait})
			if err != nil {
				t.Fatalf("render close-wait.md: %v", err)
			}
			want := "## Unread\n\nThe newest read of the checks does not count, since " + waitTime(since) + ":\n\n    " +
				strings.ReplaceAll(tc.sentence, "\n", "\n    ") + "\n\n"
			if !strings.Contains(document, want) {
				t.Fatalf("close-wait.md holds no %q:\n%s", want, document)
			}
		})
	}
}
