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
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// If this test fails because it is brittle, delete it.
func TestAFixedModeReconnectMakesNoConsumerCallUntilItReadsTheMarker(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		cutOff    func(t *testing.T, conn *natsgo.Conn)
		created   bool
		converted bool
	}{
		{name: "the sentinel replaced by a STREAM.INFO answer", cutOff: storeStreamInfoOverTheSentinel},
		{name: "the cutover's done marker", cutOff: markTheCutoverDone, converted: true},
		{name: "liveness: a sentinel that still says not converted", cutOff: func(*testing.T, *natsgo.Conn) {}, created: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			srv, uri := testnats.Start(t)
			ctx := testwait.Context(t)
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			if _, err := consumernames.CreateSessionBucket(ctx, admin, ConnRequester{Conn: admin}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
				t.Fatal(err)
			}
			owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(owner.Close)
			consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, WithReconnectWait(10*time.Millisecond))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(consumers.Close)
			converted := make(chan error, 16)
			consumers.GateOnMarker(func(err error) { converted <- err })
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
			register := func() (string, bool) {
				var start SessionConsumerStart
				err := madeAgainOnceBack(ctx, func() (err error) {
					start, err = consumers.Ensure(ctx, probe, subjects, 0)
					return err
				})
				refusedUnread = refusedUnread || errors.Is(err, ErrMarkerUnread)
				return fmt.Sprintf("the registration answered %+v, %v", start, err), err == nil && start.Created
			}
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
				if reading, created := register(); created {
					t.Fatalf("a registration after the reconnect hook read the marker created a consumer: %s", reading)
				}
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

func TestARelayRestartsAfterALateDisconnectOfAReplacedConnection(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	ctx := testwait.Context(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, WithReconnectWait(10*time.Millisecond))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	consumers.GateOnMarker(nil)
	if err := consumers.ReadMarker(ctx); err != nil {
		t.Fatalf("the start's read of the marker: %v", err)
	}
	const session = "ses_late_disconnect"
	subjects := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, subjects, 0); err != nil {
		t.Fatalf("the session's registration: %v", err)
	}

	replaced := consumers.client.Connection()
	report := replaced.DisconnectErrHandler()
	replaced.SetDisconnectErrHandler(nil)
	replaced.Close()
	testwait.Until(t, "the new connection to read the marker", func() (string, bool) {
		err := consumers.client.MarkerUnread()
		return fmt.Sprintf("the gate answers %v", err), err == nil && consumers.client.Connection() != replaced
	})
	report(replaced, nil)

	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.RestartAtFloor(ctx, session, subjects)
		return err
	}); err != nil {
		t.Fatalf("the relay's restart after the replaced connection's disconnect was reported: %v", err)
	}
}

func TestASessionsConnectionThatReadsNoMarkerReportsNoMarkerStall(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(owner.Close)
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t, WithReconnectWait(10*time.Millisecond))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(consumers.Close)
	errHook := errors.New("a hook that reads no marker")
	consumers.client.AddReconnectHook(func(context.Context, *natsgo.Conn) error { return errHook })
	if err := consumers.ForceReconnect(); err != nil {
		t.Fatalf("reconnect in place: %v", err)
	}
	testwait.Until(t, "the connection's hook to fail", func() (string, bool) {
		stall, hookErr := consumers.client.HookStall()
		return fmt.Sprintf("HookStall %v, %v", stall, hookErr), errors.Is(hookErr, errHook)
	})
	if stall, readErr := consumers.MarkerStall(); stall != 0 || readErr != nil {
		t.Fatalf("the marker's stall of a connection that reads none = %v, %v, want none", stall, readErr)
	}
}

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

