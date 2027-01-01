package bus

import (
	"errors"
	"log/slog"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestARoleRequestWhoseLimitPassedWhileItWaitedForItsConnectionDoesNotLeave(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	heard := hearHeldRoles(t, uri)
	hold := testnats.StartHandshakeHold(t, uri)
	requester := confirmedHeldRoles(t, hold)
	conn := requester.readReplies().probed.conn
	before := hold.Attempts()
	hold.Hold()
	_ = conn.ForceReconnect()
	hold.AwaitAttempt(t, conn, before)

	var passed atomic.Bool
	ended := make(chan error, 1)
	go func() {
		_, _, err := requester.Request(testwait.Context(t), heldRoleEndpoint, []byte("late"), passed.Load)
		ended <- err
	}()
	passed.Store(true)
	releaseUntilConnected(t, hold, conn)
	if err := testwait.Receive(t, "the request to end once its connection stands", ended); !errors.Is(err, ErrRequestLimitPassed) {
		t.Errorf("the request whose limit had passed ended with %v, want %v", err, ErrRequestLimitPassed)
	}
	requireRoleAnswer(t, requester, heard, "after the late one")
}

func TestARoleRequestThatTheServerRefusesIsAnsweredAndNotLogged(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish: testnats.GrantRules{Allow: []string{"example.unused"}}, Subscribe: testnats.GrantRules{Allow: []string{"_INBOX_held.>"}},
	}})
	logged := &logtest.Recorder{}
	requester, err := ConnectEndpointRequester(t.Name(), []string{hub.URL()}, testnats.SeedOnly(seed), "_INBOX_held", WithLogger(slog.New(logged)))
	if err != nil {
		t.Fatalf("connect the requester: %v", err)
	}
	t.Cleanup(requester.Close)
	for range 3 {
		if _, _, err := requester.Request(testwait.Context(t), heldRoleEndpoint, []byte("refused"), nil); !errors.Is(err, ErrPublishDenied) {
			t.Fatalf("the request without a right to its subject ended with %v, want %v", err, ErrPublishDenied)
		}
	}
	requester.Close()
	testwait.Eventually(t, "the line of the closed connection, which comes last", func() bool {
		return len(logged.Records()) > 0 && logged.Records()[len(logged.Records())-1].Message == "envoy nats connection closed"
	})
	for _, record := range logged.Records() {
		if record.Level > slog.LevelInfo {
			t.Errorf("the connection logged %s %q, want no line of its own for a refused request", record.Level, record.Message)
		}
	}
}
