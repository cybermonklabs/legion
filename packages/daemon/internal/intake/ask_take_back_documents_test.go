package intake

import (
	"slices"
	"testing"
)

func TestATakenBackApprovalNamesEachDocumentItsRequestNames(t *testing.T) {
	t.Parallel()
	person := map[string]any{"kind": "user", "id": "alice"}
	withdrawn := map[string]any{"user": "alice", "at": "2027-01-01T16:00:00.123456Z", "selected": []string{"Approve"}}
	both := map[string]any{"artifact_id": "artifact-spec", "version": 3, "requested_version": 3, "documents": []map[string]any{
		{"artifact_id": "artifact-spec", "version": 3, "requested_version": 3},
		{"artifact_id": "artifact-verification", "version": 2, "requested_version": 2},
	}}
	lead := map[string]any{"artifact_id": "artifact-spec", "version": 3, "requested_version": 3}
	for _, tc := range []struct {
		name    string
		payload map[string]any
		want    []string
	}{
		{"a request naming two documents", map[string]any{"id": "ask-a", "kind": "approval", "approval": both, "withdrawn_answer": withdrawn},
			[]string{"artifact-spec", "artifact-verification"}},
		{"a request with no document list", map[string]any{"id": "ask-a", "kind": "approval", "approval": lead, "withdrawn_answer": withdrawn},
			[]string{"artifact-spec"}},
		{"an opening with no answer taken back", map[string]any{"id": "ask-a", "kind": "approval", "approval": both}, nil},
		{"a question's answer taken back", map[string]any{"id": "ask-q", "kind": "question", "approval": both, "withdrawn_answer": withdrawn}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			decoded := decodeEvent(t, "ask.opened", person, tc.payload)
			opened, ok := decoded.Fact.(DispatchAskOpened)
			if !ok {
				t.Fatalf("decoded %#v, want an opening", decoded.Fact)
			}
			if !slices.Equal(opened.WithdrawnDocuments, tc.want) {
				t.Fatalf("the documents of the answer taken back = %q, want %q", opened.WithdrawnDocuments, tc.want)
			}
		})
	}
}
