//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/topology"
)

const retirementKeySubject = "$KV.envoy_retirements.legacy-relay"

type windowStub struct {
	answer atomic.Pointer[func() (natshold.WindowReading, bool, error)]
	reads  atomic.Int64
}

func (s *windowStub) set(answer func() (natshold.WindowReading, bool, error)) {
	s.answer.Store(&answer)
}

func (s *windowStub) row(reading natshold.WindowReading) {
	s.set(func() (natshold.WindowReading, bool, error) { return reading, true, nil })
}

func (s *windowStub) read(context.Context) (natshold.WindowReading, bool, error) {
	s.reads.Add(1)
	if answer := s.answer.Load(); answer != nil {
		return (*answer)()
	}
	return natshold.WindowReading{}, false, nil
}

func (s holdSigner) window(t testing.TB, gen uint64, state string, now time.Time) natshold.WindowReading {
	t.Helper()
	opened := now.Add(-time.Minute).UTC().Truncate(time.Microsecond)
	sig, err := signedrecord.Sign(s.key, signedrecord.RetirementWindow(gen, state, opened))
	require.NoError(t, err)
	return natshold.WindowReading{Now: now, Window: natshold.Window{Gen: gen, State: state, OpenedAt: opened, LapsesAt: opened.Add(natshold.WindowLife), SignedAt: opened, Sig: sig}}
}

