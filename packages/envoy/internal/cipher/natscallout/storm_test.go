//go:build unix

package natscallout

import (
	"context"
	"crypto/ecdsa"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sessionOption is a session's credential as natscred.Session presents it, on a token source of
// the test's own: each CONNECT takes the token current answers once, signs the nonce the server
// sent that connection for it, and sends that same token. signed, when it is not nil, is told
// each nonce as it is signed (lastNonces).
func sessionOption(key *ecdsa.PrivateKey, current func() string, signed func(nonce string)) nats.Option {
	return sessionOptionAt(key, current, signed, time.Now)
}

// sessionOptionAt is sessionOption signing each proof at the moment at reads: the clock of an auth
// service whose Deps.Now is not the wall clock, which a proof's issue time is checked against.
func sessionOptionAt(key *ecdsa.PrivateKey, current func() string, signed func(nonce string), at func() time.Time) nats.Option {
	var mu sync.Mutex
	presented := ""
	sign := func(nonce []byte) ([]byte, error) {
		token := current()
		proof, err := cipherclient.ConnectionProofAt(key, token, string(nonce), at())
		mu.Lock()
		presented = token
		mu.Unlock()
		if signed != nil {
			signed(string(nonce))
		}
		return []byte(proof), err
	}
	return func(o *nats.Options) error {
		if err := nats.UserJWT(func() (string, error) { return "-", nil }, sign)(o); err != nil {
			return err
		}
		return nats.TokenHandler(func() string { mu.Lock(); defer mu.Unlock(); return presented })(o)
	}
}

// reconnectingSession connects to url as s, as a bus client does: it keeps reconnecting, and it
// never gives up over a refused credential. That second part is what the storm below is about.
// nats.go closes a connection for good when the same server refuses it twice in a row with the
// same authorization error (v1.55.0, nats.go:4217-4222: `if nc.current.lastErr == err &&
// !nc.Opts.IgnoreAuthErrorAbort { nc.ar = true }`), and a hub whose connections this service
// admits refuses every one of them while the service is away, which a restart of the hub itself
// causes. natscred sets the option on exactly the connections the auth service decides (Session,
// Service), as a session here is. It answers the connect's error rather than failing the test
// itself, so a caller may run it on a goroutine of its own. signed is sessionOption's. Its
// connect waits until the moment every wait of the test gives up (testwait.GiveUpAt), and with no
// end under -timeout 0, where the binary has no deadline; its reconnect wait and jitter are the
// bus client's own pace.
func reconnectingSession(t *testing.T, url string, s *session, signed func(nonce string), options ...nats.Option) (*nats.Conn, error) {
	t.Helper()
	connect := time.Duration(math.MaxInt64)
	if end, ok := testwait.GiveUpAt(t); ok {
		connect = time.Until(end)
	}
	settings := []nats.Option{
		sessionOption(s.key, func() string { return s.token }, signed),
		nats.Timeout(connect), nats.MaxReconnects(-1),
		nats.ReconnectWait(100 * time.Millisecond), nats.ReconnectJitter(200*time.Millisecond, 0),
		nats.IgnoreAuthErrorAbort(),
	}
	nc, err := nats.Connect(url, append(settings, options...)...)
	if err != nil {
		return nil, fmt.Errorf("session %s was not admitted: %w", s.id, err)
	}
	t.Cleanup(nc.Close)
	return nc, nil
}

// After the server restarts, every one of five hundred open session connections is admitted
// again, each presenting a proof over its new connection's nonce. Every decision is inside its
// budget, the service answers every request the server sends it, and each connection it admits
// is the one its client holds (decidedNonces.unheld, hubRecord).
//
// A hub restart drops the auth service as well as its clients. The hub refuses each client that
// returns before the service does, and two refusals in a row close a client for good unless it
// was configured to keep trying. A second new nonce proves the first reconnect attempt ended
// without admission; keep the service stopped until every client has signed two.
//
// Five hundred is the size the auth service verification's check c-callout-available names, and
// more than the service's decision slots, so the reconnects that reach it together queue for a
// slot. Under the race detector it is two hundred (raceEnabled): the clients run in the test's own
// process, and at five hundred under -race on a loaded machine the first connects failed before
// anything under test had started. natscallout_alone_test (BUILD.bazel) runs the five hundred, in
// the plain build. The first connects are made twenty at a time for the same reason: they set the
// storm up and are not the storm.
//
// The nonces are exact where the server's log is not: the server takes one answer per request, so
// an admission it does not take leaves no client connected on that nonce. And every client signs
// the nonce of each connection the server opens for it, so a nonce signed after the restarted
// service subscribed is a request the server sent that service: one it never decided is one it
// dropped without a word, which neither the server's log nor its decided nonces could show.
//
// Every admission no client holds fails the test, and the server's own record (hubRecord) names
// what became of each: a request the server gave up on although the service's answer reached it,
// an answer the server refused, a connection it admitted and then lost, or an admission the
// service decided whose answer never reached the server. A decision, or its wait for a slot,
// past the service's budget fails too (back's log and its slowest decision).
//
// The hub and returning service each run in a process of their own (StartCalloutHubProcess,
// startStormService), so the clients' Go scheduler cannot hold up the hub reading answers or the
// service deciding requests. The hub is a build with no race detector, as a deployed hub is
// (stormHub). back stays a build of this binary, so a race build checks the service. The clients
// and first service stay here: they set the storm up.
//
//nolint:paralleltest // the hub must receive an answer to every request back within its deployed authorization timeout (testnats.CalloutAuthTimeout).
func TestACalloutStormAfterAServerRestartAdmitsEveryConnection(t *testing.T) {
	connections := 500
	if raceEnabled {
		connections = 200
	}
	keys := testnats.NewCalloutKeys(t)
	recordUser, recordSeed := newHubRecordUser(t)
	server, url := testnats.StartCalloutHubProcess(t, cmdtest.BuildCommand(t, stormHub), keys, recordUser)
	sessions := make([]*session, connections)
	for index := range sessions {
		sessions[index] = newSession(t, fmt.Sprintf("ses_storm_%03d", index), 15*time.Minute)
	}
	var decided, slowest atomic.Int64
	introspect := introspector(sessions...)
	timed := timedDecide(func(_ Request, _ error, elapsed time.Duration) {
		// The swap compares with the one value this decision read, so a longer decision recorded
		// between that read and the swap fails it, and the loop reads again: two reads, one for the
		// comparison and one for the swap, would let this shorter one replace that longer one.
		took := int64(elapsed)
		for current := slowest.Load(); took > current && !slowest.CompareAndSwap(current, took); current = slowest.Load() {
		}
	})
	deps := Deps{Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		decided.Add(1)
		return introspect(ctx, token)
	}}
	service := startService(t, url, keys, deps, timed)

	var reconnected atomic.Int64
	clients := newLastNonces()
	conns := make([]*nats.Conn, connections)
	errs := make([]error, connections)
	connecting := make(chan struct{}, 20)
	for range cap(connecting) {
		connecting <- struct{}{}
	}
	var wait sync.WaitGroup
	for index, s := range sessions {
		testwait.Receive(t, "a slot for a first connection attempt", connecting)
		wait.Go(func() {
			defer func() { connecting <- struct{}{} }()
			conns[index], errs[index] = reconnectingSession(t, url, s, clients.signer(s.id),
				nats.ReconnectHandler(func(*nats.Conn) { reconnected.Add(1) }))
		})
	}
	testwait.Returns(t, "every first connection attempt to end", wait.Wait)
	require.NoError(t, errors.Join(errs...), "a first connection was not admitted")
	require.EqualValues(t, connections, decided.Load(), "every first connection was decided")

	// Keep the service off the bus until every client has signed two new nonces. The record
	// resubscribes before back starts, so it observes every request sent to back and the refusals
	// while the service was away. back keeps every successful nonce, every decision's duration,
	// and its reporter's log (startStormService).
	record := recordHub(t, url, recordSeed, keys)
	service.Close()
	clients.mark()
	server.Restart(t, testnats.CalloutConfig(keys, recordUser))
	record.awaitResubscribed(t)
	testwait.Until(t, "every client to sign two nonces after restart", func() (string, bool) {
		redialled := clients.signedAtLeast(2)
		return fmt.Sprintf("%d of %d clients signed twice", redialled, connections), redialled == connections
	})
	back := startStormService(t, url, keys, sessions)
	backUp := time.Now()
	testwait.Until(t, "every connection admitted again, or one closed for good", func() (string, bool) {
		connected, closed := countConnections(conns)
		if closed > 0 {
			return "a connection closed for good", true
		}
		return fmt.Sprintf("%d of %d connected", connected, connections), connected == connections
	})
	_, closed := countConnections(conns)
	require.Zero(t, closed, "%d connections closed for good while the service was away", closed)
	// Every client is connected, so every request the server sent back has been answered or given
	// up on. Stopping back writes its reporter's last line; read the record after that close.
	verdicts := record.read(t, server, func() { back.process.Stop(t) })
	backed := back.decisions(t)
	decisions := decided.Load() + backed.introspected
	slowestDecision := max(time.Duration(slowest.Load()), backed.slowest)
	unheld, held := backed.decided.unheld(clients)
	gaveUp, lost := verdicts.gaveUpOn(unheld)
	refusedWhileAway := len(verdicts.refused)
	t.Logf("reconnects=%d decided=%d slowest-decision=%s back-slowest-decision=%s back-log-lines=%d; clients refused while the service was away: %d; back's admissions no client holds: %d, of them the server gave up on and back's answer reached it, by its record: %d",
		reconnected.Load(), decisions, slowestDecision, backed.slowest, strings.Count(backed.log, "\n"), refusedWhileAway, len(unheld), len(gaveUp))
	require.GreaterOrEqual(t, decisions, int64(2*connections), "each reconnect was decided afresh")
	require.Less(t, slowestDecision, decideBudget,
		"the slowest of %d decisions took %s, at or past the %s budget", decisions, slowestDecision, decideBudget)
	require.Positive(t, refusedWhileAway, "the server refused no client while the service was away, which is what the storm is for")
	require.Empty(t, backed.log, "back dropped, refused or could not answer requests the server sent it")
	require.Equal(t, connections, held, "only %d of %d clients are connected on a request back decided: the nonces do not show the connections", held, connections)
	require.Empty(t, unheld, "back admitted %d requests that no client is connected on; the server gave up on %v although back's answer to each reached it, and of the others the record says %v", len(unheld), gaveUp, lost)
	undecided := backed.decided.undecidedSince(clients, backUp)
	require.Empty(t, undecided, "back did not decide %d requests the server sent it after it subscribed: it dropped them without answering, refusing or counting them", len(undecided))
}

