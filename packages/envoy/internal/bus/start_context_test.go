package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type connectResult struct {
	client *Client
	err    error
	took   time.Duration
}

func connectUnder(ctx context.Context, url string) <-chan connectResult {
	ended := make(chan connectResult, 1)
	go func() {
		started := time.Now()
		client, err := Connect([]string{url}, WithStartContext(ctx))
		ended <- connectResult{client, err, time.Since(started)}
	}()
	return ended
}

func TestAStartContextThatEndsDuringTheFirstSubjectsReadEndsConnectWithItsCause(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	held := hold.Hold(streamInfoSubject)
	ctx, cancel := context.WithCancelCause(t.Context())
	defer cancel(nil)
	ended := connectUnder(ctx, hold.URL())
	testwait.Receive(t, "the hold to withhold the answer to the first read of the stream's subjects", held.Withheld())
	cause := errors.New("the caller's start ended")
	cancel(cause)
	got, ok := testwait.Within(ended, firstStreamSubjectsRead)
	if !ok {
		t.Fatalf("Connect ran on for %s after its start context ended during the first read of the stream's subjects", firstStreamSubjectsRead)
	}
	if got.client != nil {
		got.client.Close()
		t.Fatalf("Connect returned a live client after its start context ended during the first read of the stream's subjects (error %v)", got.err)
	}
	if !errors.Is(got.err, cause) {
		t.Fatalf("Connect after its start context ended = %v, want the context's cause %v", got.err, cause)
	}
}

func TestALongerStartContextKeepsTheFirstSubjectsReadsOwnBound(t *testing.T) {
	t.Parallel()
	hold := testnats.StartReplyHold(t, testnats.URL(t))
	held := hold.Hold(streamInfoSubject)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	ended := connectUnder(ctx, hold.URL())
	const margin = 3 * time.Second
	got, ok := testwait.Within(ended, firstStreamSubjectsRead+margin)
	if !ok {
		t.Fatalf("Connect under a 30 s start context ran on past the first subjects read's own %s and %s more", firstStreamSubjectsRead, margin)
	}
	if got.err != nil {
		t.Fatalf("Connect under a 30 s start context whose subjects read went unanswered = %v, want a client", got.err)
	}
	t.Cleanup(got.client.Close)
	select {
	case <-held.Withheld():
	default:
		t.Fatal("control: the hold withheld no answer to the subjects read, so the row did not hold the read")
	}
	if got.took < firstStreamSubjectsRead {
		t.Fatalf("control: Connect returned after %s, before the subjects read's own %s ended, so the read was not held", got.took, firstStreamSubjectsRead)
	}
}
