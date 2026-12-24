package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestDispatchQueuedPublishesStopWaitingAtExitDeadline(t *testing.T) {
	// Not parallel: it swaps the process-wide default logger (captureLog, logtest.SetDefault).
	testnats.RequireSocketQueues(t)
	for _, row := range []struct {
		name     string
		detached bool
	}{
		{"detached delivery", true},
		{"request still running after the background joins", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			_, url := testnats.Start(t)
<<<<<<< 2e76f7cbe5866f3c910b1876746a3d1944d73517
			bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
||||||| 850fcf21ea2d00c55996860cfb79392f4815eafd
=======
			testnats.Provisioned(t, url, testnats.WithMaxBytesCap(testnats.FixtureMaxBytesCap))
>>>>>>> a6dc94981516ef2b8a52e8b88e390d9e72322551
			hold := testnats.StartHandshakeHold(t, url)
			// Keep the publish's normal timer from winning. The write and the exit deadline
			// are real. Bypassing publishQueuedMessage's cutoff keeps the call waiting.
			publisher, err := bus.Connect([]string{hold.URL()}, bus.WithConnectInBackground(),
				bus.WithSilentCutDetection(), bus.WithPublishAcknowledgementClock(clocktest.Held()))
			if err != nil {
				t.Fatalf("connect the publisher: %v", err)
			}
			testcleanup.Add(t, publisher.Close)
			testwait.Eventually(t, "the publisher to connect and read the deployed subjects", func() bool {
				return publisher.HookedConnectionEvents() != 0
			})
			conn := publisher.Connection()
			hold.HoldStalledWrite(t, conn)
			if t.Failed() {
				return
			}
			logged := captureLog(t)
			lifetime, stop := context.WithCancel(t.Context())
			defer stop()
			served := register(http.NewServeMux(), lifetime, Deps{AgentPublisher: publisher})

			pending := pendingMessageDelivery{resolved: ResolvedMention{attemptSessionID: "ses_stalled", Delivery: "send"}}
			queue := func(key string) (sendOutcome, error) {
				return served.queueForUnknownSession(t.Context(), model.Message{Body: "queue this"}, pending,
					key, contracts.ExpectsReplyOptional, "no live session ses_stalled")
			}
			type result struct {
				outcome sendOutcome
				cutoff  error
				at      time.Time
			}
			publishing, published := make(chan uint64, 1), make(chan result, 1)
			settling, settled := heldUntilReleased(t)
			defer settled()
			run := func() {
				publishing <- goroutinetest.ID()
				outcome, cutoff := queue("msg-1:send")
				published <- result{outcome: outcome, cutoff: cutoff, at: time.Now()}
				<-settling // The detached join must still wait for work after the publish.
			}
			if row.detached {
				served.detached.Go(run)
			} else {
				go run()
			}
			id := testwait.Receive(t, "the queued publish to start", publishing)
			awaitParked(t, "the queued publish", id, "select", "(*server).publishQueuedMessage", func() string {
				select {
				case got := <-published:
					return fmt.Sprintf("the queued publish finished before shutdown: %+v, cutoff %v", got.outcome, got.cutoff)
				default:
					return ""
				}
			})

			stop()
			deadline := time.Now().Add(time.Second)
			waiting, continued := make(chan uint64, 1), make(chan time.Time, 1)
			go func() {
				waiting <- goroutinetest.ID()
				served.natsExit.arm(deadline)
				served.waitBackground()
				continued <- time.Now()
			}()
			if row.detached {
				id := testwait.Receive(t, "the shutdown wait to start", waiting)
				awaitParked(t, "the shutdown wait", id, workWaitState, "duty.(*Work).Wait", func() string {
					select {
					case <-continued:
						return "shutdown skipped the detached delivery"
					default:
						return ""
					}
				})
				if !time.Now().Before(deadline) {
					t.Fatal("the shutdown wait did not reach the detached join before the exit deadline")
				}
			} else if at := testwait.Receive(t, "the background joins to finish while the request still runs", continued); !at.Before(deadline) {
				t.Fatal("the background joins did not finish before the exit deadline")
			}

			var got result
			testnats.AnswersWithin(t, 3*time.Second, "the publish to answer at the exit deadline", func() error {
				got = <-published
				return nil
			})
			if late := got.at.Sub(deadline); late < 0 || late > time.Second {
				t.Fatalf("publish returned %s after the exit deadline, want between 0 and 1s", late)
			}
			if got.outcome.queued || got.outcome.duplicate || got.outcome.envelopeID != nil ||
				got.outcome.failure != "" || !errors.Is(got.cutoff, errQueuedPublishWaitAtExit) {
				t.Fatalf("cutoff recorded %+v, cutoff %v; want a recoverable unconfirmed publish with no envelope ID", got.outcome, got.cutoff)
			}
			testnats.RequireLockHeld(t, conn)
			if row.detached {
				select {
				case <-continued:
					t.Fatal("the exit deadline ended the detached work instead of only its publish")
				default:
				}
			} else {
				// A later HTTP call or recipient must not take another publish wait after cutoff.
				var late sendOutcome
				var cutoff error
				testnats.AnswersWithin(t, time.Second, "a publish started after the exit deadline", func() error {
					late, cutoff = queue("msg-2:send")
					return nil
				})
				if late.queued || late.duplicate || late.envelopeID != nil ||
					late.failure != "" || !errors.Is(cutoff, errQueuedPublishNotStartedAtExit) {
					t.Fatalf("late queue call recorded %+v, cutoff %v; want a recoverable cutoff before any publish", late, cutoff)
				}
			}
			settled()
			if row.detached {
				testwait.Receive(t, "shutdown to continue when the detached delivery finishes", continued)
			}
			warning := logged.Lines(queuedPublishExitWarning)
			if strings.Count(warning, queuedPublishExitWarning) != 1 || !strings.Contains(warning, "level=WARN") ||
				!strings.Contains(warning, bus.ErrUnacknowledged.Error()) {
				t.Fatalf("shutdown logged %q, want one warning that the stream may hold the message", logged.String())
			}
			t.Logf("the queued publish returned %s after the deadline with the write still held: %s",
				got.at.Sub(deadline).Round(time.Millisecond), strings.TrimSpace(warning))
		})
	}
}
