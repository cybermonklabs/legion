package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A fixed-mode process that started over a store the cutover had not converted, and was cut off
// while something changed the selection bucket's sentinel, makes no consumer call at its reconnect
// until a read of the marker on the new connection says the store is still not converted: a
// sentinel it cannot read (the server's STREAM.INFO answer stored over it through a request's
// reply subject, the deep review's reproduction) keeps every call refused with ErrMarkerUnread,
// through each of the recovery's retries of the failed read, and today's fixed name uncreated, and
// a done marker stops the process and creates nothing. The control is today's reconnect check (the
// hook alone, gating nothing), under which the same reconnect over the unreadable sentinel creates
// s-<id>; the liveness row is a sentinel that still says not converted, which opens the gate again
// on the new connection.
func TestAFixedModeReconnectMakesNoConsumerCallUntilItReadsTheMarker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// gate installs the marker gate; false runs today's reconnect check instead.
		gate bool
		// cutOff is what changes the sentinel while the process is cut off.
		cutOff func(t *testing.T, conn *natsgo.Conn)
		// created says whether the reconnect ends with today's fixed name on the server.
		created   bool
		converted bool
	}{
		{name: "control: today's check, the sentinel replaced by a STREAM.INFO answer", cutOff: storeStreamInfoOverTheSentinel, created: true},
		{name: "the sentinel replaced by a STREAM.INFO answer", gate: true, cutOff: storeStreamInfoOverTheSentinel},
		{name: "the cutover's done marker", gate: true, cutOff: markTheCutoverDone, converted: true},
		{name: "liveness: a sentinel that still says not converted", gate: true, cutOff: func(*testing.T, *natsgo.Conn) {}, created: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, uri := testnats.Start(t)
			ctx, _ := clock.WithShownDeadline(testwait.Context(t))
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			if _, err := consumernames.CreateSessionBucket(ctx, admin, 1, consumernames.StoreState{Boundary: 1}); err != nil {
				t.Fatal(err)
			}
			owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { closeClient(t, owner) })
			options := []ConnectOption{WithReconnectWait(shortReconnectWait)}
			// The row whose gate stays shut holds the client's clock although its server restarts,
			// because the row steps on that clock the recovery's back-offs between retries of the
			// failed marker read (recoverUntilHealthy); movedAtTheGiveUp ends any other wait on it
			// at the shared give-up.
			held := time.Now()
			var fake *clocktest.Fake
			if tc.gate && !tc.created && !tc.converted {
				fake = movedAtTheGiveUp(t, clocktest.New(held))
				options = append(options, WithClock(fake))
			}
			consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, options...)...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { closeClient(t, consumers.client) })
			converted := make(chan error, 16)
			if tc.gate {
				consumers.GateOnMarker(func(err error) { converted <- err })
			} else {
				todaysReconnectCheck(consumers, func(err error) { converted <- err })
			}
			if err := consumers.ReadMarker(ctx); err != nil {
				t.Fatalf("the start's read of a store the cutover has not converted = %v", err)
			}
			const before = "ses_before_the_cut"
			if _, err := consumers.Ensure(ctx, before, []string{contracts.LegacyAgentSubject(before)}, 0); err != nil {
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
			switch {
			case tc.created:
				testwait.Until(t, "a registration of "+probe+" after the reconnect", func() (error, bool) {
					_, err := consumers.Ensure(ctx, probe, subjects, 0)
					// A create whose reply was lost can be kept on the next call.
					return err, err == nil
				})
			case tc.converted:
				err := testwait.Receive(t, "the stop of a reconnect over the done marker", converted)
				if !errors.Is(err, ErrConvertedStore) {
					t.Fatalf("the reconnect stopped the process: %v; want ErrConvertedStore", err)
				}
			default:
				testwait.Until(t, "the reconnect's marker read to fail on the malformed sentinel", func() (error, bool) {
					_, err := consumers.client.HookStall()
					return err, errors.Is(err, consumernames.ErrMalformedSentinel)
				})
				// The recovery runs the failed read again at once, then after each back-off on the
				// held clock, doubling from recoveryFirstBackoff; only a failed retry arms the next
				// back-off, so each armed back-off is the fact that the retry before it failed.
				end := held
				for retry, backoff := range []time.Duration{recoveryFirstBackoff, 2 * recoveryFirstBackoff, 4 * recoveryFirstBackoff} {
					if retry > 0 {
						fake.Set(end)
					}
					end = end.Add(backoff)
					armed := untilOrEnded(t, fmt.Sprintf("a failed retry of the marker read to arm the back-off ending at %v on the held clock", end.Sub(held)), func() bool {
						_, err := consumers.client.HookStall()
						return err == nil
					}, func() bool { return slices.ContainsFunc(fake.Armed(), end.Equal) })
					if !armed {
						t.Fatalf("retry %d of the reconnect's marker read succeeded over the malformed sentinel", retry+1)
					}
					if _, err := consumers.client.HookStall(); !errors.Is(err, consumernames.ErrMalformedSentinel) {
						t.Fatalf("retry %d of the reconnect's marker read = %v; want it failed on the malformed sentinel", retry+1, err)
					}
					if _, err := consumers.Ensure(ctx, probe, subjects, 0); !errors.Is(err, ErrMarkerUnread) {
						t.Fatalf("the call after retry %d of the reconnect's marker read = %v; want ErrMarkerUnread", retry+1, err)
					}
				}
			}
			if tc.gate && !tc.created {
				// Neither the unchanged malformed sentinel nor the done marker can open the
				// gate. ErrMarkerUnread refuses this call unsent, not just for a quiet span.
				if _, err := consumers.Ensure(ctx, probe, subjects, 0); !errors.Is(err, ErrMarkerUnread) {
					t.Fatalf("the call after the reconnect = %v; want ErrMarkerUnread", err)
				}
			}
			check := testnats.Connect(t, uri)
			t.Cleanup(check.Close)
			js, err := jetstream.New(check, testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			_, infoErr := js.Consumer(ctx, Stream, sessionConsumerPrefix+probe)
			if infoErr != nil && (tc.created || !errors.Is(infoErr, jetstream.ErrConsumerNotFound)) {
				t.Fatalf("read consumer %s%s after the reconnect: %v", sessionConsumerPrefix, probe, infoErr)
			}
			if held := infoErr == nil; held != tc.created {
				t.Fatalf("after the reconnect the server holds %s%s: %t (%v); want %t", sessionConsumerPrefix, probe, held, infoErr, tc.created)
			}
			if !tc.converted {
				// The admitted registration or failed hook read above is the later fact:
				// neither path calls converted after returning its result.
				select {
				case err := <-converted:
					t.Fatalf("the reconnect stopped the process without a done marker: %v", err)
				default:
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
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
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
			t.Cleanup(func() { closeClient(t, client) })
			client.GateOnMarker(nil)
			err = client.ReadMarker(ctx)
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

// A consumer create published while the session consumers' connection is cut never reaches the
// server after the reconnect: the bus's connections hold no reconnect buffer (connect.go,
// options), so the publish fails at once, and nothing made under the old connection's marker read
// is sent on the new one, which no read has admitted. The gate is open before the cut. The control
// is a connection with nats.go's default reconnect buffer, which holds the same publish and sends
// it once the server is back, creating the consumer.
func TestACreatePublishedWhileCutOffNeverReachesTheServerAfterTheReconnect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		buffered bool
		// durable takes the durable's connection, the listener's owning client, in place of the
		// session consumers'.
		durable bool
	}{
		{name: "control: nats.go's default reconnect buffer", buffered: true},
		{name: "the session consumers' connection"},
		{name: "the durable's connection", durable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv, uri := testnats.Start(t)
			ctx, _ := clock.WithShownDeadline(testwait.Context(t))
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			if _, err := consumernames.CreateSessionBucket(ctx, admin, 1, consumernames.StoreState{Boundary: 1}); err != nil {
				t.Fatal(err)
			}
			owner, err := ConnectOwningStream([]string{uri}, answered(t, WithReconnectWait(shortReconnectWait))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { closeClient(t, owner) })
			consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, WithReconnectWait(shortReconnectWait))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { closeClient(t, consumers.client) })
			gated := consumers.client
			if tc.durable {
				gated = owner
			}
			gated.GateOnMarker(nil)
			if err := gated.ReadMarker(ctx); err != nil || gated.MarkerUnread() != nil {
				t.Fatalf("the start's read = %v, gate %v; want the gate open", err, gated.MarkerUnread())
			}
			conn := gated.Connection()
			if tc.buffered {
				conn, err = natsgo.Connect(uri, natsgo.Timeout(testwait.UntilGiveUp(t)), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(100*time.Millisecond))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(conn.Close)
			}
			echo, err := conn.SubscribeSync("$JS.API.CONSUMER.CREATE." + Stream + ".>")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = echo.Unsubscribe() })
			if err := conn.FlushWithContext(ctx); err != nil {
				t.Fatal(err)
			}

			reconnects := conn.Stats().Reconnects
			srv.Stop(t)
			testwait.Until(t, "the connection to see the server stop", func() (natsgo.Status, bool) {
				status := conn.Status()
				return status, status != natsgo.CONNECTED
			})
			const name = sessionConsumerPrefix + "ses_sent_while_cut_off"
			body := []byte(`{"stream_name":"` + Stream + `","config":{"durable_name":"` + name + `","ack_policy":"explicit","deliver_policy":"all","filter_subject":"notifications.agent.ses_sent_while_cut_off"},"action":"create"}`)
			publishErr := conn.Publish(consumerAPI("CREATE", name), body)
			srv.Start(t)
			testwait.Until(t, "the connection to reconnect and answer a flush", func() (string, bool) {
				return markerConnectionAgain(ctx, conn, reconnects+1)
			})

			// nats.go v1.55.0 doReconnect resends subscriptions before flushing its
			// reconnect buffer. On this one connection the buffered create must therefore
			// echo before this later marker, not after it. Bus connections keep echo on.
			const marker = sessionConsumerPrefix + "ses_after_the_buffer"
			if err := conn.Publish(consumerAPI("CREATE", marker), nil); err != nil {
				t.Fatal(err)
			}
			var sent bool
			for {
				msg, err := echo.NextMsgWithContext(ctx)
				if err != nil {
					t.Fatalf("read the create marker after the reconnect: %v", err)
				}
				if msg.Subject == consumerAPI("CREATE", marker) {
					break
				}
				sent = sent || msg.Subject == consumerAPI("CREATE", name)
			}

			check := testnats.Connect(t, uri)
			t.Cleanup(check.Close)
			js, err := jetstream.New(check, testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			if tc.buffered {
				if publishErr != nil || !sent {
					t.Fatalf("control: the buffered publish answered %v, echoed before the marker %t; want it sent after the reconnect", publishErr, sent)
				}
				testwait.Until(t, "the server to hold the buffered consumer "+name, func() (error, bool) {
					_, err := js.Consumer(ctx, Stream, name)
					return err, err == nil
				})
				return
			}
			_, infoErr := js.Consumer(ctx, Stream, name)
			if !errors.Is(publishErr, natsgo.ErrReconnectBufExceeded) || sent || !errors.Is(infoErr, jetstream.ErrConsumerNotFound) {
				t.Fatalf("the publish while cut off answered %v, echoed before the marker %t, server read %v; want it refused at once and never sent", publishErr, sent, infoErr)
			}
		})
	}
}

