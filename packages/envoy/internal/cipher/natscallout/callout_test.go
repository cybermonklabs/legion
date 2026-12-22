//go:build unix

package natscallout

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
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
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/logtest"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnkeys"
)

// startService runs the auth service against the server at url with keys' seeds, deps and decide,
// stopped when the test ends, and returns once its subscription has reached the server.
func startService(t *testing.T, url string, keys testnats.CalloutKeys, deps Deps, decide DecideFunc) *Service {
	t.Helper()
	return startServiceWith(t, serviceSettings(t, url, keys), deps, decide)
}

// startServiceWith is startService with settings of the test's own.
func startServiceWith(t *testing.T, settings Settings, deps Deps, decide DecideFunc) *Service {
	t.Helper()
	service, err := start(t.Context(), settings, deps, decide)
	require.NoError(t, err)
	t.Cleanup(service.Close)
	require.NoError(t, service.Ready(testwait.Context(t)), "the auth service's subscription never reached the server")
	return service
}

// replicaOption sets one of a test replica's own settings (replicaSettings). Each replica reads
// only its own, so the tests that tune one run beside each other.
type replicaOption func(*replicaSettings)

func (s Settings) withReplica(options ...replicaOption) Settings {
	rs := deployed()
	for _, option := range options {
		option(&rs)
	}
	s.replica = &rs
	return s
}

func startTuned(t *testing.T, url string, keys testnats.CalloutKeys, deps Deps, decide DecideFunc, options ...replicaOption) *Service {
	t.Helper()
	return startServiceWith(t, serviceSettings(t, url, keys).withReplica(options...), deps, decide)
}

func replicaSlots(n int) replicaOption {
	return func(rs *replicaSettings) { rs.slots = n }
}

func replicaWaitingBound(n int) replicaOption {
	return func(rs *replicaSettings) { rs.maxWaiting = n }
}

func replicaRefusingBound(n int) replicaOption {
	return func(rs *replicaSettings) { rs.maxRefusing = n }
}

func replicaLiveness(tick, bound time.Duration) replicaOption {
	return func(rs *replicaSettings) { rs.tick, rs.bound = tick, bound }
}

func replicaBudget(d time.Duration) replicaOption {
	return func(rs *replicaSettings) { rs.budget = d }
}

// replicaRefusalWork uses a sleep to stand in for the CPU each refusal costs, so a storm's worth
// of refusals would take much longer if they ran one at a time on the delivery goroutine.
func replicaRefusalWork(cost time.Duration) replicaOption {
	return func(rs *replicaSettings) { rs.refusalWork = func() { time.Sleep(cost) } }
}

func replicaRedialWait(take func(pass int, wait time.Duration) time.Duration) replicaOption {
	return func(rs *replicaSettings) { rs.redialWait = take }
}

func replicaHoldDelivery(h *deliveryHold) replicaOption {
	return func(rs *replicaSettings) { rs.holdDelivery = h.hold }
}

// serviceSettings are the settings of an auth service that connects to the server at url with
// keys' seeds, each written to a file of the test's own, and admits exampleServices.
func serviceSettings(t *testing.T, url string, keys testnats.CalloutKeys) Settings {
	t.Helper()
	dir := t.TempDir()
	write := func(name, seed string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(seed+"\n"), 0o600))
		return path
	}
	return Settings{
		URLs:           []string{url},
		SeedFile:       write("service.seed", keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", keys.IssuerSeed),
		XKeySeedFile:   write("xkey.seed", keys.XKeySeed),
		Services:       exampleServices,
	}
}

// connectSession connects to url as s, presenting its token and its proof over the nonce the
// server sends this connection, and hands every asynchronous error the server sends it to errs.
func connectSession(t *testing.T, url string, s *session, errs chan<- error) (*nats.Conn, error) {
	t.Helper()
	return connectSessionWithin(t, url, s, errs, 10*time.Second)
}

// connectSessionWithin is connectSession with the client's connect deadline at timeout: nats.go sets
// that one deadline over the whole handshake, the callout's answer included.
func connectSessionWithin(t *testing.T, url string, s *session, errs chan<- error, timeout time.Duration) (*nats.Conn, error) {
	t.Helper()
	sign := func(nonce []byte) ([]byte, error) {
		proof, err := cipherclient.ConnectionProof(s.key, s.token, string(nonce))
		return []byte(proof), err
	}
	options := []nats.Option{
		nats.UserJWT(func() (string, error) { return "-", nil }, sign),
		nats.Token(s.token),
		nats.Timeout(timeout),
		nats.NoReconnect(),
	}
	if errs != nil {
		options = append(options, nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			select {
			case errs <- err:
			default:
			}
		}))
	}
	nc, err := nats.Connect(url, options...)
	if err == nil {
		t.Cleanup(nc.Close)
	}
	return nc, err
}

