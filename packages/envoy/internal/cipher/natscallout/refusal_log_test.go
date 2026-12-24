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

const noCredentialReason = "no credential this hub admits"

type writeGate struct {
	entered  chan struct{}
	once     sync.Once
	released chan struct{}
}

func newWriteGate() *writeGate {
	return &writeGate{entered: make(chan struct{}), released: make(chan struct{})}
}

func (g *writeGate) hold() {
	g.once.Do(func() { close(g.entered) })
	<-g.released
}

func (g *writeGate) releaseAtCleanup(t *testing.T) { t.Cleanup(func() { close(g.released) }) }

func (g *writeGate) awaitHeld(t *testing.T, what string) {
	t.Helper()
	testwait.Receive(t, what, g.entered)
}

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

func (l *stalledLog) awaitStuck(t *testing.T) {
	t.Helper()
	l.awaitHeld(t, "the reporter's write to the stalled log")
}

func startWithStalledLog(t *testing.T, url string, keys testnats.CalloutKeys, deps Deps, options ...replicaOption) (*stalledLog, *Service) {
	t.Helper()
	log := newStalledLog()
	deps.Log = slog.New(slog.NewTextHandler(log, nil))
	return log, startWithStalledLogger(t, url, keys, deps, log, options...)
}

func startWithStalledLogger(t *testing.T, url string, keys testnats.CalloutKeys, deps Deps, log *stalledLog, options ...replicaOption) *Service {
	t.Helper()
	service := startTuned(t, url, keys, deps, Decide, append([]replicaOption{replicaLiveness(10*time.Millisecond, 10*time.Second)}, options...)...)
	log.releaseAtCleanup(t)
	return service
}

func stallWithALine(t *testing.T, server *testnats.Server, url string, log *stalledLog, reason string) {
	t.Helper()
	log.stalled.Store(true)
	requireRefusedAtOnce(t, server, url, "first", reason)
	log.awaitStuck(t)
}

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

func hubReadLinesIn(log string) []string {
	var lines []string
	for line := range strings.Lines(log) {
		if strings.HasPrefix(line, hubReadLine) {
			lines = append(lines, strings.TrimSuffix(line, "\n"))
		}
	}
	return lines
}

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
		"past the waiting bound":                               {0, maxRefusing},
		"refused in a decision slot":                           {maxWaiting, maxRefusing},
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

func requireLiveAdmittedAtOnce(t *testing.T, url string, live *session, behind string) {
	t.Helper()
	nc, err := connectSession(t, url, live, nil)
	require.NoError(t, err, "the live session was not admitted: the slot it needed was held by %s", behind)
	nc.Close()
}
