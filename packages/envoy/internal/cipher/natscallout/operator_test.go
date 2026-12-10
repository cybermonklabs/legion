//go:build unix

package natscallout

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/natshold"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
)

// startReplica runs one auth service replica against cluster's members with keys' seeds, admitting
// services, deciding with decide, stopped when the test ends, and returns once every running
// member holds interest in the auth subject. Ready flushes the replica's subscription to the one
// member it is connected to, and the others hear of it over the cluster's routes a moment later:
// an authorization request one of them sends before then reaches no replica, and the hub refuses
// its client at its own timeout. Right after Ready, 25 of 40 rigs had a member without it, for 1 to
// 3 ms, so the wait reads each member's interest (testnats.Cluster.WithoutInterest).
func startReplica(t *testing.T, cluster *testnats.Cluster, keys testnats.CalloutKeys, services []config.NATSService, deps Deps, decide decideFunc) *Service {
	t.Helper()
	urls := cluster.URLs()
	settings := serviceSettings(t, urls[0], keys)
	settings.URLs = urls
	settings.Services = services
	service := startServiceWith(t, settings, deps, decide)
	testwait.Until(t, "every running member to hold interest in "+authSubject, func() ([]string, bool) {
		without := cluster.WithoutInterest(authSubject)
		return without, len(without) == 0
	})
	return service
}

// readUnsignedToken is a stub ServiceToken: the account, issue and expiry an unsigned platform
// token names (unsignedServiceToken), read without verifying it.
func readUnsignedToken(_ context.Context, raw string) (identity.Caller, error) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return identity.Caller{}, errors.New("the token is no JWT")
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return identity.Caller{}, err
	}
	var claims struct {
		Sub      string `json:"sub"`
		Iat, Exp int64
	}
	if err := json.Unmarshal(payload, &claims); err != nil {
		return identity.Caller{}, err
	}
	return identity.Caller{Account: inCluster(claims.Sub), IssuedAt: time.Unix(claims.Iat, 0), Expiry: time.Unix(claims.Exp, 0)}, nil
}

// tokenLives is a natscred.TokenReader that answers a fresh unsigned token of account at each
// CONNECT. While a life is armed (arm), every read takes it, whatever its index; otherwise a read
// takes the next of lives, and the last of lives at every read past them, so a test sets the expiry
// of each decision a connection's reconnects ask for. reads counts the reads that took a life of
// lives and indexes lives alone, and a test may set it back to 0 to start them again. armed is the
// life every read takes while it is not 0. tokens is every token a read returned, in order, with
// its expiry, cut to whole seconds as the token's exp is, and its life, so a test can pin a
// decision to the very token it verified (issued).
type tokenLives struct {
	account string
	mu      sync.Mutex
	lives   []time.Duration
	reads   int
	armed   time.Duration
	tokens  []issuedToken
}

// issuedToken is one token a tokenLives read returned, the expiry its exp names and its life.
type issuedToken struct {
	token  string
	expiry time.Time
	life   time.Duration
}

func (r *tokenLives) Read() (string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	life := r.armed
	if life == 0 {
		life = r.lives[min(r.reads, len(r.lives)-1)]
		r.reads++
	}
	exp := time.Now().Add(life)
	token := unsignedServiceTokenUntil(r.account, exp)
	r.tokens = append(r.tokens, issuedToken{token: token, expiry: time.Unix(exp.Unix(), 0), life: life})
	return token, nil
}

// arm gives every read from now on life, whatever its index, until disarm: each CONNECT of one
// reconnect takes life, however many the reconnect sends.
func (r *tokenLives) arm(life time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.armed = life
}

// disarm ends arm: each read takes its life of lives again.
func (r *tokenLives) disarm() { r.arm(0) }