// publisher is a static user that may publish every notification topic, as a listener does.
func publisher(t *testing.T) (testnats.StaticUser, string) {
	t.Helper()
	seed, key := testnkeys.User(t)
	return testnats.StaticUser{NKey: key, Publish: []string{"notifications.>"}, Subscribe: []string{"_INBOX.>"}}, seed
}

// awaitViolation waits for the server's permissions violation naming subject among errs, failing
// the test when it does not come.
func awaitViolation(t *testing.T, errs <-chan error, subject string) {
	t.Helper()
	want := `Permissions Violation for Subscription to "` + subject + `"`
	deadline := time.After(10 * time.Second)
	for {
		select {
		case err := <-errs:
			if strings.Contains(err.Error(), want) {
				return
			}
		case <-deadline:
			t.Fatalf("no %s: the server served the subscription to %s", want, subject)
		}
	}
}

// authReplies is every reply subject a hub names on the authorization requests it sends
// (nats-server server/events.go, newRespInbox): the service publishes each answer there.
const authReplies = "$SYS._INBOX.>"

// observerPublish is the one subject an authWire's user may publish, which it never does. A grant
// names at least one subject in each direction, since an empty allow list allows every subject.
const observerPublish = "authwire.publishes.nothing"

// authWire is a test's own observer of a callout hub's authorization exchange, and no party to
// it. Its user is a static user of the hub's configuration (static), which subscribes authSubject
// outside the service's queue group and every reply subject (authReplies). So the hub delivers it
// a copy of each request it sends and of each answer the service publishes, and the service and
// the hub's own reply subscription still receive theirs. It publishes nothing and changes no
// grant, answer or expiry. It holds the fixture's keys, which open both directions: the hub seals
// a request to the service's curve key, and the service seals its answer with that key to the
// hub's.
type authWire struct {
	static testnats.StaticUser
	seed   string
	issuer string
	xkey   nkeys.KeyPair

	// mu guards what the observer heard, which its subscriptions' goroutines write while a test
	// reads it: each request in the order heard, and each answer by the reply subject it came on.
	mu       sync.Mutex
	requests []wireRequest
	answers  map[string][]byte
}

// wireRequest is one authorization request the observer heard: the reply subject its answer goes
// to, the hub's curve key that its header names, and its body as the hub sent it.
type wireRequest struct {
	reply, serverXKey string
	data              []byte
}

// newAuthWire is an observer of the exchange of a hub that keys configure. Its static user goes in
// that hub's configuration, and listen subscribes it once the hub runs.
func newAuthWire(t *testing.T, keys testnats.CalloutKeys) *authWire {
	t.Helper()
	seed, key := testnkeys.User(t)
	xkey, err := nkeys.FromSeed([]byte(keys.XKeySeed))
	require.NoError(t, err)
	return &authWire{
		static:  testnats.StaticUser{NKey: key, Publish: []string{observerPublish}, Subscribe: []string{authSubject, authReplies}},
		seed:    seed,
		issuer:  keys.IssuerPublic,
		xkey:    xkey,
		answers: map[string][]byte{},
	}
}

// listen connects the observer to the hub at url and subscribes it. It returns once the hub holds
// both subscriptions, so the observer hears the exchange of each client that connects after it.
func (w *authWire) listen(t *testing.T, url string) {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, url, w.seed)
	require.NoError(t, err, "the hub did not admit the observer's static user")
	t.Cleanup(conn.Close)
	_, err = conn.Subscribe(authSubject, func(msg *nats.Msg) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.requests = append(w.requests, wireRequest{reply: msg.Reply, serverXKey: msg.Header.Get(serverXKeyHeader), data: msg.Data})
	})
	require.NoError(t, err)
	_, err = conn.Subscribe(authReplies, func(msg *nats.Msg) {
		w.mu.Lock()
		defer w.mu.Unlock()
		w.answers[msg.Subject] = msg.Data
	})
	require.NoError(t, err)
	require.NoError(t, conn.Flush())
}

