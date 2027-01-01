package copyrules

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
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

func copyWithBody(text string) native.CopyBody {
	return native.CopyBody{
		FirstAt: 1, PublicationDigest: strings.Repeat("a", 64), Publisher: native.CopyPublisherAgent,
		OriginSubject: "notifications.team.finished-text", Body: text,
	}
}

func bodiesTheCodecsWrite(t *testing.T, text string) (ofCopy, ofAnswer json.RawMessage) {
	t.Helper()
	item := copyWithBody(text)
	stored, err := item.Encode(native.SessionMailCopyKindMessage)
	if err != nil {
		t.Fatalf("a stored copy of the text %q: %v", text, err)
	}
	var fields struct{ Body json.RawMessage }
	if err := json.Unmarshal(stored, &fields); err != nil {
		t.Fatal(err)
	}
	answered, err := native.EncodeSessionMailAnswer(native.SessionCallAnswer[native.SessionMailPage]{RequestID: strings.Repeat("a", 32), Result: &native.SessionMailPage{
		MailboxID: "m", LogID: "l", Through: map[string]native.SessionPlace{"ses_a": {Seq: 1, LogID: "l", LogSeq: 1}},
		Copies: []native.SessionMailCopy{{
			Session: "ses_a", Seq: 1, LogID: "l", LogSeq: 1, ListSeq: 1, MessageID: strings.Repeat("a", 64), Kind: native.SessionMailCopyKindMessage,
			HandledElsewhere: native.SessionHandledElsewhereNo, FirstAt: 1, PublicationDigest: item.PublicationDigest, Publisher: item.Publisher,
			OriginSubject: item.OriginSubject, Body: text,
		}},
	}})
	if err != nil {
		t.Fatalf("an answer with the text %q: %v", text, err)
	}
	var answer struct {
		Result struct {
			Copies []struct{ Body json.RawMessage }
		}
	}
	if err := json.Unmarshal(answered, &answer); err != nil || len(answer.Result.Copies) != 1 {
		t.Fatalf("the answer %s holds %d copies (%v), want one", answered, len(answer.Result.Copies), err)
	}
	return fields.Body, answer.Result.Copies[0].Body
}

func TestATextCountsTheBytesThatTheCodecsWriteForIt(t *testing.T) {
	t.Parallel()
	texts := []string{
		"", "{\"a\":\"b\",\n\"c\":\"d\"}", "{\r\n\t\"a\": 1 }", `{"a":"<b> & \u2028 \ud800 \\ \""}`,
		"\u0080", "\u00e9", "\u2028\u2029", "\ufeff", "\ufffd", "\U0001f600",
	}
	for c := range rune(0x80) {
		texts = append(texts, "a"+string(c)+"b")
	}
	for _, text := range texts {
		ofCopy, ofAnswer := bodiesTheCodecsWrite(t, text)
		if size, tooLarge := FinishedText([]byte(text)); size != int64(len(ofCopy)) || size != int64(len(ofAnswer)) || tooLarge {
			t.Errorf("FinishedText(%q) = %d, %t; a stored copy holds %d bytes for it and an answer %d, and neither is too large", text, size, tooLarge, len(ofCopy), len(ofAnswer))
		}
	}
}

func TestTheCodecTakesEachTextWithinTheBoundAndNoOther(t *testing.T) {
	t.Parallel()
	const over = "body exceeds its encoded byte limit"
	for _, row := range []struct {
		name, text string
	}{
		{"letters", strings.Repeat("m", MaxFinishedBody-2)},
		{"line feeds", strings.Repeat("\n", (MaxFinishedBody-2)/2)},
		{"quotation marks", strings.Repeat(`"`, (MaxFinishedBody-2)/2)},
		{"less-than signs", strings.Repeat("<", MaxFinishedBody-2)},
		{"line separators and a letter each", strings.Repeat("\u2028m", (MaxFinishedBody-2)/4) + "mm"},
		{"control characters", strings.Repeat("\x01", (MaxFinishedBody-2)/6) + "mm"},
	} {
		size, tooLarge := FinishedText([]byte(row.text))
		if _, err := copyWithBody(row.text).Encode(native.SessionMailCopyKindMessage); err != nil || size != MaxFinishedBody || tooLarge {
			t.Errorf("a text of %s: %d bytes, too large %t, and the codec says %v; want the %d of the bound and a copy", row.name, size, tooLarge, err, MaxFinishedBody)
		}
		size, tooLarge = FinishedText([]byte(row.text + "m"))
		if _, err := copyWithBody(row.text + "m").Encode(native.SessionMailCopyKindMessage); err == nil || !strings.HasSuffix(err.Error(), over) || size != MaxFinishedBody+1 || !tooLarge {
			t.Errorf("a text of %s and a letter: %d bytes, too large %t, and the codec says %v; want one past the bound and %q", row.name, size, tooLarge, err, over)
		}
	}
}

func TestAByteThatIsNoUTF8CountsAsItStandsAndMakesNoCopy(t *testing.T) {
	t.Parallel()
	if _, err := copyWithBody("a\xffb").Encode(native.SessionMailCopyKindMessage); err == nil || !strings.HasSuffix(err.Error(), "not UTF-8") {
		t.Errorf("a copy of a text that is no UTF-8: %v, want it refused as not UTF-8", err)
	}
	empty, err := copyWithBody("").Encode(native.SessionMailCopyKindMessage)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Repeat("\xff\n", native.CopyBodyMaxBytes)
	size, _ := FinishedText([]byte(text))
	want := fmt.Sprintf("an encoding of %d bytes, past %d", int64(len(empty)-len(`""`))+size, native.CopyBodyMaxBytes)
	if _, err := copyWithBody(text).Encode(native.SessionMailCopyKindMessage); err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Errorf("a copy of %d bytes that are no UTF-8, each before a line feed: %v, want %q", len(text)/2, err, want)
	}
}
