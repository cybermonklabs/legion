package copyrules

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func bodyOf(payload string) contracts.Envelope {
	return contracts.Envelope{
		EventID: "01J0000000000000000000000", Source: "agent", Topic: "notifications.team.finished-body",
		DedupeKey: "finished-body", IssuedAt: 1_700_000_000_000, PayloadSummary: "summary", Payload: payload, TraceID: "trace",
	}
}

func readersForm(t *testing.T, item contracts.Envelope) (stored, body []byte) {
	t.Helper()
	stored, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	body, err = json.Marshal(string(stored))
	if err != nil {
		t.Fatal(err)
	}
	return stored, body
}

func TestTheFinishedBodyIsTheStoredEnvelopeEncodedAgainAsAJSONString(t *testing.T) {
	t.Parallel()
	for _, payload := range []string{"", "plain text", `"quoted" <tag> & co` + "\n\t\x01\u2028 \\ é"} {
		item := bodyOf(payload)
		_, body := readersForm(t, item)
		size, tooLarge, err := FinishedBody(item)
		if err != nil || size != int64(len(body)) || tooLarge {
			t.Errorf("FinishedBody of the payload %q = %d, %t, %v; want the %d bytes of the stored envelope as a JSON string, not too large", payload, size, tooLarge, err, len(body))
		}
	}
}

func TestQuotationMarksAndControlCharactersMakeTheFinishedBodyLargerThanTheText(t *testing.T) {
	t.Parallel()
	one, _, err := FinishedBody(bodyOf("m"))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, text string
		each       int64
	}{
		{"a quotation mark", `"`, 4},
		{"a backslash", `\`, 4},
		{"a line feed", "\n", 3},
		{"a control character", "\x01", 7},
		{"a less-than sign", "<", 7},
		{"an ampersand", "&", 7},
		{"a line separator", "\u2028", 7},
		{"a letter", "m", 1},
	} {
		const count = 1000
		size, _, err := FinishedBody(bodyOf("m" + strings.Repeat(row.text, count)))
		if err != nil {
			t.Fatal(err)
		}
		if grown := size - one; grown != row.each*count {
			t.Errorf("%d of %s grow the finished body by %d bytes, want %d", count, row.name, grown, row.each*count)
		}
	}
}

func TestATextWhoseStoredFormFitsAndWhoseBodyDoesNotIsTooLarge(t *testing.T) {
	t.Parallel()
	item := bodyOf(strings.Repeat(`"`, 300_000))
	stored, body := readersForm(t, item)
	if len(stored) > MaxFinishedBody || len(body) <= MaxFinishedBody {
		t.Fatalf("UNKNOWN: the message is stored in %d bytes and read in %d, want the first within %d and the second past it", len(stored), len(body), MaxFinishedBody)
	}
	if size, tooLarge, err := FinishedBody(item); err != nil || !tooLarge || size != int64(len(body)) {
		t.Errorf("FinishedBody of a text of %d quotation marks = %d, %t, %v; want %d, too large", 300_000, size, tooLarge, err, len(body))
	}
}

func TestAFinishedBodyOfExactlyTheMostIsNotTooLargeAndOneByteMoreIs(t *testing.T) {
	t.Parallel()
	one, _, err := FinishedBody(bodyOf("m"))
	if err != nil {
		t.Fatal(err)
	}
	room := int(MaxFinishedBody-one) + 1
	for _, row := range []struct {
		text     string
		size     int64
		tooLarge bool
	}{
		{strings.Repeat("m", room-1), MaxFinishedBody - 1, false},
		{strings.Repeat("m", room), MaxFinishedBody, false},
		{strings.Repeat("m", room+1), MaxFinishedBody + 1, true},
	} {
		size, tooLarge, err := FinishedBody(bodyOf(row.text))
		if err != nil || size != row.size || tooLarge != row.tooLarge {
			t.Errorf("FinishedBody of a text of %d bytes = %d, %t, %v; want %d, %t", len(row.text), size, tooLarge, err, row.size, row.tooLarge)
		}
	}
}

func TestGitHubsBodyCountsForNothingInTheFinishedBody(t *testing.T) {
	t.Parallel()
	item := bodyOf("text")
	want, _, err := FinishedBody(item)
	if err != nil {
		t.Fatal(err)
	}
	item.GithubBody = strings.Repeat("b", MaxFinishedBody+1)
	if size, tooLarge, err := FinishedBody(item); err != nil || tooLarge || size != want {
		t.Fatalf("a github_body of %d bytes alone makes the finished body %d bytes, too large %t, %v; want the %d of the message without it", len(item.GithubBody), size, tooLarge, err, want)
	}
}

func TestAnEnvelopeTheStreamCannotStoreHasNoFinishedBody(t *testing.T) {
	t.Parallel()
	item := bodyOf("text")
	item.ExpectsReply = "maybe"
	if size, tooLarge, err := FinishedBody(item); err == nil {
		t.Errorf("FinishedBody of an envelope whose expects_reply cannot be written = %d, %t, nil; want an error", size, tooLarge)
	}
}
