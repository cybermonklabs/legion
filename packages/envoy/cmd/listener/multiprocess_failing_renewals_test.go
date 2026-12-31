//go:build multiprocess

package main

import (
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // every message must arrive within mpHardBound (15 s) of the last publish.
func TestTwoPodsFailingRenewalsEndTheOldPodsRelaysBeforeTheTakeover(t *testing.T) {
	const (
		unanswered     = "mp.unanswered"
		renewalsFail   = 15 * time.Second
		consumerDelay  = 400 * time.Millisecond
		relaysFollow   = "session relays follow the receive-term election"
		leaseAcquired  = "listener lease acquired"
		leaseRecordKey = "$KV." + bus.ListenerStateBucket + "."
	)
	_, uri := mpStartNATS(t, func(tb testing.TB, machineID string) testnats.Grant {
		grant := testnats.ListenerGrant(tb, machineID)
		grant.Publish.Allow = append(grant.Publish.Allow, unanswered)
		return grant
	})
	binary := cmdtest.Build(t, "envoy-listener")
	connections := mpStartConnectionRelay(t, mpServerURL(t, uri))
	renewals := testnats.StartUnansweredRelayOn(t, connections.url, leaseRecordKey+bus.ListenerLeaseKey(mpMachine))
	a := mpStartPodAt(t, binary, uri, renewals.URL(), "pod-a")
	mpWaitActive(t, a, 30*time.Second)
	b := mpStartPod(t, binary, uri, "pod-b")
	mpWaitStandby(t, b, 30*time.Second)

	serving := mpStartNATSSessions(t, uri)
	sessions := []string{"ses_mp_renewals_one", "ses_mp_renewals_two"}
	for _, sessionID := range sessions {
		a.registerNATS(t, serving, sessionID)
	}
	publisher := mpConnectPublisher(t, uri)
	if _, err := publisher.client.Conn.Request(unanswered, nil, 2*time.Second); !errors.Is(err, natsgo.ErrNoResponders) {
		t.Fatalf("a request on %s ended with %v, want %v: a renewal sent there would not read as unanswered, so the row tests nothing", unanswered, err, natsgo.ErrNoResponders)
	}
	if !connections.delay(mpSessionConsumerConnection, consumerDelay) {
		t.Fatalf("%s opened no connection named %s to slow, so the row tests nothing", a.instance, mpSessionConsumerConnection)
	}
	stop := publisher.every(100*time.Millisecond, sessions...)
	mpEventually(t, 10*time.Second, "the first messages to arrive", func() bool { return len(serving.counts()) >= 10 })
	for _, m := range publisher.all() {
		if at, took := serving.first(m.session, m.event); took && at.Sub(m.published) < consumerDelay/2 {
			t.Fatalf("%s reached %s %s after its publish, sooner than %s's slowed connection carries it, so the row tests nothing", m.event, m.session, at.Sub(m.published), a.instance)
		}
	}
	if len(linesIn(a.Output.String(), relaysFollow, map[string]any{"relaying": true})) != 1 || len(linesIn(a.Output.String(), relaysFollow, map[string]any{"relaying": false})) != 0 {
		t.Fatalf("%s did not relay from its start until its renewals fail, so the row tests nothing", a.instance)
	}

	renewals.Misdirect(0, 1000, unanswered)
	failing := time.Now()
	mpEventually(t, 5*time.Second, a.instance+" to send a renewal where nobody answers", func() bool { return renewals.Sent() > 0 })
	mpEventually(t, renewalsFail, b.instance+" to take the lease from the record "+a.instance+" could not renew", func() bool {
		return len(linesIn(b.Output.String(), leaseAcquired, map[string]any{"from": leaseTakenExpired.String()})) > 0
	})
	publisher.awaitPublishedThrough(t, failing.Add(renewalsFail))
	renewals.Arm(0)
	stop()
	if strings.Contains(a.Output.String(), unanswered) {
		t.Fatalf("%s logged %s: the server refused its renewals instead of finding no responder, so the row tests nothing", a.instance, unanswered)
	}

	messages := publisher.all()
	last := messages[len(messages)-1].published
	t.Run("every message arrives", func(t *testing.T) {
		serving.awaitAll(t, messages, time.Until(last.Add(mpHardBound)))
	})
	t.Run("each session's messages first arrive in the order published", func(t *testing.T) {
		arrived := slices.DeleteFunc(slices.Clone(messages), func(m mpMessage) bool {
			_, took := serving.first(m.session, m.event)
			return !took
		})
		serving.requireOrder(t, arrived)
	})
	t.Run("the old pod's relays end before the take", func(t *testing.T) {
		ended := linesIn(a.Output.String(), relaysFollow, map[string]any{"relaying": false})
		if len(ended) == 0 {
			t.Fatalf("%s's session relays never ended after %s took the lease", a.instance, b.instance)
		}
		taken := linesIn(b.Output.String(), leaseAcquired, map[string]any{"from": leaseTakenExpired.String()})
		if late := recordTime(t, ended[0], "time").Sub(recordTime(t, taken[0], "time")); late > 0 {
			t.Fatalf("%s's session relays ended %s after %s took the lease, want them ended by then", a.instance, late.Round(time.Millisecond), b.instance)
		}
	})
}

type mpConnectionRelay struct {
	url string

	mu     sync.Mutex
	relays []*listenerRelay
	cuts   map[string]chan struct{}
}

func mpStartConnectionRelay(t *testing.T, natsURL string) *mpConnectionRelay {
	t.Helper()
	server, err := url.Parse(natsURL)
	if err != nil {
		t.Fatalf("parse %s: %v", natsURL, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the connection relay: %v", err)
	}
	connections := &mpConnectionRelay{url: "nats://" + listener.Addr().String()}
	ctx := testwait.Context(t)
	t.Cleanup(func() {
		_ = listener.Close()
		connections.mu.Lock()
		defer connections.mu.Unlock()
		for _, relay := range connections.relays {
			relay.close()
		}
	})
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			connections.mu.Lock()
			cuts := make(map[string]chan struct{}, len(connections.cuts))
			for name, gate := range connections.cuts {
				cuts[name] = gate
			}
			relay := &listenerRelay{listener: listener, target: server.Host, ctx: ctx, done: make(chan struct{}), swallowed: make(chan struct{}, 1), cuts: cuts}
			connections.relays = append(connections.relays, relay)
			connections.mu.Unlock()
			go relay.relay(client)
		}
	}()
	return connections
}