// A connection already open stays open while the auth service is stopped, and receives on its
// own channel, until the user it was admitted as expires; the server then closes it. Once the
// service answers again it reconnects with the live token its client holds by then, and receives
// again.
//
// The server arms a user's expiry once, at admission, so a message on ses_a's connection, whose
// user expires with its two-second token, would have to reach it inside those two seconds. The
// row asks it for none before its expiry: the hub's own connect and disconnect events, which a
// user of its system account receives, show ses_a's connection admitted and then closed for its
// user's expiry, not before it; ses_b's connection, whose user lives ten minutes, receives while
// the service is stopped and stays open through ses_a's expiry. ses_a's token lives two seconds
// from its introspection, and the broker answers it live only until then, so no setup step spends
// that life and its reconnect is refused once it has expired.
func TestConnectionsSurviveTheAuthServiceStoppingUntilTheirUserExpires(t *testing.T) {
	t.Parallel()
	const name = "ses_a, its user expiring with its two-second token"
	keys := testnats.NewCalloutKeys(t)
	static, staticSeed := publisher(t)
	systemSeed, systemKey := testnats.User(t)
	url := startCalloutServerWithSystemUser(t, keys, systemKey, static)
	a := newSession(t, "ses_a", 15*time.Minute)
	renewed := *a
	renewed.token = "renewed-access-token-of-ses_a"
	b := newSession(t, "ses_b", 15*time.Minute)
	read := introspector(b, &renewed)
	var expiry atomic.Int64
	deps := Deps{Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		if token != a.token {
			return read(ctx, token)
		}
		expiry.CompareAndSwap(0, time.Now().Add(2*time.Second).Unix())
		answer := a.answer
		answer.ExpiresAt = expiry.Load()
		answer.Active = time.Now().Before(time.Unix(answer.ExpiresAt, 0))
		return answer, nil
	}}
	service := startService(t, url, keys, deps, Decide)
	pub, err := testnats.ConnectSeed(t, url, staticSeed)
	require.NoError(t, err)
	defer pub.Close()
	connects, disconnects := watchHubEvents(t, url, systemSeed)
	// receivesOn is a message to id's own channel, published by pub and received on conn's
	// subscription own.
	receivesOn := func(conn *nats.Conn, own *nats.Subscription, id string) func(payload string) {
		return func(payload string) {
			t.Helper()
			// A round trip on conn first: after a reconnect nats.go has written the subscription
			// again, but the server reads conn's socket and pub's on goroutines of their own, so
			// without it the publish can reach the server before the subscription does and go to
			// no one.
			require.NoError(t, conn.Flush())
			require.NoError(t, pub.Publish(bus.DeliverSubject(id), []byte(payload)))
			require.NoError(t, pub.Flush())
			msg, err := own.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err, "%s received nothing on its own channel", id)
			require.Equal(t, payload, string(msg.Data))
		}
	}

	var farDisconnected atomic.Int64
	far, err := nats.Connect(url, sessionOption(b.key, func() string { return b.token }, nil), nats.Timeout(10*time.Second), nats.NoReconnect(),
		nats.DisconnectErrHandler(func(*nats.Conn, error) { farDisconnected.Add(1) }))
	require.NoError(t, err)
	defer far.Close()
	farOwn, err := far.SubscribeSync(bus.DeliverSubject(b.id))
	require.NoError(t, err)
	require.NoError(t, far.Flush())
	receives := receivesOn(far, farOwn, b.id)

	var current atomic.Value
	current.Store(a.token)
	option := sessionOption(a.key, func() string { return current.Load().(string) }, nil)
	var disconnected, reconnected atomic.Int64
	nc, err := nats.Connect(url, option, nats.Name(name), nats.IgnoreAuthErrorAbort(), nats.Timeout(10*time.Second), nats.MaxReconnects(-1),
		nats.ReconnectWait(200*time.Millisecond),
		nats.DisconnectErrHandler(func(*nats.Conn, error) { disconnected.Add(1) }),
		nats.ReconnectHandler(func(*nats.Conn) { reconnected.Add(1) }))
	require.NoError(t, err)
	defer nc.Close()
	// No flush: its round trip would have to beat the user's expiry. nats.go writes the
	// subscription again at the reconnect, and the receive after it flushes first.
	own, err := nc.SubscribeSync(bus.DeliverSubject(a.id))
	require.NoError(t, err)
	admission := nextHubEvent(t, "the hub's connect event for ses_a's connection", connects, func(event hubEvent) bool {
		return event.Client.Name == name
	})

	service.Close()
	receives("while the service is stopped")
	require.True(t, far.IsConnected())
	require.Zero(t, farDisconnected.Load(), "the open connection was dropped when the service stopped")

	ended := nextHubEvent(t, "the hub closing ses_a's connection when its user expires", disconnects, func(event hubEvent) bool {
		return event.Client.ID == admission.Client.ID
	})
	require.Equal(t, hubExpiredReason, ended.Reason, "the hub closed ses_a's connection for a reason other than its user's expiry")
	require.False(t, ended.Time.Before(time.Unix(expiry.Load(), 0)), "the hub closed ses_a's connection at %s, before its user expired at %s",
		ended.Time, time.Unix(expiry.Load(), 0))
	testwait.Eventually(t, "the server closing the connection when its user expires", func() bool {
		return disconnected.Load() > 0
	})
	require.False(t, nc.IsConnected(), "the connection outlived its user")
	require.True(t, far.IsConnected(), "ses_b's connection, whose user lives ten minutes, closed while the service was stopped")
	require.Zero(t, farDisconnected.Load(), "ses_b's connection, whose user lives ten minutes, was dropped while the service was stopped")

	current.Store(renewed.token)
	startService(t, url, keys, deps, Decide)
	testwait.Eventually(t, "the reconnect once the service answers again", func() bool {
		return reconnected.Load() > 0 && nc.IsConnected()
	})
	receivesOn(nc, own, a.id)("after the service is back")
}

