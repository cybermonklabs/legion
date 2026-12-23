package bus

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lateDropReport connects a client of the test's own and forces its connection to reconnect while
// the drain of the connection's lives holds the report of that drop (connLife.reportTaken, the seam
// BeforeReportEndsLife sets), as a drain the machine has not yet scheduled holds it, and returns
// once nats.go has reconnected. It returns the client, the life the drop is to end (still current,
// since the drain holds the report), and the func that lets the drain go on, which the test's
// cleanup calls too. before, when not nil, runs once the client is connected and before the drop,
// so a row can take a life the drop cuts off. The client's windows run on a clock that never moves
// (WithWindowClock), so a window's pin waits for its connection alone, however slow the machine.
// opts are the client's further options.
func lateDropReport(t *testing.T, before func(*Client), opts ...ConnectOption) (client *Client, old <-chan struct{}, letGo func()) {
	t.Helper()
	client, err := Connect([]string{testnats.URL(t)}, append([]ConnectOption{WithWindowClock(clocktest.Held())}, opts...)...)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(client.Close)
	conn := client.Connection()
	release := make(chan struct{})
	held := make(chan struct{})
	var heldOnce sync.Once
	letGo = sync.OnceFunc(func() { close(release) })
	t.Cleanup(letGo)
	hold := func() {
		heldOnce.Do(func() { close(held) })
		<-release
	}
	life := lifeOf(conn)
	life.reportTaken.Store(&hold)
	old = life.current()
	if before != nil {
		before(client)
	}
	reconnects := conn.Stats().Reconnects
	if err := conn.ForceReconnect(); err != nil {
		t.Fatalf("force the connection to reconnect: %v", err)
	}
	testwait.Receive(t, "the drain to take the drop's report and hold it", held)
	testwait.Until(t, "nats.go to reconnect while the drain holds the drop's report", func() (string, bool) {
		now := conn.Stats().Reconnects
		return fmt.Sprintf("the connection is %s after %d reconnects, %d before the drop", conn.Status(), now, reconnects), conn.IsConnected() && now > reconnects
	})
	select {
	case <-old:
		t.Fatal("the drop's report ended the life while the drain held it")
	default:
	}
	return client, old, letGo
}

// lateTake is one of the bus's takers of a connection's life (connLife), each the life of what is
// sent next on the connection. take runs on a goroutine of the row's own and returns once the life
// is taken. It first sends on ids the id of the goroutine that takes the life, so the row can see
// that goroutine wait for the drain (waitsForTheDrain). The outcome it returns is read once the
// drain has taken the drop's report: whether what the life was taken for is kept, and whether it
// was lost with the connection.
type lateTake struct {
	name string
	take func(client *Client, ids chan<- uint64) (outcome func() lateOutcome)
}

type lateOutcome struct {
	what       string
	kept, lost bool
}

// lifeOutcome is the outcome of a row that holds the life alone: kept while it is a current life. A
// nil life (a taker that followed nothing) is neither kept nor lost, so a row that read nil fails
// the after-reconnect test rather than passing it.
func lifeOutcome(life <-chan struct{}) lateOutcome {
	if life == nil {
		return lateOutcome{what: "the life is nil"}
	}
	current := lifeCurrent(life)
	return lateOutcome{fmt.Sprintf("the life is current %v", current), current, !current}
}

