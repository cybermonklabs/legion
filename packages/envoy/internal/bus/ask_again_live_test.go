//go:build natslive

package bus

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// proxiedStream is a stream of six copies on ses_a's mailbox, their sequences, and a client that
// reaches it through proxy alone.
func proxiedStream(t *testing.T, stream string) (*Client, *testnats.Proxy, jetstream.JetStream, []uint64) {
	t.Helper()
	_, js := subjectStream(t, stream, "mailbox.>")
	var seqs []uint64
	for range 6 {
		seqs = append(seqs, storeMessage(t, js, "mailbox.ses_a.ctx_1", nil, "copy"))
	}
	proxy := testnats.StartProxy(t, testnats.URL(t))
	t.Cleanup(proxy.Restore)
	return serverClient(t, proxy.URL()), proxy, js, seqs
}

// consumersOf is the name of each consumer stream holds.
func consumersOf(t *testing.T, js jetstream.JetStream, stream string) []string {
	t.Helper()
	handle, err := js.Stream(testwait.Context(t), stream)
	if err != nil {
		t.Fatalf("open %s: %v", stream, err)
	}
	var names []string
	listed := handle.ConsumerNames(testwait.Context(t))
	for name := range listed.Name() {
		names = append(names, name)
	}
	if err := listed.Err(); err != nil {
		t.Fatalf("list %s's consumers: %v", stream, err)
	}
	return names
}

// Each read of a stream through a client, whose first request is lost on its way to the server, is
// asked again under AskAgain and answered.
func TestAReadWhoseRequestIsLostIsAskedAgain(t *testing.T) {
	t.Parallel()
	const stream = "ASK_AGAIN_LOST"
	client, proxy, _, seqs := proxiedStream(t, stream)
	for _, row := range []struct {
		name, request string
		read          func(ctx context.Context) (uint64, error)
	}{
		{"StreamStatus", "STREAM.INFO", func(ctx context.Context) (uint64, error) {
			status, err := client.StreamStatus(ctx, stream, "")
			return status.LastSequence, err
		}},
		{"LastBySubject", "STREAM.MSG.GET", func(ctx context.Context) (uint64, error) {
			message, err := client.LastBySubject(ctx, stream, "mailbox.ses_a.ctx_1")
			return message.Sequence, err
		}},
	} {
		lost := proxy.Withhold(jsAPI(row.request, stream), "")
		ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
		read := runCall(func() (uint64, error) { return row.read(AskAgain(ctx, 200*time.Millisecond, time.Millisecond)) })
		testwait.Receive(t, row.name+"'s first request", lost.Held())
		lost.Drop()
		got, err := read.await(t, row.name+" to end")
		cancel()
		if last := seqs[len(seqs)-1]; err != nil || got != last {
			t.Errorf("%s whose first request was lost = %d, %v; want %d", row.name, got, err, last)
		}
	}
}

