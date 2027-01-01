//go:build testhooks

package main

import (
	"fmt"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// serverTimes holds the times that a server tells, by each address at which a rig dials it.
var serverTimes sync.Map

// expiryURL is the address of the test's server for all of its expiry rigs, and for the proxies before them. A relay
// directly before the server moves the times that it tells, so both connections of a listener hear the same ones.
func expiryURL(t *testing.T) string {
	t.Helper()
	return timedURL(t, testnats.URL(t))
}

func timedURL(t *testing.T, url string) string {
	t.Helper()
	if timed, known := timedServers.Load(url); known {
		return timed.(string)
	}
	times := &randomTime{}
	server := testnats.StartUnansweredRelayOn(t, url, "expiry.unused")
	server.ShiftTimes(times.at)
	timedServers.Store(url, server.URL())
	serverTimes.Store(server.URL(), times)
	t.Cleanup(func() {
		timedServers.Delete(url)
		serverTimes.Delete(server.URL())
	})
	return server.URL()
}

var timedServers sync.Map

// before is the address of a proxy before the server at url, for a rig that dials the proxy alone.
func before(t *testing.T, url, proxy string) string {
	t.Helper()
	times, known := serverTimes.Load(url)
	if !known {
		t.Fatalf("the server at %s tells no times of its own", url)
	}
	serverTimes.Store(proxy, times)
	t.Cleanup(func() { serverTimes.Delete(proxy) })
	return proxy
}

// reach moves the time on to now, or leaves it where it is past now already.
func (c *randomTime) reach(now time.Time) {
	from := time.Now().Round(0)
	ahead := now.Round(0).Sub(from)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.leaps) == 0 && ahead <= 0 || len(c.leaps) > 0 && ahead <= c.leaps[len(c.leaps)-1].ahead {
		return
	}
	c.leaps = append(c.leaps, randomLeap{from: from, ahead: ahead})
}

type frontRead struct {
	First, Last, Messages     uint64
	FirstTime                 time.Duration
	Deleted                   []uint64
	DeletedCount              int
	EarlyDrop                 bool
	Gone                      []string
	Exists                    []bool
	Consumer, Later           consumerRead
	Next, Delivery, Delivered uint64
	Looked                    bus.SessionLook
}

type consumerRead struct {
	Position                bus.SessionPosition
	AckPending, Redelivered int
	Pending                 uint64
}

func (r *listenerRun) readConsumer(pending uint64) consumerRead {
	r.t.Helper()
	info := testwait.Until(r.t, fmt.Sprintf("the consumer to wait for no answer, with %d messages to hand out", pending), func() (*jetstream.ConsumerInfo, bool) {
		info := r.rig.sessionConsumer(r.t, expirySession)
		return info, info.NumAckPending == 0 && info.AckFloor.Consumer == info.Delivered.Consumer && info.NumPending == pending
	})
	position, err := r.rig.consumers.Position(testwait.Context(r.t), "", expirySession)
	if err != nil {
		r.t.Fatalf("read the consumer's position: %v", err)
	}
	position.Created, position.At = time.Time{}, time.Time{}
	return consumerRead{Position: position, AckPending: info.NumAckPending, Redelivered: info.NumRedelivered, Pending: info.NumPending}
}

func (r *listenerRun) handOut(pull *natsgo.Subscription, count int) []*natsgo.Msg {
	r.t.Helper()
	handed, err := pull.Fetch(count, natsgo.Context(testwait.Context(r.t)))
	if err != nil || len(handed) != count {
		r.t.Fatalf("UNKNOWN: the server handed out %d messages, want %d: %v", len(handed), count, err)
	}
	return handed
}