// admitted is the user the hub admitted nc with, as the service signed it on the wire. The
// request is the one the hub sent for nc's own connection: it names the hub's server ID and the
// client ID the hub gave the connection, as nc's INFO does. The answer is the one on that
// request's reply subject. It opens with the fixture's curve key, admits the connection, and is
// signed by the callout's issuer for the user key the hub made for that connection. The wait for
// it ends at the test's deadline (testwait.Until), and no failure here names a token or a key.
func (w *authWire) admitted(t *testing.T, nc *nats.Conn) *jwt.UserClaims {
	t.Helper()
	serverID := nc.ConnectedServerId()
	require.NotEmpty(t, serverID, "the connection names no server, so it is not connected")
	clientID, err := nc.GetClientID()
	require.NoError(t, err, "the hub gave the connection no client ID")
	var request *jwt.AuthorizationRequestClaims
	var serverXKey string
	var answer []byte
	testwait.Until(t, fmt.Sprintf("the observer to hear the answer to client %d of server %s", clientID, serverID), func() (string, bool) {
		var heard string
		request, serverXKey, answer, heard = w.exchange(serverID, clientID)
		return heard, answer != nil
	})
	data := answer
	if serverXKey != "" {
		data, err = w.xkey.Open(answer, serverXKey)
		require.NoError(t, err, "the answer to client %d did not open with the fixture's curve key", clientID)
	}
	response, err := jwt.DecodeAuthorizationResponseClaims(string(data))
	require.NoError(t, err, "the answer to client %d is no signed authorization response", clientID)
	require.Empty(t, response.Error, "the service refused client %d, which the hub admitted", clientID)
	require.True(t, response.Issuer == w.issuer, "the answer to client %d is not signed by the callout's issuer", clientID)
	require.True(t, response.Subject == request.UserNkey && response.Audience == serverID,
		"the answer to client %d names another user key or another server than its request", clientID)
	user, err := jwt.DecodeUserClaims(response.Jwt)
	require.NoError(t, err, "the answer to client %d holds no signed user", clientID)
	require.True(t, user.Issuer == w.issuer && user.Subject == request.UserNkey,
		"the user admitted for client %d is not the issuer's user for the key the hub made", clientID)
	return user
}

// exchange is what the observer heard for client clientID of server serverID: the one request the
// hub sent for it, the hub's curve key that the request's header names, and the answer heard on
// its reply subject, nil until then. heard says how much it heard, and names no token or key.
func (w *authWire) exchange(serverID string, clientID uint64) (request *jwt.AuthorizationRequestClaims, serverXKey string, answer []byte, heard string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	var reply string
	matched, unread := 0, 0
	for _, msg := range w.requests {
		data := msg.data
		if msg.serverXKey != "" {
			opened, err := w.xkey.Open(data, msg.serverXKey)
			if err != nil {
				unread++
				continue
			}
			data = opened
		}
		claims, err := jwt.DecodeAuthorizationRequestClaims(string(data))
		if err != nil {
			unread++
			continue
		}
		if claims.Server.ID == serverID && claims.ClientInformation.ID == clientID {
			matched++
			request, reply, serverXKey = claims, msg.reply, msg.serverXKey
		}
	}
	heard = fmt.Sprintf("%d requests (%d unreadable), %d of them for this client, and %d answers", len(w.requests), unread, matched, len(w.answers))
	if matched != 1 {
		return nil, "", nil, heard
	}
	return request, serverXKey, w.answers[reply], heard
}

// Through the service, a session's connection receives on its own delivery channel, and its
// subscribe to another session's is refused by the server, by name.
func TestTheHubAdmitsASessionThroughTheService(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	static, staticSeed := publisher(t)
	url := testnats.StartWithCallout(t, keys, static)
	a, b := newSession(t, "ses_a", 15*time.Minute), newSession(t, "ses_b", 15*time.Minute)
	startService(t, url, keys, Deps{Introspect: introspector(a, b)}, Decide)

	errs := make(chan error, 16)
	nc, err := connectSession(t, url, a, errs)
	require.NoError(t, err, "session ses_a was not admitted")
	own, err := nc.SubscribeSync(bus.DeliverSubject(a.id))
	require.NoError(t, err)
	other, err := nc.SubscribeSync(bus.DeliverSubject(b.id))
	require.NoError(t, err)
	require.NoError(t, nc.Flush())

	pub, err := testnats.ConnectSeed(t, url, staticSeed)
	require.NoError(t, err)
	defer pub.Close()
	require.NoError(t, pub.Publish(bus.DeliverSubject(a.id), []byte("for ses_a")))
	require.NoError(t, pub.Publish(bus.DeliverSubject(b.id), []byte("for ses_b")))
	require.NoError(t, pub.Flush())

	msg, err := own.NextMsg(5 * time.Second)
	require.NoError(t, err, "ses_a received nothing on its own channel")
	require.Equal(t, "for ses_a", string(msg.Data))
	awaitViolation(t, errs, bus.DeliverSubject(b.id))
	if served, err := other.NextMsg(500 * time.Millisecond); err == nil {
		t.Fatalf("ses_a received %q on session ses_b's channel", served.Data)
	}
}

