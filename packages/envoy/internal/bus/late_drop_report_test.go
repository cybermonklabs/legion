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
// so a row can watch a request the drop cuts off.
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

// A request watched on a connection that has reconnected is not lost when the drain of the
// connection's lives takes the report of the drop before that reconnect only after the watch began:
// the request goes out on the connection that came back, which answers it. nats.go reports the
// drop to the drain's listener under its connection lock, before it reconnects, and counts the
// reconnect under that lock too, so a watch that reads the reconnect count reads it after the
// report was queued; a drain the machine schedules late takes it after the watch began. Before the
// fix the watch took the life the drop was to end, and that late report ended the request although
// its connection was up (ErrRequestLostWithConnection): a sent request whose answer could still
// come, answered as one cut off, which its caller sends again.
//
// The watch is taken while the drain holds the drop's report, and the drain goes on only once the
// watch has either returned, holding the life it took, or waits for the drain to take the reports
// nats.go sent before the watch read the reconnect count (connLife.settle): the order a late
// drain makes, with no timing of the row's own.
func TestARequestWatchedAfterAReconnectIsNotLostAtTheDropsLateReport(t *testing.T) {
	t.Parallel()
	client, old, letGo := lateDropReport(t, nil)
	ids := make(chan uint64, 1)
	watched := make(chan connWatch, 1)
	go func() {
		ids <- goroutinetest.ID()
		watched <- client.watchConnection()
	}()
	id := testwait.Receive(t, "the id of the goroutine taking the request's watch", ids)
	var watch connWatch
	returned := false
	testwait.Until(t, "the request's watch to return, or to wait for the drain", func() (string, bool) {
		select {
		case watch = <-watched:
			returned = true
			return "the watch returned while the drain held the drop's report", true
		default:
		}
		if waitsForTheDrain(id) {
			return "the watch waits for the drain to take the reports before it", true
		}
		return "the watch is still being taken", false
	})
	letGo()
	if !returned {
		watch = testwait.Receive(t, "the request's watch of the reconnected connection", watched)
	}
	testwait.Receive(t, "the drain to end the life the drop cut", old)
	if watch.lost() {
		t.Fatal("a request watched after the connection reconnected is lost at the late report of the drop before that reconnect, want it kept: it went out on the connection that came back")
	}
	if watch.lostRequest() {
		t.Fatal("a request watched after the connection reconnected reads as lost (lostRequest) once the drop's late report is taken, want it kept")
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

// Control: a request watched before the drop is lost at the drop's report, however late the drain
// takes it: the drop cut the request off.
func TestARequestWatchedBeforeADropIsLostAtTheDropsLateReport(t *testing.T) {
	t.Parallel()
	var watch connWatch
	_, old, letGo := lateDropReport(t, func(client *Client) { watch = client.watchConnection() })
	letGo()
	testwait.Receive(t, "the drain to end the life the drop cut", old)
	if !watch.lost() {
		t.Fatal("a request watched before the drop is not lost once the drain takes the drop's report, want it lost")
	}
}
