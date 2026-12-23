package main

import (
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// termBucketWrites observes the bucket subjects themselves, not the code's counters. Each
// subscription has its own atomic count. A write's publish acknowledgement does not show that the
// observer has the write: the server can store and acknowledge a write before it hands the
// observer the write's copy. The server hands on what one connection sends in the order that
// connection sent it, so a snapshot first waits for a mark published on writer, the connection
// the rig's stores write on: the observer reads it after every write writer sent before it, as
// takeoverWire.countAfter reads its mark. A flush and a callback barrier then finish delivery: the
// barrier waits for the callbacks of messages the observer has read.
type termBucketWrites struct {
	conn, writer *nats.Conn
	mark         string
	marks        chan *nats.Msg
	counts       [3]atomic.Int64
}

// observeTermBucketWrites counts session, interest and known-session writes; writer
// is the connection the rig's stores send those writes on.
func observeTermBucketWrites(t *testing.T, writer *nats.Conn, natsURL string) *termBucketWrites {
	t.Helper()
	writes := &termBucketWrites{conn: testnats.Connect(t, natsURL), writer: writer, mark: "termbucketwrites.mark." + id.New(), marks: make(chan *nats.Msg, 1)}
	if _, err := writes.conn.ChanSubscribe(writes.mark, writes.marks); err != nil {
		t.Fatal(err)
	}
	for index, bucket := range [...]string{bus.SessionBucket, bus.InterestBucket, bus.KnownSessionBucket} {
		if _, err := writes.conn.Subscribe("$KV."+bucket+".>", func(*nats.Msg) {
			writes.counts[index].Add(1)
		}); err != nil {
			t.Fatal(err)
		}
	}
	// The server holds every subscription before writer publishes the first mark.
	if err := writes.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	writes.snapshot(t)
	return writes
}

// snapshot is each bucket's count of writes, every write writer sent before the call among them.
func (w *termBucketWrites) snapshot(t *testing.T) [3]int64 {
	t.Helper()
	if err := w.writer.Publish(w.mark, nil); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the bucket-write observation's mark, published on the writer after the writes the snapshot counts", w.marks)
	if err := w.conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	if err := w.conn.Barrier(func() { close(done) }); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the bucket-write observation callbacks to finish", done)
	return [3]int64{w.counts[0].Load(), w.counts[1].Load(), w.counts[2].Load()}
}

func termWriteDifference(after, before [3]int64) [3]int64 {
	return [3]int64{after[0] - before[0], after[1] - before[1], after[2] - before[2]}
}

func termWriteTotal(writes [3]int64) int64 { return writes[0] + writes[1] + writes[2] }

// termCounter reads exactly the named series from /metrics. A registered counter with no sample
// is zero; an unregistered counter or a duplicate sample is an invalid observation.
func termCounter(t *testing.T, met *metrics.Registry, name, labels string) int64 {
	t.Helper()
	value, err := readTermCounter(metricsScrape(t, met.Handler()), name, labels)
	if err != nil {
		t.Fatal(err)
	}
	return value
}

// readTermCounter parses one series without ending a test, so a callback can report a failed
// observation and return normally to the bucket call waiting for its answer.
func readTermCounter(text, name, labels string) (int64, error) {
	if !strings.Contains(text, "# TYPE "+name+" counter\n") {
		return 0, fmt.Errorf("/metrics has no counter %s", name)
	}
	prefix := name + labels + " "
	var value int64
	found := false
	for line := range strings.Lines(text) {
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		if found {
			return 0, fmt.Errorf("/metrics has two samples of %s%s", name, labels)
		}
		found = true
		var err error
		value, err = strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, prefix)), 10, 64)
		if err != nil {
			return 0, fmt.Errorf("read %s%s: %w", name, labels, err)
		}
	}
	return value, nil
}

type termWeightRig struct {
	*productionCounterRig
	deps   *listenerDeps
	routes *http.ServeMux
	writes *termBucketWrites
}

func newTermWeightRig(t *testing.T, owns, chunked bool) *termWeightRig {
	t.Helper()
	natsURL := counterFixtureURL(t, chunked)
	r := &termWeightRig{productionCounterRig: newProductionCounterRig(t, setupPublishTestClientOn(t, natsURL))}
	r.deps = r.registrationDeps(t)
	r.routes = http.NewServeMux()
	registerV1Routes(r.routes, r.deps, "test-machine", logging.NewWithWriter("test", io.Discard))
	if owns {
		ownTermWeightRig(t, r)
	}
	r.writes = observeTermBucketWrites(t, r.client.Conn, natsURL)
	return r
}

func (r *termWeightRig) request(t *testing.T, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	answer := httptest.NewRecorder()
	r.routes.ServeHTTP(answer, httptest.NewRequest(method, path, strings.NewReader(body)))
	if answer.Code != http.StatusOK {
		t.Fatalf("%s %s: %d %s", method, path, answer.Code, answer.Body.String())
	}
	return answer
}

func (r *termWeightRig) register(t *testing.T, id string) {
	t.Helper()
	r.request(t, http.MethodPost, "/v1/interests/subscribe",
		consumerRegistration(id, "weights", "notifications.team.weights"))
}

func (r *termWeightRig) claim(t *testing.T, id string) {
	t.Helper()
	r.request(t, http.MethodPost, "/v1/roles/set",
		fmt.Sprintf(`{"session_id":%q,"role":"weights-role"}`, id))
}

func (r *termWeightRig) reapSessions(t *testing.T) {
	t.Helper()
	reaped := r.harness.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{
		Known:       r.known,
		KnownWrites: r.counters.KnownSessionReapWrites,
	})
	if reaped != 1 {
		t.Errorf("session reap deleted %d entries, want 1", reaped)
	}
}
