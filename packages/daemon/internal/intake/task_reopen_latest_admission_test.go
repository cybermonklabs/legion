package intake

import (
	"context"
	"encoding/json"
	"errors"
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
	controllerReopen := json.RawMessage(`{"id":117,"seq":17,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"session","id":"controller"},"payload":{"key":"ACME-1","status":"todo","status_role":"controller","labels":["legion"],"changed":["status","closed_at"]}}`)
	controllerTodo := json.RawMessage(`{"id":118,"seq":18,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"session","id":"controller"},"payload":{"key":"ACME-1","status":"todo","status_role":"controller","labels":["legion"],"changed":["status"]}}`)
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
		ended    int64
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
		{name: "the controller's todo straight from done", reopened: []json.RawMessage{controllerReopen}, through: 17, admits: 117, failures: []int64{116}},
		{name: "the controller's todo after a person's park", reopened: []json.RawMessage{firstPark, controllerTodo}, through: 18, admits: 118, failures: []int64{116}},
		{name: "the controller's todo after a session's move out of done admits nothing", reopened: []json.RawMessage{started, controllerTodo}, through: 18,
			wantErr: "no authorized"},
		{name: "a second verified close keeps the failures of both closed periods", tail: []json.RawMessage{secondClose, secondFailed, lastTodo}, through: 21,
			admits: 121, by: "last-admitter", failures: []int64{120, 116}},
		{name: "a second verified close takes the todo before it back", tail: []json.RawMessage{secondClose}, through: 19, wantErr: "no authorized"},
		{name: "a close that nothing verified takes the todo before it back", tail: []json.RawMessage{ordinaryClose}, through: 19, ended: 119, failures: []int64{116}},
		{name: "a person's todo after that close is no todo of the verified one", tail: []json.RawMessage{ordinaryClose, secondTodo}, through: 20, ended: 119, failures: []int64{116}},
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
			if err != nil || first.Reopen.Event != 117 || got.Hint.Event != tc.admits || got.Issue.PersonActor != tc.by || got.Ended.Event != tc.ended || !slices.Equal(failures, tc.failures) {
				t.Fatalf("recovery returned %+v with failures %v, %v, want the first reopen 117, admission %d by %s, failures %v and the end %d", got, failures, err, tc.admits, tc.by, tc.failures, tc.ended)
			}
		})
	}
}

// TestVerifiedCloseRecoveryReadsPastTheDaemonsOwnTodo: a person reopens a verified close to backlog,
// and the daemon then writes todo for a person (its own session's move, as after the person's
// approval of the primary spec). The daemon's todo is no person's admission, so it neither admits the
// root nor ends the reopen: after a later park, the person's own todo admits the root. With no
// person's todo after it, the history has no authorized admission, and an in_progress after the
// reopen is none either.
func TestVerifiedCloseRecoveryReadsPastTheDaemonsOwnTodo(t *testing.T) {
	const issue = "ACME-1"
	closedAt := time.Date(2026, 12, 10, 12, 0, 0, 0, time.UTC)
	closed := json.RawMessage(`{"id":115,"seq":15,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}}`)
	reopen := json.RawMessage(`{"id":116,"seq":16,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"opener"},"payload":{"key":"ACME-1","status":"backlog","labels":["legion"],"changed":["status","closed_at"]}}`)
	daemonTodo := json.RawMessage(`{"id":117,"seq":17,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status"]}}`)
	park := json.RawMessage(`{"id":118,"seq":18,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"parker"},"payload":{"key":"ACME-1","status":"backlog","labels":["legion"],"changed":["status"]}}`)
	personTodo := json.RawMessage(`{"id":119,"seq":19,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"admitter"},"payload":{"key":"ACME-1","status":"todo","labels":["legion"],"changed":["status"]}}`)
	inProgress := json.RawMessage(`{"id":117,"seq":17,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"mover"},"payload":{"key":"ACME-1","status":"in_progress","labels":["legion"],"changed":["status"]}}`)
	for _, tc := range []struct {
		name    string
		tail    []json.RawMessage
		through int64
		wantErr string
		waits   bool
	}{
		{name: "the person's todo after the daemon's todo and a park", tail: []json.RawMessage{daemonTodo, park, personTodo}, through: 19},
		{name: "the daemon's todo with no person's todo after it", tail: []json.RawMessage{daemonTodo}, through: 17, wantErr: "no authorized admission", waits: true},
		{name: "an in_progress after the reopen", tail: []json.RawMessage{inProgress}, through: 17, wantErr: "no authorized admission", waits: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
				if key != issue || after != 14 {
					t.Fatalf("read %s after %d, want %s after 14", key, after, issue)
				}
				return dispatch.EventPage{Events: append([]json.RawMessage{closed, reopen}, tc.tail...), Last: tc.through}, nil
			}
			got, err := ReadTaskReopenRecovery(t.Context(), read, issue, 15, tc.through, closedAt)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) || errors.Is(err, ErrTaskReopenNotAdmitted) != tc.waits {
					t.Fatalf("recovery returned %+v, %v, want %q (a wait for a person's todo: %t)", got, err, tc.wantErr, tc.waits)
				}
				return
			}
			if err != nil || got.Reopen.Event != 116 || got.Hint.Event != 119 || got.Issue.PersonActor != "admitter" {
				t.Fatalf("recovery returned %+v, %v, want reopen 116 and the person's admission 119", got, err)
			}
		})
	}
}

