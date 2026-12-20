package topology

import (
	"encoding/json"
	"testing"
)

// A line of Check's (Difference) or Apply's (Change) shows a metadata key's name, which the hub
// may hold with any byte, quoted and escaped as strconv.QuoteToASCII gives it where the name holds
// a space, a quote, a backslash or a byte outside printable ASCII, and a plain name as it is. It
// shows a value the hub holds, such as a stream's description, which any grant that may update the
// stream sets, as compact JSON with each rune strconv.IsPrint refuses escaped, one above U+FFFF as
// its UTF-16 surrogate pair, so that no DEL, C1 control or bidi control reaches the line raw and
// the value shown is still the hub's; a value of printable text shows as encoding/json gives it.
func TestALineQuotesAndEscapesTheHubsNamesAndValues(t *testing.T) {
	t.Parallel()
	const stream = "ENVOY_MEASURE"
	set := json.RawMessage(`"set"`)
	for _, row := range []struct {
		name string
		// field is the difference's field and value the hub's JSON value of it; shownField and
		// shownValue are how a line shows them.
		field, shownField string
		value             json.RawMessage
		shownValue        string
	}{
		{"a plain metadata name", "metadata.envoy.test.key", "metadata.envoy.test.key", set, `"set"`},
		{"a metadata name with a space", "metadata.envoy test.key", `metadata."envoy test.key"`, set, `"set"`},
		{"a metadata name with a quote", `metadata.envoy"test.key`, `metadata."envoy\"test.key"`, set, `"set"`},
		{"a metadata name with a backslash", `metadata.envoy\test.key`, `metadata."envoy\\test.key"`, set, `"set"`},
		{"a metadata name with DEL", "metadata.envoy\x7ftest.key", `metadata."envoy\x7ftest.key"`, set, `"set"`},
		{"a metadata name with ESC", "metadata.envoy\x1btest.key", `metadata."envoy\x1btest.key"`, set, `"set"`},
		{"a metadata name with an é", "metadata.envoyétest.key", `metadata."envoy\u00e9test.key"`, set, `"set"`},
		{"a description of printable text", "description", "description",
			json.RawMessage(`"Envoy's measurements, café"`), `"Envoy's measurements, café"`},
		{"a description with a CSI and a right-to-left override", "description", "description",
			json.RawMessage("\"held\u009b31m\u202edrift\""), `"held\u009b31m\u202edrift"`},
		{"a description with DEL and a left-to-right isolate", "description", "description",
			json.RawMessage("\"held\x7f\u2066drift\""), `"held\u007f\u2066drift"`},
		{"a description with a tag character above U+FFFF", "description", "description",
			json.RawMessage("\"held\U000E0001drift\""), `"held\udb40\udc01drift"`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			shown := showJSON(row.value)
			if shown != row.shownValue {
				t.Fatalf("the hub's %q shows as %q, want %q", row.value, shown, row.shownValue)
			}
			if !sameJSON(json.RawMessage(shown), row.value) {
				t.Fatalf("the hub's %q shows as %q, which is not the same JSON value", row.value, shown)
			}
			difference := Difference{Stream: stream, Field: row.field, Declared: showJSON(nil), Deployed: shown}
			if got, want := difference.String(), "stream "+stream+": "+row.shownField+" is "+row.shownValue+", declared absent"; got != want {
				t.Errorf("Check printed %q, want %q", got, want)
			}
			change := Change{Stream: stream, Field: row.field, From: shown, To: showJSON(nil)}
			if got, want := change.String(), "stream "+stream+": set "+row.shownField+" from "+row.shownValue+" to absent"; got != want {
				t.Errorf("Apply printed %q, want %q", got, want)
			}
		})
	}
}