// A session's user expires ten minutes after its decision however long its token lives, and the
// server closes the connection then: the connection carries nothing past that expiry, since its
// reconnect is decided again and refused once the broker no longer holds the token live. The auth
// service's clock (Deps.Now) runs ten minutes less userLeft behind the wall clock while it decides
// ses_a's near connection, so those ten minutes end userLeft after that decision on the wall clock
// the server reads the user's expiry by; the client signs each proof on the service's clock, which
// the proof's issue time is checked against. The token lives an hour, so its own expiry decides
// nothing here. The broker stops holding it live as the service decides the near connection, so
// that connection's reconnect is refused however soon the server closes it.
//
// The server arms the user's expiry once, at admission, so a message on the near connection would
// have to reach it inside userLeft. The row sends that connection nothing it must receive, and
// reads what no expiry can overtake: the hub's own connect and disconnect events, which a user of
// its system account receives; the user the service admitted the near connection as, decoded from
// the answer the hub received (watchAnswers); and ses_a's far connection, decided on the wall clock
// so that its user expires ten real minutes out, which carries messages both ways once the token is
// not live, and receives the message to ses_a after the near connection closed, which the near one
// does not. Each wait ends at the test's give-up, since how long past the expiry the close comes is
// nats-server's timer on a loaded machine. Control: a user that expires with its token is decided
// an hour out, and the row fails at its decision.
func TestASessionsConnectionCarriesNothingPastTenMinutesFromItsDecision(t *testing.T) {
	t.Parallel()
	const userLeft = 5 * time.Second
	const nearName = "ses_a, its user expiring userLeft after its decision"
	keys := testnats.NewCalloutKeys(t)
	static, staticSeed := publisher(t)
	readerSeed, readerKey := testnats.User(t)
	reader := testnats.StaticUser{NKey: readerKey, Publish: []string{"_INBOX.>"}, Subscribe: []string{authSubject, "$SYS._INBOX.>"}}
	systemSeed, systemKey := testnats.User(t)
	url := startCalloutServerWithSystemUser(t, keys, systemKey, static, reader)
	a := newSession(t, "ses_a", time.Hour)
	var near atomic.Bool
	serviceNow := func() time.Time {
		if near.Load() {
			return time.Now().Add(userLeft - 10*time.Minute)
		}
		return time.Now()
	}
	var revoked atomic.Bool
	var askedAfterRevoke atomic.Int64
	live := introspector(a)
	decided := make(chan Decision, 1)
	startService(t, url, keys, Deps{Now: serviceNow, Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
		if revoked.Load() {
			askedAfterRevoke.Add(1)
			return oauthwire.Introspection{}, nil
		}
		return live(ctx, token)
	}}, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		decision, err := Decide(ctx, deps, services, req)
		if err == nil && near.Load() {
			revoked.Store(true)
			select {
			case decided <- decision:
			default:
			}
		}
		return decision, err
	})

	watcher, err := testnats.ConnectSeed(t, url, staticSeed)
	require.NoError(t, err)
	defer watcher.Close()
	heard := make(chan *nats.Msg, 8)
	_, err = watcher.ChanSubscribe(nats.InboxPrefix+">", heard)
	require.NoError(t, err)
	require.NoError(t, watcher.Flush())

	far, err := nats.Connect(url, sessionOptionAt(a.key, func() string { return a.token }, nil, serviceNow),
		nats.Name("ses_a, its user expiring ten minutes after its decision"), nats.Timeout(10*time.Second), nats.NoReconnect())
	require.NoError(t, err)
	defer far.Close()
	farDelivered := make(chan *nats.Msg, 8)
	_, err = far.ChanSubscribe(bus.DeliverSubject(a.id), farDelivered)
	require.NoError(t, err)
	require.NoError(t, far.Flush())

	connects, disconnects := watchHubEvents(t, url, systemSeed)
	admittedAs := watchAnswers(t, url, readerSeed, keys)

	near.Store(true)
	closed := make(chan time.Time, 1)
	var reconnected atomic.Int64
	toNearAfter := make(chan *nats.Msg, 8)
	dialed := time.Now()
	nc, err := nats.Connect(url, sessionOptionAt(a.key, func() string { return a.token }, nil, serviceNow), nats.Name(nearName),
		nats.IgnoreAuthErrorAbort(), nats.Timeout(10*time.Second), nats.MaxReconnects(-1),
		nats.ReconnectWait(100*time.Millisecond),
		nats.DisconnectErrHandler(func(*nats.Conn, error) {
			select {
			case closed <- time.Now():
			default:
			}
		}),
		nats.ReconnectHandler(func(*nats.Conn) { reconnected.Add(1) }))
	require.NoError(t, err)
	defer nc.Close()
	// No flush: its round trip would have to beat the user's expiry. The far connection's messages
	// reach this subscription too while it is open, so it keeps only the one sent after the expiry.
	_, err = nc.Subscribe(bus.DeliverSubject(a.id), func(msg *nats.Msg) {
		if string(msg.Data) == "to ses_a, after" {
			toNearAfter <- msg
		}
	})
	require.NoError(t, err)
	// The decision came between the dial and Connect's return, so its user's expiry, that moment's
	// ten minutes on the service's clock, is userLeft past it on the wall clock: no sooner than
	// dialed+userLeft and no later than expired. The answer writes it in whole seconds, so the
	// server's close comes no sooner than a second before dialed+userLeft.
	expired := time.Now().Add(userLeft)
	soonest := dialed.Add(userLeft - time.Second)
	admission := nextHubEvent(t, "the hub's connect event for ses_a's near connection", connects, func(event hubEvent) bool {
		return event.Client.Name == nearName
	})
	decision := testwait.Receive(t, "the decision that admitted ses_a's near connection", decided)
	require.False(t, decision.Expires.Before(dialed.Add(userLeft)) || decision.Expires.After(expired),
		"ses_a's user expires at %s, outside the ten minutes on the service's clock from its decision, %s to %s on the wall clock",
		decision.Expires, dialed.Add(userLeft), expired)
	admitted := admittedAs(nearName)
	require.Equal(t, decision.Expires.Unix(), admitted.Expires, "the user the service admitted ses_a's near connection as expires at %s, its decision at %s",
		time.Unix(admitted.Expires, 0), decision.Expires)
	inbox := nats.NewInbox()

	// The far connection still carries both ways, since the server asks nothing again before its
	// user expires.
	require.NoError(t, far.Publish(bus.SessionReplySubject(inbox, a.id), []byte("from ses_a, before")))
	require.NoError(t, far.Flush())
	require.Equal(t, "from ses_a, before", string(testwait.Receive(t, "ses_a's publish before its user expires", heard).Data))
	require.NoError(t, watcher.Publish(bus.DeliverSubject(a.id), []byte("to ses_a, before")))
	require.NoError(t, watcher.Flush())
	require.Equal(t, "to ses_a, before", string(testwait.Receive(t, "the message to ses_a before its user expires", farDelivered).Data))

	ended := nextHubEvent(t, "the hub's disconnect event for ses_a's near connection, at its user's expiry ten minutes from its decision", disconnects, func(event hubEvent) bool {
		return event.Client.ID == admission.Client.ID
	})
	require.Equal(t, hubExpiredReason, ended.Reason, "the hub closed ses_a's near connection for a reason other than its user's expiry")
	require.False(t, ended.Time.Before(soonest), "the server closed the connection at %s, before its user's ten minutes ended", ended.Time)
	at := testwait.Receive(t, "ses_a's near connection hearing the server close it", closed)
	require.False(t, at.Before(soonest), "ses_a's near connection heard the server close it at %s, before its user's ten minutes ended", at)
	testwait.Eventually(t, "ses_a's reconnect decided again", func() bool { return askedAfterRevoke.Load() > 0 })
	_ = nc.Publish(bus.SessionReplySubject(inbox, a.id), []byte("from ses_a, after"))
	require.NoError(t, watcher.Publish(bus.DeliverSubject(a.id), []byte("to ses_a, after")))
	require.NoError(t, watcher.Flush())
	require.Equal(t, "to ses_a, after", string(testwait.Receive(t, "the message to ses_a after its near connection's user expired, on its far connection", farDelivered).Data))
	const why = "a message to or from a session the hub no longer connects goes to nobody, and no state the test reads records a delivery that did not happen"
	testwait.Quiet(t, "the message to ses_a after its user expired, on its near connection", toNearAfter, time.Second, why)
	testwait.Quiet(t, "ses_a's publish after its user expired", heard, time.Second, why)
	require.Zero(t, reconnected.Load(), "the hub admitted ses_a's reconnect with a token the broker no longer holds live")
	require.False(t, nc.IsConnected(), "ses_a's connection is open past its user's expiry")
}

