package entitlement_test

import (
	"context"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/entitlement"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A notification that must not reach the reread function is proved dropped by order rather than
// by a wait: each is sent before a good one, and Postgres delivers to one listening session in the
// order the sends committed, so the good one arriving proves the earlier one was handled.

// listener opens a store on an empty database of its own (the fan-out reads no table, and a
// Postgres channel is database-wide, so a database of its own hears no other test's sends) and
// runs an entitlement reread listener on it under sender, answering that store and the channel its
// Reread reports each group on.
func listener(t *testing.T, sender string) (*store.Store, <-chan string) {
	t.Helper()
	st, err := store.Open(context.Background(), storetest.DatabaseURL(t))
	if err != nil {
		t.Fatalf("open the test database: %v", err)
	}
	t.Cleanup(st.Close)

	reread := make(chan string, 4)
	listening := make(chan struct{})
	l := &entitlement.Listener{
		Sender:      sender,
		Dial:        st.Listener,
		Reread:      func(_ context.Context, group string) { reread <- group },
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
	return st, reread
}

// TestARereadAnotherProcessAnnouncedRunsHere: a group one broker process announces reaches the
// listener another process runs on the same database, which runs its Reread for that group.
func TestARereadAnotherProcessAnnouncedRunsHere(t *testing.T) {
	t.Parallel()
	st, reread := listener(t, "pod-a")
	if err := entitlement.Notifier(st.Pool, "pod-b")(testwait.Context(t), trial); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if group := testwait.Receive(t, "the group to be reread", reread); group != trial {
		t.Fatalf("reread %q, want %s", group, trial)
	}
}

// TestAProcessDropsTheRereadItAnnouncedItself: Postgres delivers a notification to the sending
// process's own listening session too, and that process has read the group already.
func TestAProcessDropsTheRereadItAnnouncedItself(t *testing.T) {
	t.Parallel()
	st, reread := listener(t, "pod-a")
	if err := entitlement.Notifier(st.Pool, "pod-a")(testwait.Context(t), engineering); err != nil {
		t.Fatalf("notify as the listener's own sender: %v", err)
	}
	if err := entitlement.Notifier(st.Pool, "pod-b")(testwait.Context(t), trial); err != nil {
		t.Fatalf("notify as another sender: %v", err)
	}
	if group := testwait.Receive(t, "the next group to be reread", reread); group != trial {
		t.Fatalf("reread %q, want %s alone: the listener's own notification must be dropped", group, trial)
	}
}

// TestAnUnreadableRereadPayloadIsDropped: a payload this build cannot read, which any writer of
// the database can send on the channel, costs the listener nothing.
func TestAnUnreadableRereadPayloadIsDropped(t *testing.T) {
	t.Parallel()
	st, reread := listener(t, "pod-a")
	ctx := testwait.Context(t)
	for _, payload := range []string{"", "not json", `{"sender":"pod-b"}`} {
		if _, err := st.Pool.Exec(ctx, `select pg_notify($1, $2)`, entitlement.Channel, payload); err != nil {
			t.Fatalf("send %q: %v", payload, err)
		}
	}
	if err := entitlement.Notifier(st.Pool, "pod-b")(ctx, research); err != nil {
		t.Fatalf("notify: %v", err)
	}
	if group := testwait.Receive(t, "the group after the bad payloads to be reread", reread); group != research {
		t.Fatalf("reread %q, want %s alone: an unreadable payload must be dropped", group, research)
	}
}
