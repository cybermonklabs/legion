package core_test

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/nats-io/jwt/v2"
	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dpopproof"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// The live rig: a server in this process started from core's own render of a step (or of no
// step), through the seam that skips the verifier, with Cipher's real decisions in front of it from
// calloutd, which runs as a process.

// The static users the rig renders, each built by the hub's own builders (core.KindGrant): the
// auth service's, a listener's own, a listener's host user, the webhook listener's host user,
// Dispatch's, a host's, a daemon's and the session user, whom a client with no credential becomes.
const (
	rigAuth         = "layout-auth"
	rigListener     = "layout-listener"
	rigListenerHost = "layout-listener-host"
	rigWebhook      = "layout-webhook"
	rigDispatch     = "layout-dispatch"
	rigHost         = "layout-host"
	rigDaemon       = "layout-daemon"
	rigSessions     = "layout-sessions"
	rigEdge         = "layout-edge"
)

// rigHub is the hub a live test renders: the directory calloutd reads the callout's keys from, the
// authorization, and each static user's seed by name.
type rigHub struct {
	keyDir string
	auth   core.Authorization
	seeds  map[string]string
}

// newRigHub is a hub with fresh keys rendering step.
func newRigHub(t *testing.T, step natslayout.Step) *rigHub {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	dir := t.TempDir()
	require.NoError(t, keys.WriteSeeds(dir))
	h := &rigHub{keyDir: dir, seeds: map[string]string{rigAuth: keys.ServiceSeed}}
	keyed := func(name string, kind core.UserKind, machineID string, webhook bool) core.User {
		seed, key := testnats.User(t)
		h.seeds[name] = seed
		grant, ok := core.KindGrant(kind, machineID, webhook)
		require.True(t, ok)
		writer := map[core.UserKind]string{core.KindListener: "Listener", core.KindListenerHost: "ListenerHost", core.KindDispatch: "Dispatch", core.KindHost: "Host"}[kind]
		denied := natsgrant.FamilyDenyForWriter(natsgrant.Permissions{Publish: grant.Publish.Allow, PublishDeny: grant.Publish.Deny}, writer)
		grant.Publish.Deny = denied.PublishDeny
		return core.User{Name: name, NKey: key, Publish: &grant.Publish, Subscribe: &grant.Subscribe, HasSeed: kind != core.KindSession, Kind: kind}
	}
	h.auth = core.Authorization{
		Users: []core.User{
			keyed(rigListener, core.KindListener, rigListener, false),
			keyed(rigListenerHost, core.KindListenerHost, rigListenerHost, false),
			keyed(rigWebhook, core.KindListenerHost, rigWebhook, true),
			keyed(rigDispatch, core.KindDispatch, rigDispatch, false),
			keyed(rigHost, core.KindHost, rigHost, false),
			keyed(rigDaemon, core.KindDaemon, "", false),
			keyed(rigSessions, core.KindSession, "", false),
			{
				Name: rigAuth, NKey: keys.ServicePublic, HasSeed: true, Kind: core.KindPermissions,
				Publish: &core.Rules{Allow: []string{"$SYS._INBOX.>"}}, Subscribe: &core.Rules{Allow: []string{"$SYS.REQ.USER.AUTH"}},
			},
		},
		NoAuthUser: rigSessions,
		Callout:    &core.AuthCallout{Issuer: keys.IssuerPublic, XKey: keys.XKeyPublic, ServiceUser: rigAuth},
		Layout:     step,
	}
	return h
}

// layout is step's declaration for the rig's hub with in, its production inputs where in is nil.
func (h *rigHub) layout(t *testing.T, in *natslayout.Inputs) natslayout.Layout {
	t.Helper()
	inputs := productionInputs(t, nil)
	if in != nil {
		inputs = *in
	}
	return declaredStep(t, h.auth.Layout, inputs)
}

// text is the hub's render: with no step Render's own text; with a step the seam's text of l, which
// skips the verifier and the render's check, so a mutated l reaches the server.
func (h *rigHub) text(t *testing.T, l natslayout.Layout) string {
	t.Helper()
	if h.auth.Layout == natslayout.StepNone {
		text, err := h.auth.Render(nil)
		require.NoError(t, err)
		return text
	}
	text, err := core.UnverifiedRender(h.auth, nil, l)
	require.NoError(t, err)
	return text
}