// startCalloutServerWithSystemUser is testnats.StartWithCallout with system, an nkey user of the
// hub's system account, the one account nats-server publishes its connect and disconnect events
// in. The callout's auth_users lists it, or the hub would send its connect to the auth service:
// a callout that names no allowed accounts covers every account (server/auth.go).
func startCalloutServerWithSystemUser(t *testing.T, keys testnats.CalloutKeys, system string, static ...testnats.StaticUser) string {
	t.Helper()
	const authUsers = "auth_users: [ "
	config := testnats.CalloutConfig(keys, static...)
	if count := strings.Count(config, authUsers); count != 1 {
		t.Fatalf("testnats.CalloutConfig holds %q %d times, want once:\n%s", authUsers, count, config)
	}
	config = strings.Replace(config, authUsers, fmt.Sprintf("%s%q, ", authUsers, system), 1)
	config += fmt.Sprintf("accounts {\n  SYS {\n    users = [ { nkey: %q } ]\n  }\n}\nsystem_account: SYS\n", system)
	_, url := testnats.StartConfig(t, config, []string{"-js"}, false, testnats.AwaitSeed(keys.ServiceSeed))
	return url
}

// hubEvent is what the tests here read of a connect or disconnect event the hub publishes in its
// system account (nats-server's ConnectEventMsg and DisconnectEventMsg, server/events.go).
type hubEvent struct {
	Time   time.Time `json:"timestamp"`
	Client struct {
		ID   uint64 `json:"id"`
		Name string `json:"name"`
	} `json:"client"`
	Reason string `json:"reason"`
}

