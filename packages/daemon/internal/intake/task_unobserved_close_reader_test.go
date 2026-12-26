package intake

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestUnobservedTaskCloseRequiresTheStoredVerifiedRootClosure(t *testing.T) {
	const issue = "ACME-1"
	verified := json.RawMessage(`{"id":115,"seq":15,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`)
	ordinary := json.RawMessage(`{"id":115,"seq":15,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"ordinary","request_id":null}}}`)
	late := json.RawMessage(`{"id":116,"seq":16,"type":"result.recorded","issue_key":"ACME-1","payload":{"verdict":"fail","result_id":"while-closed","check_block_id":"doc"}}`)
	admit := json.RawMessage(`{"id":117,"seq":17,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"person"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status","closed_at"]}}`)
	for _, tc := range []struct {
		name         string
		first        []json.RawMessage
		wantVerified bool
		wantError    bool
	}{
		{name: "verified close", first: []json.RawMessage{verified, late}, wantVerified: true},
		{name: "ordinary close", first: []json.RawMessage{ordinary, late}},
		{name: "missing intermediate revision", first: []json.RawMessage{verified}, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
				if key != issue {
					t.Fatalf("read issue %s, want %s", key, issue)
				}
				switch after {
				case 14:
					return dispatch.EventPage{Events: tc.first, More: true, Last: int64(14 + len(tc.first))}, nil
				case 15, 16:
					return dispatch.EventPage{Events: []json.RawMessage{admit}, Last: 17}, nil
				default:
					t.Fatalf("unexpected event cursor %d", after)
					return dispatch.EventPage{}, nil
				}
			}
			closed, err := ReadUnobservedTaskClose(t.Context(), read, issue, 14, 17)
			if (err != nil) != tc.wantError || (closed.Event == 115) != tc.wantVerified {
				t.Fatalf("close search returned %+v, %v; want verified=%t and unavailable history=%t", closed, err, tc.wantVerified, tc.wantError)
			}
		})
	}
}
