package intake

import (
	"context"
	"encoding/json"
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