// hubExpiredReason is the reason a hub's disconnect event gives for a connection it closed at its
// user's expiry (nats-server's AuthenticationExpired, server/monitor.go).
const hubExpiredReason = "Authentication Expired"

// watchHubEvents connects as the user of the hub's system account whose seed is systemSeed
// (startCalloutServerWithSystemUser) and answers every connect and every disconnect event the hub
// publishes for a client of the global account from then on.
func watchHubEvents(t *testing.T, url, systemSeed string) (connects, disconnects *testwait.Stream[*nats.Msg]) {
	t.Helper()
	system, err := testnats.ConnectSeed(t, url, systemSeed)
	require.NoError(t, err)
	t.Cleanup(system.Close)
	connects, disconnects = &testwait.Stream[*nats.Msg]{}, &testwait.Stream[*nats.Msg]{}
	_, err = system.Subscribe(fmt.Sprintf("$SYS.ACCOUNT.%s.CONNECT", config.GlobalNATSAccount), connects.Add)
	require.NoError(t, err)
	_, err = system.Subscribe(fmt.Sprintf("$SYS.ACCOUNT.%s.DISCONNECT", config.GlobalNATSAccount), disconnects.Add)
	require.NoError(t, err)
	require.NoError(t, system.Flush())
	return connects, disconnects
}

// nextHubEvent waits for the first unread event of events that matches.
func nextHubEvent(t *testing.T, what string, events *testwait.Stream[*nats.Msg], match func(hubEvent) bool) hubEvent {
	t.Helper()
	var event hubEvent
	testwait.Next(t, what, events, func(msg *nats.Msg) bool {
		event = hubEvent{}
		require.NoError(t, json.Unmarshal(msg.Data, &event), "the hub's event on %s: %s", msg.Subject, msg.Data)
		return match(event)
	})
	return event
}

// watchAnswers connects as the reader, a static user the hub lets subscribe to the authorization
// subject and its reply inboxes, before the client it is asked about connects. The function it
// answers reads the user the auth service admitted the client named name as, from what the hub
// sent the reader: the request whose client the hub names name, opened with the service's curve
// key, then the answer on that request's reply subject, which the service sealed with the same
// key to the server's, so the pair opens it. Both subscriptions fill one channel, in the order the
// hub sent them, so the answer never comes before its request.
func watchAnswers(t *testing.T, url, readerSeed string, keys testnats.CalloutKeys) func(name string) *jwt.UserClaims {
	t.Helper()
	xkey, err := nkeys.FromSeed([]byte(keys.XKeySeed))
	require.NoError(t, err)
	conn, err := testnats.ConnectSeed(t, url, readerSeed)
	require.NoError(t, err)
	t.Cleanup(conn.Close)
	sent := make(chan *nats.Msg, 64)
	for _, subject := range []string{authSubject, "$SYS._INBOX.>"} {
		_, err := conn.ChanSubscribe(subject, sent)
		require.NoError(t, err)
	}
	require.NoError(t, conn.Flush())
	return func(name string) *jwt.UserClaims {
		t.Helper()
		defer conn.Close()
		var reply, serverXKey string
		for {
			msg := testwait.Receive(t, "the auth service's answer to "+name, sent)
			switch {
			case reply == "" && msg.Subject == authSubject:
				request, key, err := openRequest(xkey, msg)
				require.NoError(t, err, "the hub's authorization request does not open with the service's curve key")
				if request.ClientInformation.Name == name {
					reply, serverXKey = msg.Reply, key
				}
			case reply != "" && msg.Subject == reply:
				opened, err := xkey.Open(msg.Data, serverXKey)
				require.NoError(t, err, "the service's answer to %s does not open with its curve key and the server's", name)
				response, err := jwt.DecodeAuthorizationResponseClaims(string(opened))
				require.NoError(t, err)
				require.Empty(t, response.Error, "the service refused %s", name)
				user, err := jwt.DecodeUserClaims(response.Jwt)
				require.NoError(t, err)
				return user
			}
		}
	}
}

// countConnections counts how many of conns are connected and how many are closed for good.
func countConnections(conns []*nats.Conn) (connected, closed int) {
	for _, nc := range conns {
		switch {
		case nc.IsClosed():
			closed++
		case nc.IsConnected():
			connected++
		}
	}
	return connected, closed
}

// lastNonces keeps the nonce each client signed last, when each nonce was signed, and how many
// new nonces each client signed after the mark. A client signs the nonce of every connection the
// hub opens for it (sessionOption), and one the hub refuses is followed by another, so once a
// client is connected its last nonce is the one its connection was admitted on.
type lastNonces struct {
	mu        sync.Mutex
	last      map[string]string
	signed    map[string]time.Time
	sinceMark map[string]int
}

func newLastNonces() *lastNonces {
	return &lastNonces{last: map[string]string{}, signed: map[string]time.Time{}}
}

// signer is what client id tells each nonce it signs.
func (l *lastNonces) signer(id string) func(nonce string) {
	return func(nonce string) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if l.sinceMark != nil && l.last[id] != nonce {
			l.sinceMark[id]++
		}
		l.last[id] = nonce
		l.signed[nonce] = time.Now()
	}
}