func (c *mpConnectionRelay) delay(connection string, d time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	found := false
	for _, relay := range c.relays {
		relay.mu.Lock()
		named := slices.ContainsFunc(relay.links, func(link *listenerRelayLink) bool { return link.connection() == connection })
		relay.mu.Unlock()
		if named {
			relay.delay(d)
			found = true
		}
	}
	return found
}

func (c *mpConnectionRelay) cutConnections(t *testing.T, names ...string) func() {
	t.Helper()
	c.mu.Lock()
	if c.cuts == nil {
		c.cuts = map[string]chan struct{}{}
	}
	for _, name := range names {
		c.cuts[name] = make(chan struct{})
	}
	found := map[string]bool{}
	for _, relay := range c.relays {
		relay.mu.Lock()
		if relay.cuts == nil {
			relay.cuts = map[string]chan struct{}{}
		}
		for _, name := range names {
			relay.cuts[name] = c.cuts[name]
		}
		for _, link := range relay.links {
			name := link.connection()
			if slices.Contains(names, name) {
				found[name] = true
				_ = link.client.Close()
				if link.server != nil {
					_ = link.server.Close()
				}
			}
		}
		relay.mu.Unlock()
	}
	c.mu.Unlock()
	heal := sync.OnceFunc(func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, name := range names {
			gate := c.cuts[name]
			delete(c.cuts, name)
			for _, relay := range c.relays {
				relay.mu.Lock()
				delete(relay.cuts, name)
				relay.mu.Unlock()
			}
			close(gate)
		}
	})
	t.Cleanup(heal)
	for _, name := range names {
		if !found[name] {
			t.Fatalf("the old pod opened no connection named %q to cut", name)
		}
	}
	return heal
}

func (c *mpConnectionRelay) connectionNames() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var names []string
	for _, relay := range c.relays {
		relay.mu.Lock()
		for _, link := range relay.links {
			if name := link.connection(); name != "" && !slices.Contains(names, name) {
				names = append(names, name)
			}
		}
		relay.mu.Unlock()
	}
	return names
}
