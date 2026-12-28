//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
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

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
)

func startService(t *testing.T, url string, keys testnats.CalloutKeys, deps Deps, decide DecideFunc) *Service {
	t.Helper()
	return startServiceWith(t, serviceSettings(t, url, keys), deps, decide)
}

func startServiceWith(t *testing.T, settings Settings, deps Deps, decide DecideFunc) *Service {
	t.Helper()
	service, err := start(t.Context(), settings, deps, decide)
	require.NoError(t, err)
	t.Cleanup(service.Close)
	require.NoError(t, service.Ready(testwait.Context(t)), "the auth service's subscription never reached the server")
	return service
}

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

func replicaRefusalWork(work func()) replicaOption {
	return func(rs *replicaSettings) { rs.refusalWork = work }
}

func replicaRedialWait(take func(pass int, wait time.Duration) time.Duration) replicaOption {
	return func(rs *replicaSettings) { rs.redialWait = take }
}

func replicaHoldDelivery(h *deliveryHold) replicaOption {
	return func(rs *replicaSettings) { rs.holdDelivery = h.hold }
}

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
		Protected:      fixtureInventory(t),
	}
}

func connectSession(t *testing.T, url string, s *session, errs chan<- error) (*nats.Conn, error) {
	t.Helper()
	return connectSessionWithin(t, url, s, errs, 10*time.Second)
}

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

func publisher(t *testing.T) (testnats.StaticUser, string) {
	t.Helper()
	seed, key := testnats.User(t)
	return testnats.StaticUser{NKey: key, Publish: []string{"notifications.>"}, Subscribe: []string{"_INBOX.>"}}, seed
}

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

const authReplies = "$SYS._INBOX.>"

const observerPublish = "authwire.publishes.nothing"

type authWire struct {
	static testnats.StaticUser
	seed   string
	issuer string
	xkey   nkeys.KeyPair

	mu       sync.Mutex
	requests []wireRequest
	answers  map[string][]byte
}

type wireRequest struct {
	reply, serverXKey string
	data              []byte
}