func (l *lastNonces) mark() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.sinceMark = make(map[string]int, len(l.last))
}

func (l *lastNonces) signedAtLeast(minimum int) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	clients := 0
	for _, count := range l.sinceMark {
		if count >= minimum {
			clients++
		}
	}
	return clients
}

// decidedNonces keeps the nonce of every request a service decided with no error.
type decidedNonces struct {
	mu     sync.Mutex
	nonces map[string]bool
}

func newDecidedNonces() *decidedNonces { return &decidedNonces{nonces: map[string]bool{}} }

// add keeps nonce as one a service decided with no error, as a service in a process of its own
// reports it (stormService.decisions).
func (d *decidedNonces) add(nonce string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.nonces[nonce] = true
}

// unheld is what became of the service's decisions, read once every one of clients is connected
// and the service has closed: held is how many clients are connected on a nonce the service
// decided, and unheld every nonce it decided that no client is connected on. The server takes one
// answer per request, so a decided nonce no connection holds is an answer the server did not take:
// it had given up on the request and refused that client itself, or the service refused the
// connection after deciding it, and either way the client tried again on a new nonce. A request
// the server sent while no service was subscribed is in neither, since no service decided it.
func (d *decidedNonces) unheld(clients *lastNonces) (unheld []string, held int) {
	clients.mu.Lock()
	defer clients.mu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	holding := make(map[string]bool, len(clients.last))
	for _, nonce := range clients.last {
		holding[nonce] = true
		if d.nonces[nonce] {
			held++
		}
	}
	for nonce := range d.nonces {
		if !holding[nonce] {
			unheld = append(unheld, nonce)
		}
	}
	return unheld, held
}

// undecidedSince is every nonce clients signed at or after since that the service did not decide,
// read once the service has closed. A client signs a nonce as the server opens a connection for
// it, before the server sends the request, so when since follows the service's subscribing, each
// such nonce is a request the server sent the service; one the service did not decide is one it
// dropped unanswered, or refused, or erred on.
func (d *decidedNonces) undecidedSince(clients *lastNonces, since time.Time) (undecided []string) {
	clients.mu.Lock()
	defer clients.mu.Unlock()
	d.mu.Lock()
	defer d.mu.Unlock()
	for nonce, at := range clients.signed {
		if !at.Before(since) && !d.nonces[nonce] {
			undecided = append(undecided, nonce)
		}
	}
	return undecided
}

// hubGaveUp is what nats-server logs, at debug level only, for an authorization request no service
// answered inside its authorization timeout (server/auth_callout.go:462-463). The server then
// refuses that client itself, and an answer arriving after it is read by no one.
const hubGaveUp = "not received in time"

// hubReadLine is how nats-server writes the refusal it read from the auth service, at every log
// level, with no client id (server/auth_callout.go, v2.15.1): the hub read the service's answer
// inside its authorization timeout, so its timer for that request ended.
const hubReadLine = "[WRN] Auth callout service returned an error: "

// hubReadRefusals is how many refusals whose reason begins with reason server's log says it read
// from the auth service. The line can reach the log after the client has heard its refusal, so a
// test waits for the count to rise (testwait.Until) rather than reading it once.
func hubReadRefusals(server *testnats.Server, reason string) int {
	return hubReadRefusalsIn(server.Log(), reason)
}

func hubReadRefusalsIn(log, reason string) int {
	return linesWithPrefix(log, hubReadLine+reason)
}

// hubGaveUps is how many requests server's log says it gave up on (hubGaveUp), which a debug hub
// alone writes.
func hubGaveUps(server *testnats.Server) int { return hubGaveUpsIn(server.Log()) }

func hubGaveUpsIn(log string) int {
	const prefix = "[DBG] Authorization callout response " + hubGaveUp + " on account "
	return linesWithPrefix(log, prefix)
}

func linesWithPrefix(log, prefix string) int {
	count := 0
	for line := range strings.Lines(log) {
		if strings.HasPrefix(line, prefix) {
			count++
		}
	}
	return count
}

// debugCalloutConfig is testnats.CalloutConfig with nats-server's debug log on, so that hubGaveUp
// reaches Server.Log: without it a test that reads the server's log for one reads nothing,
// whatever the service does.
func debugCalloutConfig(keys testnats.CalloutKeys) string {
	return withDebug(testnats.CalloutConfig(keys))
}

func withDebug(config string) string {
	return config + "\ndebug: true\n"
}

// startDebugCalloutServer is testnats.StartWithCalloutServer with the server's debug log on: the
// fixture names no debug, so the server is restarted with the same configuration and debug added.
func startDebugCalloutServer(t *testing.T, keys testnats.CalloutKeys) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.StartWithCalloutServer(t, keys)
	server.Restart(t, debugCalloutConfig(keys))
	return server, url
}

// startQuickCalloutServer is testnats.StartWithCalloutServer with the server's authorization
// timeout at controlHubTimeout: the fixture names the deployed hub's, so the server is restarted at
// once with quickCalloutConfig (restartQuickCalloutServer).
func startQuickCalloutServer(t *testing.T, keys testnats.CalloutKeys) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.StartWithCalloutServer(t, keys)
	restartQuickCalloutServer(t, server, keys)
	return server, url
}

// startQuickDebugCalloutServer also enables debug so the hub logs when it gives up on a request.
func startQuickDebugCalloutServer(t *testing.T, keys testnats.CalloutKeys) (*testnats.Server, string) {
	t.Helper()
	server, url := testnats.StartWithCalloutServer(t, keys)
	server.Restart(t, withDebug(quickCalloutConfig(t, keys)))
	requireQuickCalloutTimeout(t, server)
	return server, url
}

// restartQuickCalloutServer restarts server with quickCalloutConfig, and fails the test unless its
// /varz then reports controlHubTimeout as its authorization timeout (hubAuthTimeout).
func restartQuickCalloutServer(t *testing.T, server *testnats.Server, keys testnats.CalloutKeys) {
	t.Helper()
	server.Restart(t, quickCalloutConfig(t, keys))
	requireQuickCalloutTimeout(t, server)
}

func requireQuickCalloutTimeout(t *testing.T, server *testnats.Server) {
	t.Helper()
	require.Equal(t, controlHubTimeout.Seconds(), hubAuthTimeout(t, server), "the hub's /varz auth_timeout")
}

