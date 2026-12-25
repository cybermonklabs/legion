package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
)

// A request wait set through ClientOn bounds each request of the client on a connection dialled
// elsewhere: a read of a stream whose answer the server never sends, with a context that names no
// deadline, ends at that wait, not at RequestTimeout.
func TestARequestWaitSetThroughClientOnBoundsARequestWithNoAnswer(t *testing.T) {
	t.Parallel()
	server, uri := testnats.Start(t)
	client := ClientOn(testnats.Connect(t, uri), WithRequestWait(50*time.Millisecond))
	t.Cleanup(server.FreezeReplies(t))
	began := time.Now()
	read := runCall(func() (StreamStatus, error) { return client.StreamStatus(context.Background(), Stream, "") })
	_, err := read.await(t, "the client's unanswered read of the stream to give up")
	took := time.Since(began)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrReconnecting) {
		t.Fatalf("the unanswered read ended with %v, want its request wait's deadline", err)
	}
	if took >= RequestTimeout {
		t.Fatalf("the unanswered read ended after %v, want its request wait of 50ms, under RequestTimeout (%v)", took, RequestTimeout)
	}
}
