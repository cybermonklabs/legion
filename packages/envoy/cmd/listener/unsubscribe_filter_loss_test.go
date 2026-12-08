package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAnUnsubscribePreservesTheLossOfItsInterruptedFilterRead(t *testing.T) {
	t.Parallel()
	const (
		sessionID = "ses_unsubscribe_filter_loss"
		topic     = "notifications.team.unsubscribe-filter-loss"
		kept      = "notifications.team.unsubscribe-filter-kept"
	)

	t.Run("fence", func(t *testing.T) {
		t.Parallel()
		rig, relay := unsubscribeFilterLossRig(t, sessionID, topic, kept)
		var err error
		read, ctx := loseFilterRead(t, rig, relay, func(ctx context.Context) {
			err = rig.deps.consumers.storedFilterWrite(ctx, rig.deps.registry, sessionID, filterAfterUnsubscribe)
		})
		if ctx.Err() != context.Canceled || !strings.Contains(read.failure, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the filter read returned %q with context %v, want actual connection loss followed by cancellation at its return", read.failure, ctx.Err())
		}
		if !errors.Is(err, bus.ErrRequestLostWithConnection) {
			t.Fatalf("the fence replaced its interrupted filter read's loss with %v; want bus.ErrRequestLostWithConnection even after cancellation", err)
		}

		// Cancel another real, unanswered Info read without dropping its connection. This must
		// remain cancellation, not acquire the connection-loss identity of the preceding call.
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		read = logFilterReadReturn(rig, nil)
		interruptFilterRead(t, relay, cancel, func() {
			err = rig.deps.consumers.storedFilterWrite(ctx, rig.deps.registry, sessionID, filterAfterUnsubscribe)
		})
		if !strings.Contains(read.failure, context.Canceled.Error()) ||
			!errors.Is(err, context.Canceled) || errors.Is(err, bus.ErrRequestLostWithConnection) {
			t.Fatalf("the fence answered %v after a non-loss cancellation (read: %q), want cancellation without bus.ErrRequestLostWithConnection", err, read.failure)
		}
	})

	t.Run("route", func(t *testing.T) {
		t.Parallel()
		rig, relay := unsubscribeFilterLossRig(t, sessionID, topic, kept)
		var err error
		read, ctx := loseFilterRead(t, rig, relay, func(ctx context.Context) {
			err = rig.deps.consumers.refollow(ctx, rig.deps, sessionID)
		})
		if ctx.Err() != context.Canceled || !strings.Contains(read.failure, bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("refollow's filter read returned %q with context %v, want actual loss followed by cancellation at its return", read.failure, ctx.Err())
		}
		if !errors.Is(err, bus.ErrRequestLostWithConnection) {
			t.Fatalf("refollow discarded its interrupted filter read's loss: %v; want bus.ErrRequestLostWithConnection, not apparent success", err)
		}

		// The HTTP unsubscribe must report the same unanswered work, even though its topic and
		// known-session record writes completed before the consumer's Info read lost its reply.
		body := unsubscribeBody(t, sessionID, topic)
		var answer *httptest.ResponseRecorder
		read, _ = loseFilterRead(t, rig, relay, func(ctx context.Context) {
			answer = serveReconnectRequest(ctx, rig, http.MethodPost, "/v1/interests/unsubscribe", body)
		})
		if !strings.Contains(read.failure, bus.ErrRequestLostWithConnection.Error()) ||
			answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the unsubscribe discarded its filter read's loss (read: %q): %d %s; want 503 naming the lost request, not 200", read.failure, answer.Code, answer.Body.String())
		}

		// A definite refusal is still logged best-effort filter work, not an unanswered loss.
		// Exercise both selectors and the HTTP route with that same non-loss failure.
		refusal := fmt.Errorf("the filter read was refused: %w", bus.ErrConsumerNotGranted)
		rig.deps.consumers.consumers.SetInfoFault(func(string) error { return refusal })
		defer rig.deps.consumers.consumers.SetInfoFault(nil)
		read = logFilterReadReturn(rig, nil)
		err = rig.deps.consumers.storedFilterWrite(testwait.Context(t), rig.deps.registry, sessionID, filterAfterUnsubscribe)
		if !errors.Is(err, errFilterNotWritten) || errors.Is(err, bus.ErrRequestLostWithConnection) || read.failure != refusal.Error() {
			t.Fatalf("the fence answered %v for a definite refusal (read: %q), want a filter not written, without connection loss", err, read.failure)
		}
		if err := rig.deps.consumers.refollow(testwait.Context(t), rig.deps, sessionID); err != nil {
			t.Fatalf("refollow reported a definite refusal as unanswered work: %v", err)
		}
		answer = serveReconnectRoute(t, rig, http.MethodPost, "/v1/interests/unsubscribe", body)
		if answer.Code != http.StatusOK || strings.Contains(answer.Body.String(), bus.ErrRequestLostWithConnection.Error()) {
			t.Fatalf("the unsubscribe answered %d %s for a definite refusal, want 200 for the completed removal, not a lost request", answer.Code, answer.Body.String())
		}
	})
}

