package bus

import (
	"context"
	"sync"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/testnats"
)

// unansweredJetStream is a JetStream context that leaves a start's first stream reads unanswered,
// as a server whose meta leader is changing leaves them: the request never reaches the server and
// the caller is given the deadline its wait ran out with. Once the unanswered sends are spent every
// later request reaches the real context, and the counts say how many sends each request took.
type unansweredJetStream struct {
	nats.JetStreamContext
	mu              sync.Mutex
	unansweredReads int
	reads           int
}

// send records one send of a request and reports whether it reaches the server: it does not while
// unanswered sends are left, and each such send spends one.
func (js *unansweredJetStream) send(unanswered, sent *int) bool {
	js.mu.Lock()
	defer js.mu.Unlock()
	*sent++
	if *unanswered > 0 {
		*unanswered--
		return false
	}
	return true
}

func (js *unansweredJetStream) StreamInfo(stream string, opts ...nats.JSOpt) (*nats.StreamInfo, error) {
	if !js.send(&js.unansweredReads, &js.reads) {
		return nil, context.DeadlineExceeded
	}
	return js.JetStreamContext.StreamInfo(stream, opts...)
}

// sent is how many stream reads the start has sent through the context.
func (js *unansweredJetStream) sent() int {
	js.mu.Lock()
	defer js.mu.Unlock()
	return js.reads
}

// A start that finds its bucket reads the bucket's stream for its leader, and that read is sent
// again when the server leaves it unanswered, as the lookup before it is: a member that is not
// the stream's leader leaves it unanswered while that leader is gone (sentAgain). Sent once, it
// ended the start with the bare deadline of one wait. The context here drops the first read of
// the stream the start makes itself (nats.go's lookup reads it through its own request, which
// this context does not see), on a bucket of three copies.
func TestAStartThatFindsItsBucketSendsTheStreamReadAgain(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn, js := memberJetStream(t, cluster, 0)
	config := &nats.KeyValueConfig{Bucket: "envoy_found_read_test", Storage: nats.FileStorage, Replicas: 3}
	testnats.CreateKeyValueOn(t, conn, config)
	if _, err := OpenKeyValueAtStart(t.Context(), conn, js, config.Bucket); err != nil {
		t.Fatalf("open the three-copy bucket: %v", err)
	}
	lost := &unansweredJetStream{JetStreamContext: js, unansweredReads: 1}
	if _, err := OpenKeyValueAtStart(t.Context(), conn, lost, config.Bucket); err != nil {
		t.Fatalf("a start whose first read of its bucket's stream drew no answer = %v, want it to go on", err)
	}
	if reads := lost.sent(); reads < 2 {
		t.Fatalf("stream reads sent = %d, want the lost one and the one sent again", reads)
	}
}
