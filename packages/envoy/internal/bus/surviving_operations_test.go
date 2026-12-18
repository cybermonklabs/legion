package bus

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// withoutLegacyContext puts in client's place of its legacy JetStream context one whose every call
// fails: a context on a connection closed before its first call, which nats.go answers
// nats.ErrConnectionClosed.
func withoutLegacyContext(t *testing.T, client *Client) {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	js, err := conn.JetStream()
	if err != nil {
		t.Fatalf("open a legacy context on a connection of its own: %v", err)
	}
	conn.Close()
	client.mu.Lock()
	client.js = js
	client.mu.Unlock()
}

// legacyFreeClient is a client owning the notification stream on the test's own server, made with
// options, whose keeper and own read of the deployed stream's subjects run only every hour, so
// neither puts back nor reads a change a row makes to the stream.
func legacyFreeClient(t *testing.T, options ...ConnectOption) *Client {
	t.Helper()
	client, err := ConnectOwningStream([]string{testnats.URL(t)}, append([]ConnectOption{WithKeepInterval(time.Hour), WithStreamSubjectsRefresh(time.Hour)}, options...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

// The surviving operations use the client's jetstream handle, not its legacy context, which the
// retiring operations and JS() keep. Each row replaces the legacy context with one whose calls
// fail once the stream is set up. An operation that still reads or sends through that context
// meets nats.ErrConnectionClosed.
func TestTheSurvivingOperationsUseNoLegacyContext(t *testing.T) {
	t.Parallel()

	t.Run("notification stream existence", func(t *testing.T) {
		t.Parallel()
		client := legacyFreeClient(t)
		withoutLegacyContext(t, client)
		ctx := rowWait(t)
		if exists, err := client.StreamExists(ctx); !exists || err != nil {
			t.Fatalf("read the stream without the legacy context = (%t, %v), want (true, nil)", exists, err)
		}
		_, js := client.jetStreamHandle()
		if err := js.DeleteStream(ctx, Stream); err != nil {
			t.Fatalf("delete the stream through the native handle: %v", err)
		}
		if exists, err := client.StreamExists(ctx); exists || err != nil {
			t.Fatalf("read the deleted stream without the legacy context = (%t, %v), want (false, nil)", exists, err)
		}
	})
	item := contracts.Envelope{EventID: "event-legacy-free", Source: "dispatch", Topic: "notifications.agent.ses_legacy_free", DedupeKey: "dispatch.event.legacy_free"}

	t.Run("the read of the deployed stream's subjects", func(t *testing.T) {
		t.Parallel()
		client := legacyFreeClient(t)
		const added = "notifications.legacyfree.>"
		info, err := client.JS().StreamInfo(Stream, nats.Context(rowWait(t)))
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		extended := info.Config
		extended.Subjects = append(slices.Clone(extended.Subjects), added)
		if _, err := client.JS().UpdateStream(&extended, nats.Context(rowWait(t))); err != nil {
			t.Fatalf("add %s to the stream: %v", added, err)
		}
		withoutLegacyContext(t, client)
		if !client.readDeployedSubjects(rowWait(t), client.Connection(), streamSubjectsRead) {
			t.Fatal("the read of the deployed subjects was refused")
		}
		if read := client.deployedSubjects.Load(); read == nil || !slices.Contains(read.subjects, added) {
			t.Fatalf("the client keeps the deployed subjects %+v, want the read to have kept %s", read, added)
		}
	})

	t.Run("a stored publish, its duplicate, a store and a cursor write", func(t *testing.T) {
		t.Parallel()
		client := legacyFreeClient(t)
		withoutLegacyContext(t, client)
		ctx := rowWait(t)
		first, err := client.PublishStoredAck(ctx, item.Topic, item, "legacy-free-1")
		if err != nil || first.Sequence == 0 || first.Duplicate {
			t.Fatalf("a stored publish = %+v, %v; want a new copy stored", first, err)
		}
		again, err := client.PublishStoredAck(ctx, item.Topic, item, "legacy-free-1")
		if err != nil || !again.Duplicate || again.Sequence != first.Sequence {
			t.Fatalf("the same publish again = %+v, %v; want the duplicate of the copy at %d", again, err, first.Sequence)
		}
		if stored, err := client.Store(ctx, item.Topic, "legacy-free-2", item); err != nil || stored.Sequence <= first.Sequence {
			t.Fatalf("a store = %+v, %v; want a new copy after %d", stored, err, first.Sequence)
		}
		if sequence, err := client.PublishCursorAt(ctx, KeptRoleCursorSubject("legacy-free"), []byte(`{"cursor":1}`), 0); err != nil || sequence == 0 {
			t.Fatalf("a cursor write = %d, %v; want it stored", sequence, err)
		}
	})

	t.Run("a stored publish's read of a stream that no longer captures its subject", func(t *testing.T) {
		t.Parallel()
		client, counted := countedClient(t)
		info, err := client.JS().StreamInfo(Stream, nats.Context(rowWait(t)))
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		narrowed := info.Config
		narrowed.Subjects = slices.DeleteFunc(slices.Clone(info.Config.Subjects), func(s string) bool { return s == "notifications.agent.>" })
		if _, err := client.JS().UpdateStream(&narrowed, nats.Context(rowWait(t))); err != nil {
			t.Fatalf("move the stream off notifications.agent.>: %v", err)
		}
		withoutLegacyContext(t, client)
		ctx, end := context.WithCancel(rowWait(t))
		defer end()
		counted.read = func(sent int) {
			if sent == 2 {
				end()
			}
		}
		_, err = client.PublishStoredAck(ctx, item.Topic, item, "")
		if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
			t.Fatalf("a publish to a subject the stream does not capture = %v, want nats.ErrNoStreamResponse", err)
		}
		if sent := counted.messages(); !slices.Equal(sent, []uint64{1}) {
			t.Fatalf("messages the connection sent during each publish = %v, want [1]: the read of the stream found it does not capture the subject", sent)
		}
	})

	t.Run("a stored publish's read of the stream names", func(t *testing.T) {
		t.Parallel()
		client, counted := offSubjectClient(t)
		observed := &storedListedJS{JetStream: counted.JetStream, counted: counted}
		counted.JetStream = observed
		counted.after = func(n int, err error) {
			if n == 1 && isNoStreamResponse(err) {
				counted.off.Store(false)
			}
		}
		withoutLegacyContext(t, client)
		ack, err := client.PublishStoredAck(rowWait(t), item.Topic, item, "")
		observed.mu.Lock()
		names := slices.Clone(observed.names)
		observed.mu.Unlock()
		if len(names) != 1 || names[0].name != Stream || names[0].err != nil {
			t.Fatalf("the reads of the stream names = %+v, want one listing %s", names, Stream)
		}
		if err != nil || ack.Sequence == 0 {
			t.Fatalf("the publish the stream names listed = %+v, %v; want it sent again and stored", ack, err)
		}
	})

	t.Run("a window's publishes", func(t *testing.T) {
		t.Parallel()
		client := legacyFreeClient(t)
		withoutLegacyContext(t, client)
		window := client.WindowUntil(nil)
		if err := <-window.PublishAsync(item); err != nil {
			t.Fatalf("a window's publish under the envelope's id = %v, want it stored", err)
		}
		plain := item
		plain.Source, plain.DedupeKey = "test", "plain"
		if err := <-window.PublishStoredAsync(item.Topic, plain, ""); err != nil {
			t.Fatalf("a window's publish under no id = %v, want it stored", err)
		}
		if err := <-window.PublishStoredAsync(item.Topic, item, ForwardMsgID(item.DedupeKey, item.Topic)); err != nil {
			t.Fatalf("a window's publish of a copy the stream holds = %v, want its duplicate acknowledged", err)
		}
		_, js := client.jetStreamHandle()
		stream, err := js.Stream(rowWait(t), Stream)
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		if held := stream.CachedInfo().State.Msgs; held != 2 {
			t.Fatalf("the stream holds %d messages, want the window's 2", held)
		}
	})
}
