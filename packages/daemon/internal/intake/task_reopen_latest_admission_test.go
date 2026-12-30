package intake

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

func TestVerifiedCloseRecoveryUsesOnlyTheCurrentAuthorizedAdmission(t *testing.T) {
	const issue = "ACME-1"
	closedAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	closed := json.RawMessage(`{"id":115,"seq":15,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`)
	failed := json.RawMessage(`{"id":116,"seq":16,"type":"result.recorded","issue_key":"ACME-1","created_at":"2026-12-10T12:01:00Z","payload":{"verdict":"fail","result_id":"closed-receipt","check_block_id":"doc"}}`)
	firstPark := json.RawMessage(`{"id":117,"seq":17,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"opener"},"payload":{"key":"ACME-1","status":"backlog","labels":["legion"],"changed":["status","closed_at"]}}`)
	firstTodo := json.RawMessage(`{"id":118,"seq":18,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"first-admitter"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status"]}}`)
	secondPark := json.RawMessage(`{"id":119,"seq":19,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"parker"},"payload":{"key":"ACME-1","status":"backlog","labels":["legion"],"changed":["status"]}}`)
	secondTodo := json.RawMessage(`{"id":120,"seq":20,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"latest-admitter"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status"]}}`)
	parentChange := json.RawMessage(`{"id":119,"seq":19,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"owner"},"payload":{"key":"ACME-1","status":"todo","parent":null,"labels":["legion"],"changed":["parent"]}}`)
	started := json.RawMessage(`{"id":117,"seq":17,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"session","id":"worker"},"payload":{"key":"ACME-1","status":"in_progress","labels":["legion"],"changed":["status","closed_at"]}}`)
	sessionTodo := json.RawMessage(`{"id":118,"seq":18,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"session","id":"worker"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status"]}}`)
	resumedWork := json.RawMessage(`{"id":119,"seq":19,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"session","id":"worker"},"payload":{"key":"ACME-1","status":"in_progress","labels":["legion"],"changed":["status"]}}`)
	sessionTodoAgain := json.RawMessage(`{"id":120,"seq":20,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"session","id":"worker"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status"]}}`)
	secondFailed := json.RawMessage(`{"id":120,"seq":20,"type":"result.recorded","issue_key":"ACME-1","created_at":"2026-12-10T12:04:00Z","payload":{"verdict":"fail","result_id":"second-receipt","check_block_id":"doc"}}`)
	lastTodo := json.RawMessage(`{"id":121,"seq":21,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"last-admitter"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status","closed_at"]}}`)
	ordinaryClose := json.RawMessage(`{"id":119,"seq":19,"type":"issue.closed","issue_key":"ACME-1","actor":{"kind":"user","id":"closer"},"payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:03:00Z","close":{"disposition":"ordinary","request_id":null}}}`)
	secondClose := json.RawMessage(`{"id":119,"seq":19,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:03:00Z","close":{"disposition":"verified","request_id":"0e36977c-f403-42ec-a567-5dd0b5ab9a64"}}}`)
	for _, tc := range []struct {
		name     string
		reopened []json.RawMessage
		tail     []json.RawMessage
		through  int64
		admits   int64
		by       string
		failures []int64
		wantErr  string
	}{
		{name: "latest todo after a second park", tail: []json.RawMessage{secondPark, secondTodo}, through: 20, admits: 120, by: "latest-admitter", failures: []int64{116}},
		{name: "a parent change keeps the root's todo", tail: []json.RawMessage{parentChange}, through: 19, admits: 118, by: "first-admitter", failures: []int64{116}},
		{name: "an earlier todo no longer admits while parked", tail: []json.RawMessage{secondPark}, through: 19, wantErr: "no authorized"},
		{name: "missing intervening revision", tail: []json.RawMessage{secondTodo}, through: 20, wantErr: "unavailable at revision 19"},
		{name: "a session's move out of done, then a person's todo", reopened: []json.RawMessage{started, firstTodo}, through: 18, admits: 118, by: "first-admitter",
			failures: []int64{116}},
		{name: "a session's move out of done and a session's todo admit nothing", reopened: []json.RawMessage{started, sessionTodo}, through: 18, wantErr: "no authorized"},
		{name: "a session's in_progress and todo after a person's todo keep that todo", tail: []json.RawMessage{resumedWork, sessionTodoAgain}, through: 20,
			admits: 118, by: "first-admitter", failures: []int64{116}},
		{name: "a park after the todo that follows a session's move out of done", reopened: []json.RawMessage{started, firstTodo}, tail: []json.RawMessage{secondPark},
			through: 19, wantErr: "no authorized"},
		{name: "a todo newer than that park", reopened: []json.RawMessage{started, firstTodo}, tail: []json.RawMessage{secondPark, secondTodo}, through: 20,
			admits: 120, by: "latest-admitter", failures: []int64{116}},
		{name: "a second verified close keeps the failures of both closed periods", tail: []json.RawMessage{secondClose, secondFailed, lastTodo}, through: 21,
			admits: 121, by: "last-admitter", failures: []int64{120, 116}},
		{name: "a second verified close takes the todo before it back", tail: []json.RawMessage{secondClose}, through: 19, wantErr: "no authorized"},
		{name: "a close that nothing verified takes the todo before it back", tail: []json.RawMessage{ordinaryClose}, through: 19, wantErr: "no authorized"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.reopened == nil {
				tc.reopened = []json.RawMessage{firstPark, firstTodo}
			}
			read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
				if key != issue || after != 14 {
					t.Fatalf("read %s after %d, want %s after 14", key, after, issue)
				}
				return dispatch.EventPage{Events: slices.Concat([]json.RawMessage{closed, failed}, tc.reopened, tc.tail), Last: tc.through}, nil
			}
			got, err := ReadTaskReopenRecovery(t.Context(), read, issue, 15, tc.through, closedAt)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("recovery returned %+v, %v, want %q", got, err, tc.wantErr)
				}
				return
			}
			var failures []int64
			first := &got
			for period := &got; period != nil; period = period.Earlier {
				first = period
				for _, failure := range period.Failures {
					failures = append(failures, failure.Event)
				}
			}
			if err != nil || first.Reopen.Event != 117 || got.Hint.Event != tc.admits || got.Issue.PersonActor != tc.by || !slices.Equal(failures, tc.failures) {
				t.Fatalf("recovery returned %+v with failures %v, %v, want the first reopen 117, admission %d by %s and failures %v", got, failures, err, tc.admits, tc.by, tc.failures)
			}
		})
	}
}

