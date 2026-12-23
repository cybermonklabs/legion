package bus

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A fixed-mode process that started over a store the cutover had not converted, and was cut off
// while something changed the selection bucket's sentinel, makes no consumer call at its reconnect
// until a read of the marker on the new connection says the store is still not converted: a
// sentinel it cannot read (the server's STREAM.INFO answer stored over it through a request's
// reply subject, the deep review's reproduction) keeps every call refused with ErrMarkerUnread and
// today's fixed name uncreated, and a done marker stops the process and creates nothing. The
// liveness row is a sentinel that still says not converted, which opens the gate again on the new
// connection.
//
// The rows that create s-<id> wait for the create through the shared wait (testwait.Until). The
// rows that create nothing register from the reconnect on until the reconnect hook's read of the
// marker has answered, the stop for the done marker and the failed read for the unreadable one,
// however late a loaded machine makes that read, and then read the gate: only a read of the marker
// opens it (ReadMarker, markerGate.openFor), so a gate shut once the hook's read has answered, with
// no read out (markerGate.reading), stays shut until a later read, which reads the same sentinel.
// The row's own calls, and its sentinel-changing helpers', are made under testnats.Context, which
// shows a deadline under -timeout 0 too, so neither the selection store's own five seconds
// (consumernames.KVStore) nor the bucket create's own bounds, which each arm for a context that
// shows none, ends one. The marker gate's reconnect hook reads under its run's context, which shows
// no deadline in either mode, so the row shows it one too (withShownHookDeadlines). A call that
// sent nothing because the session consumers' client read its connection down is made again once
// the connection is back (madeAgainOnceBack).
func TestAFixedModeReconnectMakesNoConsumerCallUntilItReadsTheMarker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// cutOff is what changes the sentinel while the process is cut off.
		cutOff func(t *testing.T, conn *natsgo.Conn)
		// created says whether the reconnect ends with today's fixed name on the server.
		created   bool
		converted bool
	}{
		{name: "the sentinel replaced by a STREAM.INFO answer", cutOff: storeStreamInfoOverTheSentinel},
		{name: "the cutover's done marker", cutOff: markTheCutoverDone, converted: true},
		{name: "liveness: a sentinel that still says not converted", cutOff: func(*testing.T, *natsgo.Conn) {}, created: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, uri := testnats.Start(t)
			ctx := testnats.Context(t)
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			if _, err := consumernames.CreateSessionBucket(ctx, admin, ConnRequester{Conn: admin}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
				t.Fatal(err)
			}
			owner, err := ConnectOwningStream([]string{uri}, AnsweredUnderAnyTimeout(t)...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(owner.Close)
			consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, AnsweredUnderAnyTimeout(t)...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(consumers.Close)
			converted := make(chan error, 16)
			withShownHookDeadlines(consumers.client, func() { consumers.GateOnMarker(func(err error) { converted <- err }) })
			if err := madeAgainOnceBack(ctx, func() error { return consumers.ReadMarker(ctx) }); err != nil {
				t.Fatalf("the start's read of a store the cutover has not converted = %v", err)
			}
			const before = "ses_before_the_cut"
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := consumers.Ensure(ctx, before, []string{contracts.LegacyAgentSubject(before)}, 0)
				return err
			}); err != nil {
				t.Fatalf("a registration after the start's read: %v", err)
			}

			tc.cutOff(t, admin)
			cut := consumers.client.Connection()
			reconnects := cut.Stats().Reconnects
			srv.Stop(t)
			srv.Start(t)
			awaitClientConnected(t, consumers.client, cut, reconnects)

			const probe = "ses_after_the_cut"
			subjects := []string{contracts.LegacyAgentSubject(probe)}
			var refusedUnread bool
			// register makes the probe's registration once, notes a refusal by the marker gate,
			// and reports what it answered and whether it created the probe's consumer.
			register := func() (string, bool) {
				var start SessionConsumerStart
				err := madeAgainOnceBack(ctx, func() (err error) {
					start, err = consumers.Ensure(ctx, probe, subjects, 0)
					return err
				})
				refusedUnread = refusedUnread || errors.Is(err, ErrMarkerUnread)
				return fmt.Sprintf("the registration answered %+v, %v", start, err), err == nil && start.Created
			}
			// stopped is the stop the reconnect reported, once it has.
			var stopped error
			if tc.created {
				testwait.Until(t, "a registration after the reconnect to create "+sessionConsumerPrefix+probe, register)
			} else {
				testwait.Until(t, "the reconnect hook's read of the marker to answer", func() (string, bool) {
					reading, created := register()
					var hookAnswered bool
					if tc.converted {
						select {
						case stopped = <-converted:
						default:
						}
						hookAnswered = stopped != nil
					} else {
						_, hookErr := consumers.client.HookStall()
						hookAnswered = errors.Is(hookErr, consumernames.ErrMalformedSentinel)
						reading = fmt.Sprintf("%s; the reconnect hooks' last error: %v", reading, hookErr)
					}
					return reading, created || hookAnswered
				})
				gate := consumers.client.marker.Load()
				gate.mu.Lock()
				open, out := gate.conn != nil, gate.reading != nil
				gate.mu.Unlock()
				if open || out {
					t.Fatalf("once the reconnect hook's read of the marker answered, the gate is open: %t, and a read of the marker is out: %t; want it shut with no read out, since only a read opens it", open, out)
				}
				register()
			}
			check := testnats.Connect(t, uri)
			t.Cleanup(check.Close)
			js, err := jetstream.New(check, testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			_, infoErr := js.Consumer(ctx, Stream, sessionConsumerPrefix+probe)
			if held := infoErr == nil; held != tc.created {
				t.Fatalf("after the reconnect the server holds %s%s: %t (%v); want %t", sessionConsumerPrefix, probe, held, infoErr, tc.created)
			}
			if !tc.created && !refusedUnread {
				t.Fatal("no call after the reconnect was refused by the marker gate")
			}
			if tc.converted {
				if !errors.Is(stopped, ErrConvertedStore) {
					t.Fatalf("the reconnect stopped the process: %v; want a stop %t", stopped, tc.converted)
				}
			} else {
				select {
				case err := <-converted:
					t.Fatalf("the reconnect stopped the process: %v; want a stop %t", err, tc.converted)
				default:
				}
			}
			if !tc.created && !tc.converted {
				if _, hookErr := consumers.client.HookStall(); hookErr == nil || !errors.Is(hookErr, consumernames.ErrMalformedSentinel) {
					t.Fatalf("the reconnect's marker read = %v; want it failed on the malformed sentinel, and retried", hookErr)
				}
			}
		})
	}
}