// todaysReconnectCheck is the fixed mode's reconnect check as it stood before the marker gate
// (WatchConversion at 300bee77fd): each connection reads the marker and calls converted on done,
// and a failed read fails the hook's run, but no consumer call waits for any of it.
func todaysReconnectCheck(s *SessionConsumers, converted func(error)) {
	s.client.AddReconnectHook(func(ctx context.Context, _ *natsgo.Conn) error {
		// The hook's context ends with its connection and shows no deadline, so the shown view
		// keeps the selection store's own five-second wall timeout off this read.
		readCtx, _ := clock.WithShownDeadline(ctx)
		err := s.ReadMarker(readCtx)
		switch {
		case err == nil, errors.Is(err, ErrPublishDenied):
			return nil
		case errors.Is(err, ErrConvertedStore):
			converted(err)
			return nil
		}
		return err
	})
}

// storeStreamInfoOverTheSentinel has the server store its STREAM.INFO answer for the selection
// bucket's stream under the sentinel's key, through a request's reply subject, and waits until the
// sentinel reads as malformed.
func storeStreamInfoOverTheSentinel(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	if err := conn.PublishRequest("$JS.API.STREAM.INFO.KV_"+consumernames.SessionBucket, "$KV."+consumernames.SessionBucket+"."+consumernames.SentinelKey, nil); err != nil {
		t.Fatal(err)
	}
	store := consumernames.NewKVStore(consumernames.ConnRequester{Conn: conn})
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	testwait.Until(t, "the stored STREAM.INFO answer to make the sentinel malformed", func() (error, bool) {
		_, err := store.State(ctx)
		return err, errors.Is(err, consumernames.ErrMalformedSentinel) && strings.Contains(err.Error(), "unknown field")
	})
}

