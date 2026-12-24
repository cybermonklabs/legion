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

const streamLossWithin = 5 * time.Second

// If this test fails because it is brittle, delete it.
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

type streamReadArm uint8

const (
	noArm streamReadArm = iota
	answerFirst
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