func TestOnlyTheConnectionThatNamesTheOpenWindowMayWriteTheRetirementKey(t *testing.T) {
	t.Parallel()
	now := time.Now()
	signer, stranger := newHoldSigner(t), newHoldSigner(t)
	open := signer.window(t, 7, natshold.WindowOpen, now)
	changed := func(change func(*natshold.WindowReading)) func() (natshold.WindowReading, bool, error) {
		reading := open
		change(&reading)
		return func() (natshold.WindowReading, bool, error) { return reading, true, nil }
	}
	answered := func(reading natshold.WindowReading) func() (natshold.WindowReading, bool, error) {
		return changed(func(r *natshold.WindowReading) { *r = reading })
	}
	writer := natscred.RetirementWriterName(7)
	for _, row := range []struct {
		name    string
		connect string
		phase   natsgrant.OperatorPhase
		window  func() (natshold.WindowReading, bool, error)
		clock   time.Duration
		token   time.Duration
		granted bool
		expires time.Time
		// unread is a decision that has no business with the window, and unknown one that logs why
		// it could not take the window as it read it.
		unread, unknown bool
	}{
		{name: "the writer of the open window", connect: writer, window: answered(open), granted: true, expires: open.LapsesAt},
		{name: "the writer from a stamped binary", connect: writer + " legion@" + strings.Repeat("a", 40), window: answered(open), granted: true, expires: open.LapsesAt},
		{name: "a writer whose token ends before the lapse", connect: writer, window: answered(open), token: 20 * time.Second, granted: true, expires: now.Add(20 * time.Second)},
		{name: "the writer, decided by a clock 3 minutes ahead", connect: writer, window: answered(open), clock: 3 * time.Minute, granted: true, expires: open.LapsesAt},

		{name: "no name", connect: "", window: answered(open), unread: true},
		{name: "another operator connection", connect: "envoy-infra hold", window: answered(open), unread: true},
		{name: "another generation", connect: natscred.RetirementWriterName(6), window: answered(open)},
		{name: "a name that runs on past the generation", connect: writer + " probe", window: answered(open)},
		{name: "a generation that begins with the open one", connect: natscred.RetirementWriterName(70), window: answered(open)},

		{name: "a lapsed window", connect: writer, window: changed(func(r *natshold.WindowReading) { r.Now = r.LapsesAt })},
		{name: "a lapsed window, decided by a clock 3 minutes behind", connect: writer, window: changed(func(r *natshold.WindowReading) { r.Now = r.LapsesAt }), clock: -3 * time.Minute},
		{name: "a closed window", connect: natscred.RetirementWriterName(8), window: answered(signer.window(t, 8, natshold.WindowClosed, now))},
		{name: "a window closed after its writer", connect: natscred.RetirementWriterName(8), window: answered(signer.window(t, 8, natshold.WindowDisconnected, now))},
		{name: "no window", connect: writer, window: func() (natshold.WindowReading, bool, error) { return natshold.WindowReading{}, false, nil }},

		{name: "a window another key signed", connect: writer, window: answered(stranger.window(t, 7, natshold.WindowOpen, now)), unknown: true},
		{name: "an unsigned window", connect: writer, window: changed(func(r *natshold.WindowReading) { r.Sig = "" }), unknown: true},
		{name: "a closed window rewritten open", connect: natscred.RetirementWriterName(8), window: func() (natshold.WindowReading, bool, error) {
			reading := signer.window(t, 8, natshold.WindowClosed, now)
			reading.State = natshold.WindowOpen
			return reading, true, nil
		}, unknown: true},
		{name: "a window whose lapse was put off", connect: writer, window: changed(func(r *natshold.WindowReading) { r.LapsesAt = r.LapsesAt.Add(signedrecord.SignedAtSkew + time.Minute) }), unknown: true},
		{name: "a read that fails", connect: writer, window: func() (natshold.WindowReading, bool, error) {
			return natshold.WindowReading{}, false, context.DeadlineExceeded
		}, unknown: true},

		{name: "the writer under prepare", connect: writer, phase: natsgrant.OperatorPhasePrepare, window: answered(open), unread: true},
		{name: "the writer under held", connect: writer, phase: natsgrant.OperatorPhaseHeld, window: answered(open), unread: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			phase := row.phase
			if phase == "" {
				phase = natsgrant.OperatorPhaseReleased
			}
			life := row.token
			if life == 0 {
				life = time.Hour
			}
			hold, window := &holdStub{}, &windowStub{}
			hold.set(rowOf(signer.reading(t, 3, phase, "hold-1")))
			window.set(row.window)
			clock := now.Add(row.clock)
			decision, err := Decide(t.Context(), Deps{
				ServiceToken: serviceTokens(map[string]platformToken{"operator-token": {account: operatorAccount, issued: now, expiry: now.Add(life)}}),
				Now:          func() time.Time { return clock },
				Hold:         NewHoldView(hold.read, signer.HoldKeys, nil, nil).WithWindow(window.read, nil),
			}, holdServices, func() Request {
				req := serviceRequest("operator-token")
				req.Name = row.connect
				return req
			}())
			require.NoError(t, err)

			want, expires := natsgrant.Operator(phase), clock.Add(operatorLife)
			if row.granted {
				want, expires = natsgrant.Operator(natsgrant.OperatorPhaseRetirement), row.expires
			}
			require.Equal(t, want, decision.Grant)
			require.Truef(t, decision.Expires.Equal(expires), "the user expires at %s, want %s", decision.Expires, expires)
			for _, entry := range decision.Grant.Publish {
				require.False(t, !row.granted && natsserver.SubjectsCollide(entry, "$KV.envoy_retirements.>"), "the grant writes %s", entry)
			}
			require.Equal(t, row.unread, window.reads.Load() == 0, "%d reads of the window", window.reads.Load())
			require.Equal(t, row.unknown, decision.HoldUnknown != nil, "HoldUnknown is %v", decision.HoldUnknown)
		})
	}
}

func TestAWindowNeverOpensOverAHoldRowThatIsUnknown(t *testing.T) {
	t.Parallel()
	now := time.Now()
	signer, stranger := newHoldSigner(t), newHoldSigner(t)
	hold, window := &holdStub{}, &windowStub{}
	hold.set(rowOf(stranger.reading(t, 3, natsgrant.OperatorPhaseReleased, "")))
	window.row(signer.window(t, 7, natshold.WindowOpen, now))
	req := serviceRequest("operator-token")
	req.Name = natscred.RetirementWriterName(7)
	decision, err := Decide(t.Context(), Deps{
		ServiceToken: serviceTokens(map[string]platformToken{"operator-token": {account: operatorAccount, issued: now, expiry: now.Add(time.Hour)}}),
		Hold:         NewHoldView(hold.read, signer.HoldKeys, nil, nil).WithWindow(window.read, nil),
	}, holdServices, req)
	require.NoError(t, err)
	require.Equal(t, natsgrant.Operator(natsgrant.OperatorPhaseReleased), decision.Grant)
	require.ErrorIs(t, decision.HoldUnknown, signedrecord.ErrBadSignature)
}

