package main

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/reread"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheBrokerSharesOneListenerForPolicyAndRereads: the broker's policyListener holds one LISTEN
// connection, whose one statement names both the reread fan-out's channel and the policy head's,
// and its callbacks never wait on a reread: while a peer's reread is held in its worker, a head
// hint still wakes the head follower, and the held reread runs once released. The named reverts: a
// second listener for either channel makes two LISTEN connections; a reread run on the hub's own
// goroutine holds the head hint behind it.
func TestTheBrokerSharesOneListenerForPolicyAndRereads(t *testing.T) {
	t.Parallel()
	st := storetest.Open(t)
	rereads, release := make(chan string, 4), make(chan struct{})
	refresh := func(ctx context.Context, name string) error {
		rereads <- name
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil
	}
	hints, connected := make(chan struct{}, 8), make(chan struct{}, 1)
	headChanged := func() {
		select {
		case hints <- struct{}{}:
		default:
		}
	}
	onConnected := func() {
		select {
		case connected <- struct{}{}:
		default:
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	hub := policyListener(ctx, st.Listener, "this-pod", refresh, headChanged, onConnected)
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		hub.Run(ctx)
	}()
	t.Cleanup(func() {
		select {
		case <-release:
		default:
			close(release)
		}
		cancel()
		testwait.Receive(t, "the broker's listener hub to stop", ran)
	})
	testwait.Receive(t, "the first LISTEN", connected)
	testwait.Receive(t, "the head follower's wake at the first LISTEN", hints)
	var listeners int
	var statement string
	if err := st.Pool.QueryRow(t.Context(), `select count(*), coalesce(min(query), '') from pg_stat_activity
		where datname=current_database() and pid <> pg_backend_pid() and query like 'listen %'`).Scan(&listeners, &statement); err != nil {
		t.Fatal(err)
	}
	if listeners != 1 || !strings.Contains(statement, reread.Channel) || !strings.Contains(statement, policyrev.HeadChangedChannel) {
		t.Fatalf("the database holds %d LISTEN connections, the first listening by %q; want one naming both %s and %s", listeners, statement, reread.Channel, policyrev.HeadChangedChannel)
	}
	if err := reread.Notifier(st.Pool, "another-pod")(t.Context(), "HELD_KEY"); err != nil {
		t.Fatal(err)
	}
	if name := testwait.Receive(t, "the peer's reread to start in the worker", rereads); name != "HELD_KEY" {
		t.Fatalf("the worker rereads %q; want HELD_KEY", name)
	}
	if _, err := st.Pool.Exec(t.Context(), `select pg_notify($1, '')`, policyrev.HeadChangedChannel); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the head hint while the reread is held", hints)
	close(release)
	if err := reread.Notifier(st.Pool, "another-pod")(t.Context(), "NEXT_KEY"); err != nil {
		t.Fatal(err)
	}
	if name := testwait.Receive(t, "the next reread after the held one", rereads); name != "NEXT_KEY" {
		t.Fatalf("the worker rereads %q next; want NEXT_KEY", name)
	}
}
