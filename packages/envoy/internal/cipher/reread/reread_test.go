package reread

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The two notifications that must NOT reach the reread function are proved dropped by order
// rather than by any wait: each is sent before a good one, and Postgres delivers to one
// listening session in the order the sends committed, so the good one arriving proves the
// listener was alive, the channel delivering and the earlier notification already handled — and
// the reread function having heard only the good one's name proves the earlier one was dropped.

// listener opens a store on a database of its own and runs a reread listener against it under
// sender, returning that store and the channel its reread function reports each name on. The
// database is deliberately unmigrated: the fan-out reads no table.
//
// It takes storetest.DatabaseURL, an empty database of its own, not storetest.URL's migrated copy
// of the template. A database of its own also keeps each test from hearing the others' sends:
// Channel is one constant, and a Postgres channel is database-wide.
func listener(t *testing.T, sender string) (*store.Store, <-chan string) {
	t.Helper()
	st, err := store.Open(context.Background(), storetest.DatabaseURL(t))
	if err != nil {
		t.Fatalf("open the test database: %v", err)
	}
	t.Cleanup(st.Close)

	refreshed := make(chan string, 4)
	listening := make(chan struct{})
	l := &Listener{
		Sender: sender,
		Refresh: func(_ context.Context, name string) error {
			refreshed <- name
			return nil
		},
		OnConnected: sync.OnceFunc(func() { close(listening) }),
	}
	ctx, cancel := context.WithCancel(context.Background())
	hub := &pglisten.Hub{Owner: "broker", Dial: st.Listener}
	stopped := l.Register(ctx, hub)
	ran := make(chan struct{})
	go func() { defer close(ran); hub.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the listener hub to return once its context ended", ran)
		testwait.Receive(t, "the reread worker to stop once its context ended", stopped)
	})

	testwait.Receive(t, "the listener to listen on its channel", listening)
	return st, refreshed
}

// next answers the name the listener next rereads.
func next(t *testing.T, refreshed <-chan string) string {
	t.Helper()
	return testwait.Receive(t, "the next secret to be reread", refreshed)
}

// TestARereadAnotherPodSentIsRunHere is the fan-out's whole point: a notification one pod's
// notifier sends reaches the listener another pod runs against the same database, which rereads
// the secret it names.
func TestARereadAnotherPodSentIsRunHere(t *testing.T) {
	st, refreshed := listener(t, "pod-a")
	notify := Notifier(st.Pool, "pod-b")
	if err := notify(context.Background(), "AGENT_SECRET_ONE"); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if name := next(t, refreshed); name != "AGENT_SECRET_ONE" {
		t.Fatalf("reread %q, want AGENT_SECRET_ONE", name)
	}
}

// TestAFannedOutRereadLogsItsReadWithItsCause pins the one line a pod writes for a reread a peer
// fanned out to it (ReadMessage): once Refresh has run for the name a notification carries, the
// line names that secret, the peer that sent it and the cause, fan-out, which is what tells a
// read from the fan-out from the pod's own reread route and its own reloads. The line is read off
// the log's stream, so the wait ends at the line however late the listener's goroutine writes it.
//
// The named revert: notified writes no line after a Refresh that ran; this row then gives up
// waiting for it.
func TestAFannedOutRereadLogsItsReadWithItsCause(t *testing.T) {
	logs := &logtest.Buffer{}
	logtest.SetDefault(t, slog.NewTextHandler(logs, &slog.HandlerOptions{ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
		if len(groups) == 0 && a.Key == slog.TimeKey {
			return slog.Attr{}
		}
		return a
	}}))
	st, refreshed := listener(t, "pod-a")
	if err := Notifier(st.Pool, "pod-b")(context.Background(), "FANNED_OUT_KEY"); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if name := next(t, refreshed); name != "FANNED_OUT_KEY" {
		t.Fatalf("reread %q, want FANNED_OUT_KEY", name)
	}
	const want = `level=INFO msg="` + ReadMessage + `" secret=FANNED_OUT_KEY sender=pod-b cause=` + CauseFanOut
	if line := testwait.Next(t, "the fan-out's read line", logs.Stream(), func(line string) bool {
		return strings.Contains(line, ReadMessage)
	}); line != want {
		t.Fatalf("the fan-out's read line is\n%s\nwant\n%s", line, want)
	}
}

// TestAPodDropsTheNotificationItSentItself pins the sender filter. Postgres delivers a
// notification to every session listening on the channel, including one the sending process
// holds, so a pod hears its own reread come back; running it again would be a second read of the
// secret store for nothing.
func TestAPodDropsTheNotificationItSentItself(t *testing.T) {
	st, refreshed := listener(t, "pod-a")
	own, other := Notifier(st.Pool, "pod-a"), Notifier(st.Pool, "pod-b")
	if err := own(context.Background(), "OWN_REREAD"); err != nil {
		t.Fatalf("notify as the listener's own sender: %v", err)
	}
	if err := other(context.Background(), "ANOTHER_PODS_REREAD"); err != nil {
		t.Fatalf("notify as another sender: %v", err)
	}
	if name := next(t, refreshed); name != "ANOTHER_PODS_REREAD" {
		t.Fatalf("reread %q, want ANOTHER_PODS_REREAD alone: the listener's own notification must be dropped", name)
	}
}

// TestAnUnreadablePayloadIsDroppedAndTheListenerGoesOn pins that a payload this build cannot read
// - anything another writer of the database sends on the channel - costs the listener nothing but
// the one line it logs.
func TestAnUnreadablePayloadIsDroppedAndTheListenerGoesOn(t *testing.T) {
	st, refreshed := listener(t, "pod-a")
	ctx := context.Background()
	for _, payload := range []string{"", "not json at all", `{"sender":"pod-b"}`} {
		if _, err := st.Pool.Exec(ctx, `select pg_notify($1, $2)`, Channel, payload); err != nil {
			t.Fatalf("send %q: %v", payload, err)
		}
	}
	if err := Notifier(st.Pool, "pod-b")(ctx, "AFTER_THE_BAD_ONES"); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if name := next(t, refreshed); name != "AFTER_THE_BAD_ONES" {
		t.Fatalf("reread %q, want AFTER_THE_BAD_ONES alone: an unreadable payload must be dropped", name)
	}
}
