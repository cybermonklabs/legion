package contracts

//ci:reads packages/contracts/fixtures/approval-readers/events.json TestApprovalEventsCrossTheBaselineFrameValidator replays each event Dispatch's event log answered through DispatchPayloadIsEvent

import (
	"encoding/json"
	"maps"
	"os"
	"slices"
	"testing"
)

// approvalEvents is each event of packages/contracts/fixtures/approval-readers/events.json, the
// artifact.* events Dispatch's own event log answered (api's
// TestTheApprovalReaderFixturesAreThisBuildsAnswers), by scenario.
func approvalEvents(t *testing.T) map[string]json.RawMessage {
	t.Helper()
	data, err := os.ReadFile("../../../contracts/fixtures/approval-readers/events.json")
	if err != nil {
		t.Fatalf("read the captured events: %v", err)
	}
	var events map[string]json.RawMessage
	if err := json.Unmarshal(data, &events); err != nil {
		t.Fatalf("decode the captured events: %v", err)
	}
	return events
}

// withPayloadMember is event with member set to value in its payload.
func withPayloadMember(t *testing.T, event json.RawMessage, member string, value json.RawMessage) []byte {
	t.Helper()
	var frame map[string]json.RawMessage
	if err := json.Unmarshal(event, &frame); err != nil {
		t.Fatalf("decode the event %s: %v", event, err)
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(frame["payload"], &payload); err != nil {
		t.Fatalf("decode the payload of %s: %v", event, err)
	}
	payload[member] = value
	var err error
	if frame["payload"], err = json.Marshal(payload); err != nil {
		t.Fatalf("encode the payload: %v", err)
	}
	changed, err := json.Marshal(frame)
	if err != nil {
		t.Fatalf("encode the event: %v", err)
	}
	return changed
}

// The edge listener checks a Dispatch envelope's payload by the frame schema (DispatchPayloadIsEvent,
// G14 of the approval reader inventory in packages/contracts/src/approval-readers.test.ts), not by
// any review's own members: the schema's event payload is an object that takes every member. So
// each event of events.json, the artifact.approved, artifact.changes_requested, artifact.version
// and artifact.created events the capture took from Dispatch's event log, crosses it as it
// stands, and so does each with a member a later Dispatch adds to its payload: carried_from_version
// as a version or null, the approval's current_sha256 and digest_owed, and a member no release
// names yet. An event whose payload is no object is refused, so the validator refuses something
// and the rows above are not true of every input.
func TestApprovalEventsCrossTheBaselineFrameValidator(t *testing.T) {
	t.Parallel()
	events := approvalEvents(t)
	scenarios := []string{"own_approved", "carried_approved", "plan_review_approved", "changes_requested", "carried_version", "draft_created"}
	if got := slices.Sorted(maps.Keys(events)); !slices.Equal(got, slices.Sorted(slices.Values(scenarios))) {
		t.Fatalf("the captured events are %v, want %v", got, scenarios)
	}
	added := []struct {
		member string
		value  json.RawMessage
	}{
		{"carried_from_version", json.RawMessage("1")},
		{"carried_from_version", json.RawMessage("null")},
		{"current_sha256", json.RawMessage(`"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"`)},
		{"digest_owed", json.RawMessage("false")},
		{"a_member_no_release_names", json.RawMessage(`{"nested":[1,"two",null]}`)},
	}
	for _, scenario := range scenarios {
		event := events[scenario]
		if !DispatchPayloadIsEvent(event) {
			t.Errorf("%s: DispatchPayloadIsEvent(%s) = false, want the captured event read as one", scenario, event)
		}
		for _, add := range added {
			if changed := withPayloadMember(t, event, add.member, add.value); !DispatchPayloadIsEvent(changed) {
				t.Errorf("%s with %s %s: DispatchPayloadIsEvent(%s) = false, want it read as an event", scenario, add.member, add.value, changed)
			}
		}
		var frame map[string]json.RawMessage
		if err := json.Unmarshal(event, &frame); err != nil {
			t.Fatalf("decode %s: %v", scenario, err)
		}
		frame["payload"] = json.RawMessage(`"no object"`)
		refused, err := json.Marshal(frame)
		if err != nil {
			t.Fatalf("encode %s: %v", scenario, err)
		}
		if DispatchPayloadIsEvent(refused) {
			t.Errorf("%s with a payload that is no object: DispatchPayloadIsEvent(%s) = true, want false", scenario, refused)
		}
	}
}
