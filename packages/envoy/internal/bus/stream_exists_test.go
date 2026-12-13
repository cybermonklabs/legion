package bus

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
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
	t.Run("account has no JetStream", func(t *testing.T) {
		_, public := testnats.User(t)
		config := fmt.Sprintf("accounts { APP { users: [{nkey: %q}] } }\nno_auth_user: %q\n", public, public)
		_, url := testnats.StartConfig(t, config, []string{"-js"}, true)
		client := connectForStreamRead(t, url)
		exists, err := client.StreamExists(testwait.Context(t))
		var refusal *nats.APIError
		if exists || !errors.Is(err, nats.ErrJetStreamNotEnabledForAccount) || !errors.As(err, &refusal) {
			t.Fatalf("read in an account without JetStream = (%t, %v), want the legacy account-disabled API error", exists, err)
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

// The read returns the context's error before the native handle lookup can take the client's
// mutex. Once the lock is released a fresh call can still read the stream.
func TestStreamExistsAnswersAtItsContextsEndWhileTheClientsMutexIsHeld(t *testing.T) {
	// Not parallel: it sets streamReadStepHook, which both bounded bus reads call.
	_, url := testnats.Start(t)
	client := connectForStreamRead(t, url)
	provisionStreamForRead(t, client)

	client.mu.Lock()
	release := sync.OnceFunc(client.mu.Unlock)
	defer release()
	atLookup := observeStreamReadStep(t, client, beforeStreamJS)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	type result struct {
		exists bool
		err    error
	}
	answer := make(chan result, 1)
	go func() {
		exists, err := client.StreamExists(ctx)
		answer <- result{exists, err}
	}()
	testwait.Receive(t, "StreamExists to reach the native handle lookup with a live context", atLookup)
	cancel()
	got := testwait.Receive(t, "StreamExists to answer before the client's mutex is released", answer)
	if got.exists || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("read with the mutex held = (%t, %v), want (false, context.Canceled)", got.exists, got.err)
	}

	release()
	if exists, err := client.StreamExists(testwait.Context(t)); !exists || err != nil {
		t.Fatalf("read after unlocking = (%t, %v), want (true, nil)", exists, err)
	}
}

func TestStreamExistsAnswersAtItsContextsEndWhileTheConnectionMutexIsHeld(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartHandshakeHold(t, url)
	client := connectForStreamRead(t, hold.URL())
	provisionStreamForRead(t, client)
	request := hold.Withhold(streamInfoSubject, "")
	defer request.Release()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	type result struct {
		exists bool
		err    error
	}
	answer := make(chan result, 1)
	go func() {
		exists, err := client.StreamExists(ctx)
		answer <- result{exists, err}
	}()
	testwait.Receive(t, "the stream info request to be in flight", request.Held())
	// nats.go removes the pending reply under this lock when the request's context ends.
	release := hold.HoldWriteLockUnfrozen(t, client.Connection())
	defer release()
	cancel()
	got := testwait.Receive(t, "StreamExists to answer before the connection's mutex is released", answer)
	if got.exists || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("read with the connection's mutex held = (%t, %v), want (false, context.Canceled)", got.exists, got.err)
	}

	release()
	request.Release()
	if exists, err := client.StreamExists(testwait.Context(t)); !exists || err != nil {
		t.Fatalf("read after releasing the connection's mutex = (%t, %v), want (true, nil)", exists, err)
	}
}

// Both locks AwaitConnected reads can outlast its context. Raising readFloor past the binary's
// deadline makes a wait through readWithin fail the row even if the floor would usually be short.
func TestAwaitConnectedAnswersFalseWhenItsContextEnds(t *testing.T) {
	// Not parallel: it changes readFloor and sets the process-wide streamReadStepHook.
	floor := readFloor.Swap(math.MaxInt64)
	t.Cleanup(func() { readFloor.Store(floor) })

	for _, row := range []struct {
		name string
		step streamReadStep
		hold func(*testing.T) (*Client, func())
	}{
		{"client mutex", beforeConnectionChanged, func(t *testing.T) (*Client, func()) {
			_, url := testnats.Start(t)
			client := connectForStreamRead(t, url)
			client.mu.Lock()
			return client, client.mu.Unlock
		}},
		{"connection status", beforeConnected, func(t *testing.T) (*Client, func()) {
			_, url := testnats.Start(t)
			hold := testnats.StartHandshakeHold(t, url)
			client := connectForStreamRead(t, hold.URL(), WithConnectInBackground())
			testwait.Eventually(t, "the background client's first connection event to finish before holding the reconnect", func() bool {
				return client.HookedConnectionEvents() > 0
			})
			hold.HoldReconnectUntilEnded(t, client.Connection())
			return client, hold.Release
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			client, unlock := row.hold(t)
			release := sync.OnceFunc(unlock)
			defer release()
			atRead := observeStreamReadStep(t, client, row.step)
			ctx, cancel := context.WithCancel(testwait.Context(t))
			defer cancel()
			answer := make(chan bool, 1)
			go func() { answer <- client.AwaitConnected(ctx) }()
			testwait.Receive(t, "AwaitConnected to reach the held lock with a live context", atRead)
			cancel()
			if testwait.Receive(t, "AwaitConnected to answer before the lock is released", answer) {
				t.Fatal("AwaitConnected reported a connection after its context ended")
			}
			release()
			if !client.AwaitConnected(testwait.Context(t)) {
				t.Fatal("AwaitConnected did not find the connection after the lock was released")
			}
		})
	}
}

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

// observeStreamReadStep signals the first time client reaches step. Other steps and later calls
// do not block the goroutine the hook runs on.
func observeStreamReadStep(t *testing.T, client *Client, step streamReadStep) <-chan struct{} {
	t.Helper()
	entered := make(chan struct{})
	notify := sync.OnceFunc(func() { close(entered) })
	hook := func(c *Client, at streamReadStep) {
		if c == client && at == step {
			notify()
		}
	}
	previous := streamReadStepHook.Swap(&hook)
	t.Cleanup(func() { streamReadStepHook.Store(previous) })
	return entered
}
