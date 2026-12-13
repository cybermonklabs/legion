package bus_test

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestFetchPullReplicatedClusterHandlesEarly409BatchCompletedAndMaxBytes(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	conn := testnats.Connect(t, cluster.URL())
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)

	_, err = js.AddStream(&natsgo.StreamConfig{
		Name:      "PULL_REPL",
		Subjects:  []string{"pull.repl.>"},
		Storage:   natsgo.FileStorage,
		Replicas:  3,
		Retention: natsgo.InterestPolicy,
	})
	require.NoError(t, err)
	testnats.AwaitSettledStream(t, js, "PULL_REPL")

	info, err := js.AddConsumer("PULL_REPL", &natsgo.ConsumerConfig{
		Durable:       "pull-repl-durable",
		FilterSubject: "pull.repl.>",
		AckPolicy:     natsgo.AckExplicitPolicy,
		AckWait:       30 * time.Second,
		MaxAckPending: 1000,
		Replicas:      3,
	})
	require.NoError(t, err)
	cluster.AwaitStream(t, "PULL_REPL", "pull.repl.probe")
	pull, err := bus.BindPull(conn, info, "pull.repl.>")
	require.NoError(t, err)

	// Publish 5 full batches of small messages so every batch fulfills batch=32 with remaining
	// max_bytes, causing nats-server to send 409 Batch Completed ahead of Raft-replicated messages.
	// maxBytes is the processor's GitHub prefetch budget: eight of the intake streams' largest
	// messages, 1 MiB, each with 8 KiB for its headers.
	const (
		batch    = 32
		batches  = 5
		total    = batch * batches
		maxBytes = 8 * ((1 << 20) + (8 << 10))
	)
	for i := range total {
		_, err := js.Publish(fmt.Sprintf("pull.repl.small.%04d", i), []byte(`{"ok":true}`))
		require.NoError(t, err)
	}
	seen := make(map[string]struct{}, total)
	for round := range batches {
		ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
		msgs, err := pull.Fetch(ctx, batch, maxBytes)
		cancel()
		require.NoError(t, err, "replicated batch %d failed on early 409 Batch Completed", round)
		require.Len(t, msgs, batch, "replicated batch %d dropped messages behind early 409", round)
		for _, msg := range msgs {
			seen[msg.Subject] = struct{}{}
			require.NoError(t, msg.AckSync())
		}
	}
	require.Len(t, seen, total)

	// Publish 5 large messages and pull with a byte budget fitting only 2, so nats-server sends
	// 409 Message Size Exceeds MaxBytes (Nats-Pending-Messages: 3) ahead of the 2 replicated
	// deliveries.
	large := []byte(`{"pad":"` + strings.Repeat("x", 64<<10) + `"}`)
	for i := range 5 {
		_, err := js.Publish(fmt.Sprintf("pull.repl.large.%02d", i), large)
		require.NoError(t, err)
	}
	ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	got, err := pull.Fetch(ctx, 5, 160<<10)
	cancel()
	require.NoError(t, err)
	require.Len(t, got, 2)
	for _, msg := range got {
		require.NoError(t, msg.AckSync())
	}
	ctx, cancel = context.WithTimeout(testwait.Context(t), 5*time.Second)
	rest, err := pull.Fetch(ctx, 5, 1<<20)
	cancel()
	require.NoError(t, err)
	require.Len(t, rest, 3)
	for _, msg := range rest {
		require.NoError(t, msg.AckSync())
	}
}