var lateTakes = []lateTake{
	{"a request's watch (watchConnection)", func(client *Client, ids chan<- uint64) func() lateOutcome {
		ids <- goroutinetest.ID()
		watch := client.watchConnection()
		return func() lateOutcome {
			lost, lostRequest := watch.lost(), watch.lostRequest()
			return lateOutcome{fmt.Sprintf("the watch reads lost %v, lostRequest %v", lost, lostRequest), !lost && !lostRequest, lost && lostRequest}
		}
	}},
	{"the watch of a request on a connection no client owns (watchUnowned)", func(client *Client, ids chan<- uint64) func() lateOutcome {
		ids <- goroutinetest.ID()
		watch := watchUnowned(client.Connection())
		return func() lateOutcome {
			lost := watch.lost()
			return lateOutcome{fmt.Sprintf("the watch reads lost %v", lost), !lost, lost}
		}
	}},
	{"a window's pin (pinFirst)", func(client *Client, ids chan<- uint64) func() lateOutcome {
		w := client.WindowUntil(nil).(*window)
		// The pin runs on its Bounded call's goroutine, which sends its id once it has read the
		// reconnect count, and again on each try after; the row reads the first.
		read := func() {
			select {
			case ids <- goroutinetest.ID():
			default:
			}
		}
		w.pinCountRead.Store(&read)
		err := w.pin(publishAcknowledgementTimeout)
		w.pinCountRead.Store(nil)
		return func() lateOutcome {
			if err != nil {
				return lateOutcome{what: fmt.Sprintf("the pin answered %v", err)}
			}
			current := w.current()
			return lateOutcome{fmt.Sprintf("the window's life is current %v", current), current, !current}
		}
	}},
	// The life a watched call takes before its send is the life its watch follows (watchedBy).
	{"the life a watched call takes before its send (followedLife)", func(client *Client, ids chan<- uint64) func() lateOutcome {
		ids <- goroutinetest.ID()
		life := followedLife(client.Connection())
		return func() lateOutcome { return lifeOutcome(life) }
	}},
	{"CurrentLife", func(client *Client, ids chan<- uint64) func() lateOutcome {
		ids <- goroutinetest.ID()
		life := CurrentLife(client.Connection())
		return func() lateOutcome { return lifeOutcome(life) }
	}},
}

// A life taken on a connection that has reconnected is not ended when the drain of the
// connection's lives takes the report of the drop before that reconnect only after the life was
// taken: what the life was taken for goes out on the connection that came back, which answers it.
// nats.go reports the drop to the drain's listener under its connection lock, before it
// reconnects, and counts the reconnect under that lock too, so the report is queued before the
// reconnect is done; a drain the machine schedules late takes it after the life was taken.
//
// The life is taken while the drain holds the drop's report, and the drain goes on only once the
// taker has either returned, holding the life it took, or waits for the drain to take the reports
// nats.go sent before it (connLife.settle): the order a late drain makes, with no timing of the
// row's own.
func TestALifeTakenAfterAReconnectIsNotEndedByTheDropsLateReport(t *testing.T) {
	t.Parallel()
	for _, row := range lateTakes {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client, old, letGo := lateDropReport(t, nil)
			ids := make(chan uint64, 1)
			taken := make(chan func() lateOutcome, 1)
			go func() { taken <- row.take(client, ids) }()
			id := testwait.Receive(t, "the id of the goroutine taking the life", ids)
			var outcome func() lateOutcome
			testwait.Until(t, "the life to be taken, or its taker to wait for the drain", func() (string, bool) {
				select {
				case outcome = <-taken:
					return "the life was taken while the drain held the drop's report", true
				default:
				}
				if waitsForTheDrain(id) {
					return "the taker waits for the drain to take the reports before it", true
				}
				return "the life is still being taken", false
			})
			letGo()
			if outcome == nil {
				outcome = testwait.Receive(t, "the life taken once the drain went on", taken)
			}
			testwait.Receive(t, "the drain to end the life the drop cut", old)
			if got := outcome(); !got.kept {
				t.Fatalf("%s, taken after the connection reconnected: %s once the drain took the late report of the drop before that reconnect, want it kept: it is for the connection that came back", row.name, got.what)
			}
		})
	}
}

// waitsForTheDrain reports whether the goroutine with the id id is parked in connLife.settle,
// blocked on the drain taking the reports nats.go sent before it.
func waitsForTheDrain(id uint64) bool {
	trace, live := goroutinetest.Trace(id)
	if !live {
		return false
	}
	lines := strings.SplitN(trace, "\n", 3)
	if len(lines) < 2 {
		return false
	}
	header, frame := lines[0], lines[1]
	blocked := strings.Contains(header, "[select") || strings.Contains(header, "[chan receive")
	return blocked && strings.HasPrefix(frame, "github.com/sjawhar/envoy/internal/bus.(*connLife).settle(")
}