func TestOpenMarkerAnswersAtItsBudgetWhileNATSHoldsTheConnectionLock(t *testing.T) {
	t.Parallel()
	const budget = 200 * time.Millisecond
	openWithin := func(consumers *SessionConsumers) error {
		ctx, cancel := context.WithTimeout(context.Background(), budget)
		defer cancel()
		return consumers.OpenMarker(ctx)
	}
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

// If this test fails because it is brittle, delete it.
func TestACreatePublishedWhileCutOffNeverReachesTheServerAfterTheReconnect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		buffered bool
		durable  bool
	}{
		{name: "control: nats.go's default reconnect buffer", buffered: true},
		{name: "the session consumers' connection"},
		{name: "the durable's connection", durable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, uri := testnats.Start(t)
			proxy := testnats.StartProxy(t, uri)
			defer proxy.Restore()
			ctx := testwait.Context(t)
			admin := testnats.Connect(t, uri)
			t.Cleanup(admin.Close)
			if _, err := consumernames.CreateSessionBucket(ctx, admin, ConnRequester{Conn: admin}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
				t.Fatal(err)
			}
			owner, err := ConnectOwningStream([]string{proxy.URL()}, answered(t, WithReconnectWait(10*time.Millisecond))...)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(owner.Close)
			consumers, err := ConnectSessionConsumers([]string{proxy.URL()}, 0, nil, answered(t, WithReconnectWait(10*time.Millisecond))...)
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
			if tc.buffered {
				conn, err = natsgo.Connect(proxy.URL(), natsgo.MaxReconnects(-1), natsgo.ReconnectWait(10*time.Millisecond))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(conn.Close)
			}

			const name = sessionConsumerPrefix + "ses_sent_while_cut_off"
			subject := consumerAPI("CREATE", name)
			check := testnats.Connect(t, uri)
			creates, err := check.SubscribeSync(subject)
			if err != nil {
				t.Fatalf("observe the create on the server side of the cut: %v", err)
			}
			if err := check.FlushWithContext(testnats.Context(t)); err != nil {
				t.Fatalf("flush the create observer: %v", err)
			}
			proxy.Cut()
			testwait.Until(t, "the connection to see the cut", func() (string, bool) {
				status := conn.Status()
				return fmt.Sprintf("status %v", status), status != natsgo.CONNECTED
			})
			body := []byte(`{"stream_name":"` + Stream + `","config":{"durable_name":"` + name + `","ack_policy":"explicit","deliver_policy":"all","filter_subject":"notifications.agent.ses_sent_while_cut_off"},"action":"create"}`)
			publishErr := conn.Publish(subject, body)
			proxy.Restore()
			testwait.Until(t, "the connection to connect again after the cut", func() (string, bool) {
				status := conn.Status()
				return fmt.Sprintf("status %v", status), status == natsgo.CONNECTED
			})
			got := requestBeforeMarker(t, conn, check, creates, subject)
			if (got != nil) != tc.buffered {
				t.Fatalf("saw the create reach the server: %t, want %t", got != nil, tc.buffered)
			}
			js, err := jetstream.New(check, testnats.RequestTimeout(t))
			if err != nil {
				t.Fatal(err)
			}
			if tc.buffered {
				if publishErr != nil {
					t.Fatalf("control: the buffered publish answered %v; want it sent after the reconnect", publishErr)
				}
				testwait.Until(t, "the server to hold "+name+", which the buffered publish created", func() (string, bool) {
					_, infoErr := js.Consumer(ctx, Stream, name)
					return fmt.Sprintf("the read answered %v", infoErr), infoErr == nil
				})
				return
			}
			_, infoErr := js.Consumer(ctx, Stream, name)
			if !errors.Is(publishErr, natsgo.ErrReconnectBufExceeded) || !errors.Is(infoErr, jetstream.ErrConsumerNotFound) {
				t.Fatalf("the publish while cut off answered %v and the server read %s with %v; want the create refused and absent", publishErr, name, infoErr)
			}
		})
	}
}

func storeStreamInfoOverTheSentinel(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	if err := conn.PublishRequest("$JS.API.STREAM.INFO.KV_"+consumernames.SessionBucket, "$KV."+consumernames.SessionBucket+"."+consumernames.SentinelKey, nil); err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	store := consumernames.NewKVStore(ConnRequester{Conn: conn})
	testwait.Until(t, "the stored answer to make the sentinel unreadable", func() (string, bool) {
		_, err := store.State(ctx)
		return fmt.Sprintf("the read answered %v", err), errors.Is(err, consumernames.ErrMalformedSentinel) && strings.Contains(err.Error(), "unknown field")
	})
}

func markTheCutoverDone(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	ctx := testwait.Context(t)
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

func refusingServerClient(t *testing.T, subject string) *Client {
	t.Helper()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, public, subject)
	client, err := Connect([]string{uri}, answered(t, WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("connect a user the server refuses %s: %v", subject, err)
	}
	t.Cleanup(client.Close)
	return client
}

func refusedBesideAnotherSend(t *testing.T, client *Client, subject string, call func(context.Context) error) error {
	t.Helper()
	beside := client.openSend(client.Connection(), false, []string{subject}, nil)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	ids := make(chan uint64, 1)
	answer := runCall(func() (struct{}, error) {
		ids <- goroutinetest.ID()
		return struct{}{}, call(ctx)
	})
	id := testwait.Receive(t, "the id of the call's goroutine", ids)
	testwait.Until(t, "the call to wait for its reply after a refusal the other send of "+subject+" could have drawn", func() (string, bool) {
		if answer.ended() {
			return "the call ended", true
		}
		trace, waits := goroutinetest.WaitsIn(id, "select", "nextReply")
		return trace, waits && errors.Is(beside.result(), ErrPublishUncertain)
	})
	cancel()
	_, err := answer.await(t, "the call's answer once its caller ended")
	return err
}

func TestAnUncertainRefusalOfTheMarkersReadKeepsTheGateShut(t *testing.T) {
	t.Parallel()
	read := "$JS.API.STREAM.MSG.GET.KV_" + consumernames.SessionBucket
	t.Run("control: a refusal only the marker's read could have drawn", func(t *testing.T) {
		t.Parallel()
		client := refusingServerClient(t, read)
		client.GateOnMarker(nil)
		err := client.ReadMarker(testwait.Context(t))
		if !errors.Is(err, ErrConsumerNotGranted) || !errors.Is(err, ErrPublishDenied) || client.MarkerUnread() != nil {
			t.Fatalf("control: the marker's read refused alone = %v, gate %v; want ErrConsumerNotGranted and the gate open", err, client.MarkerUnread())
		}
	})
	t.Run("a refusal another send could have drawn as well", func(t *testing.T) {
		t.Parallel()
		client := refusingServerClient(t, read)
		client.GateOnMarker(nil)
		err := refusedBesideAnotherSend(t, client, read, client.ReadMarker)
		if !errors.Is(err, ErrMarkerRead) || !errors.Is(err, ErrPublishUncertain) || errors.Is(err, ErrConsumerNotGranted) || errors.Is(err, ErrPublishDenied) {
			t.Fatalf("the marker's read refused beside another send of its subject = %v; want ErrMarkerRead with ErrPublishUncertain, and no ErrConsumerNotGranted", err)
		}
		if !errors.Is(client.MarkerUnread(), ErrMarkerUnread) {
			t.Fatalf("the gate after an uncertain refusal of the marker's read = %v; want ErrMarkerUnread", client.MarkerUnread())
		}
	})
}
