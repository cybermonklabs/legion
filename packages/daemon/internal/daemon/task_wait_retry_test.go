package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestADisconnectedTaskWaitRetriesTheOriginalSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	w := newAcceptedTaskWaits(t, "ci")
	worker := w.workers["ci"]
	launch := lastLaunch(t, w.runtime, worker.launch.Claim)
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	due := w.declare("ci", "continuous integration at the reported head", deadline)
	if !w.mounted.connected(worker.launch.Claim) {
		t.Fatal("the tester must be attached before its connection drops")
	}
	if err := worker.shim.conn.Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the tester's stream to disconnect", func() bool {
		return !w.mounted.connected(worker.launch.Claim)
	})
	eligible, err := w.client.TaskLaunchEligible(ctx, worker.launch.TaskLaunch, due.Session, worker.launch.TaskLaunchProof)
	if err != nil || !eligible {
		t.Fatalf("the disconnected session lost its standing launch authority: eligible=%t error=%v", eligible, err)
	}

	now := deadline
	runner := acceptedTaskDeadlineOutbox(w, func() time.Time { return now })
	drainAcceptedTaskDeadlines(w, runner)
	var next time.Time
	var refusal string
	err = w.pool.QueryRow(ctx, `select next_at, last_error from outbox
		where issue = $1 and kind = 'wait_due' and payload->>'id' = $2`, w.issue, due.ID).Scan(&next, &refusal)
	if err != nil || !next.After(now) || !strings.Contains(refusal, "404") {
		t.Fatalf("the unavailable session lost its pending deadline retry: next=%v error=%q read=%v", next, refusal, err)
	}
	w.standing(due)
	w.noDelivery()

	dialShim(t, w.mounted.address, launch.BootToken)
	testwait.Eventually(t, "the same tester stream to reattach", func() bool {
		return w.mounted.connected(worker.launch.Claim)
	})
	now = next
	dueRows, err := runner.listDue(ctx, w.issue, []record.OutboxKind{record.OutboxKindWaitDue}, now)
	if err != nil || len(dueRows) != 1 {
		t.Fatalf("reattaching left %d due rows, want the single current deadline: %v", len(dueRows), err)
	}
	drainAcceptedTaskDeadlines(w, runner)
	requireAcceptedTaskDeadline(w, due)
	w.ended(due)
	w.timerFinished(due)
	if err := runner.execute(ctx, dueRows[0]); err != nil {
		t.Fatalf("replay the same deadline after its receipt: %v", err)
	}
	w.noDelivery()
	if calls := launchesOf(w.runtime, worker.launch.Claim); len(calls) != 1 {
		t.Fatalf("the disconnected tester has %d launches, want only the original", len(calls))
	}
}

func TestASupersededTaskWaitDeadlineDeliversNothing(t *testing.T) {
	t.Parallel()
	w := newAcceptedTaskWaits(t, "ci")
	deadline := time.Now().UTC().Add(time.Hour).Truncate(time.Microsecond)
	old := w.declare("ci", "the superseded pre-merge check", deadline)
	due := w.declare("ci", "continuous integration at the reported head", deadline)
	w.ended(old)
	w.standing(due)
	w.noDelivery()
	runner := acceptedTaskDeadlineOutbox(w, func() time.Time { return deadline })
	drainAcceptedTaskDeadlines(w, runner)
	requireAcceptedTaskDeadline(w, due)
	w.noDelivery()
	w.ended(due)
	w.timerFinished(old)
	w.timerFinished(due)
}

func acceptedTaskDeadlineOutbox(w *acceptedTaskWaits, now func() time.Time) *outbox {
	return &outbox{pool: w.mounted.store.Pool(), records: record.NewStore(), project: w.d.cfg.Project,
		dispatchProject: w.d.cfg.Project, dispatch: w.client, now: now,
		clock: supervise.RealClock{}, reportSender: notify.New(w.envoy, "").Send, log: quietLogger()}
}

func drainAcceptedTaskDeadlines(w *acceptedTaskWaits, runner *outbox) {
	w.t.Helper()
	if clean, _ := runner.drain(w.t.Context(), w.issue, []record.OutboxKind{record.OutboxKindWaitDue}); !clean {
		w.t.Fatal("the deadline lane could not finish its pass")
	}
}

func requireAcceptedTaskDeadline(w *acceptedTaskWaits, due report.TaskWait) {
	w.t.Helper()
	select {
	case got := <-w.sent:
		message := got.request
		if message.TargetSession != due.Session || !strings.Contains(message.Message, "The time of your wait "+due.ID+" came.") ||
			!strings.Contains(message.Message, due.WaitingOn) || message.IdempotencyKey == "" || message.Handoff == nil || *message.Handoff {
			w.t.Fatalf("first deadline delivery = %+v, want only current wait %s and check %q in session %s", message, due.ID, due.WaitingOn, due.Session)
		}
	default:
		w.t.Fatalf("session %s received no wake for wait %s", due.Session, due.ID)
	}
}
