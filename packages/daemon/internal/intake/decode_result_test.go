package intake

import (
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestATestReportEventHasTheIssuesChecksReadAgain(t *testing.T) {
	t.Parallel()
	actor := map[string]any{"kind": "system", "id": "dispatch-test-reports"}
	payload := map[string]any{
		"report_id": 4, "repository": "acme/widgets", "commit": strings.Repeat("a", 40),
		"run_id": 720, "run_attempt": 2, "run_kind": "main",
	}
	want := DispatchResultChanged{Key: "LEGION-7", Seq: 12}
	for name, decode := range map[string]func(*testing.T, string, map[string]any, map[string]any) decodedMessage{
		"live": decodeEvent, "event log": decodeLoggedEvent,
	} {
		t.Run(name, func(t *testing.T) {
			got := decode(t, "test_report.recorded", actor, payload)
			if !reflect.DeepEqual(got.Fact, want) || len(got.Unread) != 0 {
				t.Fatalf("decoded %#v, unread %q; want %#v", got.Fact, got.Unread, want)
			}
		})
	}
}

func TestAResultEventIsAFactOfItsIssue(t *testing.T) {
	t.Parallel()
	tester := map[string]any{"kind": "session", "id": "session-tester"}
	person := map[string]any{"kind": "user", "id": "alice"}
	commit := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, eventType string
		actor, payload  map[string]any
		want            DispatchResultChanged
	}{{
		name: "a recorded fail", eventType: "result.recorded", actor: tester,
		payload: map[string]any{"result_id": "result-1", "issue": "LEGION-8", "check_issue": "LEGION-7",
			"check_artifact_id": "verification-7", "check_block_id": "c-close", "check_version": 3, "when": "after_merge",
			"verdict": "fail", "role": "tester", "commit_sha": commit},
		want: DispatchResultChanged{CheckIssue: "LEGION-7", RecordingIssue: "LEGION-8", Key: "LEGION-7", Seq: 12, ResultID: "result-1", Check: "c-close", Verdict: "fail", Commit: commit},
	}, {
		name: "a recorded pass", eventType: "result.recorded", actor: tester,
		payload: map[string]any{"result_id": "result-2", "issue": "LEGION-7", "check_issue": "LEGION-7",
			"check_artifact_id": "verification-7", "check_block_id": "c-close", "check_version": 3, "when": "after_merge",
			"verdict": "pass", "role": "tester", "commit_sha": commit},
		want: DispatchResultChanged{CheckIssue: "LEGION-7", RecordingIssue: "LEGION-7", Key: "LEGION-7", Seq: 12, ResultID: "result-2", Check: "c-close", Verdict: "pass", Commit: commit},
	}, {
		name: "a retraction", eventType: "result.retracted", actor: person,
		payload: map[string]any{"result_id": "result-2", "issue": "LEGION-7", "check_issue": "LEGION-7",
			"check_block_id": "c-close", "commit_sha": commit, "reason": "the run read the wrong commit"},
		want: DispatchResultChanged{CheckIssue: "LEGION-7", RecordingIssue: "LEGION-7", Key: "LEGION-7", Seq: 12, ResultID: "result-2", Check: "c-close", Commit: commit},
	}, {
		name: "a supersession of one measurement", eventType: "result.superseded", actor: tester,
		payload: map[string]any{"result_id": "result-2", "supersedes": "result-1", "check_block_id": "c-close", "commit_sha": commit},
		want:    DispatchResultChanged{Key: "LEGION-7", Seq: 12, ResultID: "result-2", Check: "c-close", Commit: commit},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			live := decodeEvent(t, tc.eventType, tc.actor, tc.payload)
			if !reflect.DeepEqual(live.Fact, tc.want) || len(live.Unread) != 0 {
				t.Fatalf("%s decoded to %#v, unread %q; want %#v", tc.eventType, live.Fact, live.Unread, tc.want)
			}
			logged := decodeLoggedEvent(t, tc.eventType, tc.actor, tc.payload)
			if !reflect.DeepEqual(logged.Fact, tc.want) || len(logged.Unread) != 0 {
				t.Fatalf("%s read from the event log decoded to %#v, unread %q; want %#v", tc.eventType, logged.Fact, logged.Unread, tc.want)
			}
		})
	}
	for _, tc := range []struct {
		eventType string
		payload   map[string]any
		want      DispatchResultChanged
		unread    []string
	}{
		{"result.recorded", map[string]any{"check_block_id": "c-close", "verdict": "fail"},
			DispatchResultChanged{Key: "LEGION-7", Seq: 12, Check: "c-close", Verdict: "fail"}, []string{"result.recorded has no result_id"}},
		{"result.recorded", map[string]any{"result_id": "result-3"},
			DispatchResultChanged{Key: "LEGION-7", Seq: 12, ResultID: "result-3"},
			[]string{"result.recorded has no check_block_id", "result.recorded has no verdict"}},
		{"result.retracted", map[string]any{"result_id": "result-3"},
			DispatchResultChanged{Key: "LEGION-7", Seq: 12, ResultID: "result-3"}, []string{"result.retracted has no check_block_id"}},
	} {
		decoded := decodeEvent(t, tc.eventType, tester, tc.payload)
		if !reflect.DeepEqual(decoded.Fact, tc.want) || !slices.Equal(decoded.Unread, tc.unread) {
			t.Errorf("%s of %v decoded to %#v, unread %q; want %#v, unread %q", tc.eventType, tc.payload, decoded.Fact, decoded.Unread, tc.want, tc.unread)
		}
	}
}
