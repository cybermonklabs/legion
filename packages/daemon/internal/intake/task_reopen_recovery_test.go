package intake

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestTaskReopenRecoveryUsesTheAuthorizedEventBeforeLaterRosterRevision(t *testing.T) {
	const key = "ACME-1"
	closeTime := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	verified := json.RawMessage(`{"id":115,"seq":15,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`)
	failed := json.RawMessage(`{"id":116,"seq":16,"type":"result.recorded","issue_key":"ACME-1","created_at":"2026-12-10T12:01:00Z","payload":{"verdict":"fail","result_id":"one-late-fail","check_block_id":"doc","commit_sha":"8d393bec13e211a3d9c8d00b5ea2fa543897ebea"}}`)
	reopen := json.RawMessage(`{"id":117,"seq":17,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"person"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status","closed_at"]}}`)
	later := json.RawMessage(`{"id":118,"seq":18,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"editor"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["title"]}}`)
	unauthorized := json.RawMessage(`{"id":117,"seq":17,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"session","id":"worker"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status","closed_at"]}}`)
	for _, tc := range []struct {
		name   string
		events []json.RawMessage
		ok     bool
	}{
		{name: "authorized", events: []json.RawMessage{verified, failed, reopen, later}, ok: true},
		{name: "missing failure revision", events: []json.RawMessage{verified, reopen, later}},
		{name: "missing listing revision", events: []json.RawMessage{verified, failed, reopen}},
		{name: "ordinary session", events: []json.RawMessage{verified, failed, unauthorized, later}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
				if issue != key || after != 14 {
					t.Fatalf("read %s after %d, want %s after revision 14", issue, after, key)
				}
				return dispatch.EventPage{Events: tc.events}, nil
			}
			got, err := ReadTaskReopenRecovery(t.Context(), read, key, 15, 18, closeTime)
			if !tc.ok {
				if err == nil {
					t.Fatalf("unavailable or unauthorized history produced proof: %+v", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.Hint.Event != 117 || got.Hint.Revision != 17 || got.Issue.Seq != 17 || got.Issue.PersonActor != "person" || len(got.Failures) != 1 {
				t.Fatalf("recovery lost the exact authorized revision or preceding failure: %+v", got)
			}
			observed, ok := got.Failures[0].Fact.(DispatchResultChanged)
			if !ok || observed.ResultID != "one-late-fail" || observed.Check != "doc" || got.Failures[0].Event != 116 {
				t.Fatalf("recovery did not keep the exact failed result: %+v", got.Failures)
			}
		})
	}

	t.Run("a stop after a session clears the close", func(t *testing.T) {
		afterReopen := json.RawMessage(`{"id":118,"seq":18,"type":"result.recorded","issue_key":"ACME-1","created_at":"2026-12-10T12:03:00Z","payload":{"verdict":"fail","result_id":"after-reopen","check_block_id":"doc","commit_sha":"8d393bec13e211a3d9c8d00b5ea2fa543897ebea"}}`)
		backlog := json.RawMessage(`{"id":119,"seq":19,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"person"},"payload":{"key":"ACME-1","status":"backlog","labels":["legion"],"changed":["status"]}}`)
		read := func(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
			if issue != key || after != 14 {
				t.Fatalf("read %s after %d, want %s after revision 14", issue, after, key)
			}
			return dispatch.EventPage{Events: []json.RawMessage{verified, failed, unauthorized, afterReopen, backlog}}, nil
		}
		got, err := ReadTaskReopenProgress(t.Context(), read, key, 15, 19, closeTime)
		if err != nil {
			t.Fatal(err)
		}
		if got.CloseRevision != 15 || got.Reopen.Event != 117 || got.Hint.Event != 0 || len(got.Failures) != 1 || got.Failures[0].Event != 116 {
			t.Fatalf("stop recovery got %+v, want the failure before the session cleared the close and no admission", got)
		}
	})
}