// controlHubTimeout is the authorization timeout of a test hub whose requests go unanswered by
// design (quickCalloutConfig), a quarter of the deployed hub's two seconds. These tests need the
// hub to refuse the client when the timeout passes, not to wait the deployed two seconds.
const controlHubTimeout = 500 * time.Millisecond

// quickCalloutConfig is testnats.CalloutConfig with the server's authorization timeout at
// controlHubTimeout, "timeout: 0.5" (calloutConfigWithTimeout).
func quickCalloutConfig(t *testing.T, keys testnats.CalloutKeys) string {
	t.Helper()
	return calloutConfigWithTimeout(t, keys, controlHubTimeout)
}

// calloutConfigWithTimeout is testnats.CalloutConfig with the server's authorization timeout at
// timeout: its one line "timeout: 2" (testnats.CalloutAuthTimeout) put as that many seconds. It
// fails the test if that line does not appear exactly once, since then the hub would not use
// timeout.
func calloutConfigWithTimeout(t *testing.T, keys testnats.CalloutKeys, timeout time.Duration) string {
	t.Helper()
	config := testnats.CalloutConfig(keys)
	line := fmt.Sprintf("\n  timeout: %d\n", testnats.CalloutAuthTimeout)
	if count := strings.Count(config, line); count != 1 {
		t.Fatalf("testnats.CalloutConfig holds the line %q %d times, want once:\n%s", strings.TrimSpace(line), count, config)
	}
	return strings.Replace(config, line, "\n  timeout: "+strconv.FormatFloat(timeout.Seconds(), 'f', -1, 64)+"\n", 1)
}

// hubVarz is what the tests here read of the hub's /varz: total_connections (hubConnects) and
// auth_timeout (hubAuthTimeout), each nil where /varz does not name it.
type hubVarz struct {
	TotalConnections *int64   `json:"total_connections"`
	AuthTimeout      *float64 `json:"auth_timeout"`
}

// readHubVarz reads server's /varz, which must answer 200 with a JSON body.
func readHubVarz(t *testing.T, server *testnats.Server) hubVarz {
	t.Helper()
	resp, err := http.Get(server.MonitorURL() + "/varz")
	require.NoError(t, err)
	defer resp.Body.Close()
	require.Equal(t, http.StatusOK, resp.StatusCode, "the hub's /varz")
	var varz hubVarz
	require.NoError(t, json.NewDecoder(resp.Body).Decode(&varz))
	return varz
}

// hubAuthTimeout is how long server waits for the auth service's answer before it refuses the
// client, as its /varz reports it: auth_timeout, a JSON number of seconds (2 at
// testnats.CalloutConfig, 0.5 at quickCalloutConfig).
func hubAuthTimeout(t *testing.T, server *testnats.Server) float64 {
	t.Helper()
	varz := readHubVarz(t, server)
	require.NotNil(t, varz.AuthTimeout, "the hub's /varz names no auth_timeout")
	return *varz.AuthTimeout
}

// refusalCost is what each refusal's work takes here (replicaRefusalWork): a stand-in, scaled up, for
// the work of answering one request, which for a refusal is about 0.3 ms of CPU to open, read, sign
// and seal it (3.6 ms under -race, measured with the service's own keys).
const refusalCost = 50 * time.Millisecond

// refusedFor is how many connections registry counts refused under label, of every kind.
func refusedFor(t *testing.T, registry *metrics.Registry, label string) int {
	t.Helper()
	return countedFor(t, registry, func(line string) bool {
		return strings.HasPrefix(line, "broker_nats_callout_decisions_total{") && strings.Contains(line, `outcome="refused",reason="`+label+`"}`)
	})
}

// droppedFor is how many requests registry counts dropped under the given drop reason.
func droppedFor(t *testing.T, registry *metrics.Registry, reason int) int {
	t.Helper()
	prefix := `broker_nats_callout_dropped_total{reason="` + dropLabels[reason] + `"} `
	return countedFor(t, registry, func(line string) bool {
		return strings.HasPrefix(line, prefix)
	})
}

// recordedFor is how many requests registry counts, answered or dropped, of every kind and reason.
func recordedFor(t *testing.T, registry *metrics.Registry) int {
	t.Helper()
	return countedFor(t, registry, func(line string) bool {
		return strings.HasPrefix(line, "broker_nats_callout_decisions_total{") || strings.HasPrefix(line, "broker_nats_callout_dropped_total{")
	})
}

// decisionCounts is every line of registry's decision and drop counters, joined on one line, for a
// failure that says why a client was refused. A client refused under load was refused because the
// decision or the hub ran out of a budget, and these counts say which: a hold read past the
// decision's budget is refused hold_unknown, a decision past its own budget is refused budget, a
// request the replica dropped unanswered, which the hub refuses at its own timeout, is counted
// dropped, and an answer the hub got past that timeout is counted admitted although its client
// was refused. The replica counts each request after it acts on it, so the counts are read at
// once and can miss the request the failure is about.
func decisionCounts(t *testing.T, registry *metrics.Registry) string {
	t.Helper()
	var lines []string
	for _, line := range strings.Split(scrape(t, registry), "\n") {
		if strings.HasPrefix(line, "broker_nats_callout_decisions_total{") || strings.HasPrefix(line, "broker_nats_callout_dropped_total{") {
			lines = append(lines, line)
		}
	}
	return strings.Join(lines, "; ")
}

// countedFor is the sum of registry's counter lines that counts says to count.
func countedFor(t *testing.T, registry *metrics.Registry, counts func(line string) bool) int {
	t.Helper()
	total := 0
	for _, line := range strings.Split(scrape(t, registry), "\n") {
		if !counts(line) {
			continue
		}
		n, err := strconv.Atoi(line[strings.LastIndex(line, " ")+1:])
		require.NoError(t, err, "a counter line: %s", line)
		total += n
	}
	return total
}

// stormRequests is how many connections each storm below sends one replica at once. The storms set
// the bounds to a handful, two slots and two waiting, or one slot and sixteen waiting for the flood
// of requests holding no credential, so almost every request goes past the waiting bound, which is
// the regime a storm of more than about 1,100 requests is for the deployed bounds (64 slots, 1,024
// waiting), and refusalCost puts what those refusals cost one after another past the hub's timeout.
// The count is kept that small because the clients and the hub run in the test's own process: at
// 400, under -race on a loaded machine, they fell behind themselves, and clients failed their
// connects with the service's fix in place.
const stormRequests = 120