// Through the service, the hub refuses the connection of a session whose person Dispatch holds,
// whose token the broker's introspection answers live and held, and admits a session whose person
// it does not hold, on the same hub at the same time: a held person's broker token opens no NATS
// connection, as it opens no broker route.
func TestTheHubRefusesASessionWhosePersonDispatchHolds(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	served, held := newSession(t, "ses_served", 15*time.Minute), newSession(t, "ses_held", 15*time.Minute)
	held.answer.Held = true
	startService(t, url, keys, Deps{Introspect: introspector(served, held)}, Decide)

	_, err := connectSession(t, url, held, nil)
	require.ErrorIs(t, err, nats.ErrAuthorization, "the hub admitted a session whose person Dispatch holds")
	_, err = connectSession(t, url, served, nil)
	require.NoError(t, err, "the hub refused a session whose person Dispatch does not hold")
}

// Through the service, a session answers a request asked on a reply subject naming it
// (bus.SessionReplySubject), as every relay frame, connection probe and agent stream replay asks,
// and the server refuses the same answer on another session's reply
// subject and on a requester's own plain inbox, by name. The watcher, a static user subscribed to
// every reply inbox, hears the one admitted answer and none of the refused ones.
func TestASessionThroughTheServiceAnswersOnlyUnderItsOwnReplyPrefix(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	static, staticSeed := publisher(t)
	url := testnats.StartWithCallout(t, keys, static)
	a, b := newSession(t, "ses_a", 15*time.Minute), newSession(t, "ses_b", 15*time.Minute)
	startService(t, url, keys, Deps{Introspect: introspector(a, b)}, Decide)

	watcher, err := testnats.ConnectSeed(t, url, staticSeed)
	require.NoError(t, err)
	defer watcher.Close()
	heard, err := watcher.SubscribeSync(nats.InboxPrefix + ">")
	require.NoError(t, err)
	require.NoError(t, watcher.Flush())

	errs := make(chan error, 16)
	nc, err := connectSession(t, url, a, errs)
	require.NoError(t, err, "session ses_a was not admitted")
	inbox := nats.NewInbox()
	own := bus.SessionReplySubject(inbox, a.id)
	refused := []string{bus.SessionReplySubject(inbox, b.id), inbox, inbox + ".1"}
	for _, subject := range append([]string{own}, refused...) {
		require.NoError(t, nc.Publish(subject, []byte("done")))
	}
	require.NoError(t, nc.Flush())

	msg, err := heard.NextMsg(5 * time.Second)
	require.NoError(t, err, "the watcher heard nothing of ses_a's answer on its own reply subject %s", own)
	require.Equal(t, own, msg.Subject)
	for _, subject := range refused {
		want := `Permissions Violation for Publish to "` + subject + `"`
		deadline := time.After(10 * time.Second)
	wait:
		for {
			select {
			case err := <-errs:
				if strings.Contains(err.Error(), want) {
					break wait
				}
			case <-deadline:
				t.Fatalf("no %s: the server served ses_a's answer on %s", want, subject)
			}
		}
	}
	if extra, err := heard.NextMsg(500 * time.Millisecond); err == nil {
		t.Fatalf("the watcher heard ses_a's answer on %s, which its grant should refuse", extra.Subject)
	}
}

// Each authorization request the hub sends is sealed to the service's curve key: a second client
// holding the service's NATS user, but not that key, reads bytes that are no JWT. The control is a
// hub configured with no curve key, whose requests that client reads in the clear, and which the
// service refuses under its own label: a request in the clear means every token and proof crossed
// the wire unsealed.
func TestRequestsAreEncryptedToTheServiceKey(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		sealed bool
	}{{"sealed to the service's key", true}, {"control: a hub with no curve key", false}} {
		t.Run(row.name, func(t *testing.T) {
			keys := testnats.NewCalloutKeys(t)
			config := keys
			if !row.sealed {
				config.XKeyPublic = ""
			}
			url := testnats.StartWithCallout(t, config)
			a := newSession(t, "ses_a", 15*time.Minute)
			log := &logtest.Buffer{}
			service := startService(t, url, keys, Deps{Introspect: introspector(a), Log: slog.New(slog.NewTextHandler(log, nil))}, Decide)

			eavesdropper, err := testnats.ConnectSeed(t, url, keys.ServiceSeed)
			require.NoError(t, err)
			defer eavesdropper.Close()
			seen, err := eavesdropper.SubscribeSync(authSubject)
			require.NoError(t, err)
			require.NoError(t, eavesdropper.Flush())

			_, err = connectSession(t, url, a, nil)
			if row.sealed {
				require.NoError(t, err, "the service did not admit the session")
			} else {
				require.ErrorIs(t, err, nats.ErrAuthorization, "the service admitted a session whose request reached it in the clear")
				// Close waits for the requests in flight, which count their refusals, and then for
				// the reporter's last report, which writes whatever is counted (close, in
				// callout.go; reportWhileRunning, in report.go). So the refusal's line, at error,
				// is in the log once Close returns, with no wait for the reporter's 1 s tick, and
				// one read finds it.
				service.Close()
				logged := log.String()
				lines := log.Lines(labelUnsealed + "=1")
				require.Contains(t, lines, "level=ERROR", "the refusal is not in the broker's log, at error, once the service has closed:\n%s", logged)
			}
			request, err := seen.NextMsgWithContext(testwait.Context(t))
			require.NoError(t, err)
			clear := strings.HasPrefix(string(request.Data), "eyJ")
			if row.sealed {
				require.False(t, clear, "the request reached a holder of the service's user in the clear: %.20q", request.Data)
				require.NotEmpty(t, request.Header.Get(serverXKeyHeader))
			} else {
				require.True(t, clear, "the control's request is not in the clear: %.20q", request.Data)
			}
		})
	}
}

