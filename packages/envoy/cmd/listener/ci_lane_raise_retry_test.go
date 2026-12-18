package main

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

// ciStreamUpdateSubject is the update the listener's start sends to raise ENVOY_CI_EVENTS's byte
// limit.
const ciStreamUpdateSubject = "$JS.API.STREAM.UPDATE." + ciLaneStreamName

// failingUpdates answers the first `failures` updates of ENVOY_CI_EVENTS, or every one when
// failures is below 0, with answer, and passes every other request, and every later update, to the
// hub; with applied, it passes each failed update to the hub first, as an update whose answer was
// lost. updates counts every update.
type failingUpdates struct {
	reconcile.Requester
	failures int32
	answer   func() (*natsgo.Msg, error)
	applied  bool
	updates  atomic.Int32
}

func (f *failingUpdates) RequestWithContext(ctx context.Context, subject string, data []byte) (*natsgo.Msg, error) {
	if subject == ciStreamUpdateSubject {
		if n := f.updates.Add(1); f.failures < 0 || n <= f.failures {
			if f.applied {
				if _, err := f.Requester.RequestWithContext(ctx, subject, data); err != nil {
					return nil, err
				}
			}
			return f.answer()
		}
	}
	return f.Requester.RequestWithContext(ctx, subject, data)
}

// The raise of a held ENVOY_CI_EVENTS is tried again only while the hub cannot answer, and never
// ends the start. The stream is held at #10262's byte limit. After two "temporarily unavailable"
// answers the third update raises it: the start logs the raise at INFO and no WARN that the limit
// stays. A refusal, a publish the grant denies, is sent once: the start returns no error and logs
// at WARN that the limit stays at the held value. A hub that answers every update "temporarily
// unavailable" holds the start no longer than its hang guard, 3 s here: the start then returns no
// error and logs the same WARN, so a hub's hiccup during a raise never takes the webhooks down. And
// an update the hub applied whose answer was lost leaves the next attempt nothing to raise: the
// start sends no second update, logs that the stream holds its row's limit, and logs no line that
// it uses the held limit it read before the raise.
func TestTheCILaneStartTriesARaiseAgainOnlyWhileTheHubCannotAnswer(t *testing.T) {
	t.Parallel()
	unavailable := errorAnswer(503, reconcile.ErrCodeTemporarilyUnavailable, "JetStream system temporarily unavailable")
	denied := func() (*natsgo.Msg, error) {
		return nil, fmt.Errorf("publish %s: %w", ciStreamUpdateSubject, bus.ErrPublishDenied)
	}
	stays := fmt.Sprintf("github ci lane: max_bytes of stream %s stays %d, not its topology row's %d: the raise failed: ", ciLaneStreamName, int64(heldMaxBytes), int64(ciLaneMaxBytes))
	raised := fmt.Sprintf("github ci lane: raised max_bytes of stream %s from %d to %d as its topology row declares it", ciLaneStreamName, int64(heldMaxBytes), int64(ciLaneMaxBytes))
	atRow := fmt.Sprintf("github ci lane: max_bytes of stream %s is its topology row's %d", ciLaneStreamName, int64(ciLaneMaxBytes))
	staleHeld := fmt.Sprintf("stream %s: max_bytes is %d, declared %d", ciLaneStreamName, int64(heldMaxBytes), int64(ciLaneMaxBytes))
	for _, row := range []struct {
		name                   string
		failures               int32
		answer                 func() (*natsgo.Msg, error)
		applied                bool
		guard                  time.Duration
		limit                  int64
		minUpdates, maxUpdates int32
		logged, notLogged      string
	}{
		{"two answers of temporarily unavailable, then the hub's", 2, unavailable, false, 2 * time.Minute, ciLaneMaxBytes, 3, 3, raised, stays},
		{"a refused update", -1, denied, false, 2 * time.Minute, heldMaxBytes, 1, 1, stays, raised},
		{"temporarily unavailable past the hang guard", -1, unavailable, false, 3 * time.Second, heldMaxBytes, 2, 1 << 30, stays, raised},
		{"an update the hub applied whose answer was lost", 1, unavailable, true, 2 * time.Minute, ciLaneMaxBytes, 1, 1, atRow, staleHeld},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			hub := startCILaneHub(t)
			store := ciEventsRow(t)
			config := store.Config()
			config.MaxBytes = heldMaxBytes
			testnats.CreateStreamOn(t, hub.conn, config)
			testnats.AwaitStreamCopies(t, hub.js, ciLaneStreamName, 3)
			// The durables are made first, so the start only reads them and its hang guard spends
			// nothing on a create's election.
			for _, consumer := range store.Consumers {
				config := consumer.Config
				if _, err := hub.js.AddConsumer(ciLaneStreamName, &config, testnats.MaxWait(t)); err != nil {
					t.Fatalf("make %s: %v", config.Durable, err)
				}
				testnats.AwaitConsumerCopies(t, hub.js, ciLaneStreamName, config.Durable, 3)
			}
			requests := &failingUpdates{Requester: hub.conn, failures: row.failures, answer: row.answer, applied: row.applied}
			var output bytes.Buffer
			started := time.Now()
			if err := ensureCIEventsStream(context.Background(), requests, row.guard, logging.NewWithWriter("test", &output)); err != nil {
				t.Fatalf("the start = %v after %s, want it to go on whatever the raise met", err, time.Since(started))
			}
			if n := requests.updates.Load(); n < row.minUpdates || n > row.maxUpdates {
				t.Errorf("the start sent %d updates of %s, want %d to %d", n, ciLaneStreamName, row.minUpdates, row.maxUpdates)
			}
			info, err := hub.js.StreamInfo(ciLaneStreamName, testnats.MaxWait(t))
			if err != nil || info.Config.MaxBytes != row.limit {
				t.Fatalf("%s after the start is %+v (%v), want the byte limit %d", ciLaneStreamName, info, err, row.limit)
			}
			if !strings.Contains(output.String(), row.logged) {
				t.Errorf("the start logged no line holding %q:\n%s", row.logged, output.String())
			}
			if strings.Contains(output.String(), row.notLogged) {
				t.Errorf("the start logged a line holding %q:\n%s", row.notLogged, output.String())
			}
		})
	}
}
