package contracts

import (
	"reflect"
	"testing"
)

// A status list decodes to each status's id, lower-cased state, context, times and texts, and to no
// creator, whatever the list names as one. A body with no statuses member or context is an error.
func TestAStatusListAnswerCarriesEachStatusWithNoCreator(t *testing.T) {
	t.Parallel()
	body := []byte(`{"statuses":[
		{"id":41,"state":"FAILURE","context":"ci/x","created_at":"2026-12-20T02:00:00Z","target_url":"https://example.invalid/b",
		 "description":"B failed","creator":{"login":"account-b","id":7}},
		{"id":40,"state":"success","context":"ci/x","created_at":"2026-12-20T01:00:00Z","creator":{"login":"bot-a[bot]","id":5}},
		{"id":39,"state":"pending","context":"ci/x","created_at":"2026-12-20T00:30:00Z","creator":{"login":"ghost","id":10137}},
		{"id":38,"state":"error","context":"ci/x","created_at":"2026-12-20T00:00:00Z","creator":null}
	]}`)
	answer, err := DecodeStatusListAnswer(body)
	if err != nil {
		t.Fatal(err)
	}
	want := StatusListAnswer{Statuses: []StatusObservation{
		{ID: "41", Context: "ci/x", State: "failure", CreatedAt: "2026-12-20T02:00:00Z", URL: "https://example.invalid/b", Description: "B failed"},
		{ID: "40", Context: "ci/x", State: "success", CreatedAt: "2026-12-20T01:00:00Z"},
		{ID: "39", Context: "ci/x", State: "pending", CreatedAt: "2026-12-20T00:30:00Z"},
		{ID: "38", Context: "ci/x", State: "error", CreatedAt: "2026-12-20T00:00:00Z"},
	}}
	if !reflect.DeepEqual(answer, want) {
		t.Errorf("decoded %+v\nwant %+v", answer, want)
	}
	if empty, err := DecodeStatusListAnswer(StatusListAnswerBody(nil)); err != nil || len(empty.Statuses) != 0 {
		t.Errorf("an empty list decodes to %+v, %v; want no statuses", empty, err)
	}
	for _, bad := range []string{`{}`, `{"statuses":[{"state":"success","created_at":"2026-12-20T00:00:00Z"}]}`} {
		if _, err := DecodeStatusListAnswer([]byte(bad)); err == nil {
			t.Errorf("DecodeStatusListAnswer(%s) = nil error, want one", bad)
		}
	}
}
