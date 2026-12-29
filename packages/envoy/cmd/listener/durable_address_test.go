package main

import (
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	addressMachine = "durable-address"
	addressPrefix  = "_INBOX_envoy.listener.durable-address.notifications."
)

type addressRig struct {
	mode       consumernames.Mode
	uri        string
	credential bus.ConnectOption
	durable    string
	before     *bus.Client
	js         natsgo.JetStreamContext
}

func newAddressRig(t *testing.T, mode consumernames.Mode) *addressRig {
	t.Helper()
	seed, public := testnats.User(t)
	grant := natsgrant.Listener(addressMachine, storeWords)
	server := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}})
	admin := testnats.Connect(t, server.AdminURL)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bus.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Cutover: consumernames.CutoverDone, Boundary: 1}); err != nil {
		t.Fatal(err)
	}
	r := &addressRig{mode: mode, uri: server.URL(), credential: bus.WithEnvironment(testnats.SeedOnly(seed)), durable: bus.ListenerDurable(addressMachine), js: js}
	r.before, err = bus.ConnectOwningStream([]string{r.uri}, bus.WithConsumerNames(mode), r.credential)
	if err != nil {
		t.Fatalf("connect as the listener of the release before: %v", err)
	}
	t.Cleanup(r.before.Close)
	return r
}

