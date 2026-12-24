package bus

import (
	"context"
	"sync/atomic"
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

// watcherStopHook is called by KeyWatcher.Stop with its answer as it returns. Only tests set it
// (ReportWatcherStops); it is nil otherwise, and Stop reports to nothing. A caller that drops its
// stop's error, such as ReadHistory or a kvwatch scan, gives a test no other reading of how that
// stop ended.
var watcherStopHook atomic.Pointer[func(error)]

// replacementDialHook is called by a replacement dial that connected (connectWithContext), with the
// dial's ctx, before the dial returns its connection to be installed. Only tests set it
// (PairReplacementDials); it is nil otherwise, and the dial returns at once.
var replacementDialHook atomic.Pointer[func(context.Context)]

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
