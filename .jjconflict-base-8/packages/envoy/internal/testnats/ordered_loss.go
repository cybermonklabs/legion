//go:build unix

package testnats

import (
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

const heartbeatEvery = 500 * time.Millisecond

type ConsumerHold struct {
	creates  *ConsumerCreates
	once     sync.Once
	stopped  chan struct{}
	done     chan struct{}
	startSeq uint64
	filter   string
	filters  []string
	replaced int
}

func HoldConsumerLost(t testing.TB, conn *natsgo.Conn, stream, consumer string) *ConsumerHold {
	t.Helper()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	info := orderedConsumerInfo(t, js, stream, consumer)
	hold := &ConsumerHold{
		stopped:  make(chan struct{}),
		done:     make(chan struct{}),
		startSeq: info.Delivered.Stream + 1,
		filter:   info.Config.FilterSubject,
		filters:  info.Config.FilterSubjects,
	}
	hold.creates = FollowConsumerCreates(t, conn, stream)
	heartbeat := idleHeartbeat(info.Config.DeliverSubject, info.Delivered.Consumer, info.Delivered.Stream)
	if err := js.DeleteConsumer(stream, consumer); err != nil {
		t.Fatalf("delete the consumer %s on %s: %v", consumer, stream, err)
	}
	go func() {
		defer close(hold.done)
		ticker := time.NewTicker(heartbeatEvery)
		defer ticker.Stop()
		for {
			_ = conn.PublishMsg(heartbeat)
			select {
			case <-hold.stopped:
				return
			case <-ticker.C:
			}
		}
	}()
	t.Cleanup(hold.Release)
	return hold
}

func (h *ConsumerHold) Release() {
	h.once.Do(func() {
		close(h.stopped)
		<-h.done
	})
}

func (h *ConsumerHold) Replaced(t testing.TB) bool {
	t.Helper()
	for _, create := range h.creates.Take(t) {
		if create.DeliverPolicy == "by_start_sequence" && create.OptStartSeq == h.startSeq &&
			create.FilterSubject == h.filter && slices.Equal(create.FilterSubjects, h.filters) {
			h.replaced++
		}
	}
	return h.replaced > 0
}

type ConsumerGap struct {
	heartbeat *natsgo.Msg
}

func OrderedConsumerGap(t testing.TB, conn *natsgo.Conn, stream, consumer string) *ConsumerGap {
	t.Helper()
	js, err := conn.JetStream(MaxWait(t))
	if err != nil {
		t.Fatalf("JetStream: %v", err)
	}
	info := orderedConsumerInfo(t, js, stream, consumer)
	return &ConsumerGap{heartbeat: idleHeartbeat(info.Config.DeliverSubject, info.Delivered.Consumer+1, info.Delivered.Stream+1)}
}

func (g *ConsumerGap) Send(t testing.TB, conn *natsgo.Conn) {
	t.Helper()
	if err := conn.PublishMsg(g.heartbeat); err != nil {
		t.Fatalf("publish the idle heartbeat on %s: %v", g.heartbeat.Subject, err)
	}
	if err := conn.FlushWithContext(Context(t)); err != nil {
		t.Fatalf("flush the idle heartbeat on %s: %v", g.heartbeat.Subject, err)
	}
}

func orderedConsumerInfo(t testing.TB, js natsgo.JetStreamContext, stream, consumer string) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := js.ConsumerInfo(stream, consumer)
	if err != nil {
		t.Fatalf("read the consumer %s on %s: %v", consumer, stream, err)
	}
	if info.Config.DeliverSubject == "" {
		t.Fatalf("the consumer %s on %s has no deliver subject: it is no ordered consumer", consumer, stream)
	}
	return info
}

func idleHeartbeat(subject string, lastConsumer, lastStream uint64) *natsgo.Msg {
	return &natsgo.Msg{
		Subject: subject,
		Header: natsgo.Header{
			"Status":             []string{"100"},
			"Description":        []string{"Idle Heartbeat"},
			"Nats-Last-Consumer": []string{strconv.FormatUint(lastConsumer, 10)},
			"Nats-Last-Stream":   []string{strconv.FormatUint(lastStream, 10)},
		},
	}
}