// rigStatic is a static test user a live test adds to the rendered text after the verifier, in
// account ("" for a render with no accounts block), under grant, and in the callout's auth_users,
// since nats-server sends every other configured user to the callout. The render's accounts,
// imports, exports and users stay as the renderer wrote them.
type rigStatic struct {
	name, account string
	grant         natsgrant.Permissions
	seed, key     string
}

// withStatic is text with each user added to its account's users list, made if the account has
// none, and to auth_users. It fills each user's seed and key where it has none, so a user added to
// two renders of one test keeps one key.
func withStatic(t *testing.T, text string, users ...*rigStatic) string {
	t.Helper()
	for _, u := range users {
		if u.key == "" {
			u.seed, u.key = testnats.User(t)
		}
		rules := func(allow, deny []string) core.Object {
			o := core.Object{{Key: "allow", Value: allow}}
			if len(deny) > 0 {
				o = append(o, core.Field{Key: "deny", Value: deny})
			}
			return o
		}
		entry := core.PyJSON(core.Object{
			{Key: "nkey", Value: u.key},
			{Key: "permissions", Value: core.Object{{Key: "publish", Value: rules(u.grant.Publish, u.grant.PublishDeny)}, {Key: "subscribe", Value: rules(u.grant.Subscribe, u.grant.SubscribeDeny)}}},
		}, core.PyJSONOptions{SortKeys: true})
		if u.account == "" {
			anchor := "authorization {\n  users: [\n"
			require.Contains(t, text, anchor)
			text = strings.Replace(text, anchor, anchor+"    # "+u.name+"\n    "+entry+"\n", 1)
		} else {
			header := "\n  " + u.account + " {\n"
			start := strings.Index(text, header)
			require.GreaterOrEqual(t, start, 0, "the render declares no account %s", u.account)
			start += len(header)
			end := start + strings.Index(text[start:], "\n  }\n")
			if users := strings.Index(text[start:end], "    users: [\n"); users >= 0 {
				at := start + users + len("    users: [\n")
				text = text[:at] + "      # " + u.name + "\n      " + entry + "\n" + text[at:]
			} else {
				text = text[:start] + "    users: [\n      # " + u.name + "\n      " + entry + "\n    ]\n" + text[start:]
			}
		}
		require.Contains(t, text, "    auth_users: [")
		text = strings.Replace(text, "    auth_users: [", "    auth_users: [\""+u.key+"\", ", 1)
	}
	return text
}

// rigServer is a nats-server in this process started from a render's text, on a loopback address
// of its own, with JetStream on, the render's accounts deciding where it runs.
type rigServer struct {
	srv        *natsserver.Server
	url        string
	path, head string
}

// startRigServer starts a server from text, named name, with clusterBlock (a cluster block or "")
// before it, and returns it once it takes connections.
func startRigServer(t *testing.T, name, clusterBlock, text string) *rigServer {
	t.Helper()
	dir := t.TempDir()
	host := testport.LoopbackIP().String()
	head := fmt.Sprintf("server_name: %q\nlisten: %q\njetstream {\n  store_dir: %q\n}\n%s", name,
		net.JoinHostPort(host, strconv.Itoa(natsserver.RANDOM_PORT)), filepath.Join(dir, "jetstream"), clusterBlock)
	path := filepath.Join(dir, "nats.conf")
	require.NoError(t, os.WriteFile(path, []byte(head+text), 0o600))
	opts, err := natsserver.ProcessConfigFile(path)
	require.NoError(t, err, "nats-server refuses the render:\n%s", text)
	opts.NoSigs = true
	srv, err := natsserver.NewServer(opts)
	require.NoError(t, err)
	go srv.Start()
	t.Cleanup(func() {
		srv.Shutdown()
		srv.WaitForShutdown()
	})
	require.True(t, srv.ReadyForConnections(testwait.UntilGiveUp(t)), "the server did not start")
	return &rigServer{srv: srv, url: srv.ClientURL(), path: path, head: head}
}