func TestOnlyAStopACloseOrARemovedLabelHoldsARootsStart(t *testing.T) {
	const issue = "ACME-1"
	const verifiedClose = `{"key":"ACME-1","status":"done","closed_at":"2026-12-27T12:00:00Z","close":{"disposition":"verified","request_id":"a45df778-7cbd-44bf-88a8-904d3f019d26"}}`
	for _, tc := range []struct {
		name    string
		changes []string
		held    string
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
		}, held: "its move to backlog at revision 19"},
		{name: "a person, a session and the controller move it forward", changes: []string{
			`"actor":{"kind":"user","id":"editor"},"payload":{"status":"in_progress","changed":["status"]}`,
			`"actor":{"kind":"session","id":"worker"},"payload":{"status":"testing","changed":["status"]}`,
			`"actor":{"kind":"session","id":"controller"},"payload":{"status":"todo","status_role":"controller","changed":["status"]}`,
		}},
		{name: "a session parks it, then a person moves it to triage", changes: []string{
			`"actor":{"kind":"session","id":"worker"},"payload":{"status":"icebox","changed":["status"]}`,
			`"actor":{"kind":"user","id":"editor"},"payload":{"status":"triage","changed":["status"]}`,
		}, held: "its move to icebox at revision 19"},
		{name: "a session's todo after a close", changes: []string{
			`"type":"issue.closed","actor":{"kind":"user","id":"editor"},"payload":{"key":"ACME-1","status":"done"}`,
			`"actor":{"kind":"session","id":"worker"},"payload":{"status":"todo","changed":["status"]}`,
		}},
		{name: "a close after that todo", changes: []string{
			`"type":"issue.closed","actor":{"kind":"user","id":"editor"},"payload":{"key":"ACME-1","status":"done"}`,
			`"actor":{"kind":"session","id":"worker"},"payload":{"status":"todo","changed":["status"]}`,
			`"type":"issue.closed","actor":{"kind":"user","id":"editor"},"payload":{"key":"ACME-1","status":"done"}`,
		}, held: "its close at revision 21"},
		{name: "a session's todo after a close and a park", changes: []string{
			`"type":"issue.closed","actor":{"kind":"user","id":"editor"},"payload":{"key":"ACME-1","status":"done"}`,
			`"actor":{"kind":"user","id":"editor"},"payload":{"status":"backlog","changed":["status"]}`,
			`"actor":{"kind":"session","id":"worker"},"payload":{"status":"todo","changed":["status"]}`,
		}, held: "its close at revision 19"},
		{name: "a person's todo after a park and a stop from above", changes: []string{
			`"actor":{"kind":"user","id":"editor"},"payload":{"status":"backlog","changed":["status"]}`,
			`"type":"issue.stopped","actor":{"kind":"user","id":"editor"},"payload":{"by":"ACME-2","by_seq":7,"cause":"backlog"}`,
			`"actor":{"kind":"user","id":"editor"},"payload":{"status":"todo","changed":["status"]}`,
		}},
		{name: "the controller's todo after a park", changes: []string{
			`"actor":{"kind":"user","id":"editor"},"payload":{"status":"backlog","changed":["status"]}`,
			`"actor":{"kind":"session","id":"controller"},"payload":{"status":"todo","status_role":"controller","changed":["status"]}`,
		}, held: "its move to backlog at revision 19"},
		{name: "the daemon's todo after a park", changes: []string{
			`"actor":{"kind":"user","id":"editor"},"payload":{"status":"backlog","changed":["status"]}`,
			`"actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":{"status":"todo","changed":["status"]}`,
		}},
		{name: "a session's todo after a stop from above", changes: []string{
			`"type":"issue.stopped","actor":{"kind":"user","id":"editor"},"payload":{"by":"ACME-2","by_seq":7,"cause":"backlog"}`,
			`"actor":{"kind":"session","id":"worker"},"payload":{"status":"todo","changed":["status"]}`,
		}, held: "the stop by ACME-2 at revision 19"},
		{name: "a session's todo after a verified close", changes: []string{
			`"type":"issue.closed","actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":` + verifiedClose,
			`"actor":{"kind":"session","id":"worker"},"payload":{"status":"todo","changed":["status"]}`,
		}, held: "its close at revision 19"},
		{name: "the daemon's todo after a verified close", changes: []string{
			`"type":"issue.closed","actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":` + verifiedClose,
			`"actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":{"status":"todo","changed":["status"]}`,
		}, held: "its close at revision 19"},
		{name: "the controller's todo after a verified close", changes: []string{
			`"type":"issue.closed","actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":` + verifiedClose,
			`"actor":{"kind":"session","id":"controller"},"payload":{"status":"todo","status_role":"controller","changed":["status"]}`,
		}, held: "its close at revision 19"},
		{name: "a person's todo after a verified close", changes: []string{
			`"type":"issue.closed","actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":` + verifiedClose,
			`"actor":{"kind":"user","id":"editor"},"payload":{"status":"todo","changed":["status"]}`,
		}},
		{name: "a session's todo after a verified close and a person's close", changes: []string{
			`"type":"issue.closed","actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":` + verifiedClose,
			`"type":"issue.closed","actor":{"kind":"user","id":"editor"},"payload":{"key":"ACME-1","status":"done"}`,
			`"actor":{"kind":"session","id":"worker"},"payload":{"status":"todo","changed":["status"]}`,
		}},
		{name: "label removed and re-added", changes: []string{
			`"payload":{"changed":["labels"],"legion_label_change":"removed"}`,
			`"payload":{"changed":["labels"],"legion_label_change":"added"}`,
		}, held: "the removal of its legion label at revision 19"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
				if key != issue || after != 18 {
					t.Fatalf("read %s after %d, want %s after 18", key, after, issue)
				}
				page := dispatch.EventPage{}
				for i, change := range tc.changes {
					seq := after + int64(i) + 1
					if !strings.HasPrefix(change, `"type":`) {
						change = `"type":"issue.updated",` + change
					}
					page.Events = append(page.Events, json.RawMessage(fmt.Sprintf(`{"id":%d,"seq":%d,"issue_key":"%s",%s}`, seq+100, seq, issue, change)))
					page.Last = seq
				}
				return page, nil
			}
			got, err := TaskRootStartHeldBy(t.Context(), read, issue, 18, 18+int64(len(tc.changes)))
			if err != nil || got == nil && tc.held != "" || got != nil && (got.By != tc.held || !strings.HasSuffix(tc.held, fmt.Sprintf(" at revision %d", got.Event.Revision)) || !got.Event.HoldsStart) {
				t.Fatalf("the start is held by %+v, %v; want %q", got, err, tc.held)
			}
		})
	}
}