func newAuthWire(t *testing.T, keys testnats.CalloutKeys) *authWire {
	t.Helper()
	seed, key := testnats.User(t)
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

// The service's own connection is listed by the hub as `envoy-auth <version> hold-aware` when the
// replica reads the hold row (Deps.Hold != nil), and `envoy-auth <version>` without ` hold-aware`
// when it does not (Deps.Hold == nil), under the service's static user, taking its reply inboxes
// under _INBOX_envoy_auth: the writer hold's report (envoy-infra hold) admits a connection of the
// service's user only with ` hold-aware`, so a replica that reads no hold row stops a hold rather
// than serving it.
func TestTheServicesConnectionIsNamedHoldAware(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	server, url := testnats.StartWithCalloutServer(t, keys)
	listNames := func() []string {
		t.Helper()
		resp, err := http.Get(server.MonitorURL() + "/connz?auth=1")
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		var connz struct {
			Connections []struct {
				Name           string `json:"name"`
				AuthorizedUser string `json:"authorized_user"`
			} `json:"connections"`
		}
		require.NoError(t, json.NewDecoder(resp.Body).Decode(&connz))
		var names []string
		for _, c := range connz.Connections {
			if c.AuthorizedUser == keys.ServicePublic {
				names = append(names, c.Name)
			}
		}
		return names
	}

	t.Run("without HoldRead, connection is not marked hold-aware", func(t *testing.T) {
		service := startService(t, url, keys, Deps{}, Decide)
		defer service.Close()
		require.Equal(t, "_INBOX_envoy_auth", service.conn.Opts.InboxPrefix)
		names := listNames()
		require.Len(t, names, 1, "the hub lists %d connections of the service's user", len(names))
		require.True(t, strings.HasPrefix(names[0], "envoy-auth ") && !strings.Contains(names[0], "hold-aware") &&
			len(strings.Fields(names[0])) == 2, "the service's connection is named %q", names[0])
	})

	t.Run("with HoldRead, connection is marked hold-aware", func(t *testing.T) {
		stub := &holdStub{}
		signer := newHoldSigner(t)
		service := startService(t, url, keys, Deps{Hold: NewHoldView(stub.read, signer.HoldKeys, nil, nil)}, Decide)
		defer service.Close()
		require.Equal(t, "_INBOX_envoy_auth", service.conn.Opts.InboxPrefix)
		names := listNames()
		require.Len(t, names, 1, "the hub lists %d connections of the service's user", len(names))
		require.True(t, strings.HasPrefix(names[0], "envoy-auth ") && strings.HasSuffix(names[0], " hold-aware") &&
			len(strings.Fields(names[0])) == 3, "the service's connection is named %q", names[0])
	})
}

// A broker whose image stamped its commit (docker/Dockerfile's -X of internal/buildversion's
// commit, which buildversion.ConnectionBuild answers as legion@<commit>) names its auth service's
// connection `envoy-auth <the commit's first 12 characters> hold-aware` when hold-aware (and
// `envoy-auth <the commit's first 12 characters>` when not), the build bus appends to every
// connection name after it, and bus.CutConnectionBuild takes that build off again leaving the name
// whole. A build that holds no commit names its connection `envoy-auth dev hold-aware` (or
// `envoy-auth dev` when not hold-aware).
func TestAStampedBuildNamesItsCommitInTheServicesConnectionName(t *testing.T) {
	// Not parallel: it swaps connectionBuild, the package variable the service's connection name is
	// built from.
	const commit = "0123456789abcdef0123456789abcdef01234567"
	previous := connectionBuild
	t.Cleanup(func() { connectionBuild = previous })
	connectionBuild = func() string { return "legion@" + commit }
	name := connectionName(true)
	require.Equal(t, "envoy-auth 0123456789ab hold-aware", name, "a stamped build's hold-aware connection does not name its commit")
	listed, cut := bus.CutConnectionBuild(name + " legion@" + commit)
	require.True(t, cut, "the build bus appends to %q was not cut", name)
	require.Equal(t, name, listed, "the name less the build bus appends is not the service's own")

	plain := connectionName(false)
	require.Equal(t, "envoy-auth 0123456789ab", plain, "a stamped build's non-hold-aware connection does not name its commit")
	listed, cut = bus.CutConnectionBuild(plain + " legion@" + commit)
	require.True(t, cut, "the build bus appends to %q was not cut", plain)
	require.Equal(t, plain, listed, "the name less the build bus appends is not the service's own")

	connectionBuild = func() string { return "" }
	require.Equal(t, "envoy-auth dev hold-aware", connectionName(true), "a build with no commit named one")
	require.Equal(t, "envoy-auth dev", connectionName(false), "a build with no commit named one")
}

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

func TestReadyNeedsNoDeadline(t *testing.T) {
	t.Parallel()
	keys := testnats.NewCalloutKeys(t)
	url := testnats.StartWithCallout(t, keys)
	service := startService(t, url, keys, Deps{}, Decide)
	require.NoError(t, service.Ready(context.Background()))
}

// If this test fails because it is brittle, delete it.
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
		Protected:      fixtureInventory(t),
		Services:       exampleServices,
	}, Deps{}, Decide)
	require.Error(t, err)
	require.True(t, strings.HasPrefix(err.Error(), "natscallout: connect to the hub's 2 BROKER_NATS_URLS entries: "), "the error does not name the hubs by count: %v", err)
	for i := 0; i+10 <= len(credential); i++ {
		require.NotContains(t, err.Error(), credential[i:i+10], "the connect error quotes the hub URL's credential")
	}
	require.NotContains(t, err.Error(), "hub-b", "the connect error quotes the hub URL")
	_, err = start(t.Context(), Settings{
		URLs:           []string{"nats://hub-b:4222/%zz"},
		SeedFile:       write("service.seed", keys.ServiceSeed),
		IssuerSeedFile: write("issuer.seed", keys.IssuerSeed),
		XKeySeedFile:   write("xkey.seed", keys.XKeySeed),
		Protected:      fixtureInventory(t),
		Services:       exampleServices,
	}, Deps{}, Decide)
	require.Error(t, err)
	require.True(t, strings.HasPrefix(err.Error(), "natscallout: connect to the hub's 1 BROKER_NATS_URLS entry: "), "the error does not name one hub in the singular: %v", err)
}

func TestEveryAdmittedUserExpiresWithin900Seconds(t *testing.T) {
	t.Parallel()
	const limit = 900 * time.Second
	const longest = 3660 * time.Second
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
	more, err := config.ParseNATSServices("edge-listener/edge-a/PRIV="+edgeAccount+" role-service/-/*="+roleServiceAccount, boot.Settings{})
	require.NoError(t, err)

	capped := func(decided time.Time) time.Time { return decided.Add(limit) }
	tenMinutes := func(decided time.Time) time.Time { return decided.Add(10 * time.Minute) }
	at := func(expiry time.Time) func(time.Time) time.Time { return func(time.Time) time.Time { return expiry } }
	long := func(account string) platformToken {
		return platformToken{account: account, issued: issued, expiry: issued.Add(longest)}
	}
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
		{"role-service", natscred.RoleServiceUser, long(roleServiceAccount), tenMinutes},
		{"a role service whose token expires in 7 minutes", natscred.RoleServiceUser,
			platformToken{account: roleServiceAccount, issued: issued, expiry: issued.Add(7 * time.Minute)}, at(issued.Add(7 * time.Minute))},
		{"a daemon whose token expires in 12 minutes", natscred.ServiceUser,
			platformToken{account: daemonAccount, issued: issued, expiry: issued.Add(12 * time.Minute)}, at(issued.Add(12 * time.Minute))},
	}
	tokens := map[string]platformToken{}
	for _, row := range kinds {
		tokens[row.name] = row.token
	}

	clock := clocktest.New(issued)
	settings := serviceSettings(t, url, keys)
	settings.Services = append(slices.Clone(holdServices), more...)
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
