package intake

import (
	"context"
	"encoding/json"
	"strconv"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

func TestTaskReopenRecoveryFindsTheVerifiedCloseBeforeTheLocalCursor(t *testing.T) {
	const key = "ACME-1"
	closeTime := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	history := []json.RawMessage{
		json.RawMessage(`{"id":14,"seq":14,"type":"issue.updated","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"in_progress","changed":["title"]}}`),
		json.RawMessage(`{"id":15,"seq":15,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`),
		json.RawMessage(`{"id":16,"seq":16,"type":"result.recorded","issue_key":"ACME-1","created_at":"2026-12-10T12:01:00Z","payload":{"verdict":"fail","result_id":"late-before-cursor","check_block_id":"doc"}}`),
		json.RawMessage(`{"id":17,"seq":17,"type":"issue.updated","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","changed":["title"]}}`),
		json.RawMessage(`{"id":18,"seq":18,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"person"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status","closed_at"]}}`),
		json.RawMessage(`{"id":19,"seq":19,"type":"issue.updated","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"todo","changed":["title"]}}`),
	}
	read := func(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
		if issue != key {
			t.Fatalf("read issue %s, want %s", issue, key)
		}
		var page dispatch.EventPage
		for n, raw := range history {
			seq := int64(n + 14)
			if seq > after {
				page.Events = append(page.Events, raw)
				page.Last = seq
			}
		}
		return page, nil
	}
	got, err := ReadTaskReopenRecovery(t.Context(), read, key, 17, 19, closeTime)
	if err != nil {
		t.Fatalf("the closed metadata edit cannot replace the verified close: %v", err)
	}
	if got.Hint.Revision != 18 || len(got.Failures) != 1 || got.Failures[0].Event != 16 {
		t.Fatalf("got reopen revision %s and failures %+v, want reopen 18 and failure 16", strconv.FormatInt(got.Hint.Revision, 10), got.Failures)
	}
}
