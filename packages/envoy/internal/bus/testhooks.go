package bus

import (
	"sync/atomic"

	"github.com/nats-io/nats.go"
)

var firstConnectGate atomic.Pointer[<-chan struct{}]

func HoldFirstConnectForTest(gate <-chan struct{}) (restore func()) {
	previous := firstConnectGate.Swap(&gate)
	return func() { firstConnectGate.Store(previous) }
}

func (c *Client) AwaitingConnectionForTest() bool { return c.awaitingFirstConnection() }

var severResetHook atomic.Pointer[func()]

func AfterSeverResetForTest(reset func()) (restore func()) {
	previous := severResetHook.Swap(&reset)
	return func() { severResetHook.Store(previous) }
}

type streamReadStep uint8

const (
	beforeStreamJS streamReadStep = iota
	beforeStreamAnswerWait
	beforeStreamAnswerSent
	streamAnswered
	afterStreamReport
	beforeConnectionChanged
	beforeConnected
)

var streamReadStepHook atomic.Pointer[func(*Client, streamReadStep)]

var heldStateReadBegins atomic.Pointer[func(conn *nats.Conn)]

func beforeHeldStateRead(conn *nats.Conn) {
	if begins := heldStateReadBegins.Load(); begins != nil {
		(*begins)(conn)
	}
}

var answeredStateReadBegins atomic.Pointer[func(conn *nats.Conn, err error)]

// BeforeAnsweredStateReadForTest sets begins to run, on the caller's goroutine, each time a request's
// error err has come back on conn and the bus is about to judge it by conn's state (namedOn), so a
// test can select its call by conn and err and hold conn reconnecting between the server's answer
// and that read. restore puts back the hook it replaced.
func BeforeAnsweredStateReadForTest(begins func(conn *nats.Conn, err error)) (restore func()) {
	previous := answeredStateReadBegins.Swap(&begins)
	return func() { answeredStateReadBegins.Store(previous) }
}

func beforeAnsweredStateRead(conn *nats.Conn, err error) {
	if begins := answeredStateReadBegins.Load(); begins != nil {
		(*begins)(conn, err)
	}
}

var lifeEndGates atomic.Pointer[func(conn *nats.Conn)]

// LifeEndGateForTest sets gate to run, on the goroutine that watches a request's connection, each
// time that watch finds conn's life ended and before it ends the request as lost with conn
// (connWatch.bound), so a test that drops conn can keep the drop from turning the request's answer
// into a loss until gate returns. restore puts back the gate it replaced.
func LifeEndGateForTest(gate func(conn *nats.Conn)) (restore func()) {
	previous := lifeEndGates.Swap(&gate)
	return func() { lifeEndGates.Store(previous) }
}
