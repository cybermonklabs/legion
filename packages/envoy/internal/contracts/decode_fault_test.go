package contracts

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
)

func TestADecodeFaultSaysWhatIsWrongAndQuotesNothing(t *testing.T) {
	t.Parallel()
	const number, words = "7316529480137.25", "words of a message"
	for _, row := range []struct {
		name, data, quoted, want string
		into                     any
	}{
		{name: "a character no value begins with", data: "Ж", quoted: "Ж", into: new(Envelope), want: "the JSON is malformed at byte 2"},
		{name: "a number its field does not take", data: `{"issued_at":` + number + `}`, quoted: number, into: new(Envelope), want: "the JSON number at byte 29 is no int64"},
		{name: "a number past every float", data: `{"id":1e999}`, quoted: "1e999", into: new(map[string]any), want: "the JSON number at byte 11 is no float64"},
		{name: "a list where a number belongs", data: `{"issued_at":[123]}`, into: new(Envelope), want: "the JSON array at byte 14 is no int64"},
		{name: "a time that is none", data: `{"read_at":"` + words + `"}`, quoted: words, into: &struct {
			ReadAt time.Time `json:"read_at"`
		}{}, want: "the JSON holds a value that its field does not take"},
		{name: "an expects_reply outside its vocabulary", data: `{"expects_reply":"` + words + `"}`, into: new(Envelope), want: "expects_reply must be one of: false, optional, required"},
		{name: "a format that is no whole number", data: `{"format":` + number + `}`, into: new(Envelope), want: "envelope format must be a JSON integer of at least 1"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := json.Unmarshal([]byte(row.data), row.into)
			if err == nil || !strings.Contains(err.Error(), row.quoted) {
				t.Fatalf("control: the decoder's own error is %v, want one that quotes %q", err, row.quoted)
			}
			if got := DecodeFault(err).Error(); got != row.want {
				t.Fatalf("DecodeFault says %q, want %q", got, row.want)
			}
		})
	}
}

func TestAnIDThatIsNoNumberIsNamedWithoutItsText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, id, want string }{
		{"an object", `{"text":"words of a message"}`, notANumber},
		{"a text", `"words of a message"`, notANumber},
		{"an empty text", `""`, notANumber},
		{"a number with a fraction", `7316529480137.25`, notANumber},
		{"a whole number", `99`, "99"},
		{"a text of digits", `"99"`, "99"},
		{"none", `null`, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var object map[string]any
			if err := json.Unmarshal([]byte(`{"head_sha":"abc","app":{"id":`+row.id+`},"check_suite":{"id":`+row.id+`},"id":1,"name":"build"}`), &object); err != nil {
				t.Fatal(err)
			}
			run, ok := GithubCIObservation(GithubCheckRun, object, "acme", "widgets", "1")
			if !ok || run.SuiteID != row.want || run.AppID != row.want {
				t.Fatalf("the check run is read as suite %q of App %q (%t), want %q for both", run.SuiteID, run.AppID, ok, row.want)
			}
			if held := GithubSuiteCanHold(run.AppID); held != (row.want == "") {
				t.Fatalf("a suite of App %q can hold a head: %t", run.AppID, held)
			}
		})
	}
}
