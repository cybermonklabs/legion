package api

import (
	"context"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A closed issue refuses before waiting for a due mark. An open issue still waits,
// and a close during that wait must win over the earlier, unlocked check.
func TestTestHandoffChecksClosedBeforeWaiting(t *testing.T) {
	t.Parallel()

	mark := func(t *testing.T, rig *fenceRig) int64 {
		t.Helper()
		var id int64
		if err := rig.database.Pool.QueryRow(context.Background(),
			`insert into check_states_owed (issue_key, due_at) values ($1, now()) returning id`, rig.issue).Scan(&id); err != nil {
			t.Fatalf("insert due mark: %v", err)
		}
		return id
	}
	closeIssue := func(t *testing.T, rig *fenceRig) {
		t.Helper()
		response := dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+rig.issue,
			map[string]string{"status": "done"}, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("close issue: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	wantClosed := func(t *testing.T, rig *fenceRig, responseCodeValue int, bodyCode string) {
		t.Helper()
		if responseCodeValue != http.StatusConflict || bodyCode != "ISSUE_CLOSED" {
			t.Fatalf("handoff: status=%d code=%s, want 409 ISSUE_CLOSED", responseCodeValue, bodyCode)
		}
		if records, events := handoffsOf(t, rig.database, rig.issue, "test"); records != 0 || events != 0 {
			t.Fatalf("refused handoff left %d records and %d events, want none", records, events)
		}
	}

	t.Run("already closed with a due mark", func(t *testing.T) {
		t.Parallel()
		rig := newSettledFenceRig(t, checkStatesTwoChecks)
		closeIssue(t, rig)
		id := mark(t, rig)
		rig.writer.checkStatesSchedule.fenceWait = time.Second
		var waited atomic.Bool
		rig.writer.checkStatesHooks.fenceWaits = func(string) { waited.Store(true) }

		response := postHandoff(t, rig.handoffs, rig.issue, "test", `{"tested":"H1"}`)
		wantClosed(t, rig, response.Code, responseCode(t, response))
		if waited.Load() {
			t.Fatal("a handoff on an already closed issue waited for a mark")
		}
		var remains bool
		if err := rig.database.Pool.QueryRow(context.Background(), `select exists(select 1 from check_states_owed where id = $1)`, id).Scan(&remains); err != nil || !remains {
			t.Fatalf("due mark remains=%v, error=%v, want it still present", remains, err)
		}
	})

	t.Run("open issue waits until its mark is removed", func(t *testing.T) {
		t.Parallel()
		rig := newSettledFenceRig(t, checkStatesTwoChecks)
		id := mark(t, rig)
		waits := make(chan struct{}, 1)
		rig.writer.checkStatesHooks.fenceWaits = signalWaits(waits)
		answered := rig.startHandoff(t, "test")
		awaitTheWait(t, waits, answered)
		rig.exec(t, `delete from check_states_owed where id = $1`, id)
		wantCreated(t, "handoff after the mark is removed", testwait.Receive(t, "handoff after mark removal", answered))
		if records, events := handoffsOf(t, rig.database, rig.issue, "test"); records != 1 || events != 1 {
			t.Fatalf("handoff left %d records and %d events, want one of each", records, events)
		}
	})

	t.Run("close during the wait", func(t *testing.T) {
		t.Parallel()
		rig := newSettledFenceRig(t, checkStatesTwoChecks)
		id := mark(t, rig)
		waits := make(chan struct{}, 1)
		rig.writer.checkStatesHooks.fenceWaits = signalWaits(waits)
		answered := rig.startHandoff(t, "test")
		awaitTheWait(t, waits, answered)
		closeIssue(t, rig)
		rig.exec(t, `delete from check_states_owed where id = $1`, id)
		response := testwait.Receive(t, "handoff after close and mark removal", answered)
		wantClosed(t, rig, response.Code, responseCode(t, response))
	})
}