func TestFetchPullHonorsMaxBytesAndConsumerDeleted(t *testing.T) {
	t.Parallel()
	conn, js := pullStream(t)
	payload := []byte(`{"pad":"` + strings.Repeat("x", 64<<10) + `"}`)
	for i := range 5 {
		_, err := js.Publish(fmt.Sprintf("pull.bind.max-bytes.%02d", i), payload)
		require.NoError(t, err)
	}
	info, err := js.AddConsumer(pullStreamName, &natsgo.ConsumerConfig{
		Durable:       "pull-bytes-durable",
		FilterSubject: pullStreamSubjects,
		AckPolicy:     natsgo.AckExplicitPolicy,
		AckWait:       30 * time.Second,
		MaxAckPending: 1000,
	})
	require.NoError(t, err)
	pull, err := bus.BindPull(conn, info, pullStreamSubjects)
	require.NoError(t, err)

	ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	msgs, err := pull.Fetch(ctx, 5, 160<<10)
	cancel()
	require.NoError(t, err)
	require.Len(t, msgs, 2)
	for _, msg := range msgs {
		require.NoError(t, msg.AckSync())
	}

	ctx, cancel = context.WithTimeout(testwait.Context(t), 5*time.Second)
	rest, err := pull.Fetch(ctx, 5, 1<<20)
	cancel()
	require.NoError(t, err)
	require.Len(t, rest, 3)
	for _, msg := range rest {
		require.NoError(t, msg.AckSync())
	}

	done := make(chan error, 1)
	waitCtx, waitCancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	defer waitCancel()
	go func() {
		_, err := pull.Fetch(waitCtx, 1, 1<<20)
		done <- err
	}()
	testwait.Until(t, "fetch to wait on durable", func() (int, bool) {
		waiting, err := js.ConsumerInfo(pullStreamName, info.Name)
		if err != nil {
			return 0, false
		}
		return waiting.NumWaiting, waiting.NumWaiting == 1
	})
	require.NoError(t, js.DeleteConsumer(pullStreamName, info.Name))
	require.ErrorIs(t, testwait.Receive(t, "deleted consumer error", done), natsgo.ErrConsumerDeleted)
}

// Fetch joins its connection-status watcher before it returns, so no goroutine or status listener
// of a pull outlives it, both for a pull its message answered and for one whose wait ran out.
func TestFetchJoinsItsStatusWatcherBeforeReturning(t *testing.T) {
	// Not parallel: it reads every goroutine of the binary, where another test's pull would show.
	conn, js := pullStream(t)
	info, err := js.AddConsumer(pullStreamName, &natsgo.ConsumerConfig{Durable: "pull-watcher-durable", FilterSubject: pullStreamSubjects, AckPolicy: natsgo.AckExplicitPolicy})
	require.NoError(t, err)
	pull, err := bus.BindPull(conn, info, pullStreamSubjects)
	require.NoError(t, err)
	const watcher = "bus.DurablePull.Fetch.func1"
	stacks := make([]byte, 1<<20)
	requireNoWatcher := func(i int, which string) {
		t.Helper()
		n := runtime.Stack(stacks, true)
		require.NotContains(t, string(stacks[:n]), watcher, "pull %d (%s) returned with its status watcher still running", i, which)
	}
	for i := range 50 {
		_, err := js.Publish(fmt.Sprintf("pull.bind.watcher.%02d", i), []byte(`{"ok":true}`))
		require.NoError(t, err)
		ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
		msgs, err := pull.Fetch(ctx, 1, 1<<20)
		cancel()
		requireNoWatcher(i, "answered")
		require.NoError(t, err)
		require.Len(t, msgs, 1)
		require.NoError(t, msgs[0].AckSync())

		ctx, cancel = context.WithTimeout(testwait.Context(t), 20*time.Millisecond)
		_, err = pull.Fetch(ctx, 1, 1<<20)
		cancel()
		requireNoWatcher(i, "waited out")
		require.Error(t, err)
	}
}