// A marker read that no server answers (no responders: here a server with no JetStream, where
// every API request meets none) is a failed read: the gate stays shut and the caller reads again.
// Only the stream's own not-found answer is no bucket. The control is a JetStream server with no
// bucket, whose read opens the gate.
func TestAMarkerReadNoServerAnswersKeepsTheGateShut(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		jetstream bool
	}{{"control: a JetStream server with no bucket", true}, {"a server no JetStream answers on", false}} {
		t.Run(tc.name, func(t *testing.T) {
			var uri string
			if tc.jetstream {
				_, uri = testnats.Start(t)
			} else {
				_, uri = testnats.StartConfig(t, "", nil, true)
			}
			client, err := Connect([]string{uri}, answered(t)...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.Close)
			client.GateOnMarker(nil)
			err = client.ReadMarker(testwait.Context(t))
			if tc.jetstream {
				if err != nil || client.MarkerUnread() != nil {
					t.Fatalf("control: the read with no bucket = %v, gate %v; want no marker and the gate open", err, client.MarkerUnread())
				}
				return
			}
			if err == nil || !errors.Is(err, natsgo.ErrNoResponders) {
				t.Fatalf("the read no server answered = %v; want a failed read wrapping nats.ErrNoResponders", err)
			}
			if !errors.Is(client.MarkerUnread(), ErrMarkerUnread) {
				t.Fatalf("the gate after a read no server answered = %v; want ErrMarkerUnread", client.MarkerUnread())
			}
		})
	}
}