// issued is the expiry and the life of token, a token a read of the reader returned. It fails the
// test, naming token, when the reader never returned it.
func (r *tokenLives) issued(t *testing.T, token string) (time.Time, time.Duration) {
	t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	i := slices.IndexFunc(r.tokens, func(issued issuedToken) bool { return issued.token == token })
	if i < 0 {
		t.Fatalf("the token reader never returned the token %q; it returned %d tokens", token, len(r.tokens))
	}
	return r.tokens[i].expiry, r.tokens[i].life
}

// hourLong is a reader whose every token lives an hour.
func hourLong(account string) *tokenLives {
	return &tokenLives{account: account, lives: []time.Duration{time.Hour}}
}

// decided is one decision the auth service admitted, when its decision ended, and token, the
// CONNECT's password (Request.Password): a service's platform token, which the decision verified,
// and empty for a credential that sends none.
type decided struct {
	Decision
	done  time.Time
	token string
}

// decisionLog keeps every decision a replica admits, by user name.
type decisionLog struct {
	mu     sync.Mutex
	byName map[string][]decided
}

func newDecisionLog() *decisionLog { return &decisionLog{byName: map[string][]decided{}} }

// wrap is decide, keeping each decision it admits.
func (l *decisionLog) wrap(decide decideFunc) decideFunc {
	return func(ctx context.Context, deps Deps, services []config.NATSService, req Request) (Decision, error) {
		decision, err := decide(ctx, deps, services, req)
		if err == nil {
			l.mu.Lock()
			l.byName[decision.Name] = append(l.byName[decision.Name], decided{Decision: decision, done: time.Now(), token: req.Password})
			l.mu.Unlock()
		}
		return decision, err
	}
}

// count is how many decisions admitted name.
func (l *decisionLog) count(name string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.byName[name])
}

// since is every decision admitting name past the first n.
func (l *decisionLog) since(name string, n int) []decided {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.byName[name][n:])
}

// latest is the last decision admitting name, the zero decided when there is none.
func (l *decisionLog) latest(name string) decided {
	l.mu.Lock()
	defer l.mu.Unlock()
	if decisions := l.byName[name]; len(decisions) > 0 {
		return decisions[len(decisions)-1]
	}
	return decided{}
}

// after waits for a decision admitting name past the first n, and returns the latest.
func (l *decisionLog) after(t *testing.T, name string, n int) decided {
	t.Helper()
	testwait.WithinPolling(t, 15*time.Second, 20*time.Millisecond, "a decision admitting "+name, func() bool { return l.count(name) > n })
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.byName[name][len(l.byName[name])-1]
}

// requireOperatorDecision requires d to be the operator's user with phase's grant, expiring at most
// operatorLife after its decision.
func requireOperatorDecision(t *testing.T, d decided, phase natsgrant.OperatorPhase) {
	t.Helper()
	require.Equal(t, natsgrant.Operator(phase), d.Grant, "the operator was not answered with %s's grant", phase)
	require.False(t, d.Expires.After(d.done.Add(10*time.Minute)),
		"the operator's user expires %s after its decision, past 10 minutes", d.Expires.Sub(d.done))
}

// The names a decision answers the operator, a listener and the probe with.
var (
	operatorName = "operator/" + operatorAccount
	listenerName = "listener/example-hub"
)

// operatorRig is the clustered hub each phase's grant is exercised on: three members of
// testnats.StartClusterWithCallout, one auth service replica deciding with Decide and keeping its
// decisions, the operator's hold signing key and a hold view whose read the test sets, and an
// admin static user that makes the streams the deployment's programs make.
type operatorRig struct {
	cluster   *testnats.Cluster
	keys      testnats.CalloutKeys
	adminSeed string
	signer    holdSigner
	hold      *holdStub
	gen       uint64
	decisions *decisionLog
	registry  *metrics.Registry
	service   *Service
	// listens counts listen's connects, which go to each member in turn.
	listens atomic.Int64
}

// newOperatorRig starts the rig with a hold signing key of its own. read is the replica's hold
// view's read; nil is the rig's own stub, whose row setPhase writes. sessions are the sessions the
// broker's introspection answers live.
func newOperatorRig(t *testing.T, read func(context.Context) (natshold.Reading, bool, error), sessions ...*session) *operatorRig {
	t.Helper()
	return newOperatorRigSigned(t, read, newHoldSigner(t), sessions...)
}

