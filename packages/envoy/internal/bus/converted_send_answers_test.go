package bus

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// answeredEnvelope is a Dispatch envelope on an agent subject named after name, published under a
// Nats-Msg-Id where its caller names none (contracts.DedupeKeyNamesTheUpstreamEvent).
func answeredEnvelope(name string) contracts.Envelope {
	return contracts.Envelope{EventID: "event-" + name, Source: "dispatch", Topic: "notifications.agent.ses_" + name, DedupeKey: "dispatch.event." + name}
}

// requireLegacyRefusal fails the row unless err carries the server's refusal as the legacy context
// answered it: a *nats.APIError with code, which the stored path's readers match (streamFull,
// duplicateInProcess, IsCASConflict, storeRefusal), worded as nats.go words it ("nats: " and the
// server's description), with no *jetstream.APIError beside it.
func requireLegacyRefusal(t *testing.T, what string, err error, code int) {
	t.Helper()
	var refusal *nats.APIError
	if !errors.As(err, &refusal) || int(refusal.ErrorCode) != code {
		t.Fatalf("%s = %v, want the server's refusal %d as a *nats.APIError", what, err, code)
	}
	if !strings.HasSuffix(err.Error(), "nats: "+refusal.Description) {
		t.Fatalf("%s reads %q, want it to end with the legacy wording %q", what, err, "nats: "+refusal.Description)
	}
	if _, converted := errors.AsType[*jetstream.APIError](err); converted {
		t.Fatalf("%s = %v still carries the jetstream package's refusal", what, err)
	}
}

