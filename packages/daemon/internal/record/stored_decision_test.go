package record

import (
	"encoding/json"
	"testing"
)

// Keep literal stored JSON independent of the current encoder so the test checks the storage format.
func TestAStoredPersonsApprovalAtNoHeadReadsAsItsRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stored string
		want   ReviewDecision
	}{
		{name: "a person's approval at no head", stored: `{"body": "Approved by an agent on its owner's account.", "state": "approved", "person": true}`,
			want: ReviewDecision{Refused: HeadlessApprovalRefused}},
		{name: "a person's approval at no head with a deferred notice", stored: `{"state": "approved", "person": true, "deferredStuck": {"repo": "o/r", "number": 7, "head": "h0"}}`,
			want: ReviewDecision{Refused: HeadlessApprovalRefused, DeferredStuck: &DeferredReviewStuck{Repo: "o/r", Number: 7, Head: "h0"}}},
		{name: "the review App's approval at no head", stored: `{"state": "approved", "body": "ship it"}`,
			want: ReviewDecision{State: "approved", Body: "ship it"}},
		{name: "a person's approval of a head", stored: `{"state": "approved", "head": "h1", "person": true}`,
			want: ReviewDecision{State: "approved", Head: "h1", Person: true}},
		{name: "a person's request for changes at no head", stored: `{"state": "changes_requested", "body": "fix it", "person": true}`,
			want: ReviewDecision{State: "changes_requested", Body: "fix it", Person: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := decodeDecision([]byte(tc.stored))
			if err != nil {
				t.Fatalf("decode %s: %v", tc.stored, err)
			}
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(tc.want)
			if string(gotJSON) != string(wantJSON) {
				t.Fatalf("the record reads %s as %s, want %s", tc.stored, gotJSON, wantJSON)
			}
		})
	}
	if got, err := decodeDecision(nil); err != nil || got != nil {
		t.Fatalf("a null decision reads as %+v, %v, want none", got, err)
	}
}