// stormRead is what a storm's clients heard, the service's record of it and the hub's count of the
// requests of it the hub gave up on.
type stormRead struct {
	admitted, failed, pastBound, gaveUp int
	slowest                             time.Duration
	other                               error
}

// readStorm reads a storm once every one of its clients has returned, from errs and took. The hub
// writes each give-up (hubGaveUp) before it refuses that client, so once every client has returned
// the hub's log names every request it gave up on. The service counts each answer only after it
// has sent it, so the read waits until registry has counted one for each client that was admitted
// or refused.
func readStorm(t *testing.T, server *testnats.Server, registry *metrics.Registry, errs []error, took []time.Duration) stormRead {
	t.Helper()
	var storm stormRead
	for index, err := range errs {
		switch {
		case err == nil:
			storm.admitted++
		case !errors.Is(err, nats.ErrAuthorization):
			storm.failed++
			storm.other = err
		}
		storm.slowest = max(storm.slowest, took[index])
	}
	testwait.Until(t, "the service to count every request of the storm", func() (int, bool) {
		recorded := recordedFor(t, registry)
		return recorded, recorded >= len(errs)-storm.failed
	})
	storm.pastBound, storm.gaveUp = refusedFor(t, registry, labelWaitingBound), hubGaveUps(server)
	t.Logf("%d requests: %d admitted, %d past the waiting bound, %d failed otherwise (%v), the slowest client back after %s; the hub gave up on %d",
		len(errs), storm.admitted, storm.pastBound, storm.failed, storm.other, storm.slowest, storm.gaveUp)
	return storm
}

// requireEveryClientHeardInsideTheHubsTimeout fails unless the hub gave up on no request of a
// storm, every client was admitted (a nil error) or refused, and the storm reached what it is for:
// at least half its requests past the waiting bound, read from registry's refusals. It answers how
// many were admitted.
//
// Inside the hub's authorization timeout is the hub's own reading. Its timer runs from the moment
// it sends the request to the moment it reads the answer, and a request it did not give up on was
// answered inside it. A client's own time does not measure that. It adds the dial, the client's
// signature and the hub's work on the CONNECT before the timer starts, all in this one test
// process. Under the race detector on four loaded CPUs those took up to 0.8 s, and clients the hub
// had answered in time came back after more than two seconds.
func requireEveryClientHeardInsideTheHubsTimeout(t *testing.T, server *testnats.Server, registry *metrics.Registry, errs []error, took []time.Duration) int {
	t.Helper()
	storm := readStorm(t, server, registry, errs, took)
	require.Zero(t, storm.gaveUp, "the hub gave up on %d requests it sent the service", storm.gaveUp)
	require.Zero(t, storm.failed, "%d clients failed their connect neither admitted nor refused: %v", storm.failed, storm.other)
	require.GreaterOrEqual(t, storm.pastBound, len(errs)/2, "the storm did not go past the waiting bound, which is the regime it is for")
	return storm.admitted
}

// A storm past the replica's waiting bound must be answered within the deployed hub's timeout.
// The replica refuses excess requests off the goroutine nats.go delivers on; doing the refusal
// work there would hold later requests back until the hub had already refused their clients.
// Two decision slots and two waiting put this storm past the bound even at its smaller size.
// The verdict must show the waiting bound was crossed and the hub gave up on no request.
//
// With two decision slots and two waiting, an admitted request has at most one preceding
// 100 ms decision wave plus its own 100 ms wave (200 ms nominal after delivery); sixteen
// waiting would allow eight preceding waves plus its own (900 ms). This test holds no delivery:
// under an outside forcing that holds the first delivery 1450 ms, the nominal totals are 1.65 s
// and 2.35 s, before other costs, against the hub's 2 s timeout. Three runs under that forcing
// with two waiting had their slowest client return within 1.724 s, at least 276 ms below 2 s;
// client time includes setup, and the verdict is the hub's zero give-ups. Neither the
// arithmetic nor the measured margin guarantees scheduling under load.
//
//nolint:paralleltest // the hub must receive an answer to every request within its deployed authorization timeout (testnats.CalloutAuthTimeout).
func TestAStormPastTheWaitingBoundIsAnsweredInsideTheHubsTimeout(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	server, url := startDebugCalloutServer(t, keys)
	sessions := sessionsNamed(t, "ses_storm", stormRequests)
	deps := slowIntrospect(100*time.Millisecond, sessions...)
	registry := metrics.New()
	deps.Metrics = NewMetrics(registry)
	startTuned(t, url, keys, deps, Decide, replicaSlots(2), replicaWaitingBound(2), replicaRefusalWork(refusalCost))

	errs, took := connectAll(t, url, sessions)
	admitted := requireEveryClientHeardInsideTheHubsTimeout(t, server, registry, errs, took)
	require.Positive(t, admitted, "no connection of the storm was admitted")
}

// A client can connect without a credential, so the replica must refuse a flood of these
// connections before the hub gives up. Each decision needs no broker call, but the flood still
// outruns one slot and sixteen waiting. Refusals past the bound run off the delivery goroutine
// so they do not delay later requests.
//
//nolint:paralleltest // the hub must receive an answer to every request within its deployed authorization timeout (testnats.CalloutAuthTimeout).
func TestAFloodOfConnectionsHoldingNoCredentialIsAnsweredInsideTheHubsTimeout(t *testing.T) {
	keys := testnats.NewCalloutKeys(t)
	server, url := startDebugCalloutServer(t, keys)
	registry := metrics.New()
	startTuned(t, url, keys, Deps{Metrics: NewMetrics(registry)}, Decide, replicaSlots(1), replicaWaitingBound(16), replicaRefusalWork(refusalCost))

	errs := make([]error, stormRequests)
	took := make([]time.Duration, stormRequests)
	var wait sync.WaitGroup
	for index := range errs {
		wait.Add(1)
		go func() {
			defer wait.Done()
			began := time.Now()
			nc, err := nats.Connect(url, nats.NoReconnect(), nats.Timeout(10*time.Second))
			took[index], errs[index] = time.Since(began), err
			if err == nil {
				nc.Close()
			}
		}()
	}
	testwait.Returns(t, "every client without a credential to return", wait.Wait)
	admitted := requireEveryClientHeardInsideTheHubsTimeout(t, server, registry, errs, took)
	require.Zero(t, admitted, "a connection holding no credential was admitted")
}