// A registration's open of the marker gate (OpenMarker) answers at the end of its own budget while
// nats.go holds the connection's lock, rather than waiting for the lock: each read it makes of the
// connection's state, the gate's and the wait for the connection alike, goes through readWithin, so
// a read the lock holds counts as the gate shut, and the call answers ErrMarkerUnread with its
// context's error. The budget is a deadline on the real clock, which nothing the row holds stops.
//   - A reconnect's handshake: the hold keeps it until the row releases it
//     (HoldReconnectUntilEnded), and the call must answer within that attempt
//     (HandshakeHold.AnswersWithinAttempt). The disconnect has shut the gate, so the call's wait for
//     the connection is what the lock holds.
//   - A write on a connection that stays connected, whose gate is open (HoldWriteLockUnfrozen): the
//     gate's own read of the connection is what the lock holds, and the call answers while the lock
//     is still taken (RequireLockHeld).
//
// The control in each: once the lock is let go, the same call under a budget of the test's opens
// the gate, or finds it open.
func TestOpenMarkerAnswersAtItsBudgetWhileNATSHoldsTheConnectionLock(t *testing.T) {
	t.Parallel()
	const budget = 200 * time.Millisecond
	openWithin := func(consumers *SessionConsumers) error {
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		return consumers.OpenMarker(ctx)
	}
	// gated is a session consumers' connection through a handshake hold of its own, with its marker
	// gate open after the start's read.
	gated := func(t *testing.T) (*SessionConsumers, *testnats.HandshakeHold) {
		t.Helper()
		url := testnats.URL(t)
		admin := testnats.Connect(t, url)
		t.Cleanup(admin.Close)
		if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, ConnRequester{Conn: admin}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
			t.Fatal(err)
		}
		hold := testnats.StartHandshakeHold(t, url)
		consumers, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(consumers.Close)
		// nats.go's Close waits for the connection lock a held handshake holds, so the hold ends
		// before it (cleanups run last registered, first run).
		t.Cleanup(hold.Restore)
		t.Cleanup(hold.Release)
		consumers.GateOnMarker(nil)
		if err := consumers.ReadMarker(testwait.Context(t)); err != nil {
			t.Fatalf("the start's read of a store the cutover has not converted = %v", err)
		}
		return consumers, hold
	}
	atBudget := func(t *testing.T, err error, during string) {
		t.Helper()
		if !errors.Is(err, ErrMarkerUnread) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("the open of the gate during %s = %v; want ErrMarkerUnread at its budget's end", during, err)
		}
	}

	t.Run("a reconnect's held handshake", func(t *testing.T) {
		t.Parallel()
		consumers, hold := gated(t)
		conn := consumers.client.Connection()
		hold.HoldReconnectUntilEnded(t, conn)
		answers := hold.AnswersWithinAttempt(t, conn, "the registration's open of the marker gate", func() error { return openWithin(consumers) })
		atBudget(t, answers[0], "the held handshake")
		hold.Release()
		if err := consumers.OpenMarker(testwait.Context(t)); err != nil {
			t.Fatalf("control: the open of the gate once the hold is released = %v; want it open", err)
		}
	})

	t.Run("a write that holds the lock on a connected connection", func(t *testing.T) {
		t.Parallel()
		consumers, hold := gated(t)
		conn := consumers.client.Connection()
		release := hold.HoldWriteLockUnfrozen(t, conn)
		answered := make(chan error, 1)
		go func() { answered <- openWithin(consumers) }()
		atBudget(t, testwait.Receive(t, "the registration's open of the marker gate while a write holds the lock", answered), "the held write")
		testnats.RequireLockHeld(t, conn)
		release()
		if err := consumers.OpenMarker(testwait.Context(t)); err != nil {
			t.Fatalf("control: the open of the gate once the write let the lock go = %v; want it open", err)
		}
	})
}