// setPhase writes the rig's stub row: phase at the next gen, signed by the operator's key.
func (r *operatorRig) setPhase(t *testing.T, phase natsgrant.OperatorPhase) {
	t.Helper()
	r.gen++
	r.hold.set(rowOf(r.signer.reading(t, r.gen, phase, "hold-1")))
}

// listen connects once as the listener entry, with an hour-long token and no reconnect, to one
// member, each call the next member, so an authorization request reaches the replica from every
// member in turn, and one connect is one decision: a connect to the cluster's whole list would try
// each member in turn on a refusal, one decision each. It answers the server's refusal, or nil once
// admitted.
func (r *operatorRig) listen() error {
	member := r.cluster.Servers[int(r.listens.Add(1))%len(r.cluster.Servers)]
	nc, err := nats.Connect(member.URL(), nats.UserInfo(natscred.ServiceUser, unsignedServiceToken(listenerAccount, time.Hour)),
		nats.NoReconnect(), nats.Timeout(5*time.Second))
	if err == nil {
		nc.Close()
	}
	return err
}

// admin is a JetStream context of the admin static user, once JetStream answers it.
func (r *operatorRig) admin(t *testing.T) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	nc, err := testnats.ConnectSeed(t, r.cluster.URL(), r.adminSeed)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(nats.MaxWait(30 * time.Second))
	require.NoError(t, err)
	testwait.WithinPolling(t, 30*time.Second, 100*time.Millisecond, "JetStream to answer the admin", func() bool {
		_, err := js.AccountInfo()
		return err == nil
	})
	return nc, js
}

// kvBucket is KV_<bucket>, the stream behind a bucket.
func kvBucket(bucket string) string { return "KV_" + bucket }

// The buckets the operator's grant names: envoy-infra buckets' copied buckets, the session
// consumers' records, and the other protected buckets.
var (
	copiedBuckets       = []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket, bus.CIStateBucket}
	sessionConsumers    = "envoy_session_consumers"
	otherProtected      = []string{bus.LegionAgentBucket, bus.DPoPProofBucket, bus.WebhookRedeliveryBucket}
	retiredHoldBucketKV = "$KV.envoy_maintenance.hold"
)

// rigBuckets is every bucket makeStreams makes.
var rigBuckets = slices.Concat(copiedBuckets, []string{sessionConsumers}, otherProtected)

// makeStreams makes every bucket the operator's grant names (rigBuckets) and ENVOY_NOTIFICATIONS
// on an admin connection of its own (makeStreamsOn), and returns the admin's JetStream context.
func (r *operatorRig) makeStreams(t *testing.T, entries, entryBytes, maxConsumers int) nats.JetStreamContext {
	t.Helper()
	admin, js := r.admin(t)
	r.makeStreamsOn(t, admin, rigBuckets, entries, entryBytes, maxConsumers)
	return js
}