// Each row draws one answer of ## Error mapping (the plan's table of the converted send's errors)
// from a real server and reads it as the stored path's callers read it: the bus's own error, with
// the legacy context's error beside it as its callers matched it before the send moved to the
// jetstream package (storedSendAnswer), and a window's send of the same where the window answers it
// (windowSendAnswer).
func TestTheConvertedSendMapsEachServerAnswerToItsBusError(t *testing.T) {
	t.Parallel()

	t.Run("no stream answers the subject", func(t *testing.T) {
		t.Parallel()
		client := legacyFreeClient(t)
		if err := client.JS().DeleteStream(Stream, nats.Context(rowWait(t))); err != nil {
			t.Fatalf("delete the stream: %v", err)
		}
		item := answeredEnvelope("no_stream")
		_, err := client.PublishStoredAck(rowWait(t), item.Topic, item, "no-stream-1")
		if !errors.Is(err, nats.ErrNoStreamResponse) || errors.Is(err, jetstream.ErrNoStreamResponse) || errors.Is(err, ErrUnacknowledged) {
			t.Fatalf("a stored publish no stream answers = %v, want nats.ErrNoStreamResponse, which stored nothing", err)
		}
		err = <-client.WindowUntil(nil).PublishAsync(item)
		if !errors.Is(err, ErrNotAcknowledged) || !errors.Is(err, nats.ErrNoResponders) || errors.Is(err, jetstream.ErrNoStreamResponse) {
			t.Fatalf("a window's send no stream answers = %v, want ErrNotAcknowledged wrapping nats.ErrNoResponders", err)
		}
	})

	t.Run("a full stream refuses the publish", func(t *testing.T) {
		t.Parallel()
		client := legacyFreeClient(t, WithStreamMaxBytes(16<<10))
		testnats.FillStream(t, client.JS(), Stream, "notifications.agent.ses_fill")
		item := answeredEnvelope("full")
		_, err := client.PublishStoredAck(rowWait(t), item.Topic, item, "full-1")
		if !errors.Is(err, ErrStreamFull) || errors.Is(err, ErrUnacknowledged) {
			t.Fatalf("a stored publish into the full stream = %v, want ErrStreamFull", err)
		}
		requireLegacyRefusal(t, "a stored publish into the full stream", err, jsStreamStoreFailed)
		if err := <-client.WindowUntil(nil).PublishAsync(item); !errors.Is(err, ErrStreamFull) {
			t.Fatalf("a window's send into the full stream = %v, want ErrStreamFull", err)
		}
	})

	t.Run("a write under a last sequence that moved", func(t *testing.T) {
		t.Parallel()
		client := legacyFreeClient(t)
		ctx := rowWait(t)
		cursor := KeptRoleCursorSubject("answers")
		if _, err := client.PublishCursorAt(ctx, cursor, []byte(`{"cursor":1}`), 0); err != nil {
			t.Fatalf("the first cursor write: %v", err)
		}
		_, err := client.PublishCursorAt(ctx, cursor, []byte(`{"cursor":2}`), 0)
		if !errors.Is(err, ErrCursorMoved) || !IsCASConflict(err) {
			t.Fatalf("a cursor write at a sequence another moved = %v, want ErrCursorMoved", err)
		}
		requireLegacyRefusal(t, "a cursor write at a sequence another moved", err, int(nats.JSErrCodeStreamWrongLastSequence))
		write := SubjectWrite{Subject: KeptRoleCursorSubject("answers-subject"), Data: []byte(`{}`)}
		if _, err := client.PublishIfLastSubjectSequence(ctx, Stream, write, "", 0); err != nil {
			t.Fatalf("the first subject write: %v", err)
		}
		if _, err := client.PublishIfLastSubjectSequence(ctx, Stream, write, "", 0); !errors.Is(err, ErrWrongLastSequence) {
			t.Fatalf("a subject write at a sequence another moved = %v, want ErrWrongLastSequence", err)
		}
	})

	t.Run("any other refusal of the stream", func(t *testing.T) {
		t.Parallel()
		client := legacyFreeClient(t)
		info, err := client.JS().StreamInfo(Stream, nats.Context(rowWait(t)))
		if err != nil {
			t.Fatalf("read the stream: %v", err)
		}
		const maxMsgSize = 512
		limited := info.Config
		limited.MaxMsgSize = maxMsgSize
		if _, err := client.JS().UpdateStream(&limited, nats.Context(rowWait(t))); err != nil {
			t.Fatalf("limit the stream's messages to %d bytes: %v", maxMsgSize, err)
		}
		item := answeredEnvelope("refused")
		item.PayloadSummary = strings.Repeat("x", 2*maxMsgSize)
		_, err = client.PublishStoredAck(rowWait(t), item.Topic, item, "refused-1")
		if errors.Is(err, ErrStreamFull) || errors.Is(err, ErrDuplicateInProcess) || errors.Is(err, ErrUnacknowledged) {
			t.Fatalf("a stored publish past the stream's message size = %v, want the server's refusal alone", err)
		}
		var refusal *nats.APIError
		if !errors.As(err, &refusal) {
			t.Fatalf("a stored publish past the stream's message size = %v, want the server's refusal", err)
		}
		requireLegacyRefusal(t, "a stored publish past the stream's message size", err, int(refusal.ErrorCode))
		if _, err := client.Store(rowWait(t), item.Topic, "refused-2", item); !errors.Is(err, ErrStreamRefused) {
			t.Fatalf("a store past the stream's message size = %v, want ErrStreamRefused", err)
		}
		err = <-client.WindowUntil(nil).PublishAsync(item)
		requireLegacyRefusal(t, "a window's send past the stream's message size", err, int(refusal.ErrorCode))
	})

	t.Run("NATS denies the publish", func(t *testing.T) {
		t.Parallel()
		seed, public := testnats.User(t)
		uri := testnats.StartNkeyGranted(t, public, "$JS.API.>", "_INBOX.>").URL
		client, err := ConnectOwningStream([]string{uri}, Answered(t, WithEnvironment(testnats.SeedOnly(seed)), WithPublishAcknowledgementClock(clocktest.New(time.Unix(0, 0))))...)
		if err != nil {
			t.Fatalf("connect as the granted user: %v", err)
		}
		t.Cleanup(client.Close)
		item := answeredEnvelope("denied")
		testwait.Returns(t, "the denied stored publish to be answered", func() {
			_, err = client.PublishStoredAck(context.Background(), item.Topic, item, "denied-1")
		})
		if !errors.Is(err, ErrPublishDenied) || !errors.Is(err, nats.ErrPermissionViolation) || errors.Is(err, ErrUnacknowledged) {
			t.Fatalf("a stored publish the grant denies = %v, want ErrPublishDenied", err)
		}
		testwait.Returns(t, "the denied window send to be answered", func() {
			err = <-client.WindowUntil(nil).PublishAsync(item)
		})
		if !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("a window's send the grant denies = %v, want ErrPublishDenied", err)
		}
	})

	t.Run("the stream acknowledges a duplicate", func(t *testing.T) {
		t.Parallel()
		client := legacyFreeClient(t)
		item := answeredEnvelope("duplicate")
		first, err := client.PublishStoredAck(rowWait(t), item.Topic, item, "duplicate-1")
		if err != nil {
			t.Fatalf("the first publish: %v", err)
		}
		again, err := client.PublishStoredAck(rowWait(t), item.Topic, item, "duplicate-1")
		if err != nil || !again.Duplicate || again.Sequence != first.Sequence || again.Stream != Stream {
			t.Fatalf("the same publish again = %+v, %v; want the duplicate of the copy at %d", again, err, first.Sequence)
		}
		if err := <-client.WindowUntil(nil).PublishStoredAsync(item.Topic, item, "duplicate-1"); err != nil {
			t.Fatalf("a window's send of the same id = %v, want its duplicate acknowledged", err)
		}
	})

	// A three-copy stream's leader whose routes are frozen takes a publish and cannot store it: the
	// publish draws no answer, a second under the same id meanwhile is refused as still in process,
	// and once the routes thaw the same id is answered as the duplicate of the first's copy. A write
	// whose subject's last sequence another write is still replicating is refused 10164.
	t.Run("the leader of a three-copy stream", func(t *testing.T) {
		t.Parallel()
		cluster := testnats.StartCluster(t, 3)
		startOnCluster(t, cluster, WithReplicas(3), WithKeepInterval(time.Hour))
		admin := cluster.JetStream(t)
		leader := cluster.Member(testnats.AwaitStreamCopies(t, admin, Stream, 3).Cluster.Leader)
		if leader < 0 {
			t.Fatal("the stream's leader is no member of the cluster")
		}
		client, err := Connect([]string{cluster.Servers[leader].URL()}, WithStreamSubjectsRefresh(time.Hour))
		if err != nil {
			t.Fatalf("connect to the stream's leader: %v", err)
		}
		t.Cleanup(client.Close)
		item := answeredEnvelope("in_process")

		thaw := cluster.FreezeRoutes(t)
		t.Cleanup(thaw)
		unanswered, cancel := context.WithTimeout(rowWait(t), time.Second)
		_, err = client.PublishStoredAck(unanswered, item.Topic, item, "in-process-1")
		cancel()
		if !errors.Is(err, ErrUnacknowledged) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("a stored publish the leader cannot store = %v, want ErrUnacknowledged wrapping the deadline", err)
		}
		_, err = client.PublishStoredAck(rowWait(t), item.Topic, item, "in-process-1")
		if !errors.Is(err, ErrDuplicateInProcess) || errors.Is(err, ErrUnacknowledged) {
			t.Fatalf("the same publish while the first is in process = %v, want ErrDuplicateInProcess", err)
		}
		requireLegacyRefusal(t, "the same publish while the first is in process", err, jsStreamDuplicateMessageConflict)
		thaw()
		ack := testwait.Until(t, "the first publish's copy to be stored once the routes thaw", func() (StoredAck, bool) {
			ack, err := client.PublishStoredAck(rowWait(t), item.Topic, item, "in-process-1")
			return ack, err == nil
		})
		stored, err := admin.GetMsg(Stream, ack.Sequence, nats.Context(rowWait(t)))
		if err != nil {
			t.Fatalf("read the copy at %d: %v", ack.Sequence, err)
		}
		if !ack.Duplicate || stored.Header.Get(nats.MsgIdHdr) != "in-process-1" {
			t.Fatalf("the publish after the thaw = %+v naming a copy under %q, want the duplicate of the first's copy", ack, stored.Header.Get(nats.MsgIdHdr))
		}

		cursor := KeptRoleCursorSubject("replicating")
		last, err := client.PublishCursorAt(rowWait(t), cursor, []byte(`{"cursor":1}`), 0)
		if err != nil {
			t.Fatalf("the first cursor write: %v", err)
		}
		release := cluster.HoldReplicatingWrite(t, Stream, cursor)
		_, err = client.PublishCursorAt(rowWait(t), cursor, []byte(`{"cursor":2}`), last)
		release()
		if !errors.Is(err, ErrCursorMoved) {
			t.Fatalf("a cursor write meeting a write still being replicated = %v, want ErrCursorMoved", err)
		}
		requireLegacyRefusal(t, "a cursor write meeting a write still being replicated", err, int(wrongLastSequenceReplicated.ErrorCode))
	})
}