// reload rewrites the server's configuration as its head and text and reloads it.
func (s *rigServer) reload(t *testing.T, text string) {
	t.Helper()
	require.NoError(t, os.WriteFile(s.path, []byte(s.head+text), 0o600))
	require.NoError(t, s.srv.Reload())
}

// account is the account the server holds conn in, "$G" where its connection listing names none.
func (s *rigServer) account(t *testing.T, conn *natsgo.Conn) string {
	t.Helper()
	cid, err := conn.GetClientID()
	require.NoError(t, err)
	connz, err := s.srv.Connz(&natsserver.ConnzOptions{CID: cid, Username: true})
	require.NoError(t, err)
	require.Len(t, connz.Conns, 1, "the server holds no connection %d", cid)
	if connz.Conns[0].Account == "" {
		return "$G"
	}
	return connz.Conns[0].Account
}

// rigServiceEntry is one BROKER_NATS_SERVICES entry calloutd admits: its kind, the entry, the
// CONNECT user that asks for it and the inbox prefix its grant subscribes.
type rigServiceEntry struct {
	kind, entry, user, inbox string
}

var rigServices = []rigServiceEntry{
	{natsgrant.KindDispatch, "dispatch/" + rigDispatch + "/*", natscred.ServiceUser, ""},
	{natsgrant.KindListener, "listener/" + rigListener + "/*", natscred.ServiceUser, ""},
	{natsgrant.KindWebhookListener, "webhook-listener/" + rigWebhook + "/*", natscred.ServiceUser, ""},
	{natsgrant.KindIntakeReceiver, "intake-receiver/-/*", natscred.ServiceUser, bus.IntakeReceiverInbox},
	{natsgrant.KindDaemon, "daemon/-/*", natscred.ServiceUser, ""},
	{natsgrant.KindMeasure, "measure/-/*", natscred.ServiceUser, natsgrant.MeasureInbox},
	{natsgrant.KindJSRead, "jsread/-/*", natscred.ServiceUser, natsgrant.JSReadInbox},
	{natsgrant.KindProofFrontier, "proof-frontier/-/PROJ", natscred.ServiceUser, natsgrant.ProofFrontierInbox},
	{natsgrant.KindStepDown, "stepdown/-/*", natscred.StepDownUser, natsgrant.StepDownInbox},
	{natsgrant.KindOSSVFind, "ossv-find/-/*", natscred.ServiceUser, natsgrant.OSSVFindInbox},
	{natsgrant.KindOSSVFindConsumers, "ossv-find-consumers/-/*", natscred.ServiceUser, natsgrant.OSSVFindConsumersInbox},
	{natsgrant.KindTopology, "topology/-/*", natscred.ServiceUser, natsgrant.TopologyInbox},
	{natsgrant.KindEdgeListener, "edge-listener/" + rigEdge + "/P1", natscred.ServiceUser, natsgrant.EdgeInboxPrefix(rigEdge)},
	{natsgrant.KindOperator, "operator/-/*", natscred.ServiceUser, natsgrant.OperatorInbox},
	{natsgrant.KindProbe, "probe/-/*", natscred.ServiceUser, ""},
	{natsgrant.KindConsumerAge, "consumer-age/-/*", natscred.ServiceUser, natsgrant.ConsumerAgeInbox},
	{natsgrant.KindConsumerDrill, "consumer-drill/-/*", natscred.ServiceUser, natsgrant.ConsumerDrillInbox},
	{natsgrant.KindCaptureRead, "capture-read/-/*", natscred.CaptureReadUser, natsgrant.CaptureReadInbox},
	{natsgrant.KindRoleRPC, "role-service-rpc/-/*", natscred.RoleRPCUser, natsgrant.RoleRPCInbox},
	{natsgrant.KindRoleStorage, "role-service-storage/-/*", natscred.RoleStorageUser, natsgrant.RoleStorageInbox},
}

func TestTheRigAdmitsEveryServiceKind(t *testing.T) {
	t.Parallel()
	var missing []string
	for _, kind := range config.NATSServiceKinds() {
		if !slices.ContainsFunc(rigServices, func(s rigServiceEntry) bool { return s.kind == string(kind) }) {
			missing = append(missing, string(kind))
		}
	}
	require.Empty(t, missing, "rigServices holds no entry of these kinds the auth service admits")
}

