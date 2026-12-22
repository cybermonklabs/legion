//go:build unix

package natscallout

import (
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// noCredentialReason is the refusal Decide sends when a connection presents no credential.
const noCredentialReason = "no credential this hub admits"

// writeGate holds a writer's writes, as a reader that stops reading holds the writes of whatever
// writes to it: the broker's stdout when the reader of the pod's log pipe falls behind (the
// deliver comment's "a log line is a write, which can block"), and a metrics server's write when a
// scrape client stops reading. A write that calls hold waits until release, and the first one
// marks the gate entered, which awaitHeld waits for.
type writeGate struct {
	entered  chan struct{}
	once     sync.Once
	released chan struct{}
}

func newWriteGate() *writeGate {
	return &writeGate{entered: make(chan struct{}), released: make(chan struct{})}
}

// hold marks the gate entered and waits until it is released.
func (g *writeGate) hold() {
	g.once.Do(func() { close(g.entered) })
	<-g.released
}

// releaseAtCleanup lets every held write through, and every later one, when t's cleanups run: the
// gate releases them at no other time, so a write it holds stays held for the rest of the test.
func (g *writeGate) releaseAtCleanup(t *testing.T) { t.Cleanup(func() { close(g.released) }) }

// awaitHeld waits for the first write to reach the gate.
func (g *writeGate) awaitHeld(t *testing.T, what string) {
	t.Helper()
	testwait.Receive(t, what, g.entered)
}

// stalledLog is a log sink whose writes the gate holds once stalled is set.
type stalledLog struct {
	*writeGate
	stalled atomic.Bool
}

func newStalledLog() *stalledLog {
	return &stalledLog{writeGate: newWriteGate()}
}

func (l *stalledLog) Write(p []byte) (int, error) {
	if l.stalled.Load() {
		l.hold()
	}
	return len(p), nil
}

// awaitStuck waits until a write has reached the stalled log and waits there: the reporter's,
// since nothing else of the service writes to its log.
func (l *stalledLog) awaitStuck(t *testing.T) {
	t.Helper()
	l.awaitHeld(t, "the reporter's write to the stalled log")
}

// startWithStalledLog starts the service with a text logger whose writes stall when the test
// sets the log's stalled flag.
func startWithStalledLog(t *testing.T, url string, keys testnats.CalloutKeys, deps Deps, options ...replicaOption) (*stalledLog, *Service) {
	t.Helper()
	log := newStalledLog()
	deps.Log = slog.New(slog.NewTextHandler(log, nil))
	return log, startWithStalledLogger(t, url, keys, deps, log, options...)
}

// startWithStalledLogger also serves tests that wrap the text handler to observe log calls.
// The reporter ticks every 10 ms unless an option changes it. Cleanup releases the log before
// the service closes, so Close can wait for the reporter's last line.
func startWithStalledLogger(t *testing.T, url string, keys testnats.CalloutKeys, deps Deps, log *stalledLog, options ...replicaOption) *Service {
	t.Helper()
	service := startTuned(t, url, keys, deps, Decide, append([]replicaOption{replicaLiveness(10*time.Millisecond, 10*time.Second)}, options...)...)
	log.releaseAtCleanup(t)
	return service
}

// stallWithALine stalls log and puts the reporter's write on it: one refusal, which the reporter
// owes a line, and then a wait until that line's write is stuck. What the test does next it does
// with the reporter blocked in its write.
func stallWithALine(t *testing.T, server *testnats.Server, url string, log *stalledLog, reason string) {
	t.Helper()
	log.stalled.Store(true)
	requireRefusedAtOnce(t, server, url, "first", reason)
	log.awaitStuck(t)
}

// requireRefusedAtOnce connects once with no credential and requires that the hub read the
// replica's refusal with reason, and no other answer: a refusal that waited on the stalled write
// would not reach the hub inside its authorization timeout (testnats.CalloutAuthTimeout), and the
// hub would give up and refuse the client itself, which its log shows; one that waited for a
// decision slot a refusal stuck behind that write holds would be refused at the replica's own
// decision budget (decideBudget) with that budget's reason. The wait ends on any refusal the hub
// reads or on its give-up, so each of those fails at once. The log is read from where it stood
// before the connect, since the hub only appends whole lines to it, so a test that refuses many
// clients reads each line once.
func requireRefusedAtOnce(t *testing.T, server *testnats.Server, url, which, reason string) {
	t.Helper()
	before := len(server.Log())
	nc, err := nats.Connect(url, nats.NoReconnect(), nats.Timeout(5*time.Second))
	if err == nil {
		nc.Close()
	}
	require.ErrorIs(t, err, nats.ErrAuthorization, "the %s connection holding no credential was not refused", which)
	read := testwait.Until(t, "the hub to read the "+which+" refusal or give up", func() (int, bool) {
		since := server.Log()[before:]
		return hubReadRefusalsIn(since, reason), hubReadRefusalsIn(since, "") > 0 || hubGaveUpsIn(since) > 0
	})
	require.Equal(t, 1, read, "the hub did not read exactly one %s refusal with reason %q; it read %q", which, reason, hubReadLinesIn(server.Log()[before:]))
	require.Zero(t, hubGaveUpsIn(server.Log()[before:]), "the hub gave up on the %s refusal", which)
}

// hubReadLinesIn is each line of log that says the hub read a refusal from the auth service
// (hubReadLine), whatever its reason.
func hubReadLinesIn(log string) []string {
	var lines []string
	for line := range strings.Lines(log) {
		if strings.HasPrefix(line, hubReadLine) {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
	}
	return lines
}

// requireHoldsNothing requires that the replica comes to hold no request while the stalled write
// is still held: none waiting for a decision slot, none counted against the refusing bound and no
// slot taken. The heartbeat takes a slot for an instant each tick, so the slots are read until they
// read empty. A refusal that waits on the stalled write holds one of these for as long as the write
// stays held, so the wait would give up.
func requireHoldsNothing(t *testing.T, service *Service) {
	t.Helper()
	testwait.Until(t, "the replica's waiting, refusing and occupied slot counts to reach zero", func() ([3]int64, bool) {
		held := [3]int64{service.waiting.Load(), service.refusing.Load(), int64(len(service.slots))}
		return held, held == [3]int64{}
	})
}

// A refused client must hear the replica's answer while the broker's log cannot be written.
// A refusing bound of one would run out of room if even one refusal kept its place while
// waiting on the log.
//
//nolint:paralleltest // the hub must read each refusal within its deployed authorization timeout (testnats.CalloutAuthTimeout).
func TestARefusalIsAnsweredWhileTheLogCannotBeWritten(t *testing.T) {
	for name, row := range map[string]struct {
		waitingBound, refusingBound int
	}{
		// Every request is past the waiting bound, refused on a goroutine of its own.
		"past the waiting bound": {0, maxRefusing},
		// A request decided in a slot and refused there.
		"refused in a decision slot": {maxWaiting, maxRefusing},
		// Past the waiting bound, with a refusing bound of one.
		"past the waiting bound, with a refusing bound of one": {0, 1},
	} {
		t.Run(name, func(t *testing.T) {
			keys := testnats.NewCalloutKeys(t)
			server, url := startDebugCalloutServer(t, keys)
			log, service := startWithStalledLog(t, url, keys, Deps{}, replicaWaitingBound(row.waitingBound), replicaRefusingBound(row.refusingBound))
			reason := noCredentialReason
			if row.waitingBound == 0 {
				reason = waitingRefusal(0).Reason
			}
			stallWithALine(t, server, url, log, reason)
			requireRefusedAtOnce(t, server, url, "second", reason)
			requireHoldsNothing(t, service)
		})
	}
}

// A refusal must release its decision slot even when the broker's log cannot be written.
// A live session admitted through the only slot proves refusals did not keep it while the
// reporter's write was stalled.
//
//nolint:paralleltest // the hub must read each refusal and the live admission within its deployed authorization timeout (testnats.CalloutAuthTimeout).
func TestARefusalStuckOnTheLogHoldsNoDecisionSlot(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	server, url := startDebugCalloutServer(t, keys)
	live := newSession(t, "ses_live", 15*time.Minute)
	log, _ := startWithStalledLog(t, url, keys, Deps{Introspect: introspector(live)}, replicaSlots(1))
	stallWithALine(t, server, url, log, noCredentialReason)

	requireRefusedAtOnce(t, server, url, "second", noCredentialReason)
	requireLiveAdmittedAtOnce(t, url, live, "a refusal stuck on the log")
}

// requireLiveAdmittedAtOnce requires live's connection admitted; behind names the refusal that
// would hold the slot it needs, for the failure's message. A refusal waiting behind the stalled
// write holds its slot, and a request waiting for that slot is refused at the replica's own
// decision budget (decideBudget), before the hub's authorization timeout.
func requireLiveAdmittedAtOnce(t *testing.T, url string, live *session, behind string) {
	t.Helper()
	nc, err := connectSession(t, url, live, nil)
	require.NoError(t, err, "the live session was not admitted: the slot it needed was held by %s", behind)
	nc.Close()
}
