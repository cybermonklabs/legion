package contracts

import (
	"reflect"
	"testing"
)

// A status answer's body round-trips: StatusListAnswerBody of GitHub's REST statuses decodes, by
// DecodeStatusListAnswer, to each status's id, state (lower-cased), context, times and texts, its
// creator from the list's creator, and a null or ghost creator as an unknown one; complete is kept.
// A body with no statuses member, or a status with no context, is an error. Mutant: the ghost login
// kept as a creator (the third status names ghost; fails).
func TestAStatusListAnswerCarriesEachStatusWithItsCreator(t *testing.T) {
	t.Parallel()
	body := StatusListAnswerBody([]map[string]any{
		{"id": 41.0, "state": "FAILURE", "context": "ci/x", "created_at": "2026-12-20T02:00:00Z", "target_url": "https://example.invalid/b",
			"description": "B failed", "creator": map[string]any{"login": "account-b", "id": 7.0}},
		{"id": 40.0, "state": "success", "context": "ci/x", "created_at": "2026-12-20T01:00:00Z", "creator": map[string]any{"login": "bot-a[bot]", "id": 5.0}},
		{"id": 39.0, "state": "pending", "context": "ci/x", "created_at": "2026-12-20T00:30:00Z", "creator": map[string]any{"login": "ghost", "id": 10137.0}},
		{"id": 38.0, "state": "error", "context": "ci/x", "created_at": "2026-12-20T00:00:00Z", "creator": nil},
	}, true)
	answer, err := DecodeStatusListAnswer(body)
	if err != nil {
		t.Fatal(err)
	}
	want := StatusListAnswer{Complete: true, Statuses: []StatusObservation{
		{ID: "41", Context: "ci/x", State: "failure", CreatedAt: "2026-12-20T02:00:00Z", URL: "https://example.invalid/b", Description: "B failed",
			CreatorLogin: "account-b", CreatorID: "7"},
		{ID: "40", Context: "ci/x", State: "success", CreatedAt: "2026-12-20T01:00:00Z", CreatorLogin: "bot-a[bot]", CreatorID: "5"},
		{ID: "39", Context: "ci/x", State: "pending", CreatedAt: "2026-12-20T00:30:00Z"},
		{ID: "38", Context: "ci/x", State: "error", CreatedAt: "2026-12-20T00:00:00Z"},
	}}
	if !reflect.DeepEqual(answer, want) {
		t.Errorf("decoded %+v\nwant %+v", answer, want)
	}
	if empty, err := DecodeStatusListAnswer(StatusListAnswerBody(nil, false)); err != nil || len(empty.Statuses) != 0 || empty.Complete {
		t.Errorf("an empty list decodes to %+v, %v; want no statuses, not complete", empty, err)
	}
	for _, bad := range []string{`{"complete":true}`, `{"statuses":[{"state":"success","created_at":"2026-12-20T00:00:00Z"}]}`} {
		if _, err := DecodeStatusListAnswer([]byte(bad)); err == nil {
			t.Errorf("DecodeStatusListAnswer(%s) = nil error, want one", bad)
		}
	}
}
