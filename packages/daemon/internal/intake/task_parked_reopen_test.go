package intake

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

func TestVerifiedCloseRecoverySeparatesAParkedReopenFromLaterAdmission(t *testing.T) {
	const key = "ACME-1"
	closedAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	page := dispatch.EventPage{Last: 19, Events: []json.RawMessage{
		json.RawMessage(`{"id":115,"seq":15,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`),
		json.RawMessage(`{"id":116,"seq":16,"type":"result.recorded","issue_key":"ACME-1","created_at":"2026-12-10T12:01:00Z","payload":{"verdict":"fail","result_id":"while-closed","check_block_id":"doc"}}`),
		json.RawMessage(`{"id":117,"seq":17,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"author"},"payload":{"key":"ACME-1","status":"backlog","labels":["legion"],"changed":["status","closed_at"]}}`),
		json.RawMessage(`{"id":118,"seq":18,"type":"result.recorded","issue_key":"ACME-1","created_at":"2026-12-10T12:02:00Z","payload":{"verdict":"fail","result_id":"while-parked","check_block_id":"doc"}}`),
		json.RawMessage(`{"id":119,"seq":19,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"admitter"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status"]}}`),
	}}
	read := func(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
		if issue != key || after != 14 {
			t.Fatalf("read %s after %d, want %s after 14", issue, after, key)
		}
		return page, nil
	}
	progress, err := ReadTaskReopenProgress(t.Context(), read, key, 15, 18, closedAt)
	if err != nil || progress.Reopen.Event != 117 || progress.Hint.Event != 0 {
		t.Fatalf("parked at revision 18: progress %+v, error %v, want reopen 117 and no admission", progress, err)
	}
	if got, err := ReadTaskReopenRecovery(t.Context(), read, key, 15, 18, closedAt); !errors.Is(err, ErrTaskReopenNotAdmitted) || got.Hint.Event != 0 {
		t.Fatalf("parked at revision 18: recovered %+v, error %v, want no authorized admission", got, err)
	}
	recovered, err := ReadTaskReopenRecovery(t.Context(), read, key, 15, 19, closedAt)
	if err != nil {
		t.Fatalf("recover the already verified close and the person's parked reopen: %v", err)
	}
	if recovered.Reopen.Event != 117 || recovered.Hint.Event != 119 || recovered.Hint.Revision != 19 ||
		!recovered.Hint.Lifecycle || recovered.Issue.PersonActor != "admitter" || !recovered.Change.Resumed ||
		len(recovered.Failures) != 1 || recovered.Failures[0].Event != 116 {
		t.Fatalf("recovered %+v, want reopen event 117, admission event 119 and only the failure before the parked reopen", recovered)
	}
}
