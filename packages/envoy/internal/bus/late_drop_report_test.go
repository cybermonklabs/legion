package bus

import (
	"fmt"
	"strings"
	"sync"
	"testing"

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
// so a row can take a life the drop cuts off.
func lateDropReport(t *testing.T, before func(*Client)) (client *Client, old <-chan struct{}, letGo func()) {
	t.Helper()
	client, err := Connect([]string{testnats.URL(t)})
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

// lifeOutcome is the outcome of a row that holds the life alone: kept while it is current.
func lifeOutcome(life <-chan struct{}) lateOutcome {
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
// reconnect is done; a drain the machine schedules late takes it after the life was taken. Before
// the fix each taker took the life the drop was to end, and that late report ended what it was
// taken for although its connection was up: a sent request whose answer could still come, answered
// as one cut off (ErrRequestLostWithConnection), which its caller sends again; a window refused as
// lost; a live view ended.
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

// waitsForTheDrain reports whether the goroutine with the id id waits in connLife.settle, for the
// drain to take the reports nats.go sent before it.
func waitsForTheDrain(id uint64) bool {
	header := fmt.Sprintf("goroutine %d ", id)
	for _, trace := range goroutinetest.Traces() {
		if strings.HasPrefix(trace, header) {
			return strings.Contains(trace, "internal/bus.(*connLife).settle(")
		}
	}
	return false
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