func TestTheWindowIsReadThroughItsOwnFloor(t *testing.T) {
	t.Parallel()
	now := time.Now()
	signer, floor := newHoldSigner(t), &signedrecord.Floor{}
	closed := signer.window(t, 8, natshold.WindowClosed, now)
	require.NoError(t, floor.Accept(8, closed.SignedAt, signedrecord.RetirementWindow(8, closed.State, closed.SignedAt)))
	hold, window := &holdStub{}, &windowStub{}
	hold.set(rowOf(signer.reading(t, 3, natsgrant.OperatorPhaseReleased, "")))
	window.row(signer.window(t, 7, natshold.WindowOpen, now))
	req := serviceRequest("operator-token")
	req.Name = natscred.RetirementWriterName(7)
	decision, err := Decide(t.Context(), Deps{
		ServiceToken: serviceTokens(map[string]platformToken{"operator-token": {account: operatorAccount, issued: now, expiry: now.Add(time.Hour)}}),
		Hold:         NewHoldView(hold.read, signer.HoldKeys, nil, nil).WithWindow(window.read, floor),
	}, holdServices, req)
	require.NoError(t, err)
	require.Equal(t, natsgrant.Operator(natsgrant.OperatorPhaseReleased), decision.Grant, "an open window put back after its close was granted")
	require.ErrorIs(t, decision.HoldUnknown, signedrecord.ErrReplay)
}

func TestTheWindowReadCannotOutliveTheDecisionBudget(t *testing.T) {
	t.Parallel()
	for _, slow := range []bool{false, true} {
		name := "the window answers within the budget"
		if slow {
			name = "the window uses the remaining budget"
		}
		t.Run(name, func(t *testing.T) {
			now := time.Now()
			fake := clocktest.New(now)
			signer, hold := newHoldSigner(t), &holdStub{}
			hold.set(rowOf(signer.reading(t, 1, natsgrant.OperatorPhaseReleased, "")))
			window := signer.window(t, 1, natshold.WindowOpen, now)
			entered := make(chan struct{})
			view := NewHoldView(hold.read, signer.HoldKeys, nil, nil).WithWindow(func(ctx context.Context) (natshold.WindowReading, bool, error) {
				if slow {
					close(entered)
					<-ctx.Done()
					return natshold.WindowReading{}, false, ctx.Err()
				}
				return window, true, nil
			}, nil)
			keys := testnats.NewCalloutKeys(t)
			url := testnats.StartWithCallout(t, keys)
			settings := serviceSettings(t, url, keys)
			settings.Services = holdServices
			registry := metrics.New()
			startServiceWith(t, settings, Deps{
				Clock: fake, ServiceToken: readUnsignedToken, Hold: view, Metrics: NewMetrics(registry),
			}, Decide)
			connect := func() error {
				nc, err := nats.Connect(url, nats.Name(natscred.RetirementWriterName(1)),
					nats.UserInfo(natscred.ServiceUser, unsignedServiceToken(operatorAccount, time.Hour)), nats.NoReconnect())
				if nc != nil {
					nc.Close()
				}
				return err
			}
			if !slow {
				require.NoError(t, connect())
				return
			}
			result := make(chan error, 1)
			go func() { result <- connect() }()
			testwait.Receive(t, "the window read to begin", entered)
			fake.Advance(decideBudget)
			require.ErrorIs(t, testwait.Receive(t, "the authorization refusal", result), nats.ErrAuthorization)
			testwait.Eventually(t, "the budget refusal to be counted", func() bool {
				return refusedFor(t, registry, labelBudget) == 1
			})
		})
	}
}