// rigAccountOf is the platform account of kind's entry, and rigTokenOf its token.
func rigAccountOf(kind string) string { return "system:serviceaccount:envoy:" + kind }
func rigTokenOf(kind string) string   { return "token-of-" + kind }

// rigService is kind's entry.
func rigService(t *testing.T, kind string) rigServiceEntry {
	t.Helper()
	for _, s := range rigServices {
		if s.kind == kind {
			return s
		}
	}
	t.Fatalf("the rig lists no %s entry", kind)
	return rigServiceEntry{}
}

// calloutdBinary is calloutd: the build Bazel declares (cmdtest's ENVOY_TEST_BINARIES), else a go
// build from the Envoy module's root.
func calloutdBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "calloutd", Dir: filepath.Join("..", ".."), Target: "./internal/testnats/cmd/calloutd"})
}

// rigCallout is calloutd in front of a hub's servers: the key ClickHouse's user JWTs are signed by
// and the sessions its stub introspection route answers.
type rigCallout struct {
	process    *cmdtest.Process
	clickHouse nkeys.KeyPair
	sessions   *rigSessionsRoute
}

// startCallout starts calloutd on the hub's keys and servers urls, admitting every rig service, a
// ClickHouse user JWT its issuer signed and each session the route answers, with each request with
// no step tag placed in $G, under the hold row phase ("" for no row), and returns it once ready.
func (h *rigHub) startCallout(t *testing.T, urls []string, phase string) *rigCallout {
	t.Helper()
	tokens := t.TempDir()
	var entries []string
	for _, s := range rigServices {
		entries = append(entries, s.entry+"="+rigAccountOf(s.kind))
		require.NoError(t, os.WriteFile(filepath.Join(tokens, rigAccountOf(s.kind)), []byte(rigTokenOf(s.kind)+"\n"), 0o600))
	}
	clickHouse, err := nkeys.CreateAccount()
	require.NoError(t, err)
	issuer, err := clickHouse.PublicKey()
	require.NoError(t, err)
	sessions := startSessionsRoute(t)
	args := []string{"-keys", h.keyDir, "-nats", strings.Join(urls, ","), "-services", strings.Join(entries, " "), "-service-tokens", tokens,
		"-account", "$G", "-clickhouse-issuer", issuer, "-introspect", sessions.url}
	if phase != "" {
		args = append(args, "-hold-phase", phase)
	}
	process := cmdtest.Start(t, "calloutd", exec.CommandContext(testwait.Context(t), calloutdBinary(t), args...))
	process.WaitForOutput(t, "calloutd: ready")
	return &rigCallout{process: process, clickHouse: clickHouse, sessions: sessions}
}

// stop stops calloutd as a deploy stops it, for a test that starts another under another phase.
func (c *rigCallout) stop(t *testing.T) {
	t.Helper()
	c.process.Terminate(t)
	c.process.WaitExit(t, "SIGTERM")
}

// rigErrors keeps every asynchronous error the server sends a connection.
type rigErrors struct {
	mu    sync.Mutex
	lines []string
}

func (e *rigErrors) handle(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lines = append(e.lines, err.Error())
}

func (e *rigErrors) String() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.lines, "\n")
}

// rigClient is one test connection with the errors the server sent it.
type rigClient struct {
	*natsgo.Conn
	errs *rigErrors
}

// rigConnect connects to url with opts and an error handler, closing the connection when the test
// ends, and returns the server's refusal as the error.
func rigConnect(t *testing.T, url, name string, opts ...natsgo.Option) (*rigClient, error) {
	t.Helper()
	errs := &rigErrors{}
	conn, err := natsgo.Connect(url, append([]natsgo.Option{natsgo.Name(name), natsgo.NoReconnect(), natsgo.Timeout(10 * time.Second), natsgo.ErrorHandler(errs.handle)}, opts...)...)
	if err != nil {
		return nil, err
	}
	t.Cleanup(conn.Close)
	return &rigClient{Conn: conn, errs: errs}, nil
}

// mustConnect is rigConnect, which the test requires to admit the client.
func mustConnect(t *testing.T, url, name string, opts ...natsgo.Option) *rigClient {
	t.Helper()
	c, err := rigConnect(t, url, name, opts...)
	require.NoError(t, err, "%s was refused", name)
	return c
}

