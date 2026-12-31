package intake

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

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

func TestTaskHistoryUsesTheCanonicalSequenceThroughTheListedRevision(t *testing.T) {
	const key = "ACME-1"
	close := json.RawMessage(`{"id":115,"seq":15,"SEQ":150,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`)
	future := json.RawMessage(`{"id":116,"seq":16,"SEQ":15,"type":17,"issue_key":"ACME-1"}`)
	read := func(_ context.Context, issue string, after int64) (dispatch.EventPage, error) {
		if issue != key || after != 14 {
			t.Fatalf("read %s after %d, want %s after 14", issue, after, key)
		}
		return dispatch.EventPage{Events: []json.RawMessage{close, future}, Last: 16}, nil
	}
	if got, err := ReadUnobservedTaskClose(t.Context(), read, key, 14, 15); err != nil || got.Event != 115 {
		t.Errorf("unobserved close through 15 = %+v, %v, want event 115", got, err)
	}
	if got, err := ReadTaskClosedPeriod(t.Context(), read, key, 14, 15, false); err != nil || len(got) != 1 || got[0].Event != 115 {
		t.Errorf("closed period through 15 = %+v, %v, want event 115", got, err)
	}
}

func TestTodoPeriodWithoutProofIgnoresEventsAfterTheListing(t *testing.T) {
	events := []json.RawMessage{
		issueLogEvent(3, "issue.created", "user"),
		json.RawMessage(`{"seq":4,"type":17}`),
	}
	if got, err := TodoPeriodOpenedUpTo(events, 3); err != nil || got != 0 {
		t.Errorf("Todo period through 3 = %d, %v, want no proven Todo move", got, err)
	}
}

func TestVerifiedTaskChildClosureRequiresItsStoredStatusEvent(t *testing.T) {
	at := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	const verified = `{"id":115,"seq":15,"type":"issue.closed","issue_key":"ACME-2","created_at":"2026-12-10T12:00:00Z","actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":{"key":"ACME-2","parent":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`
	for _, tc := range []struct {
		name, event string
		want        int64
		wantError   bool
	}{
		{"verified child", verified, 115, false},
		{"ordinary child", strings.Replace(verified, `"verified"`, `"ordinary"`, 1), 0, false},
		{"cancelled child", strings.Replace(verified, `"verified"`, `"cancelled"`, 1), 0, false},
		{"different parent", strings.Replace(verified, `"ACME-1"`, `"ACME-3"`, 1), 0, false},
		{"different actor", strings.Replace(verified, `"legion-daemon:ACME"`, `"legion-daemon:OTHER"`, 1), 0, false},
		{"different revision", strings.Replace(verified, `"seq":15`, `"seq":14`, 1), 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snapshot := dispatch.WorkflowSnapshot{
				Issue: "ACME-2", Project: "ACME", Revision: 17, Status: "done",
				Parent: &dispatch.WorkflowTaskReference{Issue: "ACME-1", TaskKey: "default/work"},
				People: &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{
					Value: "done", IssueRevision: 17, Changed: &dispatch.WorkflowPeopleSource{
						EventID: 115, Sequence: 15, At: at, Actor: dispatch.Actor{Kind: "session", ID: "legion-daemon:ACME"},
					},
				}},
			}
			read := func(_ context.Context, issue string, id int64) (json.RawMessage, bool, error) {
				if issue != "ACME-2" || id != 115 {
					t.Fatalf("read %s event %d, want ACME-2 event 115", issue, id)
				}
				return json.RawMessage(tc.event), true, nil
			}
			observed, err := ReadVerifiedTaskChildClosure(t.Context(), read, snapshot)
			if observed.Event != tc.want || (err != nil) != tc.wantError {
				t.Fatalf("close observation = %+v, %v, want event %d and error %t", observed, err, tc.want, tc.wantError)
			}
			if tc.want != 0 {
				fact := observed.Fact.(DispatchIssue)
				if fact.Seq != 15 || fact.Parent != "ACME-1" || fact.VerifiedCloseAt == nil {
					t.Fatalf("observed child close does not retain the stored close fact: %+v", fact)
				}
			}
		})
	}
}
