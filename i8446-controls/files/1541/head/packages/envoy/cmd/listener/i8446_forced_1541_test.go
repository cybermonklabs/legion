package main

import (
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
)

// This file is the forcing of control 1541 and is never committed: each arm's overlay adds it,
// with the same bytes, to that arm's tree.

// forced1541Watcher is the probe's watcher connection (watchJetStreamAPI) with the handler of each
// subscription wrapped. The wrapper holds each $JS.API.CONSUMER. call of the watched connection
// before the probe's handler records it, until an independent observer, on a connection of its
// own, has received the probe's control call: the schedule under which a probe that records on
// more than one goroutine records the control before a call sent earlier. A held call whose
// subscription also takes the control is released then, since the control waits behind it in that
// subscription's one queue, and a wait for its recording there would never end. A held call whose
// subscription does not take the control waits, after that, until the probe has recorded the
// control through the subscription that takes it, so such a probe records the control first in
// every run.
type forced1541Watcher struct {
	*natsgo.Conn
	prefix       string
	control      string
	seen         chan struct{}
	seenOnce     sync.Once
	recorded     chan struct{}
	recordedOnce sync.Once
	ended        <-chan struct{}
}

// forced1541Watch connects the probe's watcher to uri and starts the control's observer on a
// connection of its own, subscribed and flushed before it returns. prefix is the watched
// connection's response inbox prefix (jetStreamInboxPrefix). Every hold ends when t does.
func forced1541Watch(t *testing.T, uri, prefix string) *forced1541Watcher {
	t.Helper()
	watcher := testnats.Connect(t, uri)
	t.Cleanup(watcher.Close)
	w := &forced1541Watcher{
		Conn:     watcher,
		prefix:   prefix,
		control:  "$JS.API.STREAM.INFO." + jetStreamAPIControlStream,
		seen:     make(chan struct{}),
		recorded: make(chan struct{}),
		ended:    t.Context().Done(),
	}
	observer := testnats.Connect(t, uri)
	t.Cleanup(observer.Close)
	if _, err := observer.Subscribe(w.control, func(msg *natsgo.Msg) {
		if strings.HasPrefix(msg.Reply, prefix) {
			w.seenOnce.Do(func() { close(w.seen) })
		}
	}); err != nil {
		t.Fatalf("control 1541: observe the probe's control call: %v", err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("control 1541: flush the control call's observer: %v", err)
	}
	return w
}

// Subscribe is the watcher's Subscribe with record, the probe's handler, run behind the hold.
func (w *forced1541Watcher) Subscribe(subject string, record natsgo.MsgHandler) (*natsgo.Subscription, error) {
	takesControl := subjectMatches(subject, w.control)
	return w.Conn.Subscribe(subject, func(msg *natsgo.Msg) {
		watched := strings.HasPrefix(msg.Reply, w.prefix)
		if watched && strings.HasPrefix(msg.Subject, "$JS.API.CONSUMER.") {
			w.hold(takesControl)
		}
		record(msg)
		if watched && msg.Subject == w.control {
			w.recordedOnce.Do(func() { close(w.recorded) })
		}
	})
}

// hold waits until the observer has received the control call, and then, where the held call's
// subscription does not take the control (takesControl), until the probe has recorded it.
func (w *forced1541Watcher) hold(takesControl bool) {
	select {
	case <-w.seen:
	case <-w.ended:
		return
	}
	if takesControl {
		return
	}
	select {
	case <-w.recorded:
	case <-w.ended:
	}
}

// forced1541Scans is control 1541's independent observer of the scan: on a connection of its own
// it takes every consumer create of its account, and counts those on the Legion agent registry's
// bucket that carry the watched connection's response inbox prefix.
type forced1541Scans struct {
	conn   *natsgo.Conn
	sub    *natsgo.Subscription
	prefix string
}

// forced1541FollowScans starts the observer of the scan, subscribed and flushed before it returns.
func forced1541FollowScans(t *testing.T, uri, prefix string) *forced1541Scans {
	t.Helper()
	conn := testnats.Connect(t, uri)
	t.Cleanup(conn.Close)
	sub, err := conn.SubscribeSync("$JS.API.CONSUMER.CREATE.>")
	if err != nil {
		t.Fatalf("control 1541: follow the consumer creates: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("control 1541: flush the consumer creates' observer: %v", err)
	}
	return &forced1541Scans{conn: conn, sub: sub, prefix: prefix}
}

// required answers calls, the probe's, once the observer has seen at least one consumer create on
// the registry's bucket from the watched connection where the case's publish must scan it (reads).
// It counts what the server sent the observer before a round trip made now, which holds every
// create the watched connection sent before the probe's control call, the call callsBeforeControl
// has seen by then. A control case whose publish made no scan, its leaders showing a live holder,
// fails here by this name and never reaches the probe's assertion.
func (s *forced1541Scans) required(t *testing.T, reads bool, calls []string) []string {
	t.Helper()
	if err := s.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("control 1541: read the consumer creates: %v", err)
	}
	if dropped, err := s.sub.Dropped(); err != nil || dropped != 0 {
		t.Fatalf("control 1541: the observer of the consumer creates dropped %d of them: %v", dropped, err)
	}
	pending, _, err := s.sub.Pending()
	if err != nil {
		t.Fatalf("control 1541: read the consumer creates pending: %v", err)
	}
	made := 0
	for range pending {
		// The flush brought each of them, so none waits.
		msg, err := s.sub.NextMsg(time.Second)
		if err != nil {
			t.Fatalf("control 1541: read a consumer create the flush brought: %v", err)
		}
		if strings.Split(msg.Subject, ".")[4] == "KV_"+bus.LegionAgentBucket && strings.HasPrefix(msg.Reply, s.prefix) {
			made++
		}
	}
	t.Logf("control 1541: the independent observer saw %d CONSUMER.CREATE on KV_%s from the publishing connection", made, bus.LegionAgentBucket)
	if reads && made == 0 {
		t.Fatalf("control 1541: the independent observer saw no CONSUMER.CREATE on KV_%s from the publishing connection, so this publish made no scan", bus.LegionAgentBucket)
	}
	return calls
}