// A reader whose create's answer is lost is made under a new name, and Close deletes the consumer the
// server made for the lost one too. A create that its context ends while no server answers it answers
// a reader beside the context's error, and Close deletes the consumer the server made for it.
func TestAReaderAskedForAgainTakesANewNameAndDeletesEachAtClose(t *testing.T) {
	t.Parallel()
	const stream = "ASK_AGAIN_CREATE"
	client, proxy, js, seqs := proxiedStream(t, stream)
	proxy.FreezeServerReplies()
	opened := runCall(func() (*Reader, error) {
		return client.OpenReader(AskAgain(testwait.Context(t), 200*time.Millisecond, time.Millisecond), stream, "mailbox.ses_a.*", 0)
	})
	testwait.Until(t, "the server to make a second consumer while it answers no create", func() ([]string, bool) {
		names := consumersOf(t, js, stream)
		return names, len(names) >= 2
	})
	proxy.Restore()
	reader, err := opened.await(t, "the reader to open")
	if err != nil {
		t.Fatalf("OpenReader whose first create's answer was lost: %v", err)
	}
	if len(reader.left) == 0 || slices.Contains(reader.left, reader.name) {
		t.Fatalf("the reader reads with %s and left %v, want a new name beside the one whose answer was lost", reader.name, reader.left)
	}
	if read, _ := readAll(t, reader, 4); !slices.Equal(sequencesOf(read), seqs) {
		t.Errorf("the reader read %v, want %v", sequencesOf(read), seqs)
	}
	if err := reader.Close(testwait.Context(t)); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if names := consumersOf(t, js, stream); len(names) != 0 {
		t.Errorf("after Close the stream holds %v, want no consumer the reader asked for", names)
	}

	proxy.FreezeServerReplies()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	cut := runCall(func() (*Reader, error) {
		return client.OpenReader(AskAgain(ctx, time.Minute, time.Millisecond), stream, "mailbox.ses_a.*", 0)
	})
	testwait.Until(t, "the server to make a consumer while it answers no create", func() ([]string, bool) {
		names := consumersOf(t, js, stream)
		return names, len(names) > 0
	})
	cancel()
	ended, err := cut.await(t, "the create its context ended to end")
	proxy.Restore()
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("OpenReader whose context ended during its create ended with %v, want %v", err, context.Canceled)
	}
	if ended == nil {
		t.Fatalf("OpenReader whose context ended during its create answered no reader to close, and the stream holds %v", consumersOf(t, js, stream))
	}
	if err := ended.Close(testwait.Context(t)); err != nil {
		t.Fatalf("Close of the reader whose create its context ended: %v", err)
	}
	if names := consumersOf(t, js, stream); len(names) != 0 {
		t.Errorf("after Close the stream holds %v, want no consumer that the ended create asked for", names)
	}
}

// Under AskAgain a pull whose deliveries never arrive ends the reader, whose consumer has passed
// them, with no pull of that consumer again. A reader opened after the last message the first
// answered reads the rest, each once and in order.
func TestAPullWhoseDeliveriesAreLostEndsTheReader(t *testing.T) {
	t.Parallel()
	const stream = "ASK_AGAIN_PULL"
	client, proxy, _, seqs := proxiedStream(t, stream)
	bounded, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	defer cancel()
	ctx := AskAgain(bounded, time.Second, time.Millisecond)
	reader, err := client.OpenReader(ctx, stream, "mailbox.ses_a.*", 0, WithoutEmptyPullCount())
	if err != nil {
		t.Fatalf("OpenReader: %v", err)
	}
	t.Cleanup(func() { _ = reader.Close(testwait.Context(t)) })
	first, _, err := reader.Next(ctx, 2)
	if err != nil || !slices.Equal(sequencesOf(first), seqs[:2]) {
		t.Fatalf("the first Next = %v, %v; want %v", sequencesOf(first), err, seqs[:2])
	}
	proxy.FreezeServerReplies()
	lost, _, err := reader.Next(ctx, 4)
	proxy.Restore()
	if !errors.Is(err, ErrPullUnanswered) || len(lost) != 0 {
		t.Fatalf("the Next whose deliveries were lost = %v, %v; want ErrPullUnanswered", sequencesOf(lost), err)
	}
	if again, _, err := reader.Next(ctx, 4); !errors.Is(err, ErrPullUnanswered) || len(again) != 0 {
		t.Fatalf("a Next after it = %v, %v; want the reader ended by ErrPullUnanswered", sequencesOf(again), err)
	}
	next, err := client.OpenReader(testwait.Context(t), stream, "mailbox.ses_a.*", seqs[1]+1)
	if err != nil {
		t.Fatalf("open the reader that goes on: %v", err)
	}
	t.Cleanup(func() { _ = next.Close(testwait.Context(t)) })
	if rest, _ := readAll(t, next, 4); !slices.Equal(sequencesOf(rest), seqs[2:]) {
		t.Errorf("the reader that goes on read %v, want %v", sequencesOf(rest), seqs[2:])
	}
}