// static connects to url as the static user whose seed is seed.
func static(t *testing.T, url, name, seed string, opts ...natsgo.Option) *rigClient {
	t.Helper()
	return mustConnect(t, url, name, append([]natsgo.Option{testnats.SeedOption(t, seed)}, opts...)...)
}

// service connects to url as kind's listed service, with user as its CONNECT user where it is not
// "" (an operator entry's other users), and inbox in place of the entry's inbox where it is not "".
func service(t *testing.T, url, kind, user, inbox string) (*rigClient, error) {
	t.Helper()
	s := rigService(t, kind)
	if user == "" {
		user = s.user
	}
	if inbox == "" {
		inbox = s.inbox
	}
	opts := []natsgo.Option{natsgo.UserInfo(user, rigTokenOf(kind))}
	if inbox != "" {
		opts = append(opts, natsgo.CustomInboxPrefix(inbox))
	}
	return rigConnect(t, url, kind+"/"+user, opts...)
}

func requireRoleRPCExchange(t *testing.T, requester, provider *rigClient, subject, body string, imported bool) {
	t.Helper()
	requests, err := provider.QueueSubscribeSync(subject, native.RoleServiceName)
	require.NoError(t, err)
	defer func() { require.NoError(t, requests.Unsubscribe()) }()
	inbox := requester.NewInbox()
	replies, err := requester.SubscribeSync(inbox)
	require.NoError(t, err)
	defer func() { require.NoError(t, replies.Unsubscribe()) }()
	require.NoError(t, provider.Flush())
	require.NoError(t, requester.Flush())
	require.NoError(t, requester.PublishRequest(subject, inbox, []byte(body)))
	request, err := requests.NextMsgWithContext(rigContext(t))
	require.NoError(t, err)
	require.Equal(t, subject, request.Subject)
	require.Equal(t, body, string(request.Data))
	if imported {
		require.True(t, strings.HasPrefix(request.Reply, "_R_."), "%s", request.Reply)
	} else {
		require.Equal(t, inbox, request.Reply)
	}
	require.NoError(t, request.Respond([]byte("served "+body)))
	reply, err := replies.NextMsgWithContext(rigContext(t))
	require.NoError(t, err)
	require.Equal(t, inbox, reply.Subject)
	require.Equal(t, "served "+body, string(reply.Data))
	require.Empty(t, provider.errs.String())
}

// clickHouseClient connects to url as ClickHouse's reader, with a user JWT the callout's
// ClickHouse issuer signed, and opts.
func (c *rigCallout) clickHouseClient(t *testing.T, url string, opts ...natsgo.Option) (*rigClient, error) {
	t.Helper()
	user, err := nkeys.CreateUser()
	require.NoError(t, err)
	public, err := user.PublicKey()
	require.NoError(t, err)
	claims := jwt.NewUserClaims(public)
	claims.Name = natscred.ClickHouseUser
	claims.Expires = time.Now().Add(time.Hour).Unix()
	encoded, err := claims.Encode(c.clickHouse)
	require.NoError(t, err)
	return rigConnect(t, url, natscred.ClickHouseUser, append([]natsgo.Option{natsgo.UserInfo(natscred.ClickHouseUser, encoded)}, opts...)...)
}

// The broker's answer about a session's token and the proof a session's client signs, as their wire
// spells them (oauthwire's Introspection, ExchangeClientID, ProjectScopePerson,
// ConnectionProofMethod and ConnectionProofTarget).
const (
	sessionClientID     = "dispatch-token-exchange"
	sessionProjectScope = "person"
	sessionProofMethod  = "CONNECT"
	sessionProofTarget  = "nats:connect"
)

// rigSessionsRoute is a stub of the broker's introspection route, which answers each session's
// token the test made as that session's, and every other token not live.
type rigSessionsRoute struct {
	url      string
	mu       sync.Mutex
	sessions map[string]rigSession
}

// rigSession is one session: its id, its proof key and its token.
type rigSession struct {
	id    string
	key   *ecdsa.PrivateKey
	token string
}

