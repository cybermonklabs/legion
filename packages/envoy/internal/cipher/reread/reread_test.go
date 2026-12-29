package reread

import (
	"context"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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
		Dial:   st.Listener,
		Refresh: func(_ context.Context, name string) error {
			refreshed <- name
			return nil
		},
		OnConnected: sync.OnceFunc(func() { close(listening) }),
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); l.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the listener to return once its context ended", stopped)
	})

	testwait.Receive(t, "the listener to listen on its channel", listening)
	return st, refreshed
}

func next(t *testing.T, refreshed <-chan string) string {
	t.Helper()
	return testwait.Receive(t, "the next secret to be reread", refreshed)
}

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
