package intake

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
)

type reviewRecord struct {
	Kind           *string
	CarriesVersion *int
	CarryKnown     bool
	OpensGate      bool
	Carry          bool
}

func (r reviewRecord) String() string {
	kind, carries := "absent", "null"
	if r.Kind != nil {
		kind = fmt.Sprintf("%q", *r.Kind)
	}
	if r.CarriesVersion != nil {
		carries = fmt.Sprint(*r.CarriesVersion)
	}
	return fmt.Sprintf("{kind %s, carries_version %s (key sent %t), opens a gate %t, a carry %t}", kind, carries, r.CarryKnown, r.OpensGate, r.Carry)
}

func recordOfReview(t *testing.T, fact Fact) reviewRecord {
	t.Helper()
	review, ok := fact.(DispatchArtifact)
	if !ok || (review.Kind != DispatchArtifactApproved && review.Kind != DispatchArtifactChangesRequested) {
		t.Fatalf("decoded %#v, want a review fact", fact)
	}
	return reviewRecord{Kind: review.ReviewKind, CarriesVersion: review.CarriesVersion, CarryKnown: review.CarryKnown,
		OpensGate: review.OpensGate(), Carry: review.Carry()}
}

func withPayloadKey(t *testing.T, event []byte, key string, value json.RawMessage) []byte {
	t.Helper()
	return editedJSON(t, event, func(fields map[string]any) {
		payload := object(t, fields, "payload")
		if _, ok := payload[key]; !ok {
			t.Fatalf("the event's payload %v holds no %s to change", payload, key)
		}
		payload[key] = value
	})
}

func TestTheReviewEventsKindAndCarryDecodeFromDispatchsPayload(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		variant string
		want    reviewRecord
	}{
		{variant: "artifact-approved-person", want: reviewRecord{Kind: new("person"), CarryKnown: true, OpensGate: true}},
		{variant: "artifact-approved-session", want: reviewRecord{Kind: new("person"), CarryKnown: true, OpensGate: true}},
		{variant: "artifact-approved-plan-review", want: reviewRecord{Kind: new("plan_review"), CarryKnown: true}},
		{variant: "artifact-approved-carry", want: reviewRecord{Kind: new("person"), CarriesVersion: new(1), CarryKnown: true, OpensGate: true, Carry: true}},
		{variant: "artifact-approved-precarry", want: reviewRecord{Kind: new("person"), OpensGate: true}},
		{variant: "artifact-approved-prekind", want: reviewRecord{OpensGate: true}},
		{variant: "artifact-changes-requested", want: reviewRecord{Kind: new("person"), CarryKnown: true}},
	} {
		t.Run(tc.variant, func(t *testing.T) {
			pair := readBackPair(t, tc.variant)
			if got := recordOfReview(t, decodedEvent(t, pair.key, pair.event)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("the stored event of %s decodes to %v, want %v", tc.variant, got, tc.want)
			}
			if got := recordOfReview(t, decodedEnvelope(t, pair.subject, pair.envelope)); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("the envelope of %s decodes to %v, want %v", tc.variant, got, tc.want)
			}
		})
	}
	t.Run("the envelope captured before kind", func(t *testing.T) {
		data, err := os.ReadFile("testdata/dispatch/artifact-approved.json")
		if err != nil {
			t.Fatalf("read the captured envelope: %v", err)
		}
		decoded, err := decodeMessage("notifications.dispatch.issue.CAPTURE-4.artifact.approved", "CAPTURE", data, nil)
		if err != nil {
			t.Fatalf("decode the captured envelope: %v", err)
		}
		if got, want := recordOfReview(t, decoded.Fact), (reviewRecord{OpensGate: true}); !reflect.DeepEqual(got, want) {
			t.Errorf("the envelope captured before kind decodes to %v, want %v", got, want)
		}
	})

	person := readBackPair(t, "artifact-approved-person")
	for _, tc := range []struct {
		name string
		kind json.RawMessage
	}{
		{name: "a kind present and empty", kind: json.RawMessage(`""`)},
		{name: "a kind of null", kind: json.RawMessage(`null`)},
		{name: "a kind that is no string", kind: json.RawMessage(`1`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := withPayloadKey(t, person.event, "kind", tc.kind)
			fact, _, err := DecodeDispatchEvent("ACME", person.key, stored)
			if err != nil {
				t.Fatalf("decode the stored approval with the kind %s: %v, want it decoded", tc.kind, err)
			}
			if got, want := recordOfReview(t, fact), (reviewRecord{Kind: new(""), CarryKnown: true}); !reflect.DeepEqual(got, want) {
				t.Errorf("the stored approval with the kind %s decodes to %v, want %v: no person's", tc.kind, got, want)
			}
		})
	}
	for _, tc := range []struct {
		name    string
		carries json.RawMessage
	}{
		{name: "a carries_version that is no number", carries: json.RawMessage(`"x"`)},
		{name: "a carries_version of 0", carries: json.RawMessage(`0`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			stored := withPayloadKey(t, person.event, "carries_version", tc.carries)
			if fact, _, err := DecodeDispatchEvent("ACME", person.key, stored); err == nil || fact != nil {
				t.Errorf("the stored approval with the carries_version %s decodes to %#v, %v; want the decode refused", tc.carries, fact, err)
			}
		})
	}
}

// A review names the approval request it answered in its payload's ask_id, and the fact keeps it, so the daemon can
// record which answer gave an approval. A review given with no request open names none.
func TestAReviewNamesTheApprovalRequestItAnswered(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/dispatch/artifact-approved.json")
	if err != nil {
		t.Fatalf("read the captured envelope: %v", err)
	}
	decoded, err := decodeMessage("notifications.dispatch.issue.CAPTURE-4.artifact.approved", "CAPTURE", data, nil)
	if err != nil {
		t.Fatalf("decode the captured envelope: %v", err)
	}
	if fact, ok := decoded.Fact.(DispatchArtifact); !ok || fact.Ask != "37a5d440-6fe4-4900-b4a8-8829b4727035" {
		t.Errorf("the captured approval decodes to %#v, want it to name the approval request 37a5d440-6fe4-4900-b4a8-8829b4727035", decoded.Fact)
	}
	person := readBackPair(t, "artifact-approved-person")
	fact, _, err := DecodeDispatchEvent("ACME", person.key, person.event)
	if artifact, ok := fact.(DispatchArtifact); err != nil || !ok || artifact.Ask != "" {
		t.Errorf("the stored approval with a null ask_id decodes to %#v, %v; want it to name no approval request", fact, err)
	}
}
