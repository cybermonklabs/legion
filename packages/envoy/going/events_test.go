package going_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// If this test fails because it is brittle, delete it.
func TestEventsAreTheContractsFramesAndEndOnlyOnEndAndError(t *testing.T) {
	hit := going.Hit{Kind: "issue", ID: "INFRA-1279", Title: "Answer a question", Href: "/issues/INFRA-1279"}
	for _, tc := range []struct {
		event    going.Event
		wantName string
		wantData string
		terminal bool
	}{
		{going.Text("half an "), contracts.GoingEventText, `{"text":"half an "}`, false},
		{
			going.Item(hit),
			contracts.GoingEventItem,
			`{"kind":"issue","id":"INFRA-1279","href":"/issues/INFRA-1279","title":"Answer a question"}`,
			false,
		},
		{
			going.Item(going.Hit{Kind: "comment", ID: "c1", Title: "Answer a question", Href: "/issues/INFRA-1279#comment-c1",
				Owner: model.SearchOwner{Kind: "issue", Key: "INFRA-1279", Title: "Answer a question", Status: "todo"}}),
			contracts.GoingEventItem,
			`{"kind":"comment","id":"c1","href":"/issues/INFRA-1279#comment-c1","title":"Answer a question",` +
				`"owner":{"kind":"issue","key":"INFRA-1279","title":"Answer a question","status":"todo"}}`,
			false,
		},
		{going.Cut(120), contracts.GoingEventCut, `{"words":120}`, false},
		{going.Changed(3), contracts.GoingEventChanged, `{"dropped":3}`, false},
		{going.None(), contracts.GoingEventNone, `{}`, false},
		{going.Replace(), contracts.GoingEventReplace, `{}`, false},
		{going.Wait(time.Date(2026, 12, 4, 11, 5, 1, 0, time.FixedZone("UTC+1", 3600))), contracts.GoingEventWait, `{"until":"2026-12-04T10:05:01Z"}`, false},
		{going.Wait(time.Time{}), contracts.GoingEventWait, `{}`, false},
		{going.End(42, 2), contracts.GoingEventEnd, `{"words":42,"items":2}`, true},
		{
			going.Event{Name: contracts.GoingEventEnd, Data: going.EndData{Words: 42, Items: 2, Given: 12}},
			contracts.GoingEventEnd,
			`{"words":42,"items":2,"given":12}`,
			true,
		},
		{
			going.Fault(contracts.GoingErrorAnswerFailed),
			contracts.GoingEventError,
			`{"code":"ANSWER_FAILED"}`,
			true,
		},
	} {
		t.Run(tc.wantName, func(t *testing.T) {
			if tc.event.Name != tc.wantName {
				t.Errorf("event name = %q, want %q", tc.event.Name, tc.wantName)
			}
			data, err := json.Marshal(tc.event.Data)
			if err != nil {
				t.Fatalf("marshal %s data: %v", tc.wantName, err)
			}
			if string(data) != tc.wantData {
				t.Errorf("event data = %s, want %s", data, tc.wantData)
			}
			if tc.event.Terminal() != tc.terminal {
				t.Errorf("Terminal() = %v, want %v", tc.event.Terminal(), tc.terminal)
			}
		})
	}
}

func TestHitKeyNamesAHitAcrossKinds(t *testing.T) {
	issue := going.Hit{Kind: "issue", ID: "42"}
	comment := going.Hit{Kind: "comment", ID: "42"}
	if got, want := issue.Key(), "issue:42"; got != want {
		t.Errorf("Key() = %q, want %q", got, want)
	}
	if issue.Key() == comment.Key() {
		t.Errorf("two kinds sharing id 42 share the key %q", issue.Key())
	}
}
