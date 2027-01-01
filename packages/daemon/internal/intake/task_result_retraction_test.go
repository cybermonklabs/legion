package intake

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

func TestTaskReopenRecoveryWithdrawsOnlyTheRetractedFailedResult(t *testing.T) {
	const issue = "ACME-1"
	closedAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	page := dispatch.EventPage{Last: 20, Events: []json.RawMessage{
		json.RawMessage(`{"id":115,"seq":15,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`),
		json.RawMessage(`{"id":116,"seq":16,"type":"result.recorded","issue_key":"ACME-1","created_at":"2026-12-10T12:01:00Z","payload":{"verdict":"fail","result_id":"bad-reading","check_block_id":"doc","commit_sha":"8d393bec13e211a3d9c8d00b5ea2fa543897ebea"}}`),
		json.RawMessage(`{"id":117,"seq":17,"type":"result.recorded","issue_key":"ACME-1","created_at":"2026-12-10T12:02:00Z","payload":{"verdict":"fail","result_id":"real-failure","check_block_id":"doc","commit_sha":"8d393bec13e211a3d9c8d00b5ea2fa543897ebea"}}`),
		json.RawMessage(`{"id":118,"seq":18,"type":"result.retracted","issue_key":"ACME-1","created_at":"2026-12-10T12:03:00Z","payload":{"result_id":"bad-reading","check_block_id":"doc","commit_sha":"8d393bec13e211a3d9c8d00b5ea2fa543897ebea"}}`),
		json.RawMessage(`{"id":119,"seq":19,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"person"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status","closed_at"]}}`),
		json.RawMessage(`{"id":120,"seq":20,"type":"issue.updated","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"todo","changed":["title"]}}`),
	}}
	read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
		if key != issue || after != 14 {
			t.Fatalf("read %s after %d, want %s after 14", key, after, issue)
		}
		return page, nil
	}
	recovered, err := ReadTaskReopenRecovery(t.Context(), read, issue, 15, 20, closedAt)
	if err != nil {
		t.Fatal(err)
	}
	if len(recovered.Failures) != 1 || recovered.Failures[0].Event != 117 || len(recovered.Retractions) != 1 || recovered.Retractions[0].Event != 118 {
		t.Fatalf("recovered %+v, want the standing failure at 117 and a withdrawal of the exact result at 118", recovered)
	}
}

func TestTaskResultRetractionUsesExactIdentityAndRefusesMissingHistory(t *testing.T) {
	const issue = "ACME-1"
	const commit = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
	other := json.RawMessage(`{"id":117,"seq":17,"type":"result.retracted","issue_key":"ACME-1","created_at":"2026-12-10T12:01:00Z","payload":{"result_id":"other-result","check_block_id":"doc","commit_sha":"` + commit + `"}}`)
	target := json.RawMessage(`{"id":118,"seq":18,"type":"result.retracted","issue_key":"ACME-1","created_at":"2026-12-10T12:02:00Z","payload":{"result_id":"our-result","check_block_id":"doc","commit_sha":"` + commit + `"}}`)
	const without = `{"id":118,"seq":18,"type":"result.retracted","issue_key":"ACME-1","created_at":"2026-12-10T12:02:00Z","payload":{"check_issue":"ACME-1","result_id":"our-result","check_block_id":"doc"`
	unseen, elsewhere := json.RawMessage(without+`}}`), json.RawMessage(without+`,"commit_sha":"0db27b98c1f2a3d4e5f60718293a4b5c6d7e8f90"}}`)
	failed := DispatchResultChanged{Key: issue, Seq: 16, ResultID: "our-result", Check: "doc", Commit: commit, Verdict: "fail"}
	for _, tc := range []struct {
		name    string
		page    []json.RawMessage
		through int64
		wantID  int64
		missing bool
	}{
		{name: "different result on the same check", page: []json.RawMessage{other}, through: 17},
		{name: "exact result in later canonical history", page: []json.RawMessage{other, target}, through: 18, wantID: 118},
		{name: "as a reader gets it who does not see the issue that recorded it", page: []json.RawMessage{other, unseen}, through: 18, wantID: 118},
		{name: "our result at another commit", page: []json.RawMessage{other, elsewhere}, through: 18},
		{name: "history ends before the snapshot", page: []json.RawMessage{other}, through: 18, missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
				if key != issue || after != 16 {
					t.Fatalf("read %s after %d, want %s after 16", key, after, issue)
				}
				return dispatch.EventPage{Events: tc.page}, nil
			}
			observed, err := ReadTaskResultRetraction(t.Context(), read, failed, tc.through)
			if (err != nil) != tc.missing || observed.Event != tc.wantID {
				t.Fatalf("retraction returned %+v, %v, want event %d and unavailable history=%t", observed, err, tc.wantID, tc.missing)
			}
		})
	}
}