// A consumer create published while the session consumers' connection is cut never reaches the
// server after the reconnect: the bus's connections hold no reconnect buffer (connect.go,
// options), so the publish fails at once, and nothing made under the old connection's marker read
// is sent on the new one, which no read has admitted. The gate is open before the cut. The
// connection watches its own consumer creates, which the server echoes back to it; nats.go sends
// that subscription again on the reconnect ahead of anything it had buffered, and the server hands
// the connection its own messages in the order it sent them, so a create sent at the reconnect
// comes back ahead of a marker the row publishes once the connection is up again.
func TestACreatePublishedWhileCutOffNeverReachesTheServerAfterTheReconnect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// durable takes the durable's connection, the listener's owning client, in place of the
		// session consumers'.
		durable bool
	}{
		{name: "the session consumers' connection"},
		{name: "the durable's connection", durable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, uri := testnats.Start(t)
			ctx := testnats.Context(t)
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			if _, err := consumernames.CreateSessionBucket(ctx, admin, ConnRequester{Conn: admin}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
				t.Fatal(err)
			}
			owner, err := ConnectOwningStream([]string{uri}, AnsweredUnderAnyTimeout(t)...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(owner.Close)
			consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, AnsweredUnderAnyTimeout(t)...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(consumers.Close)
			gated := consumers.client
			if tc.durable {
				gated = owner
			}
			gated.GateOnMarker(nil)
			if err := madeAgainOnceBack(ctx, func() error { return gated.ReadMarker(ctx) }); err != nil || gated.MarkerUnread() != nil {
				t.Fatalf("the start's read = %v, gate %v; want the gate open", err, gated.MarkerUnread())
			}
			conn := gated.Connection()
			creates, err := conn.SubscribeSync("$JS.API.CONSUMER.CREATE.>")
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}

			srv.Stop(t)
			testwait.Until(t, "the connection to see the server stop", func() (string, bool) {
				status := conn.Status()
				return fmt.Sprintf("status %v", status), status != natsgo.CONNECTED
			})
			const name = sessionConsumerPrefix + "ses_sent_while_cut_off"
			body := []byte(`{"stream_name":"` + Stream + `","config":{"durable_name":"` + name + `","ack_policy":"explicit","deliver_policy":"all","filter_subject":"notifications.agent.ses_sent_while_cut_off"},"action":"create"}`)
			publishErr := conn.Publish(consumerAPI("CREATE", name), body)
			srv.Start(t)
			testwait.Until(t, "the connection to connect again after the restart", func() (string, bool) {
				status := conn.Status()
				return fmt.Sprintf("status %v", status), status == natsgo.CONNECTED
			})
			if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatal(err)
			}

			// The marker names a stream the server does not have and carries no reply, so
			// nothing is created and nothing answers it.
			marker := "$JS.API.CONSUMER.CREATE.MARK_" + strings.TrimPrefix(natsgo.NewInbox(), natsgo.InboxPrefix)
			if err := conn.Publish(marker, nil); err != nil {
				t.Fatal(err)
			}
			sent := false
			for {
				echo, err := creates.NextMsg(testwait.UntilGiveUp(t))
				if err != nil {
					if errors.Is(err, natsgo.ErrTimeout) {
						testwait.NoteGaveUp(t)
					}
					t.Fatalf("the marker published once the connection was up again did not come back to it: %v", err)
				}
				if echo.Subject == marker {
					break
				}
				sent = sent || echo.Subject == consumerAPI("CREATE", name)
			}
			if !errors.Is(publishErr, natsgo.ErrReconnectBufExceeded) || sent {
				t.Fatalf("the publish while cut off answered %v and the connection sent it after the reconnect: %t; want it refused at once and never sent", publishErr, sent)
			}
			check := testnats.Connect(t, uri)
			t.Cleanup(check.Close)
			js, err := jetstream.New(check, testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := js.Consumer(ctx, Stream, name); err == nil {
				t.Fatalf("the server holds %s, which only the create published while cut off makes", name)
			}
		})
	}
}

// storeStreamInfoOverTheSentinel has the server store its STREAM.INFO answer for the selection
// bucket's stream under the sentinel's key, through a request's reply subject, and waits through
// the shared wait (testwait.Until) until the sentinel reads as malformed, each read made under
// testnats.Context, which shows a deadline under -timeout 0 too, and not the five seconds the store
// gives a read whose context shows none.
func storeStreamInfoOverTheSentinel(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	if err := conn.PublishRequest("$JS.API.STREAM.INFO.KV_"+consumernames.SessionBucket, "$KV."+consumernames.SessionBucket+"."+consumernames.SentinelKey, nil); err != nil {
		t.Fatal(err)
	}
	ctx := testnats.Context(t)
	store := consumernames.NewKVStore(ConnRequester{Conn: conn})
	testwait.Until(t, "the stored answer to make the sentinel unreadable", func() (string, bool) {
		_, err := store.State(ctx)
		return fmt.Sprintf("the read answered %v", err), errors.Is(err, consumernames.ErrMalformedSentinel) && strings.Contains(err.Error(), "unknown field")
	})
}

