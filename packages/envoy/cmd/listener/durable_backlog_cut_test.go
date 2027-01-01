package main

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
)

const (
	backlogCutMessages = 300
	backlogCutPayload  = 256 * 1024
	backlogCutIdle     = 30 * time.Second
	backlogCutWait     = 3 * time.Minute
	backlogCutAttempts = 3
)

// Every message of a backlog the durable pushes reaches a subscriber exactly once, even when the
// only subscriber of the machine's durable vanishes mid-push: the messages already pushed come
// back one ack wait later, and the rest follow as the next subscriber acks them.
//
// A listener build that limits its durable's deliveries makes that a server-version requirement, and
// a rollback can bring one back, so the row's durables have the limit of such a build, 200
// (aimBacklogCut). A push consumer's delivery loop reads the end of the deliver subject's interest from a channel, which it does not
// read while it has messages to push and room under MaxAckPending, so the messages it pushes in
// between reach a subject nothing holds. nats-server reports each of those writes undelivered
// (`server/stream.go` internalLoop, `!didDeliver` -> `consumer.didNotDeliver`) and takes one off
// that message's delivery count. Through v2.14.x the subtraction underflows a first delivery,
// which has no count yet: v2.10.29's decDeliveryCount (`server/consumer.go:3533-3538`) writes
// `o.rdc[sseq] -= 1` into a map of unsigned counts, leaving 2^64-1, so with MaxDeliver set
// hasMaxDeliveries (`:1738-1765`) drops the message at the ack wait with no
// redelivery and no advisory, and nothing brings it back. v2.15.0 fixed that subtraction, and
// v2.15.1's decDeliveryCount (`server/consumer.go:4866-4883`) leaves a first delivery's count
// alone, so the message comes back one ack wait later like every other outstanding message. That
// is why the listener requires nats-server v2.15.0 or later (`cmd/listener/README.md`, "The
// delivery lease"); with MaxDeliver set, on anything older this row fails with messages missing.
//
// A cut that lands once the durable has pushed its whole ack-pending ceiling is a miss of the
// row's own setup, never a pass: nothing the server pushes after that reaches a deliver subject
// nothing holds. The row aims the cut again rather than fail on one (backlogCutAttempts), each
// time on an empty stream with a durable of its own (aimBacklogCut), passes only on an attempt
// whose cut landed inside the push and whose backlog came back exactly once, and fails when every
// attempt missed, naming each and how far its push had got.
func TestEveryBackloggedMessagePushedAtAVanishingSubscriberComesBackExactlyOnce(t *testing.T) {
	// Not parallel: load beside it lets the push end before the cut lands.
	uri := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{uri}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	var cut backlogCut
	var misses []string
	for attempt := 1; ; attempt++ {
		var miss string
		if cut, miss = aimBacklogCut(t, client, uri, attempt); miss == "" {
			t.Logf("the cut landed inside the push on attempt %d after %d misses: the durable had pushed %d messages, under its ack-pending ceiling of %d",
				attempt, len(misses), cut.pushing, consumerMaxAckPending)
			break
		}
		misses = append(misses, miss)
		t.Logf("%s, which missed the push", miss)
		if attempt == backlogCutAttempts {
			t.Fatalf("the row did not land the cut inside the push in %d attempts: %s; the row needs the server pushing as its only subscriber goes",
				backlogCutAttempts, strings.Join(misses, "; "))
		}
		if err := client.JS().DeleteConsumer(bus.Stream, cut.consumer); err != nil {
			t.Fatalf("delete attempt %d's durable: %v", attempt, err)
		}
		if err := client.JS().PurgeStream(bus.Stream); err != nil {
			t.Fatalf("purge attempt %d's backlog: %v", attempt, err)
		}
	}
	consumer, pushing := cut.consumer, cut.pushing
	waitFor(t, "the durable to lose its only subscriber", func() bool {
		info, err := client.JS().ConsumerInfo(bus.Stream, consumer)
		return err == nil && !info.PushBound
	})

	var mu sync.Mutex
	seen := map[int]int{}
	last := time.Now()
	var readErr error
	complete := make(chan struct{})
	var completed sync.Once
	next := testnats.Connect(t, uri)
	t.Cleanup(next.Close)
	if _, err := next.Subscribe(cut.deliver, func(msg *natsgo.Msg) {
		id, idErr := strconv.Atoi(strings.SplitN(string(msg.Data), " ", 2)[0])
		ack := msg.Ack()
		mu.Lock()
		defer mu.Unlock()
		last = time.Now()
		if idErr != nil || ack != nil {
			if readErr == nil {
				readErr = fmt.Errorf("read the id: %v; ack: %v", idErr, ack)
			}
			return
		}
		seen[id]++
		if len(seen) == backlogCutMessages {
			completed.Do(func() { close(complete) })
		}
	}); err != nil {
		t.Fatalf("subscribe the next subscriber: %v", err)
	}
	if err := next.Flush(); err != nil {
		t.Fatalf("flush the next subscriber's subscription: %v", err)
	}
	waited := time.Now()
	for deadline := waited.Add(backlogCutWait); ; {
		select {
		case <-complete:
		case <-time.After(250 * time.Millisecond):
			mu.Lock()
			idle, got := time.Since(last), len(seen)
			mu.Unlock()
			if got < backlogCutMessages && idle < backlogCutIdle && time.Now().Before(deadline) {
				continue
			}
		}
		break
	}

	mu.Lock()
	defer mu.Unlock()
	if readErr != nil {
		t.Fatalf("the next subscriber could not read or ack a message of the backlog: %v", readErr)
	}
	var missing, twice []int
	for id := range backlogCutMessages {
		switch count := seen[id]; {
		case count == 0:
			missing = append(missing, id)
		case count > 1:
			twice = append(twice, id)
		}
	}
	if len(missing) > 0 || len(twice) > 0 {
		t.Fatalf("of %d messages, %d of them pushed when the cut landed, the next subscriber got %d in %s, the last of them %s ago: %d are missing (%v) and %d arrived more than once (%v). A missing message is the server dropping a first delivery it pushed at no subscriber: nats-server before v2.15.0 underflows that message's delivery count, and MaxDeliver then drops it at the ack wait",
			backlogCutMessages, pushing, len(seen), time.Since(waited).Round(time.Second), time.Since(last).Round(time.Second), len(missing), backlogCutIDs(missing), len(twice), backlogCutIDs(twice))
	}
}

