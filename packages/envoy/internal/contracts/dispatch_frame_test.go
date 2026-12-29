package contracts

import (
	"encoding/json"
	"os"
	"testing"
)

func TestDispatchPayloadIsEventAgreesWithTheHostsReading(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("../../../contracts/fixtures/dispatch-frame-verdicts.json")
	if err != nil {
		t.Fatalf("read the verdicts fixture: %v", err)
	}
	var cases []struct {
		Name    string `json:"name"`
		Payload string `json:"payload"`
		Kind    string `json:"kind"`
	}
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatalf("decode the verdicts fixture: %v", err)
	}
	events := 0
	for _, c := range cases {
		if c.Kind == "event" {
			events++
		}
		if got := DispatchPayloadIsEvent([]byte(c.Payload)); got != (c.Kind == "event") {
			t.Errorf("DispatchPayloadIsEvent(%s) = %t; the host reads it as %s (%s)", c.Payload, got, c.Kind, c.Name)
		}
	}
	if len(cases) < 500 || events < 100 || events == len(cases) {
		t.Fatalf("the fixture holds %d payloads, %d of them events: it tests too little to tell the readers apart", len(cases), events)
	}
}

func TestDispatchPayloadIsEventIsOneJSONValue(t *testing.T) {
	t.Parallel()
	event := `{"issue_key":"CORE-1","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1"}}`
	if !DispatchPayloadIsEvent([]byte(event + " \n")) {
		t.Errorf("DispatchPayloadIsEvent of an event and blanks = false, want true")
	}
	for _, tail := range []string{"]", "}", "} garbage", "] " + event, " \n]", "{}", "x"} {
		if DispatchPayloadIsEvent([]byte(event + tail)) {
			t.Errorf("DispatchPayloadIsEvent of an event and the tail %q = true, want false", tail)
		}
	}
}

func TestDispatchPayloadIsEventRefusesAPrototypeKey(t *testing.T) {
	t.Parallel()
	event := `{"issue_key":"CORE-1","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1"}}`
	if !DispatchPayloadIsEvent([]byte(event)) {
		t.Fatalf("control: DispatchPayloadIsEvent(%s) = false, want true", event)
	}
	proto := `{"issue_key":"CORE-1","type":"comment.created","actor":{"kind":"user","id":"alice"},"payload":{"id":"c-1","__proto__":{"body":"PUB"}}}`
	if DispatchPayloadIsEvent([]byte(proto)) {
		t.Fatalf("DispatchPayloadIsEvent(%s) = true, want false", proto)
	}
}
