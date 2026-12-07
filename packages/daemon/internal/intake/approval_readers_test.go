package intake

//ci:reads packages/contracts/fixtures/approval-readers/events.json TestBaselineReviewEventsAcceptCarryProvenance replays each event Dispatch's event log answered through the event log's and the envelope's decoders

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The baseline daemon's review events (D3 of the approval reader inventory in
// packages/contracts/src/approval-readers.test.ts): the decoder reads an artifact.approved or
// artifact.changes_requested payload's artifact_id, version and reason, with the event's actor
// and place, and nothing else. It replays each event Dispatch's own event log answered
// (packages/contracts/fixtures/approval-readers/events.json, which
// TestTheApprovalReaderFixturesAreThisBuildsAnswers in packages/envoy/internal/dispatch/api
// captures): a person's own approval, an approval Dispatch carried to a later version, a plan
// review's approval, a request for changes, the carried version's artifact.version and a
// document's artifact.created, which is no fact. Each decodes whole, from the event log and from
// an Envoy envelope, and decodes to the same fact with carried_from_version on its payload (the
// approved version on the carried approval, null on every other event) and a member no release
// names yet. The carried approval is told from a person's own act by its reason's prefix
// (CarriedApprovalReasonPrefix), never by the new member: it stays the person's review in name,
// queues no handover (PersonApproval false), and the person's own approval does.
func TestBaselineReviewEventsAcceptCarryProvenance(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "approval-readers", "events.json"))
	if err != nil {
		t.Fatalf("read the captured events: %v", err)
	}
	var events map[string]json.RawMessage
	if err := json.Unmarshal(data, &events); err != nil {
		t.Fatalf("decode the captured events: %v", err)
	}
	const (
		key           = "READER-1"
		carriedReason = "Carried forward from the approval of version 1: this version's text is that version's, unchanged."
	)
	mark := func(seq int64, seconds int) record.EventMark {
		return record.EventMark{Seq: seq, At: time.Date(2000, 1, 1, 0, 0, seconds, 0, time.UTC)}
	}
	alice := dispatch.Actor{Kind: "user", ID: "alice"}
	session := dispatch.Actor{Kind: "session", ID: "session-0123456789abcdef"}
	cases := []struct {
		scenario, eventType string
		want                Fact
		carried, person     bool
	}{
		{"own_approved", "artifact.approved", DispatchArtifact{Key: key, ArtifactID: "00000000-0000-4000-8000-000000000002",
			Kind: DispatchArtifactApproved, Version: 1, Actor: alice, Mark: mark(1, 3)}, false, true},
		{"carried_approved", "artifact.approved", DispatchArtifact{Key: key, ArtifactID: "00000000-0000-4000-8000-000000000004",
			Kind: DispatchArtifactApproved, Version: 3, Reason: carriedReason, Actor: alice, Mark: mark(3, 8)}, true, false},
		{"plan_review_approved", "artifact.approved", DispatchArtifact{Key: key, ArtifactID: "00000000-0000-4000-8000-000000000006",
			Kind: DispatchArtifactApproved, Version: 1, Actor: session, Mark: mark(5, 11)}, false, false},
		{"changes_requested", "artifact.changes_requested", DispatchArtifact{Key: key, ArtifactID: "00000000-0000-4000-8000-000000000009",
			Kind: DispatchArtifactChangesRequested, Version: 1, Reason: "Name the rollback path.", Actor: alice, Mark: mark(7, 16)}, false, false},
		{"carried_version", "artifact.version", DispatchArtifact{Key: key, ArtifactID: "00000000-0000-4000-8000-000000000004",
			Kind: DispatchArtifactVersion, Version: 3, Actor: session, Mark: mark(4, 8)}, false, false},
		{"draft_created", "artifact.created", nil, false, false},
	}
	scenarios := make([]string, len(cases))
	for index, tc := range cases {
		scenarios[index] = tc.scenario
	}
	if got := slices.Sorted(maps.Keys(events)); !slices.Equal(got, slices.Sorted(slices.Values(scenarios))) {
		t.Fatalf("the captured events are %v, want %v", got, scenarios)
	}
	for _, tc := range cases {
		t.Run(tc.scenario, func(t *testing.T) {
			provenance := json.RawMessage("null")
			if tc.carried {
				provenance = json.RawMessage("1")
			}
			variants := map[string][]byte{
				"as captured": events[tc.scenario],
				"with carried_from_version": withPayloadFields(t, events[tc.scenario], map[string]json.RawMessage{
					"carried_from_version":      provenance,
					"a_member_no_release_names": json.RawMessage(`{"nested":[1,"two",null]}`),
				}),
			}
			for name, event := range variants {
				fact, unread, err := DecodeDispatchEvent("READER", key, event)
				if err != nil || len(unread) != 0 {
					t.Fatalf("%s: decode %s from the event log = %v, unread %v; want it decoded whole", name, event, err, unread)
				}
				if !reflect.DeepEqual(fact, tc.want) {
					t.Fatalf("%s: fact from the event log = %#v, want %#v", name, fact, tc.want)
				}
				subject := "notifications.dispatch.issue.READER." + key + "." + tc.eventType
				envelope := envelopeJSON(t, fmt.Sprintf("dispatch-%s", tc.scenario), "dispatch", string(event))
				delivered, err := decodeMessage(subject, "READER", capturedRepositories, envelope, nil)
				if err != nil || delivered.LegacyName || len(delivered.Unread) != 0 || !reflect.DeepEqual(delivered.Fact, tc.want) {
					t.Fatalf("%s: fact from the envelope on %s = %#v (legacy name %t, unread %v), %v; want %#v",
						name, subject, delivered.Fact, delivered.LegacyName, delivered.Unread, err, tc.want)
				}
				if review, ok := fact.(DispatchArtifact); ok && tc.want.(DispatchArtifact).Kind != DispatchArtifactVersion {
					if review.CarriedApproval() != tc.carried || review.PersonApproval() != tc.person {
						t.Fatalf("%s: CarriedApproval = %t and PersonApproval = %t, want %t and %t",
							name, review.CarriedApproval(), review.PersonApproval(), tc.carried, tc.person)
					}
				}
			}
		})
	}
}
