package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
)

func TestABasisCueTakesOnlyTheMoveTheSnapshotShows(t *testing.T) {
	t.Parallel()
	const issue = "ACME-2"
	event := func(seq int64, actor, payload string) json.RawMessage {
		return json.RawMessage(fmt.Sprintf(`{"id":%d,"seq":%d,"type":"issue.updated","issue_key":"ACME-2","actor":%s,"payload":%s}`,
			100+seq, seq, actor, payload))
	}
	const person, session = `{"kind":"user","id":"smoke"}`, `{"kind":"session","id":"legion-daemon:ACME"}`
	back := event(6, person, `{"key":"ACME-2","status":"in_progress","changed":["status"]}`)
	ahead := event(7, session, `{"key":"ACME-2","status":"retro","changed":["status"]}`)
	title := event(6, person, `{"key":"ACME-2","status":"retro","changed":["title"]}`)
	unread := errors.New("Dispatch is restarting")
	move := intake.DispatchIssue{Key: issue, Seq: 5, Status: "retro", StatusChanged: true}
	for _, row := range []struct {
		name     string
		issue    intake.DispatchIssue
		status   string
		revision int64
		events   []json.RawMessage
		readErr  error
		current  bool
	}{
		{name: "the snapshot is the move", issue: move, status: "retro", revision: 5, current: true},
		{name: "a title edit after the move", issue: move, status: "retro", revision: 6, events: []json.RawMessage{title}, current: true},
		{name: "a person's move back, then the daemon's own move to retro", issue: move, status: "retro", revision: 7,
			events: []json.RawMessage{back, ahead}},
		{name: "a move back that the snapshot shows", issue: move, status: "in_progress", revision: 6},
		{name: "an event that does not change the status", issue: intake.DispatchIssue{Key: issue, Seq: 5, Status: "retro"}, status: "retro", revision: 5},
		{name: "an event past the snapshot", issue: intake.DispatchIssue{Key: issue, Seq: 6, Status: "retro", StatusChanged: true}, status: "retro", revision: 5},
		{name: "an unread history", issue: move, status: "retro", revision: 6, readErr: unread},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := 0
			read := func(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
				reads++
				if key != issue || after != 5 {
					t.Fatalf("read %s after %d, want %s after 5", key, after, issue)
				}
				return dispatch.EventPage{Events: row.events, Last: row.revision}, row.readErr
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: issue, Revision: row.revision, Status: row.status, Open: true}
			current, err := basisCueCurrent(t.Context(), read, snapshot, row.issue)
			if !errors.Is(err, row.readErr) || current != row.current {
				t.Fatalf("basisCueCurrent = %t, %v; want %t, %v", current, err, row.current, row.readErr)
			}
			if wantReads := len(row.events); row.readErr == nil && reads != min(wantReads, 1) {
				t.Fatalf("basisCueCurrent read the history %d times, want %d", reads, min(wantReads, 1))
			}
		})
	}
}
