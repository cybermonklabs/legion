package shimwire

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestLauncherStartClaimIsAdditiveAndRoundTrips(t *testing.T) {
	t.Parallel()
	raw, err := json.Marshal(agentOrder().Agent)
	if err != nil {
		t.Fatal(err)
	}
	order := string(raw)
	for _, line := range []string{
		`{"type":"launcher_start","id":"start-1","generation":1,"argv":["true"],"env":["A=B"],"agent":` + order + `}`,
		`{"type":"launcher_start","id":"start-1","generation":1,"claim":"legion-acme-acme-1-tester","argv":["true"],"env":["A=B"],"agent":` + order + `}`,
	} {
		frame, err := Decode([]byte(line))
		if err != nil {
			t.Fatal(err)
		}
		start, ok := frame.(LauncherStart)
		if !ok || start.Validate() != nil {
			t.Fatalf("%s decoded as %#v, want a valid launcher_start", line, frame)
		}
		if encoded, err := json.Marshal(start); err != nil || string(encoded) != line {
			t.Errorf("%s was sent again as %s, %v", line, encoded, err)
		}
	}
}

func TestALauncherStartClaimIsOnePathElement(t *testing.T) {
	t.Parallel()
	for _, claim := range []string{"a/b", "a\x00b"} {
		start := LauncherStart{ID: "start-1", Generation: 1, Claim: claim, Argv: []string{"true"}}
		if err := start.Validate(); !errors.Is(err, ErrMalformedFrame) {
			t.Errorf("a start naming the claim %q = %v, want ErrMalformedFrame", claim, err)
		}
	}
}