// makeStreamsOn makes, on admin, a connection of the admin static user (operatorRig.admin), each
// of buckets, envoy_sessions holding entries of entryBytes random bytes each, three copies of it
// and one of the others, and ENVOY_NOTIFICATIONS capped at maxConsumers (0 for the server's
// default). A test that reads only some of the buckets the operator's grant names makes only
// those, on the admin connection it already holds. Each create is sent until the cluster answers it
// (testnats.SendCreate): a create can land while its reply is lost, and the same create sent again
// is answered with the stream it made. Before the first create it waits until every member holds
// every member's JetStream statistics (testnats.Cluster.AwaitStatistics): a meta leader that lacks
// a member's refuses the three-copy bucket, "no suitable peers for placement, peer offline", and
// the rig's AwaitReady reads only the leader it found then.
func (r *operatorRig) makeStreamsOn(t *testing.T, admin *nats.Conn, buckets []string, entries, entryBytes, maxConsumers int) {
	t.Helper()
	r.cluster.AwaitStatistics(t)
	for _, bucket := range buckets {
		replicas := 1
		if bucket == bus.SessionBucket {
			replicas = 3
		}
		kv := testnats.CreateKeyValueOn(t, admin, &nats.KeyValueConfig{Bucket: bucket, Storage: nats.FileStorage, Replicas: replicas})
		if bucket == sessionConsumers {
			writeWhenRouted(t, "the admin's put of listener.example-hub in "+bucket, func() error {
				_, err := kv.Put("listener.example-hub", []byte(`{"name":"session-a"}`))
				return err
			})
		}
		if bucket == bus.SessionBucket {
			for index := range entries {
				value := make([]byte, entryBytes)
				_, _ = rand.Read(value)
				key := fmt.Sprintf("ses_%03d", index)
				writeWhenRouted(t, "the admin's put of "+key+" in "+bucket, func() error {
					_, err := kv.Put(key, value)
					return err
				})
			}
		}
	}
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.FileStorage, MaxConsumers: maxConsumers})
}

// writeWhenRouted sends write, one write to a stream that what names (a bucket's stream, or a
// stream the test made itself), until it draws anything but nats.ErrNoStreamResponse, and requires
// that last answer to be nil, so any other error fails the test at once, naming what. Each send
// again is logged with the error that caused it.
//
// A stream's subscription holds the interest a write to its subjects is routed by, and that
// interest reaches the writer's member over the cluster's routes after the stream's create is
// answered. A write through a member that does not hold it yet is answered "no responders", which
// nats.go v1.55.0 sends again twice, 250 ms apart, and then returns as nats.ErrNoStreamResponse.
// For a bucket, testnats.Cluster.AwaitBucket waits for that interest, but it reads each member
// over a connection that carries no credential, which this callout cluster sends to the auth
// service and the auth service refuses, so the write itself is sent again here instead.
//
// Sending the write again is safe: the server answers no-responders only for a publish that no
// stream's subscription matched, so a write that drew it reached no stream and stored nothing,
// and the write lands once.
func writeWhenRouted(t *testing.T, what string, write func() error) {
	t.Helper()
	err := testwait.Until(t, what+" to reach its stream", func() (error, bool) {
		err := write()
		if errors.Is(err, nats.ErrNoStreamResponse) {
			t.Logf("%s reached no stream, so it is sent again: %v", what, err)
			return err, false
		}
		return err, true
	})
	require.NoError(t, err, what)
}

// serverErrors keeps every asynchronous error the server sends a connection.
type serverErrors struct {
	mu    sync.Mutex
	lines []string
}

func (e *serverErrors) handle(_ *nats.Conn, _ *nats.Subscription, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lines = append(e.lines, err.Error())
}

// String is every error the server sent, one a line, for a failure's message: a refused publish
// inside a backup or a restore is named only here.
func (e *serverErrors) String() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.lines, "\n")
}

// seen is whether the server sent an error that contains want.
func (e *serverErrors) seen(want string) bool {
	return e.count(want) > 0
}

// count is how many errors the server sent that contain want.
func (e *serverErrors) count(want string) int {
	e.mu.Lock()
	defer e.mu.Unlock()
	n := 0
	for _, line := range e.lines {
		if strings.Contains(line, want) {
			n++
		}
	}
	return n
}

// operatorConn is the operator's connection as its commands make one: user service and its
// platform token through natscred.Service, the operator's own inbox prefix, the server's
// asynchronous errors kept, and each disconnect and reconnect signalled.
type operatorConn struct {
	*nats.Conn
	errs                      *serverErrors
	disconnected, reconnected chan struct{}
}

// connectOperator connects the operator through reader to the cluster.
func (r *operatorRig) connectOperator(t *testing.T, reader natscred.TokenReader) *operatorConn {
	t.Helper()
	return connectService(t, r.cluster.URL(), reader, natsgrant.OperatorInbox)
}

