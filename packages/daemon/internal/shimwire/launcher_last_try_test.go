package shimwire

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/launcherwire"
)

func lastTry() LauncherTurnEnded {
	frame := turnEnded()
	frame.End.Reason, frame.End.LastTry = launcherwire.EndReasonFailed, true
	frame.End.Error = &LauncherTurnError{Code: "overloaded", Message: "529 Overloaded"}
	return frame
}

func TestTheEndOfTheLastTryRoundTripsItsWireLine(t *testing.T) {
	t.Parallel()
	line := `{"type":"launcher_turn_ended","id":"end-1","generation":9,"session":"ses_1","end":{"turn":"turn-1","number":1,"reason":"failed","at":"2026-12-29T07:00:00Z",` +
		`"error":{"code":"overloaded","message":"529 Overloaded"},"lastTry":true}}`
	decoded, err := Decode([]byte(line))
	if err != nil {
		t.Fatalf("Decode(%s): %v", line, err)
	}
	if want := lastTry(); !reflect.DeepEqual(decoded, want) {
		t.Fatalf("Decode(%s) = %#v, want %#v", line, decoded, want)
	}
	encoded, err := json.Marshal(lastTry())
	if err != nil {
		t.Fatal(err)
	}
	if string(encoded) != line {
		t.Fatalf("Marshal = %s, want %s", encoded, line)
	}
	if err := lastTry().Validate(); err != nil {
		t.Fatalf("the end of the last try is refused: %v", err)
	}
}

func TestALastTryIsRefusedOnAnEndThatIsNoLastTry(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*LauncherTurnEnd)
	}{
		{"a stopped turn", func(end *LauncherTurnEnd) { end.Reason, end.Error = launcherwire.EndReasonStopped, nil }},
		{"a completed turn", func(end *LauncherTurnEnd) { end.Reason, end.Error = launcherwire.EndReasonCompleted, nil }},
		{"a failed turn that saved a report", func(end *LauncherTurnEnd) { end.Saved = []string{"key-1"} }},
		{"a failed turn with a next try", func(end *LauncherTurnEnd) { end.NextTry = end.At }},
	} {
		frame := lastTry()
		tc.change(&frame.End)
		if err := frame.Validate(); !errors.Is(err, ErrMalformedFrame) || !strings.Contains(err.Error(), "lastTry") {
			t.Errorf("%s with a last try: Validate = %v, want ErrMalformedFrame that names lastTry", tc.name, err)
		}
	}
}
