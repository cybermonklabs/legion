package intake

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsconn"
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
	return r.hand(t, reader, testforeigndelivery.OnNextPull)
}

func (r ownDeliveriesRig) hand(t *testing.T, reader jetstream.Consumer, hand func(testing.TB, *nats.Conn, string, string, string) *testforeigndelivery.Handed) *testforeigndelivery.Handed {
	t.Helper()
	return hand(t, testnats.Connect(t, r.js.Conn().ConnectedUrl()), notificationStream, reader.CachedInfo().Name, otherReader)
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

type startedReader struct {
	name    string
	handed  *testforeigndelivery.Handed
	applied chan int
	ended   chan error
}

func (r ownDeliveriesRig) store(t *testing.T, reader string, id int, header nats.Header) {
	t.Helper()
	message := &nats.Msg{Header: header}
	if reader == "the intake" {
		message.Subject, message.Data = fmt.Sprintf("notifications.github.sjawhar.legion.pr.%d", id), pullRequestOpenedEnvelope(t, id)
	} else {
		session := fmt.Sprintf("ses_%d", id)
		message.Subject, message.Data = listenerwire.LegionHandoffSubject(captureToken, session), handoffJSON(t, captureToken, session)
	}
	if _, err := r.js.PublishMsg(testwait.Context(t), message); err != nil {
		t.Fatalf("publish %s: %v", message.Subject, err)
	}
}

func (r ownDeliveriesRig) start(t *testing.T, reader string, hand func(testing.TB, *nats.Conn, string, string, string) *testforeigndelivery.Handed) startedReader {
	t.Helper()
	started := startedReader{applied: make(chan int, 8), ended: make(chan error, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	if reader == "the intake" {
		consumers := openLagConsumers(t, r.js, r.pool, r.spec)
		consumer := laneNamed(t, consumers, githubConsumerName(consumers.spec.Project)).consumer
		started.name, started.handed = consumer.CachedInfo().Name, r.hand(t, consumer, hand)
		go func() {
			started.ended <- consumers.Run(ctx, handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
				if opened, ok := fact.(PullRequestOpened); ok {
					started.applied <- opened.Number
				}
				return Result{}, nil
			}))
		}()
		return started
	}
	handoffs, err := OpenHandoffs(testwait.Context(t), r.js, testpg.ForProject(r.pool), r.spec)
	if err != nil {
		t.Fatalf("OpenHandoffs: %v", err)
	}
	t.Cleanup(handoffs.Close)
	started.name, started.handed = handoffs.consumer.CachedInfo().Name, r.hand(t, handoffs.consumer, hand)
	go func() {
		started.ended <- handoffs.Run(ctx, func(_ context.Context, handoff Handoff, _ []byte) (bool, error) {
			var id int
			_, err := fmt.Sscanf(handoff.TargetSession, "ses_%d", &id)
			started.applied <- id
			return false, err
		})
	}()
	return started
}

func TestAMessageWithAPinEndsNoReader(t *testing.T) {
	t.Parallel()
	const anothers, first, second = 1, 2, 3
	pin := nats.Header{"Nats-Pin-Id": {"x"}}
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, reader := range []string{"the intake", "the hand-overs"} {
			for _, pinned := range []string{"another consumer's message", "its own message"} {
				t.Run(fmt.Sprintf("%s on %s names, %s", reader, names, pinned), func(t *testing.T) {
					t.Parallel()
					r := newOwnDeliveriesRig(t, names)
					var others, own nats.Header
					if pinned == "its own message" {
						own = pin
					} else {
						others = pin
					}
					r.store(t, reader, anothers, others)
					started := r.start(t, reader, testforeigndelivery.OnNextPull)
					started.handed.Await(t)
					want := []int{second}
					if own != nil {
						r.store(t, reader, first, own)
						want = []int{first, second}
					}
					started.handed.AwaitNewInbox(t)
					r.store(t, reader, second, nil)
					for _, id := range want {
						if got := testwait.Receive(t, "a message of the reader's own", started.applied); got != id {
							t.Fatalf("%s applied message %d, want %d: %v are its own", reader, got, id, want)
						}
					}
					started.handed.RequireLeft(t)
					started.handed.RequireOneLine(t, r.logs.String())
					started.handed.RefusePull(t)
					if err := testwait.Receive(t, "the reader's Run to end on the server's 400", started.ended); err == nil || !strings.Contains(err.Error(), started.name+" stopped unexpectedly") {
						t.Fatalf("Run after the server refused a pull = %v, want an error that says %s stopped unexpectedly", err, started.name)
					}
				})
			}
		}
	}
}

type lineHook struct {
	slog.Handler
	line string
	call func()
}

func (h lineHook) Handle(ctx context.Context, record slog.Record) error {
	if record.Message == h.line {
		h.call()
	}
	return h.Handler.Handle(ctx, record)
}

func TestADeletedConsumerEndsItsReaderAndIsNotMadeAgain(t *testing.T) {
	t.Parallel()
	for _, names := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, reader := range []string{"the intake", "the hand-overs"} {
			for _, pinned := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s on %s names, during another consumer's message, which has a pin: %t", reader, names, pinned), func(t *testing.T) {
					t.Parallel()
					r := newOwnDeliveriesRig(t, names)
					name, deleted := make(chan string, 1), make(chan error, 1)
					r.spec.Logger = slog.New(lineHook{Handler: r.spec.Logger.Handler(), line: natsconn.ForeignDeliveryLine, call: func() {
						deleted <- r.stream.DeleteConsumer(testwait.Context(t), <-name)
					}})
					var header nats.Header
					if pinned {
						header = nats.Header{"Nats-Pin-Id": {"x"}}
					}
					r.store(t, reader, 1, header)
					started := r.start(t, reader, testforeigndelivery.OthersOnNextPull)
					name <- started.name
					if err := testwait.Receive(t, "the delete of the reader's consumer", deleted); err != nil {
						t.Fatalf("delete %s: %v", started.name, err)
					}
					if err := testwait.Receive(t, "the reader's Run to end with its consumer", started.ended); err == nil || !strings.Contains(err.Error(), started.name) {
						t.Fatalf("Run after its consumer was deleted = %v, want an error that names %s", err, started.name)
					}
					if _, err := r.stream.Consumer(testwait.Context(t), started.name); !errors.Is(err, jetstream.ErrConsumerNotFound) {
						t.Fatalf("read %s after its reader ended: %v, want %v: nobody made it again", started.name, err, jetstream.ErrConsumerNotFound)
					}
				})
			}
		}
	}
}

type answersToLookups struct {
	consumerNaming
	left []error
}

func (n *answersToLookups) again(context.Context, string) (jetstream.Consumer, error) {
	next := n.left[0]
	n.left = n.left[1:]
	return nil, next
}

func TestALookupWithNoAnswerIsTriedAgain(t *testing.T) {
	t.Parallel()
	names := &answersToLookups{left: []error{nats.ErrTimeout, nats.ErrNoResponders, jetstream.ErrConsumerNotFound}}
	if _, err := lookUpAgain(testwait.Context(t), names, "reader", slog.New(slog.DiscardHandler)); !errors.Is(err, jetstream.ErrConsumerNotFound) || len(names.left) != 0 {
		t.Fatalf("a lookup that got no answer twice ended with %v, %d answers unread; want the server's answer %v", err, len(names.left), jetstream.ErrConsumerNotFound)
	}
}
