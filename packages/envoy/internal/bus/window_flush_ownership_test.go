package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestConnectionWorkFinishAndRetireKeepMembership(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"finish_first", "retire_first", "concurrent"} {
		t.Run(order, func(t *testing.T) {
			conn := &nats.Conn{}
			life := &connLife{conn: conn}
			t.Cleanup(func() {
				connLives.mu.Lock()
				if connLives.of[conn] == life {
					delete(connLives.of, conn)
					rebaseConnLives()
				}
				connLives.mu.Unlock()
			})
			for range 64 {
				work, err := life.beginWork(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				switch order {
				case "finish_first":
					work.finish()
					work.retire()
				case "retire_first":
					work.retire()
					work.finish()
				default:
					start := make(chan struct{})
					var joined sync.WaitGroup
					joined.Add(2)
					go func() { defer joined.Done(); <-start; work.retire() }()
					go func() { defer joined.Done(); <-start; work.finish() }()
					close(start)
					joined.Wait()
				}
				work.finish()
				work.retire()
				life.mu.Lock()
				clean := work.finished && life.retiring == 0 && life.work == nil
				life.mu.Unlock()
				if !clean {
					t.Fatal("completed work left retirement without a registered member")
				}
			}
			waiting, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			next, err := life.beginWork(waiting)
			if err != nil {
				t.Fatalf("completed work blocked later admission: %v", err)
			}
			next.finish()
		})
	}
}

func TestAWindowFlushRetirementBlocksLaterSetupWithoutGrowingItsCohort(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{}, 1)
	defer close(release)
	windows := clocktest.New(time.Now())
	client, _ := heldHandshakeClient(t, WithWindowClock(windows), WithBeforeRequestFlush(sync.OnceFunc(func() {
		close(entered)
		<-release
	})))
	conn := client.Connection()
	before := conn.NumSubscriptions()
	subject := contracts.LegacyAgentSubject("ses_flush_cohort")
	item := contracts.Envelope{EventID: "cohort", Topic: subject}
	first := client.WindowUntil(nil).Request(subject, item, RequestOptions{MsgID: "cohort-first", Timeout: time.Minute})
	testwait.Receive(t, "the first request's existing flush child", entered)
	if err := testwait.Receive(t, "the acknowledgement while its flush stays held", first); err != nil {
		t.Fatal(err)
	}
	life := lifeOf(conn)
	life.mu.Lock()
	owner := life.work
	owned := owner != nil && owner.retiring && life.retiring == 1
	noWaiter := life.workChanged == nil
	life.mu.Unlock()
	if !owned || !noWaiter {
		t.Fatal("the first unfinished flush did not own the initial retirement cohort")
	}
	for run := range 4 {
		end := windows.Now().Add(time.Second)
		later := client.WindowUntil(func() time.Time { return end }).(*window)
		if err := later.pinToSend(); err != nil {
			t.Fatal(err)
		}
		subscribed := make(chan struct{}, 1)
		hook := func() { subscribed <- struct{}{} }
		later.requestSubscribed.Store(&hook)
		started := make(chan (<-chan error), 1)
		go func() {
			started <- later.Request(subject, item, RequestOptions{MsgID: "cohort-later", Timeout: time.Minute})
		}()
		windows.AwaitArmedAt(t, "later setup's existing deadline", end)
		if run == 0 {
			testwait.Until(t, "later setup to wait before subscribing", func() (string, bool) {
				select {
				case <-subscribed:
					t.Fatal("later setup subscribed behind unfinished flush retirement")
				case <-started:
					t.Fatal("later setup returned before its held retirement or deadline")
				default:
				}
				life.mu.Lock()
				blocked := life.workChanged != nil
				life.mu.Unlock()
				return "the later request has not reached its work barrier", blocked
			})
		}
		windows.Set(end)
		outcome := testwait.Receive(t, "later setup to honor its deadline", started)
		if err := testwait.Receive(t, "the unsent later request", outcome); !errors.Is(err, ErrWindowDeadline) {
			t.Fatalf("later request: %v", err)
		}
		select {
		case <-subscribed:
			t.Fatal("canceled admission created a late reply subscription")
		default:
		}
		life.mu.Lock()
		unchanged := life.work == owner && owner.next == nil && life.retiring == 1
		life.mu.Unlock()
		if !unchanged || conn.NumSubscriptions() != before {
			t.Fatal("canceled later calls accumulated flush owners or reply subscriptions")
		}
	}
	release <- struct{}{}
	testwait.Returns(t, "the first flush cohort to finish", life.joinWork)
	if err := testwait.Receive(t, "a fresh request after retirement", client.WindowUntil(nil).Request(subject, item,
		RequestOptions{MsgID: "cohort-after", Timeout: time.Minute})); err != nil {
		t.Fatal(err)
	}
}

func TestAWindowLossReturnsWhileItsFlushRemainsConnectionOwned(t *testing.T) {
	// Not parallel: the lost request has a wall-clock bound of heldBound + heldMargin while its flush is held.
	entered, release := make(chan struct{}), make(chan struct{}, 1)
	defer close(release)
	client, hold := heldHandshakeClient(t, WithBeforeRequestFlush(func() {
		close(entered)
		<-release
	}))
	conn := client.Connection()
	before := conn.NumSubscriptions()
	pending := client.WindowUntil(nil).Request("ownership.uncaptured", contracts.Envelope{EventID: "lost-flush"},
		RequestOptions{MsgID: "lost-flush", Timeout: time.Hour})
	testwait.Receive(t, "the unanswered request's flush child", entered)
	hold.HoldReconnect(t, conn)
	select {
	case err := <-pending:
		if !errors.Is(err, ErrUnavailable) || errors.Is(err, ErrNotAcknowledged) {
			t.Fatalf("lost request: %v", err)
		}
	case <-time.After(heldBound + heldMargin):
		t.Fatal("connection loss waited for its unfinished flush")
	}
	testnats.RequireLockHeld(t, conn)
	life := lifeOf(conn)
	life.mu.Lock()
	owned := life.work != nil && life.retiring != 0
	life.mu.Unlock()
	if !owned || conn.NumSubscriptions() != before {
		t.Fatal("loss dropped its unfinished flush owner or retained its reply inbox")
	}
	release <- struct{}{}
	testwait.Returns(t, "the canceled loss flush to release its connection owner", life.joinWork)
	hold.Release()
}

func TestConnectionWorkRetirementDoesNotSerializeActiveLifetimes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		conn := &nats.Conn{}
		life := &connLife{conn: conn, detached: true}
		first, err := life.beginWork(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer first.finish()
		active, err := life.beginWork(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		defer active.finish()
		first.retire()
		admitted := make(chan *connectionWork, 1)
		go func() {
			work, err := life.beginWork(context.Background())
			if err != nil {
				t.Error(err)
			}
			admitted <- work
		}()
		synctest.Wait()
		select {
		case work := <-admitted:
			work.finish()
			t.Fatal("unfinished retirement admitted new work")
		default:
		}
		first.finish()
		next := <-admitted
		if next == nil {
			t.Fatal("completed retirement did not wake its waiter")
		}
		life.mu.Lock()
		stillActive := !active.finished
		life.mu.Unlock()
		next.finish()
		if !stillActive {
			t.Fatal("admission waited for an entire active lifetime")
		}
	})
}
