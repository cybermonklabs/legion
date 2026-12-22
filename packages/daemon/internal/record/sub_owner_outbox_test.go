package record

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"
)

// Without the validators and decoder registrations, a valid row cannot round-trip.
// A bad inclusion head and a child on a view-creation request must still be refused.
func TestOutboxDecodesSubWorkflowReservations(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-515"
	bind := SubWorkflowBindRequest{Issue: issue, Generation: 3, Task: "g", BlockID: "block-g"}
	inclusion := SubWorkflowInclusionRequest{Issue: issue, Generation: 3, Repo: "acme/widgets", Number: 41,
		Head: "1111111111111111111111111111111111111111", MergeCommit: "2222222222222222222222222222222222222222", Children: []string{"LEGION-516"}}
	for _, want := range []OutboxPayload{bind, inclusion, Notice{Kind: PartsDoneNotice, Summary: "Join the passed parts."}} {
		row, err := NewOutboxRow(issue, want, time.Time{})
		if err != nil {
			t.Errorf("encode %T: %v", want, err)
			continue
		}
		got, err := DecodeOutboxPayload(row)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("decode %s = %+v, %v; want %+v", row.Kind, got, err, want)
		}
	}
	if got := bind.RequestKey(); got != "sub-workflow-bind:LEGION-515:block-g" {
		t.Errorf("bind key = %q, want a key for the issue and block", got)
	}
	replayed := bind
	replayed.Generation++
	if replayed.RequestKey() != bind.RequestKey() {
		t.Error("a carry changes the bind request key")
	}
	inclusion.Head = "not-a-commit"
	if _, err := NewOutboxRow(issue, inclusion, time.Time{}); err == nil {
		t.Error("accepted an inclusion with no valid source commit")
	}
	row := OutboxRow{Issue: issue, Kind: OutboxKindSubWorkflowBind,
		Payload: json.RawMessage(`{"issue":"LEGION-515","generation":3,"task":"g","block_id":"block-g","child":"LEGION-516"}`)}
	if _, err := DecodeOutboxPayload(row); err == nil {
		t.Error("accepted an existing child on a view-creation request")
	}
}