// unsubscribeFilterLossRig keeps the registry on a direct connection while the real consumer
// Info request travels through a relay that can leave that request unanswered before a cut.
func unsubscribeFilterLossRig(t *testing.T, sessionID string, topics ...string) (*sessionConsumerRig, *testnats.UnansweredRelay) {
	t.Helper()
	_, uri := testnats.Start(t)
	name, ok := bus.SessionConsumerName(sessionID)
	if !ok {
		t.Fatalf("no consumer name for %s", sessionID)
	}
	relay := testnats.StartUnansweredRelayOn(t, uri, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+name)
	rig := newPromptSessionConsumerRig(t, uri, relay.URL())
	freezeRegistrationBudgets(rig.deps)
	registerReconnectSession(t, rig, consumerRegistration(sessionID, "epoch-1", topics...))
	return rig, relay
}

// loseFilterRead drops a real Info request's connection and cancels its caller at the failure log.
// Each caller checks the captured failure and context with its own assertion text.
func loseFilterRead(t *testing.T, rig *sessionConsumerRig, relay *testnats.UnansweredRelay, call func(context.Context)) (*filterReadReturnLog, context.Context) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	read := logFilterReadReturn(rig, cancel)
	interruptFilterRead(t, relay, relay.Drop, func() {
		call(ctx)
	})
	return read, ctx
}

// interruptFilterRead waits for the real Info request and its confirming flush before either
// cutting the connection or canceling the call. No injected loss substitutes for the bus error.
func interruptFilterRead(t *testing.T, relay *testnats.UnansweredRelay, interrupt, call func()) {
	t.Helper()
	relay.Arm(1)
	done := make(chan struct{})
	go func() {
		call()
		close(done)
	}()
	testwait.Until(t, "the filter's Info request to reach the relay", func() (int, bool) {
		sent := relay.Sent()
		return sent, sent == 1
	})
	testwait.Until(t, "the filter's Info request to be flushed before interruption", func() (bool, bool) {
		flushed := relay.FlushedSinceDrop()
		return flushed, flushed
	})
	interrupt()
	testwait.Receive(t, "the interrupted filter read and its caller to return", done)
}

// filterReadReturnLog cancels synchronously at storedFilterStep's existing failure log: the
// consumer read has returned its own error, but the fence has not yet read the bucket again.
// Only the call under test uses this logger; its completion synchronizes reads of failure.
type filterReadReturnLog struct {
	logs    *cmdtest.LockedBuffer
	cancel  context.CancelFunc
	failure string
}

func (l *filterReadReturnLog) Write(p []byte) (int, error) {
	var line struct {
		Message string `json:"msg"`
		Error   string `json:"error"`
	}
	if json.Unmarshal(p, &line) == nil && line.Message == "session consumer filter update failed" {
		l.failure = line.Error
		if l.cancel != nil {
			l.cancel()
		}
	}
	return l.logs.Write(p)
}

func logFilterReadReturn(rig *sessionConsumerRig, cancel context.CancelFunc) *filterReadReturnLog {
	read := &filterReadReturnLog{logs: rig.harness.logs, cancel: cancel}
	rig.deps.consumers.logger = logging.NewWithWriter("test-machine", read)
	return read
}