// markTheCutoverDone writes the selection bucket's sentinel with the cutover's done marker, as the
// cutover's convert does, under testnats.Context, which shows a deadline under -timeout 0 too, so
// the store's read and write take it in place of their own five seconds, on a JetStream handle
// that takes testnats.RequestTimeout.
func markTheCutoverDone(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	ctx := testnats.Context(t)
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatal(err)
	}
	kv, err := js.KeyValue(ctx, consumernames.SessionBucket)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := kv.Get(ctx, consumernames.SentinelKey)
	if err != nil {
		t.Fatal(err)
	}
	store := consumernames.NewKVStore(ConnRequester{Conn: conn})
	state, err := store.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.Cutover = consumernames.CutoverDone
	if _, err := store.WriteSentinel(ctx, state, entry.Revision()); err != nil {
		t.Fatal(err)
	}
}

// withShownHookDeadlines runs register, which adds reconnect hooks to c, and has each hook it added
// see its run's context as clock.WithShownDeadline shows it. The run's context (whileConnected)
// reports no deadline in either mode, and the selection store gives a read whose context reports
// none five seconds of its own (consumernames.KVStore), so GateOnMarker's hook would fail a read a
// correct server answers later than that. The view arms no timer and keeps the run's cancellation
// and values, so the hook still ends when its connection leaves CONNECTED. It holds rewatchMu from
// before register to after the wrap: every run of the hooks clones them under that lock (rewatch,
// runReconnectHooks), so none runs a hook register added before it is wrapped. That is rewatch's
// order, rewatchMu before reconnectHooksMu, and register's adds take reconnectHooksMu alone.
func withShownHookDeadlines(c *Client, register func()) {
	c.rewatchMu.Lock()
	defer c.rewatchMu.Unlock()
	c.reconnectHooksMu.Lock()
	before := len(c.reconnectHooks)
	c.reconnectHooksMu.Unlock()
	register()
	c.reconnectHooksMu.Lock()
	defer c.reconnectHooksMu.Unlock()
	for i := before; i < len(c.reconnectHooks); i++ {
		hook := c.reconnectHooks[i]
		c.reconnectHooks[i] = func(ctx context.Context, conn *natsgo.Conn) error {
			shown, release := clock.WithShownDeadline(ctx)
			defer release()
			return hook(shown, conn)
		}
	}
}

// awaitClientConnected waits until client's connection is up again after a restart and answers
// JetStream: cut is the connection the client held before the server stopped, which had
// reconnected reconnects times by then. A CONNECTED status alone is not that fact: cut still
// reports it until nats.go reads the relay's EOF, and a request sent on it meanwhile is never
// answered, so the call that sent it waits out its whole bound. So the wait ends once the client's
// connection is either another one, which the client dialled to replace cut once it closed, or cut
// with its count risen; that connection is CONNECTED and answers a flush (connectedAgain); and an
// account info request on it is answered. It waits through the shared wait (testwait.Until), each
// account info request made under the shared wait's context (testwait.Context), so a loaded
// machine only makes the reconnect come later.
func awaitClientConnected(t *testing.T, client *Client, cut *natsgo.Conn, reconnects uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Until(t, "the client to connect again after the restart and answer JetStream", func() (string, bool) {
		conn := client.Connection()
		if conn == nil {
			return "no connection", false
		}
		least := reconnects + 1
		if conn != cut {
			// A connection dialled to replace cut counts its reconnects from 0.
			least = 0
		}
		reading, back := connectedAgain(conn, least)
		if !back {
			return reading, false
		}
		if _, err := client.JS().AccountInfo(natsgo.Context(ctx)); err != nil {
			return fmt.Sprintf("%s, account info: %v", reading, err), false
		}
		return reading, true
	})
}