func readPastFront(t *testing.T, end func(r *listenerRun, mail runMail)) (read frontRead) {
	t.Helper()
	r := newListenerRun(t, runPlaces)
	ctx, client := testwait.Context(t), r.rig.harness.client
	config := testnats.AwaitSettledStream(t, client.JS(), bus.Stream).Config
	config.AllowMsgTTL = true
	testnats.UpdateStream(t, client.JS(), config)
	mail := r.store(5)
	stays, err := client.JS().PublishMsg(&natsgo.Msg{Subject: r.rig.inbox(), Header: natsgo.Header{natsgo.MsgTTLHdr: {"never"}},
		Data: marshalListenerEnvelope(t, listenerTestEnvelope(r.rig.inbox(), "expiry-run"))}, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("store a message that does not expire: %v", err)
	}
	name := r.rig.sessionConsumer(t, expirySession).Name
	pull, err := client.JS().PullSubscribe("", "", natsgo.Bind(bus.Stream, name))
	if err != nil {
		t.Fatalf("pull from %s: %v", name, err)
	}
	if _, err := client.Conn.RequestWithContext(ctx, r.handOut(pull, 2)[0].Reply, []byte("-NAK")); err != nil {
		t.Fatalf("hand a message back: %v", err)
	}
	r.handOut(pull, 1)

	end(r, mail)

	stream, err := client.ExpiryStream(ctx)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	stayed, err := client.StoredMessageAtInTurn(ctx, stays.Sequence)
	if err != nil {
		t.Fatalf("read the message that does not expire: %v", err)
	}
	read = frontRead{First: stream.First, Last: stream.Last, Messages: stream.Messages, FirstTime: stream.FirstTime.Sub(stayed.Time), DeletedCount: stream.Deleted, EarlyDrop: stream.EarlyDrop}
	if _, read.Deleted, err = client.DeletedSequences(ctx); err != nil {
		t.Fatalf("read the stream's deleted sequences: %v", err)
	}
	for sequence := mail.first; sequence <= mail.last; sequence++ {
		_, err := client.StoredMessageAtInTurn(ctx, sequence)
		read.Gone = append(read.Gone, fmt.Sprint(err))
		exists, err := client.StoredMessageExists(ctx, sequence)
		if err != nil {
			t.Fatalf("ask whether the message at %d is stored: %v", sequence, err)
		}
		read.Exists = append(read.Exists, exists)
	}
	read.Consumer = r.readConsumer(stream.Messages)
	relayed, err := r.rig.deps.consumers.consumers.Pull(ctx, expirySession, name, nil)
	if err != nil {
		t.Fatalf("pull as a relay does: %v", err)
	}
	defer relayed.Stop()
	next, err := relayed.Next(ctx)
	if err != nil {
		t.Fatalf("take the next message: %v", err)
	}
	if err := next.Ack(); err != nil {
		t.Fatalf("answer the next message: %v", err)
	}
	read.Next, read.Delivery, read.Delivered = next.StreamSeq, next.ConsumerSeq, next.Delivered
	read.Later = r.readConsumer(stream.Messages - 1)
	go func() { _, _ = relayed.Next(t.Context()) }()
	read.Looked = testwait.Until(t, "the server to say how far it has looked", func() (bus.SessionLook, bool) {
		look := relayed.Looked()
		return look, look != bus.SessionLook{}
	})
	return read
}

func TestAMessageDeletedAtTheFrontReadsAsAnExpiredOne(t *testing.T) {
	t.Parallel()
	expired := readPastFront(t, func(r *listenerRun, mail runMail) {
		js := r.rig.harness.client.JS()
		config := testnats.AwaitSettledStream(t, js, bus.Stream).Config
		config.MaxAge, config.Duplicates = time.Second, time.Second
		testnats.UpdateStream(t, js, config)
		testwait.Until(t, "the messages to expire", func() (uint64, bool) {
			first := r.front()
			return first, first > mail.last
		})
	})
	deleted := readPastFront(t, (*listenerRun).expire)
	if want, got := string(mustJSON(t, expired)), string(mustJSON(t, deleted)); got != want {
		t.Fatalf("a listener reads this past messages that were deleted:\n%s\nand this past messages that expired:\n%s", got, want)
	}
}