// A request in the clear is refused and logged at error even when the hub has given up on it.
// A drop would hide from the operator that the hub lost its curve key. Wait for the reporter's
// first ERROR line so the two refusals cannot be counted on the same line. Only seven seconds
// pass on the replica's clock, so the reporter leaves the second ERROR line for Close to write.
func TestAnUnsealedRequestIsRefusedEvenWhenTheHubHasGivenUpOnIt(t *testing.T) {
	t.Parallel()
	start := time.Now()
	fake := clocktest.New(start)
	hold := newDeliveryHold()
	keys := testnats.NewCalloutKeys(t)
	config := keys
	config.XKeyPublic = ""
	url := testnats.StartWithCallout(t, config)
	first, late := newSession(t, "ses_first", 15*time.Minute), newSession(t, "ses_late", 15*time.Minute)
	log := &logtest.Buffer{}
	registry := metrics.New()
	deps := Deps{Introspect: introspector(first, late), Log: slog.New(slog.NewTextHandler(log, nil)), Metrics: NewMetrics(registry), Clock: fake}
	service := startTuned(t, url, keys, deps, Decide, replicaHoldDelivery(hold), replicaLiveness(20*time.Millisecond, 10*time.Second))
	t.Cleanup(hold.release)

	_, err := connectSession(t, url, first, nil)
	require.ErrorIs(t, err, nats.ErrAuthorization)
	testwait.Next(t, "the first unsealed refusal reported at error", log.Stream(), func(line string) bool {
		return strings.Contains(line, "unsealed=1") && strings.Contains(line, "level=ERROR")
	})
	hold.arm()
	refused := connectSessionInBackground(t, url, late)
	testwait.Receive(t, "the late request to reach the delivery hold", hold.entered)
	fake.Advance(7 * time.Second)
	hold.release()
	require.ErrorIs(t, testwait.Receive(t, "the late client's refusal", refused), nats.ErrAuthorization)
	testwait.Until(t, "both requests counted as unsealed refusals", func() (string, bool) {
		measured := scrape(t, registry)
		require.NotContains(t, measured, `reason="hub_gave_up"`, "the request in the clear was dropped")
		return measured, strings.Contains(measured, `outcome="refused",reason="unsealed"} 2`)
	})
	service.Close()
	lines := log.Lines("arrived in the clear")
	require.Equal(t, 2, strings.Count(lines, "level=ERROR"), "each request in the clear was not logged at error:\n%s", lines)
	require.Equal(t, 2, strings.Count(lines, "unsealed=1"), "the late request in the clear was not in the closing line:\n%s", lines)
}