// TestTaskHistoryReadsPastWhatAPrivateProjectHides reads the history of an issue as Dispatch gives it to a reader who does not see one
// of its children and one of the issues that recorded a result on its checks. A row without words stands for the child's event, and the
// result's events keep the ids of the result and the check alone. The daemon reads such a history to its end, counts no failure from a
// result whose verdict it does not get, and takes the withdrawal by the result's id. Controls: a history that leaves the child's event
// out, or a withdrawal without the result's id, stops the read.
func TestTaskHistoryReadsPastWhatAPrivateProjectHides(t *testing.T) {
	const issue = "ACME-1"
	const commit = "8d393bec13e211a3d9c8d00b5ea2fa543897ebea"
	const hidden = `"payload":{"check_issue":"ACME-1","check_block_id":"doc"`
	closedAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	const withheld, retracted = 1, 3
	whole := []string{
		`{"id":115,"seq":15,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`,
		`{"id":116,"seq":16,"type":"event.withheld","issue_key":"ACME-1","project":"ACME","created_at":"2026-12-10T12:00:30Z","actor":{"kind":"system","id":"dispatch"},"notify":false,"payload":{}}`,
		`{"id":117,"seq":17,"type":"result.recorded","issue_key":"ACME-1","created_at":"2026-12-10T12:01:00Z",` + hidden + `,"result_id":"our-result"}}`,
		`{"id":118,"seq":18,"type":"result.retracted","issue_key":"ACME-1","created_at":"2026-12-10T12:02:00Z",` + hidden + `,"result_id":"our-result"}}`,
		`{"id":119,"seq":19,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"person"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status","closed_at"]}}`,
	}
	for _, tc := range []struct {
		name  string
		rows  func([]string) []string
		reads bool
	}{
		{name: "as Dispatch gives it", rows: func(rows []string) []string { return rows }, reads: true},
		{name: "without the row for the child's event", rows: func(rows []string) []string { return slices.Delete(rows, withheld, withheld+1) }},
		{name: "a withdrawal that names no result", rows: func(rows []string) []string {
			rows[retracted] = strings.Replace(rows[retracted], `,"result_id":"our-result"`, "", 1)
			return rows
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var events []json.RawMessage
			for _, row := range tc.rows(slices.Clone(whole)) {
				events = append(events, json.RawMessage(row))
			}
			read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
				if key != issue || after != 14 && after != 15 {
					t.Fatalf("read %s after %d, want %s after 14 or 15", key, after, issue)
				}
				return dispatch.EventPage{Last: 19, Events: events[after-14:]}, nil
			}
			recovered, err := ReadTaskReopenRecovery(t.Context(), read, issue, 15, 19, closedAt)
			if (err == nil) != tc.reads {
				t.Fatalf("the reopen's history returned %+v, %v, want it read: %t", recovered, err, tc.reads)
			}
			if tc.reads && (len(recovered.Failures) != 0 || len(recovered.Retractions) != 1 || recovered.Retractions[0].Event != 118 || recovered.Reopen.Event != 119) {
				t.Fatalf("recovered %+v, want no failure, the withdrawal at 118 and the reopen at 119", recovered)
			}
			observed, err := ReadTaskResultRetraction(t.Context(), read, DispatchResultChanged{Key: issue, Seq: 15, ResultID: "other-result", Check: "doc", Commit: commit, Verdict: "fail"}, 19)
			if (err == nil) != tc.reads || observed.Event != 0 {
				t.Fatalf("the search for another result's withdrawal returned %+v, %v, want none and the history read: %t", observed, err, tc.reads)
			}
			if !tc.reads {
				return
			}
			fact, err := taskCloseFactOf(dispatchEvent{ID: 118, Seq: 18, Type: "result.retracted", IssueKey: issue, Payload: json.RawMessage(`{"check_block_id":"doc","result_id":"our-result"}`)})
			if withdrawn, ok := fact.(DispatchResultChanged); err != nil || !ok || withdrawn.ResultID != "our-result" || !withdrawn.Retracted {
				t.Fatalf("the notice of the withdrawal is %+v, %v, want it with the result's id", fact, err)
			}
		})
	}
}