func (r *addressRig) listener(t *testing.T) *bus.Client {
	t.Helper()
	start := newNATSStart(listenerCredentialWait)
	start.extra = []bus.ConnectOption{r.credential}
	client, err := connectListenerBus(config.Service{MachineID: addressMachine, NATSURLs: []string{r.uri}, NATSReplicas: 1, ConsumerNames: r.mode}, nil, "durable-address-pod", start)
	if err != nil {
		t.Fatalf("connect as this release's listener: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func (r *addressRig) physical(t *testing.T) string {
	t.Helper()
	if r.mode == consumernames.ModeFixed {
		return r.durable
	}
	record, _, err := r.before.SelectionStore().Read(testwait.Context(t), consumernames.DurableKey(r.durable))
	if err != nil {
		t.Fatalf("read the record of %s: %v", r.durable, err)
	}
	return record.Current
}

func (r *addressRig) requireAddress(t *testing.T, physical, prefix string) {
	t.Helper()
	info, err := r.js.ConsumerInfo(bus.Stream, physical)
	if err != nil {
		t.Fatalf("read the durable %s: %v", physical, err)
	}
	if !strings.HasPrefix(info.Config.DeliverSubject, prefix) {
		t.Fatalf("the durable %s delivers to %s, want an address under %s", physical, info.Config.DeliverSubject, prefix)
	}
}

func (r *addressRig) store(t *testing.T, bodies ...string) {
	t.Helper()
	for _, body := range bodies {
		if _, err := r.js.Publish(contracts.LegacyAgentSubject("ses_durable_address"), []byte(body)); err != nil {
			t.Fatalf("store the message %s: %v", body, err)
		}
	}
}

func (r *addressRig) redeliverSoon(t *testing.T, physical string) {
	t.Helper()
	info, err := r.js.ConsumerInfo(bus.Stream, physical)
	if err != nil {
		t.Fatalf("read the durable %s: %v", physical, err)
	}
	info.Config.AckWait = time.Second
	if _, err := r.js.UpdateConsumer(bus.Stream, &info.Config); err != nil {
		t.Fatalf("shorten the wait for a confirmation of the durable %s: %v", physical, err)
	}
}

type taken struct {
	mu       sync.Mutex
	bodies   []string
	confirms func(body string) bool
}

func (k *taken) take(msg *natsgo.Msg) {
	body := string(msg.Data)
	if k.confirms(body) {
		_ = msg.Ack()
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if !slices.Contains(k.bodies, body) {
		k.bodies = append(k.bodies, body)
	}
}

func (k *taken) await(t *testing.T, who string, want ...string) {
	t.Helper()
	testwait.Until(t, who+" to have taken "+strings.Join(want, ", "), func() ([]string, bool) {
		k.mu.Lock()
		defer k.mu.Unlock()
		return slices.Clone(k.bodies), !slices.ContainsFunc(want, func(body string) bool { return !slices.Contains(k.bodies, body) })
	})
}

func (r *addressRig) awaitUnconfirmed(t *testing.T, physical string, want int) {
	t.Helper()
	testwait.Until(t, "the durable to have delivered every message, with those that nobody confirmed left", func() (string, bool) {
		info, err := r.js.ConsumerInfo(bus.Stream, physical)
		if err != nil {
			t.Fatalf("read the durable %s: %v", physical, err)
		}
		return "", info.NumPending == 0 && info.NumAckPending == want
	})
}

func onlyConfirmed(body string) bool { return strings.HasPrefix(body, "confirmed") }

func every(string) bool { return true }

func TestADurableOfTheReleaseBeforeMovesToTheListenersAddressAndLosesNoMessage(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, row := range []struct {
			name string
			runs bool
		}{{name: "the-listener-before-gone"}, {name: "the-listener-before-still-running", runs: true}} {
			t.Run(string(mode)+"/"+row.name, func(t *testing.T) {
				t.Parallel()
				r := newAddressRig(t, mode)
				before := &taken{confirms: onlyConfirmed}
				if _, err := startListenerSubscription(testwait.Context(t), r.before, r.durable, before.take, nil); err != nil {
					t.Fatalf("bind the durable as the listener of the release before: %v", err)
				}
				physical := r.physical(t)
				r.requireAddress(t, physical, "_INBOX.")
				r.store(t, "confirmed 1", "unconfirmed 1", "confirmed 2", "unconfirmed 2")
				before.await(t, "the listener of the release before", "confirmed 1", "unconfirmed 1", "confirmed 2", "unconfirmed 2")
				r.awaitUnconfirmed(t, physical, 2)
				if !row.runs {
					bustest.Close(t, r.before)
				}

				client, logs := r.listener(t), &lockedBuffer{}
				now := &taken{confirms: every}
				bound := make(chan error, 1)
				go func() {
					_, err := bindListenerDurable(testwait.Context(t), clock.Real(), client, r.durable, now.take, logging.NewWithWriter("test", logs), 50*time.Millisecond, untilGiveUp(t), nil)
					bound <- err
				}()
				want := []string{"unconfirmed 1", "unconfirmed 2"}
				if row.runs {
					testwait.Until(t, "the server to refuse the new listener the durable while the one before runs", func() (string, bool) {
						return logs.String(), strings.Contains(logs.String(), `"msg":"subscribe failed, retrying"`)
					})
					r.requireAddress(t, physical, "_INBOX.")
					r.store(t, "confirmed 3", "unconfirmed 3")
					before.await(t, "the listener of the release before", "confirmed 3", "unconfirmed 3")
					r.awaitUnconfirmed(t, physical, 3)
					want = append(want, "unconfirmed 3")
					bustest.Close(t, r.before)
				}
				if err := testwait.Receive(t, "the new listener to bind the durable", bound); err != nil {
					t.Fatalf("bind the durable as this release's listener: %v", err)
				}
				r.requireAddress(t, physical, addressPrefix)

				r.store(t, "after the move")
				want = append(want, "after the move")
				now.await(t, "the new listener", want...)
				r.awaitUnconfirmed(t, physical, 0)
				now.mu.Lock()
				defer now.mu.Unlock()
				if got := slices.Sorted(slices.Values(now.bodies)); !slices.Equal(got, slices.Sorted(slices.Values(want))) {
					t.Fatalf("the new listener took %q, want %q: each message that nobody had confirmed, and none that was", got, want)
				}
			})
		}
	}
}

func TestAListenerOfTheReleaseBeforeBindsTheMovedDurable(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			r := newAddressRig(t, mode)
			client := r.listener(t)
			now := &taken{confirms: onlyConfirmed}
			if _, err := startListenerSubscription(testwait.Context(t), client, r.durable, now.take, nil); err != nil {
				t.Fatalf("bind the durable as this release's listener: %v", err)
			}
			physical := r.physical(t)
			r.requireAddress(t, physical, addressPrefix)
			r.store(t, "confirmed 1", "unconfirmed 1")
			now.await(t, "this release's listener", "confirmed 1", "unconfirmed 1")
			r.awaitUnconfirmed(t, physical, 1)
			bustest.Close(t, client)
			r.redeliverSoon(t, physical)

			before := &taken{confirms: every}
			testwait.Until(t, "the listener of the release before to bind the durable where it is", func() (error, bool) {
				_, err := r.before.Subscribe("", before.take, natsgo.Bind(bus.Stream, physical), natsgo.ManualAck())
				return err, err == nil
			})
			r.requireAddress(t, physical, addressPrefix)
			r.store(t, "after the way back")
			before.await(t, "the listener of the release before", "unconfirmed 1", "after the way back")
			r.awaitUnconfirmed(t, physical, 0)
			before.mu.Lock()
			defer before.mu.Unlock()
			if slices.Contains(before.bodies, "confirmed 1") {
				t.Fatalf("the listener of the release before took %q again, which was confirmed", before.bodies)
			}
		})
	}
}
