package bus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// StreamExists reports absence only when the stream info request answers not-found. A copy that
// answers without naming a leader still exists; a server that cannot answer tells us nothing.
func TestStreamExistsAnswersByWhatTheServerSays(t *testing.T) {
	t.Parallel()
	t.Run("present then deleted", func(t *testing.T) {
		_, url := testnats.Start(t)
		client := connectForStreamRead(t, url)
		provisionStreamForRead(t, client)
		ctx := testwait.Context(t)
		if exists, err := client.StreamExists(ctx); !exists || err != nil {
			t.Fatalf("read the provisioned stream = (%t, %v), want (true, nil)", exists, err)
		}
		if err := client.JS().DeleteStream(Stream, nats.Context(ctx)); err != nil {
			t.Fatalf("delete the stream: %v", err)
		}
		if exists, err := client.StreamExists(ctx); exists || err != nil {
			t.Fatalf("read the deleted stream = (%t, %v), want (false, nil)", exists, err)
		}
	})
	t.Run("JetStream disabled", func(t *testing.T) {
		_, url := testnats.StartConfig(t, "", nil, true)
		client := connectForStreamRead(t, url)
		if exists, err := client.StreamExists(testwait.Context(t)); exists || !errors.Is(err, nats.ErrJetStreamNotEnabled) {
			t.Fatalf("read without JetStream = (%t, %v), want (false, nats.ErrJetStreamNotEnabled)", exists, err)
		}
	})
	t.Run("info request denied", func(t *testing.T) {
		seed, user := testnats.User(t)
		grant := testnats.StartNkeyGranted(t, user, "_INBOX.>", jsAPI("INFO"))
		client := connectForStreamRead(t, grant.URL, WithEnvironment(testnats.SeedOnly(seed)))
		if exists, err := client.StreamExists(testwait.Context(t)); exists || !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("read with no grant for stream info = (%t, %v), want (false, ErrPublishDenied)", exists, err)
		}
	})
	t.Run("no answer", func(t *testing.T) {
		server, url := testnats.Start(t)
		client := connectForStreamRead(t, url)
		provisionStreamForRead(t, client)
		thaw := server.Freeze(t)
		defer thaw()
		ctx, cancel := context.WithTimeout(testwait.Context(t), time.Second)
		defer cancel()
		if exists, err := client.StreamExists(ctx); exists || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("read while the server is frozen = (%t, %v), want (false, context.DeadlineExceeded)", exists, err)
		}
	})
	t.Run("no stream leader", func(t *testing.T) {
		// Keep metadata quorum when two of the stream's three members stop.
		cluster := testnats.StartCluster(t, 5)
		cluster.CreateStream(t, nats.StreamConfig{
			Name: Stream, Subjects: []string{"notifications.agent.>"}, Replicas: 3,
		})
		held := testnats.HoldStreamWithoutLeader(t, cluster, Stream, RequestTimeout)
		client := connectForStreamRead(t, cluster.Servers[held.Kept].URL())
		if exists, err := client.StreamExists(testwait.Context(t)); !exists || err != nil {
			t.Fatalf("read the copy that named no leader = (%t, %v), want (true, nil)", exists, err)
		}
	})
}

// streamLossWithin is how long after the drop a stream read whose reply the drop lost may take to
// answer the loss: Dispatch's start check bounds its read to the same 5 s (startStreamReadWait).
const streamLossWithin = 5 * time.Second

// A stream read whose reply the drop of its connection lost answers the loss while the connection
// is still down, within streamLossWithin of the drop: the hold withholds the read's reply, then
// cuts the connection and refuses every reconnect until the read has answered. The read's own
// listener, registered before its request goes out (streamReadWatch), takes nats.go's report of
// the drop itself.
func TestAStreamReadLostWithItsConnectionAnswersTheLossWhileItsConnectionIsDown(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartReplyHold(t, url)
	t.Cleanup(hold.Restore)
	client := connectForStreamRead(t, hold.URL(), WithStreamSubjectsRefresh(time.Hour))
	provisionStreamForRead(t, client)
	conn := client.Connection()

	held := hold.Hold(jsAPI("STREAM.INFO", Stream))
	ctx := testwait.Context(t)
	answer := make(chan error, 1)
	go func() {
		_, err := client.StreamExists(ctx)
		answer <- err
	}()
	testwait.Receive(t, "the hold to withhold the read's reply", held.Withheld())
	hold.Cut()
	err, answered := testwait.Within(answer, streamLossWithin)
	if !answered {
		t.Fatalf("the read whose reply the drop lost did not answer within %s of the drop, want ErrRequestLostWithConnection", streamLossWithin)
	}
	if conn.IsConnected() {
		t.Fatalf("the read answered %v only once the client was connected again, want it answered while the connection was down", err)
	}
	if !errors.Is(err, ErrRequestLostWithConnection) {
		t.Fatalf("the read whose reply the drop lost answered %v, want ErrRequestLostWithConnection", err)
	}
}

// streamReadArm is the order in which a cut-off row has the stream read's wait take its request's
// answer and its listener's report (streamReadWatch).
type streamReadArm uint8

const (
	// noArm holds nothing: the read on a connection closed before it began.
	noArm streamReadArm = iota
	// answerFirst holds the wait until the request has answered, so the wait finds the answer, and
	// the report beside it, already ready.
	answerFirst
	// reportFirst holds the request's answer until the wait has taken the report, and the wait
	// until the answer is there, so the wait reads the answer after the report.
	reportFirst
)

func connectForStreamRead(t *testing.T, url string, options ...ConnectOption) *Client {
	t.Helper()
	client, err := Connect([]string{url}, options...)
	if err != nil {
		t.Fatalf("connect the stream reader: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func provisionStreamForRead(t *testing.T, client *Client) {
	t.Helper()
	testnats.CreateStreamOn(t, client.Connection(), nats.StreamConfig{
		Name: Stream, Subjects: []string{"notifications.agent.>"},
	})
}