func TestFirstRootStartKeepsOnlyTheCurrentReadmission(t *testing.T) {
	const issue = "ACME-1"
	for _, tc := range []struct {
		name       string
		changes    []string
		superseded string
	}{
		{name: "title and the daemon's own promotion", changes: []string{
			`"actor":{"kind":"user","id":"editor"},"payload":{"changed":["title"]}`,
			`"actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":{"status":"in_progress","changed":["status"]}`,
		}},
		{name: "reparented and detached before start", changes: []string{
			`"payload":{"status":"todo","changed":["parent"],"parent":"ACME-2"}`,
			`"payload":{"status":"todo","changed":["parent"],"parent":null}`,
		}},
		{name: "parked by the edit that reparents it", changes: []string{
			`"payload":{"status":"backlog","changed":["parent","status"],"parent":"ACME-2"}`,
		}, superseded: "the change of parent and status at revision 19"},
		{name: "different actor changes status", changes: []string{
			`"actor":{"kind":"user","id":"editor"},"payload":{"status":"in_progress","changed":["status"]}`,
		}, superseded: "the change of status at revision 19"},
		{name: "label removed and re-added", changes: []string{
			`"payload":{"changed":["labels"],"legion_label_change":"removed"}`,
			`"payload":{"changed":["labels"],"legion_label_change":"added"}`,
		}, superseded: "the change of labels at revision 20"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
				if key != issue || after != 18 {
					t.Fatalf("read %s after %d, want %s after 18", key, after, issue)
				}
				page := dispatch.EventPage{}
				for i, change := range tc.changes {
					seq := after + int64(i) + 1
					page.Events = append(page.Events, json.RawMessage(fmt.Sprintf(
						`{"id":%d,"seq":%d,"type":"issue.updated","issue_key":"%s",%s}`, seq+100, seq, issue, change)))
					page.Last = seq
				}
				return page, nil
			}
			got, err := TaskRootStartSupersededBy(t.Context(), read, issue, 18, 18+int64(len(tc.changes)))
			if err != nil || got != tc.superseded {
				t.Fatalf("first root start authority was superseded by %q, %v; want %q", got, err, tc.superseded)
			}
		})
	}
}