type kvAnswer struct {
	Seq   uint64 `json:"seq"`
	Error *struct {
		Description string `json:"description"`
	} `json:"error"`
}

func put(t *testing.T, nc *nats.Conn, subject, value string, header nats.Header) kvAnswer {
	t.Helper()
	msg, err := nc.RequestMsg(&nats.Msg{Subject: subject, Data: []byte(value), Header: header}, answerWait)
	require.NoError(t, err, "a publish on %s", subject)
	var answer kvAnswer
	require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s", msg.Data)
	return answer
}

func TestTheWindowsWriterWritesTheKeyOnceAndNothingAfterTheLapse(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	admin, err := testnats.ConnectSeed(t, url, adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	for _, store := range topology.Declared() {
		if store.Name() == "KV_"+topology.RetirementsBucket {
			config := store.Config()
			config.Replicas = 1
			testnats.CreateStreamOn(t, admin, config)
		}
	}
	stored := func() string {
		t.Helper()
		msg, err := admin.Request("$JS.API.DIRECT.GET.KV_envoy_retirements."+retirementKeySubject, nil, answerWait)
		require.NoError(t, err)
		if msg.Header.Get("Status") == "404" {
			return ""
		}
		return string(msg.Data)
	}

	signer, hold, window := newHoldSigner(t), &holdStub{}, &windowStub{}
	hold.set(rowOf(signer.reading(t, 1, natsgrant.OperatorPhaseReleased, "")))
	settings := serviceSettings(t, url, keys)
	settings.Services = holdServices
	startServiceWith(t, settings, Deps{ServiceToken: readUnsignedToken, Hold: NewHoldView(hold.read, signer.HoldKeys, nil, nil).WithWindow(window.read, nil)}, Decide)
	connect := func(name string) *operatorConn {
		t.Helper()
		option, _ := natscred.Service(hourLong(operatorAccount))
		return connectWith(t, url, func(o *nats.Options) error { o.Name = name; return option(o) }, natsgrant.OperatorInbox)
	}

	lapsing := signer.window(t, 1, natshold.WindowOpen, time.Now())
	lapsing.LapsesAt = time.Now().Add(3 * time.Second)
	window.set(func() (natshold.WindowReading, bool, error) {
		reading := lapsing
		reading.Now = time.Now()
		return reading, true, nil
	})
	late := connect(natscred.RetirementWriterName(1))
	late.refused(t, "$KV.envoy_retirements.another", nil)
	testwait.Receive(t, "the hub to end the writer's user at the window's lapse", late.disconnected)
	require.False(t, time.Now().After(lapsing.LapsesAt.Add(time.Second)), "the writer's user outlived the window by over a second")
	testwait.Receive(t, "the writer to connect again after the lapse", late.reconnected)
	late.refused(t, retirementKeySubject, nil)
	require.Empty(t, stored(), "the key was written after the lapse")

	window.row(signer.window(t, 3, natshold.WindowOpen, time.Now()))
	connect("envoy-infra hold").refused(t, retirementKeySubject, nil)
	connect(natscred.RetirementWriterName(1)).refused(t, retirementKeySubject, nil)
	writer := connect(natscred.RetirementWriterName(3))
	require.EqualValues(t, 1, put(t, writer.Conn, retirementKeySubject, "retired", nil).Seq)
	for name, header := range map[string]nats.Header{
		"a second write":  nil,
		"a delete marker": {"KV-Operation": {"DEL"}},
		"a purge marker":  {"KV-Operation": {"PURGE"}, "Nats-Rollup": {"sub"}},
	} {
		if answer := put(t, writer.Conn, retirementKeySubject, "again", header); answer.Error == nil {
			t.Errorf("the hub stored %s at sequence %d", name, answer.Seq)
		}
	}
	require.Equal(t, "retired", stored())

	t.Log("--- a reconnect after the close holds nothing")
	window.row(signer.window(t, 4, natshold.WindowDisconnected, time.Now()))
	writer.reconnect(t)
	writer.refused(t, retirementKeySubject, nil)
}