// A push consumer, a durable with a deliver subject, is refused at the bind, from the info its
// caller read, as nats.go's PullSubscribe refuses it, and no pull request is sent to it. The
// control: a pull durable of the same stream and filter binds and pulls the stream's message.
func TestBindPullRefusesAPushConsumer(t *testing.T) {
	t.Parallel()
	conn, js := pullStream(t)
	_, err := js.Publish("pull.bind.one", []byte(`{"ok":true}`))
	require.NoError(t, err)
	push, err := js.AddConsumer(pullStreamName, &natsgo.ConsumerConfig{
		Durable:        "push-durable",
		DeliverSubject: "push.bind.deliveries",
		FilterSubject:  pullStreamSubjects,
		AckPolicy:      natsgo.AckExplicitPolicy,
	})
	require.NoError(t, err)
	requests := pullRequests(t, conn)

	_, err = bus.BindPull(conn, push, pullStreamSubjects)
	require.ErrorIs(t, err, natsgo.ErrPullSubscribeToPushConsumer)
	requireNoPullRequest(t, conn, requests)

	requireBindsAndPulls(t, conn, js, &natsgo.ConsumerConfig{Durable: "pull-durable", FilterSubject: pullStreamSubjects, AckPolicy: natsgo.AckExplicitPolicy}, pullStreamSubjects)
}

// A durable whose filter is not the subject its caller takes is refused at the bind, from the info
// its caller read, as nats.go's PullSubscribe refuses it, and no pull request is sent to it. The
// control: the same durable bound for its own filter pulls the stream's message.
func TestBindPullRefusesADurableThatFiltersAnotherSubject(t *testing.T) {
	t.Parallel()
	conn, js := pullStream(t)
	_, err := js.Publish("pull.bind.one", []byte(`{"ok":true}`))
	require.NoError(t, err)
	config := &natsgo.ConsumerConfig{Durable: "narrow-durable", FilterSubject: "pull.bind.one", AckPolicy: natsgo.AckExplicitPolicy}
	narrow, err := js.AddConsumer(pullStreamName, config)
	require.NoError(t, err)
	requests := pullRequests(t, conn)

	_, err = bus.BindPull(conn, narrow, pullStreamSubjects)
	require.ErrorIs(t, err, natsgo.ErrSubjectMismatch)
	requireNoPullRequest(t, conn, requests)

	requireBindsAndPulls(t, conn, js, config, "pull.bind.one")
}

// pullStreamName and pullStreamSubjects are the stream pullStream makes in a test's own account.
const (
	pullStreamName     = "PULL_BIND"
	pullStreamSubjects = "pull.bind.>"
)

// pullStream makes pullStreamName in the test's own JetStream account and answers a connection to
// it and its JetStream context.
func pullStream(t *testing.T) (*natsgo.Conn, natsgo.JetStreamContext) {
	t.Helper()
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&natsgo.StreamConfig{Name: pullStreamName, Subjects: []string{pullStreamSubjects}, Storage: natsgo.MemoryStorage})
	require.NoError(t, err)
	return conn, js
}

// pullRequests subscribes on conn to every pull request of pullStreamName, through which a pull
// sent on conn would show.
func pullRequests(t *testing.T, conn *natsgo.Conn) *natsgo.Subscription {
	t.Helper()
	sub, err := conn.SubscribeSync("$JS.API.CONSUMER.MSG.NEXT." + pullStreamName + ".>")
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	return sub
}

// requireNoPullRequest requires requests to hold no pull request once the server has answered a
// flush of conn, which it answers after delivering anything conn published before it.
func requireNoPullRequest(t *testing.T, conn *natsgo.Conn, requests *natsgo.Subscription) {
	t.Helper()
	require.NoError(t, conn.Flush())
	pending, _, err := requests.Pending()
	require.NoError(t, err)
	require.Zero(t, pending, "a refused bind sent a pull request")
}

// requireBindsAndPulls requires the durable config makes on pullStreamName to bind for subject and
// pull the one message the stream holds.
func requireBindsAndPulls(t *testing.T, conn *natsgo.Conn, js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, subject string) {
	t.Helper()
	info, err := js.AddConsumer(pullStreamName, config)
	require.NoError(t, err)
	pull, err := bus.BindPull(conn, info, subject)
	require.NoError(t, err, "the control durable did not bind")
	ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
	defer cancel()
	msgs, err := pull.Fetch(ctx, 1, 1<<20)
	require.NoError(t, err)
	require.Len(t, msgs, 1, "the control durable pulled no message")
	require.NoError(t, msgs[0].AckSync())
}
