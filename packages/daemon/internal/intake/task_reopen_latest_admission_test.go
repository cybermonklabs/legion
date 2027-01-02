package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
	maskedParentChange := json.RawMessage(`{"id":119,"seq":19,"type":"issue.updated","issue_key":"ACME-1","actor":{"kind":"user","id":"owner"},"payload":{"key":"ACME-1","status":"todo","parent":null,"labels":["legion"],"changed":["parent"]}}`)
	secondClose := json.RawMessage(`{"id":119,"seq":19,"type":"issue.closed","issue_key":"ACME-1","payload":{"key":"ACME-1","status":"done","closed_at":"2026-12-10T12:03:00Z","close":{"disposition":"verified","request_id":"0e36977c-f403-42ec-a567-5dd0b5ab9a64"}}}`)
	for _, tc := range []struct {
		name    string
		tail    []json.RawMessage
		through int64
		wantErr string
	}{
		{name: "latest todo after a second park", tail: []json.RawMessage{secondPark, secondTodo}, through: 20},
		{name: "an earlier todo no longer admits while parked", tail: []json.RawMessage{secondPark}, through: 19, wantErr: "no authorized"},
		{name: "a masked parent change supersedes the root's todo", tail: []json.RawMessage{maskedParentChange}, through: 19, wantErr: "root membership changed"},
		{name: "missing intervening revision", tail: []json.RawMessage{secondTodo}, through: 20, wantErr: "unavailable at revision 19"},
		{name: "a second close is a distinct period", tail: []json.RawMessage{secondClose, secondTodo}, through: 20, wantErr: "supersedes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
				if key != issue || after != 14 {
					t.Fatalf("read %s after %d, want %s after 14", key, after, issue)
				}
				return dispatch.EventPage{Events: append([]json.RawMessage{closed, failed, firstPark, firstTodo}, tc.tail...), Last: tc.through}, nil
			}
			got, err := ReadTaskReopenRecovery(t.Context(), read, issue, 15, tc.through, closedAt)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("recovery returned %+v, %v, want %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil || got.Reopen.Event != 117 || got.Hint.Event != 120 || got.Issue.PersonActor != "latest-admitter" ||
				len(got.Failures) != 1 || got.Failures[0].Event != 116 {
				t.Fatalf("recovery returned %+v, %v, want reopen 117, admission 120, and closed result 116", got, err)
			}
		})
	}
}

// TestVerifiedCloseRecoveryReadsPastTheDaemonsOwnTodo: a person reopens a verified close to backlog,
// and the daemon then writes todo for a person (its own session's move, as after the person's
// approval of the primary spec). The daemon's todo is no person's admission, so it neither admits the
// root nor ends the reopen: after a later park, the person's own todo admits the root. With no
// person's todo after it, the history has no authorized admission. The control: another status after
// the reopen still ends it.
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
		{name: "control: an in_progress after the reopen", tail: []json.RawMessage{inProgress}, through: 17, wantErr: "does not continue its authorized reopen"},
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

func TestFirstRootStartKeepsOnlyTheCurrentReadmission(t *testing.T) {
	const issue = "ACME-1"
	for _, tc := range []struct {
		name       string
		changes    []string
		superseded bool
	}{
		{name: "title and the daemon's own promotion", changes: []string{
			`"actor":{"kind":"user","id":"editor"},"payload":{"changed":["title"]}`,
			`"actor":{"kind":"session","id":"legion-daemon:ACME"},"payload":{"status":"in_progress","changed":["status"]}`,
		}},
		{name: "reparented and detached before start", changes: []string{
			`"payload":{"status":"todo","changed":["parent"],"parent":null}`,
			`"payload":{"status":"todo","changed":["parent"],"parent":null}`,
		}, superseded: true},
		{name: "different actor changes status", changes: []string{
			`"actor":{"kind":"user","id":"editor"},"payload":{"status":"in_progress","changed":["status"]}`,
		}, superseded: true},
		{name: "the root architect shows testing and then review", changes: []string{
			`"actor":{"kind":"session","id":"ses-architect"},"payload":{"status":"testing","changed":["status"]}`,
			`"actor":{"kind":"session","id":"ses-architect"},"payload":{"status":"needs_review","changed":["status"]}`,
		}},
		{name: "a person parks the root in review", changes: []string{
			`"actor":{"kind":"session","id":"ses-architect"},"payload":{"status":"needs_review","changed":["status"]}`,
			`"actor":{"kind":"user","id":"editor"},"payload":{"status":"backlog","changed":["status"]}`,
		}, superseded: true},
		{name: "the root architect moves the root back to in progress after testing", changes: []string{
			`"actor":{"kind":"session","id":"ses-architect","proven":true},"payload":{"status":"testing","changed":["status"]}`,
			`"actor":{"kind":"session","id":"ses-architect","proven":true},"payload":{"status":"in_progress","changed":["status"]}`,
		}},
		{name: "another session moves the root back to in progress after testing", changes: []string{
			`"actor":{"kind":"session","id":"ses-architect","proven":true},"payload":{"status":"testing","changed":["status"]}`,
			`"actor":{"kind":"session","id":"ses-worker","proven":true},"payload":{"status":"in_progress","changed":["status"]}`,
		}, superseded: true},
		{name: "an unproven session under the architect's name moves the root to in progress", changes: []string{
			`"actor":{"kind":"session","id":"ses-architect"},"payload":{"status":"in_progress","changed":["status"]}`,
		}, superseded: true},
		{name: "a person moves the root back to in progress after testing", changes: []string{
			`"actor":{"kind":"session","id":"ses-architect","proven":true},"payload":{"status":"testing","changed":["status"]}`,
			`"actor":{"kind":"user","id":"editor"},"payload":{"status":"in_progress","changed":["status"]}`,
		}, superseded: true},
		{name: "the root architect parks the root", changes: []string{
			`"actor":{"kind":"session","id":"ses-architect","proven":true},"payload":{"status":"backlog","changed":["status"]}`,
		}, superseded: true},
		{name: "label removed and re-added", changes: []string{
			`"payload":{"changed":["labels"],"legion_label_change":"removed"}`,
			`"payload":{"changed":["labels"],"legion_label_change":"added"}`,
		}, superseded: true},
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
			got, err := TaskRootStartSuperseded(t.Context(), read, issue, 18, 18+int64(len(tc.changes)), []string{"ses-architect"})
			if err != nil || got != tc.superseded {
				t.Fatalf("first root start authority was superseded=%t, %v; want %t", got, err, tc.superseded)
			}
		})
	}
}
