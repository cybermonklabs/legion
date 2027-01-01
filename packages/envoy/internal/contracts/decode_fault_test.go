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
