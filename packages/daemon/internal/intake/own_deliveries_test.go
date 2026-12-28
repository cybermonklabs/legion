package intake

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/testforeigndelivery"

	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const otherReader = "a-reader-of-its-own"

type ownDeliveriesRig struct {
	pool   *pgxpool.Pool
	js     jetstream.JetStream
	stream jetstream.Stream
	spec   ConsumerSpec
	logs   *lockedBuffer
}

func newOwnDeliveriesRig(t *testing.T, names consumernames.Mode) ownDeliveriesRig {
	t.Helper()
	r := ownDeliveriesRig{pool: migratedPool(t), logs: &lockedBuffer{}}
	if names == consumernames.ModeFresh {
		cutover(t, r.pool, consumernames.CutoverDone)
		r.js, r.stream, _ = freshJetStream(t)
		r.spec = freshSpec(t, r.logs, r.js)
	} else {
		r.js, r.stream = testJetStream(t)
		r.spec = consumerSpec(r.logs)
	}
	r.spec.AckWait = time.Hour
	if _, err := r.stream.CreateConsumer(testwait.Context(t), jetstream.ConsumerConfig{Durable: otherReader, AckPolicy: jetstream.AckExplicitPolicy, AckWait: time.Hour}); err != nil {
		t.Fatalf("make %s: %v", otherReader, err)
	}
	return r
}

func (r ownDeliveriesRig) handOnNextPull(t *testing.T, reader jetstream.Consumer) *testforeigndelivery.Handed {
	t.Helper()
	return testforeigndelivery.OnNextPull(t, testnats.Connect(t, r.js.Conn().ConnectedUrl()), notificationStream, reader.CachedInfo().Name, otherReader)
}

func TestTheIntakeLeavesWhatAnotherConsumerDelivered(t *testing.T) {
	t.Parallel()
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(fmt.Sprintf("on %s names", names), func(t *testing.T) {
			t.Parallel()
			r := newOwnDeliveriesRig(t, names)
			const anothers, itsOwn = 41, 42
			publishPullRequest(t, r.js, r.stream, anothers)
			consumers := openLagConsumers(t, r.js, r.pool, r.spec)
			lane := laneNamed(t, consumers, githubConsumerName(consumers.spec.Project))
			handed := r.handOnNextPull(t, lane.consumer)
			var mu sync.Mutex
			var applied []int
			runConsumers(t, consumers, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
				if opened, ok := fact.(PullRequestOpened); ok {
					mu.Lock()
					defer mu.Unlock()
					applied = append(applied, opened.Number)
				}
				return Result{}, nil
			}))
			handed.Await(t)
			own := publishPullRequest(t, r.js, r.stream, itsOwn)
			handed.RequireLeft(t)
			held := testwait.Until(t, "the intake to let go of its own message", func() ([]uint64, bool) {
				held := heldSequences(lane.progress)
				return held, !slices.Contains(held, own.Sequence)
			})
			if len(held) != 0 {
				t.Errorf("the intake still holds %v, want nothing: the first message is another consumer's", held)
			}
			mu.Lock()
			defer mu.Unlock()
			if !slices.Equal(applied, []int{itsOwn}) {
				t.Errorf("the intake applied the pull requests %v, want %d alone", applied, itsOwn)
			}
			handed.RequireOneLine(t, r.logs.String())
		})
	}
}

func TestTheHandoffsLeaveWhatAnotherConsumerDelivered(t *testing.T) {
	t.Parallel()
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		t.Run(fmt.Sprintf("on %s names", names), func(t *testing.T) {
			t.Parallel()
			r := newOwnDeliveriesRig(t, names)
			const anothers, itsOwn = "ses_of_another", "ses_of_its_own"
			send := func(session string) {
				t.Helper()
				publish(t, r.js, listenerwire.LegionHandoffSubject(captureToken, session), handoffJSON(t, captureToken, session))
			}
			send(anothers)
			handoffs, err := OpenHandoffs(testwait.Context(t), r.js, testpg.ForProject(r.pool), r.spec)
			if err != nil {
				t.Fatalf("OpenHandoffs: %v", err)
			}
			t.Cleanup(handoffs.Close)
			handed := r.handOnNextPull(t, handoffs.consumer)
			recorded := make(chan string, 4)
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				done <- handoffs.Run(ctx, func(_ context.Context, handoff Handoff, _ []byte) (bool, error) {
					recorded <- handoff.TargetSession
					return false, nil
				})
			}()
			t.Cleanup(func() {
				cancel()
				if err := testwait.Receive(t, "the hand-overs' Run to end", done); err != nil {
					t.Errorf("Run: %v", err)
				}
			})
			handed.Await(t)
			send(itsOwn)
			if got := testwait.Receive(t, "a hand-over", recorded); got != itsOwn {
				t.Errorf("the first hand-over recorded is for %s, want %s: the other is another consumer's", got, itsOwn)
			}
			handed.RequireLeft(t)
			handed.RequireOneLine(t, r.logs.String())
		})
	}
}
