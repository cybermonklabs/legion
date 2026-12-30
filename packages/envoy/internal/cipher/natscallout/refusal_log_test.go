//go:build unix

package natscallout

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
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
	stalled  atomic.Bool
	accepted atomic.Bool
}

func newStalledLog() *stalledLog {
	return &stalledLog{writeGate: newWriteGate()}
}

func (l *stalledLog) Write(p []byte) (int, error) {
	if l.stalled.Load() {
		l.hold()
	} else if bytes.Contains(p, []byte("the hub accepted the NATS auth service")) {
		l.accepted.Store(true)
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
	testwait.Eventually(t, "the reporter to log that the hub accepted the service", log.accepted.Load)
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
	nc, err := nats.Connect(url, nats.NoReconnect(), nats.Timeout(testwait.UntilGiveUp(t)))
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

func TestTheOperatorsUnknownHoldIsLoggedWithItsCause(t *testing.T) {
	t.Parallel()
	signer := newHoldSigner(t)
	for _, row := range []struct {
		name   string
		answer holdAnswer
		line   string
		cause  string
	}{
		{"a failed read refuses it", holdAnswer{err: errors.New("natshold: read the hold row: connection refused")}, "refused NATS connections", "connection refused"},
		{"a missing row admits it", holdAnswer{}, "admitted the operator on released's grant", "the writer hold has no row"},
	} {
		t.Run(row.name, func(t *testing.T) {
			keys := testnats.NewCalloutKeys(t)
			url := testnats.StartWithCallout(t, keys)
			stub := &holdStub{}
			stub.set(row.answer)
			log := &logtest.Buffer{}
			settings := serviceSettings(t, url, keys)
			settings.Services = holdServices
			service := startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken, Hold: NewHoldView(stub.read, signer.HoldKeys, nil, nil),
				Log: slog.New(slog.NewTextHandler(log, nil))}, Decide)
			nc, err := nats.Connect(url, nats.UserInfo(natscred.ServiceUser, unsignedServiceToken(operatorAccount, time.Hour)),
				nats.NoReconnect(), nats.Timeout(5*time.Second))
			if row.answer.err != nil {
				require.ErrorIs(t, err, nats.ErrAuthorization)
			} else {
				require.NoError(t, err)
				nc.Close()
			}
			service.Close()
			line := log.Lines(row.line)
			require.Contains(t, line, "level=WARN", "the broker's log:\n%s", log.String())
			require.Contains(t, line, "hold_unknown=1")
			require.Contains(t, line, row.cause)
		})
	}
}
