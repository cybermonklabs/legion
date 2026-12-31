package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// keepsWaitAhead is how far ahead the agent puts its wait's deadline: far enough for the daemon to
// record its outbox row, stop and boot again before the deadline comes. The outbox reads the wall
// clock for a due row, so the test waits it out in real time.
const keepsWaitAhead = 12 * time.Second

// TestARestartedDaemonSendsAWaitsDeadlineThroughEnvoyOnceAndKeepsNoRowOfIt cuts a daemon after it
// records a durable intent to message an agent and before the message goes out. A worker declares
// a wait of its task with a deadline T. The daemon records the deadline as its outbox row, and the
// test stops the daemon before T: the intent is committed and its effect has not run. The daemon
// boots again on the same database. At T the restarted daemon sends the deadline to the worker's
// own session through Envoy, once, and the outbox then holds no row for it.
//
// The negative control OUTBOX_KEEPS_CONTROL=drop-intent deletes that outbox row while the daemon
// is down, after its commit and before the send. No message then reaches Envoy, and the test
// fails on that observation.
func TestARestartedDaemonSendsAWaitsDeadlineThroughEnvoyOnceAndKeepsNoRowOfIt(t *testing.T) {
	r := newKeepsRig(t, "Outbox keeps a message")
	issue := r.issue("A worker waits across a daemon restart")
	r.plan(issue, dispatch.WorkflowTask{ID: "own", Role: "planner", Type: "planning", Agent: "planner", Needs: []string{}, Merges: new(false)})
	r.boot()
	r.status(issue, "todo")
	r.answerArchitect(issue)
	worker := r.startTask(issue, "own")

	wakeAt := time.Now().UTC().Truncate(time.Second).Add(keepsWaitAhead)
	waitID := worker.declareWait("the build of the own task to finish", wakeAt)
	t.Logf("the worker declared wait %s at %s for %s", waitID, time.Now().UTC().Format(time.RFC3339Nano), wakeAt.Format(time.RFC3339))
	var row int64
	var nextAt time.Time
	testwait.Eventually(t, "the daemon to record the deadline of wait "+waitID+" as its outbox row", func() bool {
		var count int
		r.sql(`select count(*) from outbox where kind = $1 and issue = $2 and payload->>'id' = $3`, []any{&count},
			record.OutboxKindWaitDue, issue, waitID)
		return count == 1
	})
	r.sql(`select id, next_at from outbox where kind = $1 and issue = $2 and payload->>'id' = $3`, []any{&row, &nextAt},
		record.OutboxKindWaitDue, issue, waitID)
	if !nextAt.Equal(wakeAt) {
		t.Fatalf("the outbox row %d of wait %s is due at %s, want the deadline %s", row, waitID, nextAt, wakeAt)
	}

	t.Logf("the daemon recorded the outbox row %d of wait %s by %s", row, waitID, time.Now().UTC().Format(time.RFC3339Nano))
	r.restart(func() {
		if sent := r.sent.naming(waitID); len(sent) != 0 {
			t.Fatalf("the deadline of wait %s went out before its time and before the restart: %+v", waitID, sent)
		}
		if !time.Now().Before(wakeAt) {
			t.Fatalf("the daemon stopped at %s, after the deadline %s: the cut must come before the message", time.Now().UTC(), wakeAt)
		}
		var kept int
		r.sql(`select count(*) from outbox where id = $1`, []any{&kept}, row)
		if kept != 1 {
			t.Fatalf("the stopped daemon kept %d outbox rows with the id %d, want its committed intent", kept, row)
		}
		if keepsControl == "drop-intent" {
			r.sql(`delete from outbox where id = $1`, nil, row)
			t.Logf("control drop-intent: deleted the outbox row %d of wait %s while the daemon was down", row, waitID)
		}
	})
	worker.reconnect()
	t.Logf("the daemon booted again by %s", time.Now().UTC().Format(time.RFC3339Nano))

	var sent []keepsSend
	if !testwait.Holds(time.Until(wakeAt)+60*time.Second, 100*time.Millisecond, func() bool {
		sent = r.sent.naming(waitID)
		return len(sent) > 0
	}) {
		t.Fatalf("the deadline of wait %s never reached the worker through Envoy after the restart; the daemon sent %d messages in all",
			waitID, len(r.sent.naming("")))
	}
	message := sent[0].request
	if message.TargetSession != worker.session || message.SourceSession != dispatch.DaemonSession(r.cfg.Project) ||
		message.Handoff == nil || *message.Handoff || !strings.Contains(message.Message, "The time of your wait "+waitID+" came.") {
		t.Fatalf("the deadline of wait %s went out as %+v, want a live-only message from the daemon's session %s to the worker's session %s",
			waitID, message, dispatch.DaemonSession(r.cfg.Project), worker.session)
	}
	if sent[0].at.Before(wakeAt) {
		t.Fatalf("the deadline of wait %s went out at %s, before its time %s", waitID, sent[0].at.UTC(), wakeAt)
	}

	var left int
	testwait.Eventually(t, "the outbox to hold no row of wait "+waitID+" once its message went out", func() bool {
		r.sql(`select count(*) from outbox where issue = $1 and (id = $2 or payload::text like '%' || $3 || '%')`, []any{&left},
			issue, row, waitID)
		return left == 0
	})
	time.Sleep(2 * time.Second)
	if again := r.sent.naming(waitID); len(again) != 1 {
		t.Fatalf("the deadline of wait %s reached Envoy %d times, want once: %+v", waitID, len(again), again)
	}
	r.sql(`select count(*) from outbox where issue = $1 and (id = $2 or payload::text like '%' || $3 || '%')`, []any{&left},
		issue, row, waitID)
	if left != 0 {
		t.Fatalf("the outbox holds %d rows of wait %s after its message went out, want none", left, waitID)
	}
	testwait.Eventually(t, "Dispatch to end wait "+waitID, func() bool {
		snapshot, err := r.client.WorkflowSnapshot(t.Context(), issue)
		if err != nil {
			t.Fatal(err)
		}
		for _, wait := range snapshot.TaskWaits() {
			if wait.ID == waitID {
				return wait.EndedAt != nil && !wait.Current
			}
		}
		return false
	})
}