func startSessionsRoute(t *testing.T) *rigSessionsRoute {
	t.Helper()
	r := &rigSessionsRoute{sessions: map[string]rigSession{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if err := req.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		r.mu.Lock()
		s, ok := r.sessions[req.PostForm.Get("token")]
		r.mu.Unlock()
		answer := map[string]any{"active": false}
		if ok {
			sum, err := (&jose.JSONWebKey{Key: s.key.Public()}).Thumbprint(crypto.SHA256)
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			answer = map[string]any{
				"active": true, "session": s.id, "person": "person@example.com",
				"client_id": sessionClientID, "project_scope": sessionProjectScope,
				"jkt": base64.RawURLEncoding.EncodeToString(sum), "exp": time.Now().Add(time.Hour).Unix(), "valid_for": 8,
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(answer)
	}))
	t.Cleanup(server.Close)
	r.url = server.URL + "/v1/oauth/introspect"
	return r
}

// sessionClient connects to url as a new session id, presenting its token and its proof over the
// server's nonce, as a session's client does.
func (c *rigCallout) sessionClient(t *testing.T, url, id string) (*rigClient, error) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	s := rigSession{id: id, key: key, token: "access-token-of-" + id}
	c.sessions.mu.Lock()
	c.sessions.sessions[s.token] = s
	c.sessions.mu.Unlock()
	sign := func(nonce []byte) ([]byte, error) {
		signed, err := dpopproof.SignAt(s.key, sessionProofMethod, sessionProofTarget, string(nonce), dpopproof.TokenHash(s.token), time.Now())
		return []byte(signed), err
	}
	return rigConnect(t, url, "session/"+id, natsgo.UserJWT(func() (string, error) { return "-", nil }, sign), natsgo.Token(s.token))
}

// rigJetStream is conn's JetStream, its requests bounded by the test's wait.
func rigJetStream(t *testing.T, conn *natsgo.Conn) jetstream.JetStream {
	t.Helper()
	js, err := jetstream.New(conn, testnats.RequestTimeout(t))
	require.NoError(t, err)
	return js
}

// noAnswer is the wait a request gets before the test reads its silence as no answer: a refused
// request gets none at all, so the wait is only how long the test listens.
const noAnswer = 750 * time.Millisecond

// answered is every answer conn's request on subject with body gets on its own inbox until noAnswer
// has passed, a no-responders status counting as none, and fails the test where it gets none: each
// caller needs an answer, so silence never reads as an empty list of answers.
func answered(t *testing.T, conn *natsgo.Conn, subject string, body []byte) []*natsgo.Msg {
	t.Helper()
	return answeredEach(t, conn, body, subject)[subject]
}

func answeredEach(t *testing.T, conn *natsgo.Conn, body []byte, subjects ...string) map[string][]*natsgo.Msg {
	t.Helper()
	subs := make(map[string]*natsgo.Subscription, len(subjects))
	defer func() {
		for _, sub := range subs {
			_ = sub.Unsubscribe()
		}
	}()
	for _, subject := range subjects {
		inbox := conn.NewInbox() // not NewRespInbox, for jsExchange's reason
		sub, err := conn.SubscribeSync(inbox)
		require.NoError(t, err)
		subs[subject] = sub
		require.NoError(t, conn.PublishRequest(subject, inbox, body))
	}
	require.NoError(t, conn.Flush())
	end := time.Now().Add(noAnswer)
	got := make(map[string][]*natsgo.Msg, len(subjects))
	for _, subject := range subjects {
		for {
			msg, err := subs[subject].NextMsg(time.Until(end))
			if errors.Is(err, natsgo.ErrTimeout) {
				require.NotEmpty(t, got[subject], "no answer to %s within %s", subject, noAnswer)
				break
			}
			if errors.Is(err, natsgo.ErrNoResponders) {
				continue
			}
			require.NoError(t, err)
			got[subject] = append(got[subject], msg)
		}
	}
	return got
}

// adminGrant is a test-only store-side grant: the whole JetStream API, every subject, and its own
// replies.
var adminGrant = natsgrant.Permissions{Publish: []string{">"}, Subscribe: []string{"_INBOX.>"}}

// rigContext is a context that ends with the test's wait.
func rigContext(t *testing.T) context.Context { return testwait.Context(t) }