// A session's own grant refuses it the authorization subject, and so does the server: from
// nats-server 2.15.3 it denies every client the callout admits into the callout account both the
// publish and the subscribe of $SYS.REQ.USER.AUTH and $SYS._INBOX.> (denyAuthCalloutSubjects,
// v2.15.4 server/auth_callout.go:630-638; 2.15.1 denied only the publish), so a stand-in that
// answers with a grant naming $SYS.>, past the service's guard, is refused the same subscribe. The
// guard still matters for every other system subject, which the server takes from no grant: the
// control is that stand-in's grant serving a subscribe to such a subject, and the guard's own
// refusal is TestAGrantNamingASystemSubjectIsRefused (decide_test.go).
func TestASessionCannotSubscribeTheAuthSubject(t *testing.T) {
	t.Parallel()
	const otherSystemSubject = "$SYS.ENVOY.PROBE"
	for _, row := range []struct {
		name    string
		standIn bool
		subject string
		served  bool
	}{
		{"the service's decision", false, authSubject, false},
		{"the server's own deny, past the guard: a stand-in granting $SYS.>", true, authSubject, false},
		{"control: a stand-in granting $SYS.>, on a system subject the server does not deny", true, otherSystemSubject, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			keys := testnats.NewCalloutKeys(t)
			url := testnats.StartWithCallout(t, keys)
			a, b := newSession(t, "ses_a", 15*time.Minute), newSession(t, "ses_b", 15*time.Minute)
			if row.standIn {
				standIn := standInGranting(t, url, keys, []string{"_INBOX.>", otherSystemSubject}, []string{bus.DeliverSubject(a.id), "$SYS.>"})
				defer standIn.Close()
			} else {
				startService(t, url, keys, Deps{Introspect: introspector(a, b)}, Decide)
			}

			errs := make(chan error, 16)
			nc, err := connectSession(t, url, a, errs)
			require.NoError(t, err)
			received, err := nc.SubscribeSync(row.subject)
			require.NoError(t, err)
			require.NoError(t, nc.Flush())
			if !row.served {
				awaitViolation(t, errs, row.subject)
				return
			}
			require.NoError(t, nc.Publish(row.subject, []byte("a probe")))
			msg, err := received.NextMsg(5 * time.Second)
			require.NoError(t, err, "the control's grant did not serve the subscribe to %s", row.subject)
			require.Equal(t, "a probe", string(msg.Data))
		})
	}
}

// Two replicas answer in one queue group, so the server sends each request to one of them: with
// both up, every connection is decided once. After one closes, every client is still admitted:
// the closed replica left the group, so the server sends it nothing. The control's subscriber
// never answers; its callback distinguishes a missing answer from a request never routed to it.
func TestOneStoppedReplicaDelaysNoConnection(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	sessions := make([]*session, 50)
	for index := range sessions {
		sessions[index] = newSession(t, "ses_"+strings.Repeat("a", index+1), 15*time.Minute)
	}
	var stoppedDecided, healthyDecided atomic.Int64
	introspect := introspector(sessions...)
	deps := func(decided *atomic.Int64) Deps {
		return Deps{Introspect: func(ctx context.Context, token string) (oauthwire.Introspection, error) {
			decided.Add(1)
			return introspect(ctx, token)
		}}
	}
	stopped := startService(t, url, keys, deps(&stoppedDecided), Decide)
	startService(t, url, keys, deps(&healthyDecided), Decide)

	for _, s := range sessions[:10] {
		nc, err := connectSession(t, url, s, nil)
		require.NoError(t, err, "%s was not admitted", s.id)
		nc.Close()
	}
	require.EqualValues(t, 10, stoppedDecided.Load()+healthyDecided.Load(),
		"ten connections were decided %d times: the replicas do not share one queue group", stoppedDecided.Load()+healthyDecided.Load())
	stopped.Close()
	stoppedAtClose := stoppedDecided.Load()

	for _, s := range sessions {
		_, err := connectSession(t, url, s, nil)
		require.NoError(t, err, "%s was not admitted", s.id)
	}
	require.EqualValues(t, stoppedAtClose, stoppedDecided.Load(),
		"the closed replica decided %d authorization requests after it left the queue group", stoppedDecided.Load()-stoppedAtClose)

	t.Run("control: the sole replica receives but does not answer", func(t *testing.T) {
		t.Parallel()
		_, url := startQuickCalloutServer(t, keys)
		hung, err := testnats.ConnectSeed(t, url, keys.ServiceSeed)
		require.NoError(t, err)
		defer hung.Close()
		received := make(chan struct{})
		_, err = hung.QueueSubscribe(authSubject, queueGroup, func(*nats.Msg) { close(received) })
		require.NoError(t, err)
		require.NoError(t, hung.FlushWithContext(testnats.Context(t)))

		result := connectSessionInBackground(t, url, sessions[0])
		testwait.Receive(t, "the non-answering replica to receive the broker's authorization request", received)
		require.Error(t, testwait.Receive(t, "the client connection to be refused after its auth request had no answer", result))
	})
}

// Ready answers under a context with no deadline, which is what the broker's own serving context
// is: a Ready that needed one never returned there, so the broker never logged the service up.
func TestReadyNeedsNoDeadline(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	service := startService(t, url, keys, Deps{}, Decide)
	require.NoError(t, service.Ready(context.Background()))
}