// connectService connects a service to url through reader as the user service (natscred.Service),
// its inboxes under inbox ("" for nats.go's own).
func connectService(t *testing.T, url string, reader natscred.TokenReader, inbox string) *operatorConn {
	t.Helper()
	option, _ := natscred.Service(reader)
	return connectWith(t, url, option, inbox)
}

// connectWith connects a client to url with option, the credential it presents at each CONNECT,
// its inboxes under inbox ("" for nats.go's own).
func connectWith(t *testing.T, url string, option nats.Option, inbox string) *operatorConn {
	t.Helper()
	o := &operatorConn{errs: &serverErrors{}, disconnected: make(chan struct{}, 16), reconnected: make(chan struct{}, 16)}
	signal := func(ch chan struct{}) {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	options := []nats.Option{option, nats.Timeout(5 * time.Second), nats.ErrorHandler(o.errs.handle),
		nats.MaxReconnects(-1), nats.ReconnectWait(100 * time.Millisecond),
		nats.DisconnectErrHandler(func(*nats.Conn, error) { signal(o.disconnected) }),
		nats.ReconnectHandler(func(*nats.Conn) { signal(o.reconnected) })}
	if inbox != "" {
		options = append(options, nats.CustomInboxPrefix(inbox))
	}
	nc, err := nats.Connect(url, options...)
	require.NoError(t, err, "the service's connection was refused")
	t.Cleanup(nc.Close)
	o.Conn = nc
	return o
}

// drain empties ch.
func drain(ch chan struct{}) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

// reconnect forces a reconnect, so the connection is decided again, and waits for it.
func (o *operatorConn) reconnect(t *testing.T) {
	t.Helper()
	drain(o.reconnected)
	require.NoError(t, o.ForceReconnect())
	select {
	case <-o.reconnected:
	case <-time.After(15 * time.Second):
		t.Fatal("the forced reconnect never reconnected")
	}
	drain(o.disconnected)
}

// apiAnswer is a JetStream API answer, read as far as its error.
type apiAnswer struct {
	Error *struct {
		Code        int    `json:"code"`
		ErrCode     int    `json:"err_code"`
		Description string `json:"description"`
	} `json:"error"`
	raw []byte
}

// answerWait bounds one JetStream request the grant admits. A create of a stream of three copies is
// answered by its first leader once its members elect one, which on a loaded machine comes after
// ten seconds (testnats.jetStreamWait says so): one such create here got no answer within ten.
const answerWait = 30 * time.Second

// requestAnswer sends one request and returns its decoded answer. A caller that can safely retry
// a request after its reply is lost reads the timeout rather than failing here.
func requestAnswer(t *testing.T, nc *nats.Conn, subject string, body any) (apiAnswer, error) {
	t.Helper()
	msg, err := nc.Request(subject, encoded(t, body), answerWait)
	if err != nil {
		return apiAnswer{}, err
	}
	answer := apiAnswer{raw: msg.Data}
	require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s answered %q", subject, msg.Data)
	return answer, nil
}

// answered requires a request on subject to be answered, and returns the answer.
func answered(t *testing.T, nc *nats.Conn, subject string, body any) apiAnswer {
	t.Helper()
	answer, err := requestAnswer(t, nc, subject, body)
	require.NoError(t, err, "%s got no answer", subject)
	return answer
}

// notFoundRetry bounds succeeds's retry of a 10059, "stream not found", for a stream the test made.
// Twice in about ten runs, on this package's three members of nats-server v2.15.1,
// STREAM.MSG.GET.KV_envoy_session_consumers was answered so just after the same stream's
// STREAM.INFO was answered, with no meta leader change logged in the run; nats-server's
// jsMsgGetRequest answers it only from a meta leader with no assignment for the stream, or from
// the stream leader's failed lookup. The cause is not found, so each retry is logged.
const notFoundRetry = 5 * time.Second

// succeeds requires a request on subject to be answered with no error, and returns the answer.
func succeeds(t *testing.T, nc *nats.Conn, subject string, body any) apiAnswer {
	t.Helper()
	answer := answered(t, nc, subject, body)
	for first := time.Now(); answer.Error != nil && answer.Error.ErrCode == 10059 && time.Since(first) < notFoundRetry; {
		t.Logf("%s answered %s; asking again", subject, answer.raw)
		time.Sleep(250 * time.Millisecond)
		answer = answered(t, nc, subject, body)
	}
	require.Nil(t, answer.Error, "%s was refused: %s", subject, answer.raw)
	return answer
}

type streamRequester func(t *testing.T, nc *nats.Conn, subject string, body any) (apiAnswer, error)

// createsStream creates config's named stream with a raw create on subject, sent on nc until the
// cluster answers it (testnats.SendCreate). A create can land while its reply is lost, and the
// same create sent again is answered with the stream it made. Any refusal fails the test at once
// and names it: an answer that carries an error, a name in use with other settings among them,
// and a create nc's grant does not cover, which draws no answer and which the server reports on
// nc. The held operator's grant names the barrier's create and delete and no read of it, so the
// answer alone decides.
func createsStream(t *testing.T, nc *nats.Conn, subject string, config map[string]any) {
	t.Helper()
	createsStreamWith(t, nc, subject, config, requestAnswer)
}

// createsStreamWith is createsStream with the request function the test uses. Its caller can make
// a reply unavailable after the server created the stream, the loss the send again recovers.
func createsStreamWith(t *testing.T, nc *nats.Conn, subject string, config map[string]any, ask streamRequester) {
	t.Helper()
	err := testnats.SendCreate(t, nc, subject, answerWait, []string{subject}, func() error {
		answer, err := ask(t, nc, subject, config)
		if err != nil {
			return err
		}
		if answer.Error != nil {
			return fmt.Errorf("answered %s", answer.raw)
		}
		return nil
	})
	require.NoError(t, err, "%s was refused", subject)
}

// refusedFirst runs call, a call whose request o publishes on subject, with a context of its own,
// and waits for whichever comes first: call's return, or a publish permissions violation naming
// subject that raises the connection's count above what it was before the call. nats-server drops
// a publish it refuses before routing it and answers nothing (client.go,
// processInboundClientMsg), so a refused call would wait for its context alone and fail only at
// the binary's deadline. When the violation comes first, refusedFirst cancels that context and
// waits for call to return. It reports whether the violation came first, with call's error either
// way; call has returned by then, so what it wrote is the caller's to read.
//
// The server's violation names no request, so every write of a subject on a connection goes
// through refusedFirst before a later count of that subject is taken.
func (o *operatorConn) refusedFirst(t *testing.T, subject string, call func(context.Context) error) (bool, error) {
	t.Helper()
	want := `Permissions Violation for Publish to "` + subject + `"`
	before := o.errs.count(want)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	type reading struct {
		returned bool
		err      error
	}
	done := make(chan error, 1)
	go func() { done <- call(ctx) }()
	got := testwait.Until(t, fmt.Sprintf("a publish violation or answer for %s", subject), func() (reading, bool) {
		select {
		case err := <-done:
			return reading{returned: true, err: err}, true
		default:
		}
		return reading{}, o.errs.count(want) > before
	})
	if got.returned {
		return false, got.err
	}
	cancel()
	return true, testwait.Receive(t, fmt.Sprintf("the cancelled call on %s to return", subject), done)
}

// outcome sends one request on subject and waits for its decisive outcome through refusedFirst:
// either a publish permissions violation naming subject, or the request's own return. nats-server
// sends no-responders only for a publish it routed (client.go, processInboundClientMsg), so an
// answer or nats.ErrNoResponders means the grant admitted the write and outcome returns an error
// naming subject and what came. When the violation comes first, refusedFirst cancels the request,
// and outcome requires it to have ended with context.Canceled and no message.
func (o *operatorConn) outcome(t *testing.T, subject string, body any) error {
	t.Helper()
	payload := encoded(t, body)
	var msg *nats.Msg
	refused, err := o.refusedFirst(t, subject, func(ctx context.Context) (err error) {
		msg, err = o.RequestWithContext(ctx, subject, payload)
		return err
	})
	switch {
	case refused && msg == nil && errors.Is(err, context.Canceled):
		return nil
	case msg != nil:
		return fmt.Errorf("%s was answered: %s", subject, msg.Data)
	case errors.Is(err, nats.ErrNoResponders):
		return fmt.Errorf("%s was admitted by the server with no responders (%w)", subject, err)
	default:
		return fmt.Errorf("%s returned %w", subject, err)
	}
}

// refused requires a request on subject to draw this request's own publish permissions violation
// rather than an answer or no-responders, waiting on that violation or answer through outcome.
func (o *operatorConn) refused(t *testing.T, subject string, body any) {
	t.Helper()
	require.NoError(t, o.outcome(t, subject, body))
}

// answers requires call, a JetStream call whose request o publishes on subject, to return with no
// error before the server refuses that publish, waiting on whichever comes first through
// refusedFirst: on the refusal the test fails at once, naming subject and the server's errors,
// rather than at the binary's deadline.
func (o *operatorConn) answers(t *testing.T, subject string, call func(context.Context) error) {
	t.Helper()
	refused, err := o.refusedFirst(t, subject, call)
	require.False(t, refused, "the server refused the publish on %s: %s", subject, o.errs)
	require.NoError(t, err, "%s", subject)
}

// encoded is body as a request's payload: nil for none, bytes as they are, anything else as JSON.
func encoded(t *testing.T, body any) []byte {
	t.Helper()
	switch body := body.(type) {
	case nil:
		return nil
	case []byte:
		return body
	}
	raw, err := json.Marshal(body)
	require.NoError(t, err)
	return raw
}

// streamConfig is stream's configuration as its info answers it, for an update of it.
func streamConfig(t *testing.T, nc *nats.Conn, stream string) map[string]any {
	t.Helper()
	var info struct {
		Config map[string]any `json:"config"`
	}
	require.NoError(t, json.Unmarshal(succeeds(t, nc, "$JS.API.STREAM.INFO."+stream, nil).raw, &info))
	return info.Config
}

// protectedKey is a key of envoy_sessions, a protected bucket, that the admin puts, and which no
// write outside a hold may change.
type protectedKey struct {
	subject  string
	sequence uint64
	value    string
}

// putProtectedKey puts key in envoy_sessions as the admin and reads back where it is stored.
func putProtectedKey(t *testing.T, js nats.JetStreamContext, key string) protectedKey {
	t.Helper()
	kv, err := js.KeyValue(bus.SessionBucket)
	require.NoError(t, err)
	var sequence uint64
	writeWhenRouted(t, "the admin's put of "+key+" in "+bus.SessionBucket, func() error {
		var err error
		sequence, err = kv.Put(key, []byte("put by the admin"))
		return err
	})
	return protectedKey{subject: "$KV." + bus.SessionBucket + "." + key, sequence: sequence, value: "put by the admin"}
}

// checkUnchanged reads the key's last stored message once and, where it is not the admin's put,
// fails the test naming the key and what was stored over it, going on, so a test checking two keys
// names both. Its caller reads the key once no write can reach it, because each write that could,
// or the create of the stream that would carry it there, has had its outcome (outcome).
func (k protectedKey) checkUnchanged(t *testing.T, js nats.JetStreamContext) {
	t.Helper()
	msg, err := js.GetLastMsg(kvBucket(bus.SessionBucket), k.subject)
	require.NoError(t, err, "read %s", k.subject)
	if msg.Sequence != k.sequence || string(msg.Data) != k.value {
		t.Errorf("the protected key %s was written: sequence %d (%q) became sequence %d (%q, headers %v)",
			k.subject, k.sequence, k.value, msg.Sequence, msg.Data, msg.Header)
	}
}

// staticUserEntry is one nkey user of a lone server's configuration, holding exactly grant.
func staticUserEntry(nkey string, grant natsgrant.Permissions) string {
	quoted := func(subjects []string) string {
		out := make([]string, len(subjects))
		for index, subject := range subjects {
			out[index] = fmt.Sprintf("%q", subject)
		}
		return strings.Join(out, ", ")
	}
	return fmt.Sprintf("{ nkey: %q, permissions: { publish: { allow: [%s] }, subscribe: { allow: [%s] } } }",
		nkey, quoted(grant.Publish), quoted(grant.Subscribe))
}

// storedMessage is one message as the server stores it, read back with STREAM.MSG.GET.
type storedMessage struct {
	Subject string    `json:"subject"`
	Seq     uint64    `json:"seq"`
	Header  []byte    `json:"hdrs"`
	Data    []byte    `json:"data"`
	Time    time.Time `json:"time"`
}

// storedMessages is every message stream stores, in sequence order, read through nc one sequence
// at a time, a sequence the server no longer stores (10037) left out.
func storedMessages(t *testing.T, nc *nats.Conn, stream string) []storedMessage {
	t.Helper()
	var info struct {
		State struct {
			FirstSeq uint64 `json:"first_seq"`
			LastSeq  uint64 `json:"last_seq"`
		} `json:"state"`
	}
	require.NoError(t, json.Unmarshal(succeeds(t, nc, "$JS.API.STREAM.INFO."+stream, nil).raw, &info))
	var messages []storedMessage
	for seq := max(info.State.FirstSeq, 1); seq <= info.State.LastSeq; seq++ {
		answer := answered(t, nc, "$JS.API.STREAM.MSG.GET."+stream, map[string]uint64{"seq": seq})
		if answer.Error != nil {
			require.Equal(t, 10037, answer.Error.ErrCode, "%s sequence %d: %s", stream, seq, answer.raw)
			continue
		}
		var got struct {
			Message storedMessage `json:"message"`
		}
		require.NoError(t, json.Unmarshal(answer.raw, &got))
		messages = append(messages, got.Message)
	}
	return messages
}

// mapped is each of in through f.
func mapped(in []string, f func(string) string) []string {
	out := make([]string, len(in))
	for index, each := range in {
		out[index] = f(each)
	}
	return out
}

// startCalloutCluster starts three members of a cluster behind the auth service on keys
// (testnats.StartClusterWithCallout), beside the admin static user adminKey, which publishes and
// subscribes every subject. On a failure it prints each member's log lines that name a leader.
func startCalloutCluster(t *testing.T, keys testnats.CalloutKeys, adminKey string) *testnats.Cluster {
	t.Helper()
	cluster := testnats.StartClusterWithCallout(t, 3, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		// A JetStream answer that names a stream missing which exists comes from a meta leader that
		// has not applied the stream's assignment yet: each member's leader changes say whether one
		// came during the test.
		for i, server := range cluster.Servers {
			for _, line := range strings.Split(server.Log(), "\n") {
				if strings.Contains(line, "leader") {
					t.Logf("member %s: %s", cluster.Name(i), line)
				}
			}
		}
	})
	return cluster
}

// newOperatorRigSigned is newOperatorRig with signer the operator's key its rows are signed with.
func newOperatorRigSigned(t *testing.T, read func(context.Context) (natshold.Reading, bool, error), signer holdSigner, sessions ...*session) *operatorRig {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	r := &operatorRig{keys: keys, adminSeed: adminSeed, signer: signer, hold: &holdStub{}, decisions: newDecisionLog(), registry: metrics.New()}
	r.cluster = startCalloutCluster(t, keys, adminKey)
	if read == nil {
		read = r.hold.read
	}
	metrics := NewMetrics(r.registry)
	deps := Deps{Introspect: introspector(sessions...), ServiceToken: readUnsignedToken, Metrics: metrics,
		Hold: NewHoldView(read, signer.HoldKeys, nil, metrics)}
	r.service = startReplica(t, r.cluster, keys, holdServices, deps, r.decisions.wrap(Decide))
	return r
}
