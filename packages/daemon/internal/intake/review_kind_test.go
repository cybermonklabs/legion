package intake

import (
	"encoding/json"
	"fmt"
	"os"
	"reflect"
	"testing"
)

// reviewRecord is what the rule of who approved reads of a decoded review fact: Dispatch's record
// of the review's kind and carry, and whether the review is a person's approval and is a carry.
type reviewRecord struct {
	Kind             *string
	CarriesVersion   *int
	CarryKnown       bool
	ApprovedByPerson bool
	Carry            bool
}

func (r reviewRecord) String() string {
	kind, carries := "absent", "null"
	if r.Kind != nil {
		kind = fmt.Sprintf("%q", *r.Kind)
	}
	if r.CarriesVersion != nil {
		carries = fmt.Sprint(*r.CarriesVersion)
	}
	return fmt.Sprintf("{kind %s, carries_version %s (key sent %t), approved by a person %t, a carry %t}", kind, carries, r.CarryKnown, r.ApprovedByPerson, r.Carry)
}

// recordOfReview is the record of fact, which must be a review: an approval or a changes request.
func recordOfReview(t *testing.T, fact Fact) reviewRecord {
	t.Helper()
	review, ok := fact.(DispatchArtifact)
	if !ok || (review.Kind != DispatchArtifactApproved && review.Kind != DispatchArtifactChangesRequested) {
		t.Fatalf("decoded %#v, want a review fact", fact)
	}
	return reviewRecord{Kind: review.ReviewKind, CarriesVersion: review.CarriesVersion, CarryKnown: review.CarryKnown,
		ApprovedByPerson: review.ApprovedByPerson(), Carry: review.Carry()}
}

// withPayloadKey is event, a Dispatch event as its feed answers it, with key of its payload set to
// value; the payload must hold key, so that one key's value is the whole change.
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

// A review event's fact carries Dispatch's record of the review from the event's payload, read
// alike from the event as Dispatch's feed stores it (DecodeDispatchEvent) and from the envelope
// that delivered it, on every captured shape (testdata/dispatch-readback/README): `kind` as it
// stands, nil only where the payload holds no `kind` key, which reads as `person`, the default of
// Dispatch's column (the shape of a Dispatch before review kinds, captured from a real one, and the
// envelope of testdata/dispatch captured before `kind`); `carries_version` null as no carry with
// the key sent, absent as no carry with no key (a review stored before Dispatch recorded carries),
// and a version as the carry of the person's approval of it. A person's approval, through a
// session of theirs too, and its carry are a person's approval; a plan review and a changes request
// are not.
//
// The synthetic rows are the person's captured approval with one key of its payload changed, which
// no Dispatch writes: a `kind` that is present and empty, null or no string decodes to the empty
// kind, no person's approval, and the decode does not fail; a `carries_version` that is neither
// null nor a version of 1 or more fails the decode, so no such approval reads as no carry.
func TestTheReviewEventsKindAndCarryDecodeFromDispatchsPayload(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		variant string
		want    reviewRecord
	}{
		{variant: "artifact-approved-person", want: reviewRecord{Kind: new("person"), CarryKnown: true, ApprovedByPerson: true}},
		{variant: "artifact-approved-session", want: reviewRecord{Kind: new("person"), CarryKnown: true, ApprovedByPerson: true}},
		{variant: "artifact-approved-plan-review", want: reviewRecord{Kind: new("plan_review"), CarryKnown: true}},
		{variant: "artifact-approved-carry", want: reviewRecord{Kind: new("person"), CarriesVersion: new(1), CarryKnown: true, ApprovedByPerson: true, Carry: true}},
		{variant: "artifact-approved-precarry", want: reviewRecord{Kind: new("person"), ApprovedByPerson: true}},
		{variant: "artifact-approved-prekind", want: reviewRecord{ApprovedByPerson: true}},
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
		decoded, err := decodeMessage("notifications.dispatch.issue.CAPTURE-4.artifact.approved", "CAPTURE", capturedRepositories, nil, data, nil)
		if err != nil {
			t.Fatalf("decode the captured envelope: %v", err)
		}
		if got, want := recordOfReview(t, decoded.Fact), (reviewRecord{ApprovedByPerson: true}); !reflect.DeepEqual(got, want) {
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