type backlogCut struct {
	consumer, deliver string
	pushing           int
}

func aimBacklogCut(t *testing.T, client *bus.Client, uri string, attempt int) (backlogCut, string) {
	t.Helper()
	consumer := bus.ListenerDurable("box-backlog-cut-" + strconv.Itoa(attempt))
	config := natsgo.ConsumerConfig{Durable: consumer, DeliverSubject: natsgo.NewInbox()}
	applyListenerConsumerPolicy(&config)
	config.MaxDeliver = 200
	if _, err := client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create attempt %d's durable: %v", attempt, err)
	}

	filler := strings.Repeat("x", backlogCutPayload)
	for id := range backlogCutMessages {
		if _, err := client.JS().Publish(receiveTestSubject, []byte(strconv.Itoa(id)+" "+filler)); err != nil {
			t.Fatalf("publish message %d of attempt %d's backlog: %v", id, attempt, err)
		}
	}

	vanishing := testnats.Connect(t, uri)
	t.Cleanup(vanishing.Close)
	if _, err := vanishing.Subscribe(config.DeliverSubject, func(*natsgo.Msg) {}); err != nil {
		t.Fatalf("subscribe attempt %d's vanishing subscriber: %v", attempt, err)
	}
	if err := vanishing.Flush(); err != nil {
		t.Fatalf("flush attempt %d's vanishing subscriber's subscription: %v", attempt, err)
	}
	pushing := backlogCutPushing(t, client, consumer)
	vanishing.Close()
	cut := backlogCut{consumer: consumer, deliver: config.DeliverSubject, pushing: pushing}
	if pushing >= consumerMaxAckPending {
		return cut, fmt.Sprintf("attempt %d: the durable had pushed %d messages, its whole ack-pending ceiling, before the cut landed", attempt, pushing)
	}
	return cut, ""
}

func backlogCutPushing(t *testing.T, client *bus.Client, consumer string) int {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; {
		info, err := client.JS().ConsumerInfo(bus.Stream, consumer)
		if err == nil && info.NumAckPending > 0 {
			return info.NumAckPending
		}
		if time.Now().After(deadline) {
			t.Fatalf("the durable pushed none of its %d messages at its only subscriber: %v", backlogCutMessages, err)
			return 0
		}
	}
}

func backlogCutIDs(list []int) []int {
	if len(list) > 10 {
		return list[:10]
	}
	return list
}
