package dispatchbody

import (
	"errors"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
)

func TestNoticeInputKeepsRawBoundsAndExactMarker(t *testing.T) {
	t.Parallel()
	const session = "legion-daemon:TEST"
	for _, row := range []struct {
		name, body, want string
		accepted         bool
	}{
		{"ordinary", "a notice\n\n<!-- legion-outbox:7 -->", "a notice\n\n<!-- legion-outbox:7 -->", true},
		{"normalize once", "a\r\nb\r\n\r\n<!-- legion-outbox:7 -->", "a\nb\n\n<!-- legion-outbox:7 -->", true},
		{"maximum marker", "a\n\n<!-- legion-outbox:9223372036854775807 -->", "a\n\n<!-- legion-outbox:9223372036854775807 -->", true},
		{"empty", "\n\n<!-- legion-outbox:7 -->", "", false},
		{"whitespace", " \n\n<!-- legion-outbox:7 -->", "", false},
		{"zero", "a\n\n<!-- legion-outbox:0 -->", "", false},
		{"negative", "a\n\n<!-- legion-outbox:-1 -->", "", false},
		{"overflow", "a\n\n<!-- legion-outbox:9223372036854775808 -->", "", false},
		{"trailing newline", "a\n\n<!-- legion-outbox:7 -->\n", "", false},
		{"raw block bound", strings.Repeat("x", 32000) + "\n\n<!-- legion-outbox:7 -->", strings.Repeat("x", 32000) + "\n\n<!-- legion-outbox:7 -->", true},
		{"raw block beyond bound", strings.Repeat("x", 32001) + "\n\n<!-- legion-outbox:7 -->", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := NoticeInput(row.body, session)
			if row.accepted {
				if err != nil || got != row.want {
					t.Fatalf("NoticeInput = %q, %v; want exact normalized source", got, err)
				}
			} else if err == nil {
				t.Fatal("NoticeInput accepted invalid raw source")
			}
		})
	}
}

func TestNoticeInputPreservesValidationOrder(t *testing.T) {
	t.Parallel()
	const suffix = "\n\n<!-- legion-outbox:7 -->"
	const decision = ":::ask{urgency=\"med\"}\nWhich transport?\n\n- A: first\n- B: second\n:::"
	blockOverflow := strings.Repeat("x", (1<<20)+1)
	canonicalOverflow := strings.Repeat(strings.Repeat("&", 30000)+"\n\n", 6)
	for _, row := range []struct {
		name, body string
		refused    func(error) bool
	}{
		{"marker before block and request bounds", blockOverflow, func(err error) bool {
			var cap *itemblocks.CapExceeded
			return err != nil && !errors.As(err, &cap) && !errors.Is(err, ErrNoticeTooLarge)
		}},
		{"block before request bound", blockOverflow + suffix, func(err error) bool {
			var cap *itemblocks.CapExceeded
			return errors.As(err, &cap)
		}},
		{"decision before request bound", decision + "\n\n" + canonicalOverflow + suffix, IsDecisionBlock},
		{"canonical request bound", canonicalOverflow + suffix, func(err error) bool {
			return errors.Is(err, ErrNoticeTooLarge)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, err := NoticeInput(row.body, "legion-daemon:TEST")
			if !row.refused(err) {
				t.Fatalf("NoticeInput refused with %T: %v", err, err)
			}
		})
	}
}

func TestNoticeRefusalAndMeasuredBodyShareOneBoundedSentence(t *testing.T) {
	t.Parallel()
	const suffix = "\n\n<!-- legion-outbox:7 -->"
	const sentence = "\n\nDispatch refused the full list that this comment links, with status 403 and code PROJECT_SCOPE."
	const raw = "Asked [@O'Connor](dispatch://person/o'connor@example.co.uk)."
	const escaped = "Asked [@O'Connor](dispatch\\://person/o'connor@example.co.uk)."
	appended, err := AppendNoticeRefusal(raw+suffix, ArtifactRefusal{Status: 403, Code: "PROJECT_SCOPE"})
	if err != nil || appended != raw+sentence+suffix {
		t.Fatalf("AppendNoticeRefusal = %q, %v", appended, err)
	}
	for _, row := range []struct{ body, want string }{
		{escaped + sentence + suffix, raw + suffix},
		{escaped, raw},
		{"first" + sentence + "second" + sentence, "first" + sentence + "second"},
		{"first\r\nsecond" + sentence, "first\r\nsecond"},
		{`dispatch\://agent/ses_a/artifact/notes-md`, `dispatch\://agent/ses_a/artifact/notes-md`},
		{`dispatch\\://agent/ses_a`, `dispatch\\://agent/ses_a`},
		{"first\n\nDispatch refused the full list that this comment links, with status 399 and code PROJECT_SCOPE.", "first\n\nDispatch refused the full list that this comment links, with status 399 and code PROJECT_SCOPE."},
		{"first\n\nDispatch refused the full list that this comment links, with status 403 and code bad.", "first\n\nDispatch refused the full list that this comment links, with status 403 and code bad."},
	} {
		if got := NoticeMeasuredBody(row.body); got != row.want {
			t.Errorf("measured %q = %q, want %q", row.body, got, row.want)
		}
	}
	for _, refusal := range []ArtifactRefusal{{400, "A"}, {599, strings.Repeat("Z", 128)}} {
		if err := refusal.Validate(); err != nil {
			t.Errorf("valid refusal %#v = %v", refusal, err)
		}
	}
	for _, refusal := range []ArtifactRefusal{{399, "A"}, {600, "A"}, {400, ""}, {400, "lower"}, {400, "A-B"}, {400, strings.Repeat("Z", 129)}, {400, "A\x00B"}} {
		if err := refusal.Validate(); err == nil {
			t.Errorf("invalid refusal %#v accepted", refusal)
		}
		if _, err := AppendNoticeRefusal(raw+suffix, refusal); err == nil {
			t.Errorf("appended invalid refusal %#v", refusal)
		}
	}
}
