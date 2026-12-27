package daemon

import (
	"bytes"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAQuietTreeNoticeEndsOnTheListenersPermanentRefusal(t *testing.T) {
	t.Parallel()
	for _, answer := range []struct {
		name     string
		status   int
		body     string
		terminal bool
	}{
		{"typed 413 message refusal", http.StatusRequestEntityTooLarge, listenerTooLarge, true},
		{"typed 400 message refusal", http.StatusBadRequest, listenerFieldRequired, true},
		{"untyped 400", http.StatusBadRequest, `{}`, false},
		{"untyped 413", http.StatusRequestEntityTooLarge, `{}`, false},
		{"403 holder refuses delivery mode", http.StatusForbidden, `{"reason":"capability","holder":"ses_controller"}`, false},
		{"404 no holder", http.StatusNotFound, listenerNoHolder, false},
		{"503 unavailable bus", http.StatusServiceUnavailable, listenerBusDown, false},
		{"504 receipt timeout", http.StatusGatewayTimeout, listenerReceiptTimeout, false},
	} {
		t.Run(answer.name, func(t *testing.T) {
			listener := newListenerStandIn(t, answer.status, answer.body)
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
			listener.holds(legionController, "ses_controller")
			clock := time.Now().UTC()
			now := func() time.Time { return clock }
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2",
				record.ControllerNotice{Kind: record.TreeStalledNotice, Reason: "the tree has not moved"}, clock))
			id := noticeRowID(t, pool)
			var logged bytes.Buffer
			runner := &outbox{log: slog.New(slog.NewJSONHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION",
				records: records, notices: listener.publisher, project: "legion", now: now,
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, kept := outboxRowOf(t, pool, id); kept == answer.terminal {
				t.Fatalf("row kept=%t, want %t after HTTP %d", kept, !answer.terminal, answer.status)
			}
			wantLogs := 0
			if answer.terminal {
				wantLogs = 1
			}
			if got := len(loggedMessages(t, logged.String(), messageRefusedLine)); got != wantLogs {
				t.Fatalf("permanent refusal lines=%d, want %d", got, wantLogs)
			}
			first := listener.publishes()
			if len(first) != 1 || first[0].Topic != controllerRoleTopic || first[0].DedupeKey == "" || first[0].Payload == nil {
				t.Fatalf("first attempt=%+v, want one keyed publish to %s", first, controllerRoleTopic)
			}
			listener.mu.Lock()
			listener.status, listener.body = http.StatusOK, `{"holder":"ses_controller"}`
			listener.mu.Unlock()
			clock = clock.Add(time.Hour)
			if err := runner.RunOnce(t.Context()); err != nil {
				t.Fatal(err)
			}
			if _, kept := outboxRowOf(t, pool, id); kept {
				t.Fatal("row still present after the listener recovered")
			}
			attempts := listener.publishes()
			if answer.terminal {
				if len(attempts) != 1 {
					t.Fatalf("attempts after permanent refusal=%d, want 1", len(attempts))
				}
				t.Logf("HTTP %d finished the notice without replay", answer.status)
				return
			}
			if len(attempts) != 2 || attempts[1].DedupeKey != first[0].DedupeKey || attempts[1].Payload == nil ||
				*attempts[1].Payload != *first[0].Payload || attempts[1].Topic != first[0].Topic {
				t.Fatalf("attempts on recovery=%+v, want the same bytes and key sent again", attempts)
			}
			t.Logf("HTTP %d retried the same notice after recovery under %s", answer.status, first[0].DedupeKey)
		})
	}
}