// The service's connect error names the hub's URLs by their count, and quotes none of them: the
// broker prints it as it is, and its loader refuses a URL with user info, a query or a fragment,
// but start takes its settings from any caller. Here a URL with a made-up user name and password
// that does not parse, which the bus refuses by its position (bus.checkedNATSURLs) before any
// dial, so the error it wraps holds none of the URL either.
func TestTheConnectErrorNamesTheHubsByCount(t *testing.T) {
	t.Parallel()
	const credential = "madeUpHubUser0123:madeUpHubPassword0123"
	keys := testnats.NewCalloutKeys(t)
	dir := t.TempDir()
	write := func(name, seed string) string {
		path := filepath.Join(dir, name)
		require.NoError(t, os.WriteFile(path, []byte(seed+"\n"), 0o600))
		return path
	}
	_, err := start(t.Context(), Settings{
		URLs:           []string{"nats://hub-a:4222", "nats://" + credential + "@hub-b:4222/%zz"},
		SeedFile:       write("service.seed", keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", keys.IssuerSeed),
		XKeySeedFile:   write("xkey.seed", keys.XKeySeed),
		Services:       exampleServices,
	}, Deps{}, Decide)
	require.Error(t, err)
	require.True(t, strings.HasPrefix(err.Error(), "natscallout: connect to the hub's 2 BROKER_NATS_URLS entries: "), "the error does not name the hubs by count: %v", err)
	for i := 0; i+10 <= len(credential); i++ {
		require.NotContains(t, err.Error(), credential[i:i+10], "the connect error quotes the hub URL's credential")
	}
	require.NotContains(t, err.Error(), "hub-b", "the connect error quotes the hub URL")
	// One hub is named in the singular.
	_, err = start(t.Context(), Settings{
		URLs:           []string{"nats://hub-b:4222/%zz"},
		SeedFile:       write("service.seed", keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", keys.IssuerSeed),
		XKeySeedFile:   write("xkey.seed", keys.XKeySeed),
		Services:       exampleServices,
	}, Deps{}, Decide)
	require.Error(t, err)
	require.True(t, strings.HasPrefix(err.Error(), "natscallout: connect to the hub's 1 BROKER_NATS_URLS entry: "), "the error does not name one hub in the singular: %v", err)
}

// Every user the service admits expires at most 900 seconds after its decision began, whatever
// credential its connection presented, read off the wire from the answer the service signed
// (authWire). One connection of each kind of entry BROKER_NATS_SERVICES takes presents a platform
// token of 3,660 seconds, the longest life the service admits a service's token with. Each of
// those users expires 900 seconds after its decision began. A credential that expires sooner keeps
// its own expiry: a session's token of 7 minutes, a session's not-held deadline 5 minutes ahead, a
// daemon's token of 12 minutes. A person's session and a job's session present tokens that live
// an hour, as a longer BROKER_ACCESS_TOKEN_SECONDS mints them, and their users expire ten minutes
// after the decision (sessionLife), as the operator's does (operatorLife).
//
// The decision's clock (Deps.Now) reads one set moment through each decision and moves on ten
// minutes as the decision returns, which stands for an answer sent late. A cap counted from the
// answer, not from before the decision, would let each long credential's user live those ten
// minutes longer, past the limit. The negative control removes the cap from admit: the service
// tokens of 3,660 seconds are then admitted for their whole life, and their rows fail.
func TestEveryAdmittedUserExpiresWithin900Seconds(t *testing.T) {
	t.Parallel()
	// limit is the user-lifetime bound, written out rather than read from userLife, so a change of that constant
	// fails this test.
	const limit = 900 * time.Second
	// longest is the longest life the service admits a service's platform token with
	// (longestServiceToken): a token login's hour, beside the proof clock skew.
	const longest = 3660 * time.Second
	// late is how far the decision's clock moves on as each decision returns.
	const late = 10 * time.Minute
	keys := testnats.NewCalloutKeys(t)
	wire := newAuthWire(t, keys)
	url := testnats.StartWithCallout(t, keys, wire.static)
	wire.listen(t, url)

	issued := time.Now().Truncate(time.Second)
	hour := newSession(t, "ses_hour", time.Hour)
	job := newJobSession(t, "ses_job", time.Hour, ciphertoken.ProjectScopeNamed, "ACME")
	short := newSession(t, "ses_short", 7*time.Minute)
	deadline := newSession(t, "ses_deadline", time.Hour)
	deadline.answer.NotHeldUntil = time.Now().Add(5 * time.Minute).Unix()
	edge, err := config.ParseNATSServices("edge-listener/edge-a/PRIV="+edgeAccount, boot.Settings{})
	require.NoError(t, err)

	capped := func(decided time.Time) time.Time { return decided.Add(limit) }
	tenMinutes := func(decided time.Time) time.Time { return decided.Add(10 * time.Minute) }
	at := func(expiry time.Time) func(time.Time) time.Time { return func(time.Time) time.Time { return expiry } }
	long := func(account string) platformToken {
		return platformToken{account: account, issued: issued, expiry: issued.Add(longest)}
	}
	// kinds are one connection of each kind of entry, each presenting its row's name as its raw
	// platform token, which the stub verifier answers with the row's token.
	type kindRow struct {
		name  string
		user  string
		token platformToken
		want  func(decided time.Time) time.Time
	}
	kinds := []kindRow{
		{"dispatch", natscred.ServiceUser, long("system:serviceaccount:dispatch:dispatch"), capped},
		{"listener", natscred.ServiceUser, long(listenerAccount), capped},
		{"webhook-listener", natscred.ServiceUser, long(webhookListenerAccount), capped},
		{"edge-listener", natscred.ServiceUser, long(edgeAccount), capped},
		{"daemon", natscred.ServiceUser, long(daemonAccount), capped},
		{"measure", natscred.ServiceUser, platformToken{account: measureAccount, google: true, issued: issued, expiry: issued.Add(longest)}, capped},
		{"jsread", natscred.ServiceUser, long(jsreadAccount), capped},
		{"stepdown", natscred.StepDownUser, long(stepdownAccount), capped},
		{"ossv-find", natscred.ServiceUser, long(ossvFindAccount), capped},
		{"ossv-find-consumers", natscred.ServiceUser, long(ossvFindConsumersAccount), capped},
		{"probe", natscred.ServiceUser, long(probeAccount), capped},
		{"operator", natscred.ServiceUser, long(operatorAccount), tenMinutes},
		{"a daemon whose token expires in 12 minutes", natscred.ServiceUser,
			platformToken{account: daemonAccount, issued: issued, expiry: issued.Add(12 * time.Minute)}, at(issued.Add(12 * time.Minute))},
	}
	tokens := map[string]platformToken{}
	for _, row := range kinds {
		tokens[row.name] = row.token
	}

	// The decision's clock, set before each client connects, so the test controls the moment
	// every decision reads.
	clock := clocktest.New(issued)
	settings := serviceSettings(t, url, keys)
	settings.Services = append(slices.Clone(holdServices), edge...)
	introspect := introspector(hour, job, short, deadline)
	startServiceWith(t, settings, Deps{Introspect: introspect, ServiceToken: serviceTokens(tokens), Now: clock.Now}, func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		decision, err := Decide(ctx, deps, services, req)
		clock.Advance(late)
		return decision, err
	})

	type admission struct {
		name    string
		connect func(t *testing.T) (*nats.Conn, error)
		want    func(decided time.Time) time.Time
	}
	asSession := func(s *session) func(t *testing.T) (*nats.Conn, error) {
		return func(t *testing.T) (*nats.Conn, error) { return connectSession(t, url, s, nil) }
	}
	admissions := []admission{
		{"a session whose token lives an hour", asSession(hour), tenMinutes},
		{"a job's session whose token lives an hour", asSession(job), tenMinutes},
		{"a session whose token expires in 7 minutes", asSession(short), at(time.Unix(short.answer.ExpiresAt, 0))},
		{"a session whose not-held deadline comes in 5 minutes", asSession(deadline), at(time.Unix(deadline.answer.NotHeldUntil, 0))},
	}
	for _, row := range kinds {
		user, raw := row.user, row.name
		admissions = append(admissions, admission{"service " + row.name, func(t *testing.T) (*nats.Conn, error) {
			nc, err := nats.Connect(url, nats.UserInfo(user, raw), nats.Timeout(10*time.Second), nats.NoReconnect())
			if err == nil {
				t.Cleanup(nc.Close)
			}
			return nc, err
		}, row.want})
	}
	for _, row := range admissions {
		t.Run(row.name, func(t *testing.T) {
			decided := time.Now().Truncate(time.Second)
			clock.Set(decided)
			nc, err := row.connect(t)
			require.NoError(t, err, "the hub did not admit %s", row.name)
			user := wire.admitted(t, nc)
			expires, want := time.Unix(user.Expires, 0), row.want(decided)
			require.False(t, expires.After(decided.Add(limit)), "the user of %s expires %s after its decision began, past %s", row.name, expires.Sub(decided), limit)
			require.Equal(t, want.Unix(), user.Expires, "the user of %s expires at %s, want %s", row.name, expires.UTC(), want.UTC())
		})
	}
}