// markTheCutoverDone writes the selection bucket's sentinel with the cutover's done marker, as the
// cutover's convert does.
func markTheCutoverDone(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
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
	store := consumernames.NewKVStore(consumernames.ConnRequester{Conn: conn})
	state, err := store.State(ctx)
	if err != nil {
		t.Fatal(err)
	}
	state.Cutover = consumernames.CutoverDone
	if _, err := store.WriteSentinel(ctx, state, entry.Revision()); err != nil {
		t.Fatal(err)
	}
}

// awaitClientConnected waits until client's connection is up again after a restart and answers
// JetStream: cut is the connection the client held before the server stopped, which had
// reconnected reconnects times by then. A CONNECTED status alone is not that fact: cut still
// reports it until nats.go reads the relay's EOF, and a request sent on it meanwhile is never
// answered, so the call that sent it waits out its whole bound. So the wait ends once the client's
// connection is either another one, which the client dialled to replace cut once it closed, or cut
// with its count risen; that connection is CONNECTED and answers a context-aware flush
// (markerConnectionAgain); and an account info request on it is answered.
func awaitClientConnected(t *testing.T, client *Client, cut *natsgo.Conn, reconnects uint64) {
	t.Helper()
	ctx, _ := clock.WithShownDeadline(testwait.Context(t))
	testwait.Until(t, "the client to connect again and answer JetStream", func() (string, bool) {
		reading := "no connection"
		if conn := client.Connection(); conn != nil {
			least := reconnects + 1
			if conn != cut {
				// A connection dialled to replace cut counts its reconnects from 0.
				least = 0
			}
			var back bool
			if reading, back = markerConnectionAgain(ctx, conn, least); back {
				_, err := client.JS().AccountInfo(natsgo.Context(ctx))
				if err == nil {
					return reading, true
				}
				reading = fmt.Sprintf("%s, account info: %v", reading, err)
			}
		}
		return reading, false
	})
}

// markerConnectionAgain is connectedAgain's reconnect-count-before-status proof with a flush
// bounded by this test's context, rather than nats.go's fixed flush wait.
func markerConnectionAgain(ctx context.Context, conn *natsgo.Conn, least uint64) (string, bool) {
	reconnects := conn.Stats().Reconnects
	status := conn.Status()
	reading := fmt.Sprintf("status %v, %d reconnect(s) where it waits for %d", status, reconnects, least)
	if status != natsgo.CONNECTED || reconnects < least {
		return reading, false
	}
	if err := conn.FlushWithContext(ctx); err != nil {
		return fmt.Sprintf("%s, flush: %v", reading, err), false
	}
	return reading, true
}
