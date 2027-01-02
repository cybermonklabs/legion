package model

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTheSecondIssueOfEveryRecordedPayloadIsItsStoredMember(t *testing.T) {
	t.Parallel()
	paths, err := filepath.Glob("testdata/event_payloads/*.json")
	if err != nil {
		t.Fatal(err)
	}
	told := map[string]bool{}
	for _, path := range paths {
		if strings.HasSuffix(path, "event_payloads_sources.json") {
			continue
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var recorded struct {
			Type    string          `json:"type"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &recorded); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		var members map[string]any
		if err := json.Unmarshal(recorded.Payload, &members); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		member, want := members["child_key"]
		if !want {
			member, want = members["issue"]
		}
		wantKey, _ := member.(string)
		payload, err := DecodeEventPayload(recorded.Type, recorded.Payload)
		if err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		if key, got := SecondIssue(Event{Type: recorded.Type, Payload: payload}); key != wantKey || got != want {
			t.Errorf("%s (%s): the second issue is %q (%t), and the stored member is %q (%t)", path, recorded.Type, key, got, wantKey, want)
		}
		if want {
			told[recorded.Type] = true
		}
	}
	if len(told) < 7 {
		t.Errorf("only %v are recorded with a second issue", told)
	}
	for _, row := range []struct{ kind, raw, want string }{
		{"child.status", `{"child_key":"SIDE-7","issue":"T-1","to":7}`, "SIDE-7"},
		{"child.status", `{"issue":"SIDE-7","to":7}`, ""},
		{"child.status", `{"CHILD_KEY":"SIDE-7","issue":"T-1","to":7}`, ""},
		{"child.status", `{"child_key":7}`, ""},
		{"child.status", `{"to":7}`, ""},
		{"result.recorded", `{"issue":"SIDE-7","to":7}`, "SIDE-7"},
	} {
		if key, got := SecondIssue(Event{Type: row.kind, Payload: UndecodedEventPayload(row.raw)}); key != row.want || !got {
			t.Errorf("a %s of %s, which does not decode, tells of %q (%t), want %q and that it may tell of one", row.kind, row.raw, key, got, row.want)
		}
	}
}