// Control: a life taken before the drop is ended at the drop's report, however late the drain
// takes it: the drop cut off what the life was taken for.
func TestALifeTakenBeforeADropIsEndedByTheDropsLateReport(t *testing.T) {
	t.Parallel()
	for _, row := range lateTakes {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var outcome func() lateOutcome
			_, old, letGo := lateDropReport(t, func(client *Client) {
				outcome = row.take(client, make(chan uint64, 1))
			})
			letGo()
			testwait.Receive(t, "the drain to end the life the drop cut", old)
			if got := outcome(); !got.lost {
				t.Fatalf("%s, taken before the drop: %s once the drain took the drop's report, want it lost with the connection", row.name, got.what)
			}
		})
	}
}

// settle must take a drop's report that waits in the drain's listener while the drain is busy, not
// only one the drain is about to receive. The drain takes a report sent while it waits straight
// into its select; a report sent while it is busy goes to the listener's buffer, and its next
// select finds reports and settles both ready and takes one at random. Every take of a life sends
// the drain a settle, so the busy case is common, and only the drain's take of every queued
// report before it answers a settle keeps a life settle returns from being ended by a drop already
// reported.
//
// The row builds a connLife by hand (handBuiltLife) and drives its drain through reportTaken, as
// the check tests do: it holds the drain at a first report, queues a second behind it, waits until
// a settler is parked in settle, and lets the drain go, so its next select has both ready. It holds
// the drain again at the second report, so a settle that answered before that report is read as
// such and not raced by the drain's next take. The random choice means one round can miss the
// race, so the row runs many; each builds and closes its own connLife.
func TestSettleTakesADropReportQueuedWhileTheDrainWasBusy(t *testing.T) {
	t.Parallel()
	const rounds = 200
	for i := range rounds {
		l := handBuiltLife(t, 10)
		held1, release1 := make(chan struct{}), make(chan struct{})
		held2, release2 := make(chan struct{}), make(chan struct{})
		var calls atomic.Int32
		hook := func() {
			switch calls.Add(1) {
			case 1:
				close(held1)
				<-release1
			case 2:
				close(held2)
				<-release2
			}
		}
		l.reportTaken.Store(&hook)
		l.reports <- nats.RECONNECTING
		testwait.Receive(t, "the drain to hold the first report", held1)
		l.reports <- nats.RECONNECTING
		ids := make(chan uint64, 1)
		got := make(chan (<-chan struct{}), 1)
		go func() {
			ids <- goroutinetest.ID()
			got <- l.settled()
		}()
		id := testwait.Receive(t, "the id of the settler's goroutine", ids)
		testwait.Until(t, "the settler to park in settle", func() (string, bool) {
			return "the settler has not parked yet", waitsForTheDrain(id)
		})
		close(release1)
		var life <-chan struct{}
		select {
		case life = <-got:
			close(release2)
		case <-held2:
			// Held at the second report, the drain cannot answer the settle unless it took the
			// report queued before it. A settler answered before that report reads its life here,
			// before the drain may take it; one not answered stays parked in settle.
			testwait.Until(t, "the settler to read its life, or to stay parked in settle, while the drain holds the second report", func() (string, bool) {
				select {
				case life = <-got:
					return "the settler read its life", true
				default:
				}
				return "the settler has been answered and not yet read its life", waitsForTheDrain(id)
			})
			close(release2)
			if life == nil {
				life = testwait.Receive(t, "the settled life", got)
			}
		}
		// The life settle returned must survive the second report, which was queued before the
		// settle: a drain that answered the settle without taking the queued report leaves it to
		// end that life once it goes on.
		taken(t, l)
		if !lifeCurrent(life) {
			t.Fatalf("round %d: the life settle returned was ended by a report queued before the settle, want it kept", i)
		}
		l.end(nats.CLOSED)
	}
}
