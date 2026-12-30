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

func startReplica(t *testing.T, urls []string, withoutInterest func(string) []string, keys testnats.CalloutKeys, deps Deps, decide DecideFunc) {
	t.Helper()
	settings := serviceSettings(t, urls[0], keys)
	settings.URLs = urls
	settings.Services = holdServices
	startServiceWith(t, settings, deps, decide)
	testwait.Until(t, "every running member to hold interest in "+authSubject, func() ([]string, bool) {
		without := withoutInterest(authSubject)
		return without, len(without) == 0
	})
}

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

type tokenLives struct {
	account string
	mu      sync.Mutex
	lives   []time.Duration
	reads   int
	armed   time.Duration
	tokens  []issuedToken
}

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

func (r *tokenLives) arm(life time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.armed = life
}

func (r *tokenLives) disarm() { r.arm(0) }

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

func hourLong(account string) *tokenLives {
	return &tokenLives{account: account, lives: []time.Duration{time.Hour}}
}

type decided struct {
	Decision
	done  time.Time
	token string
}

type decisionLog struct {
	mu     sync.Mutex
	byName map[string][]decided
}

func newDecisionLog() *decisionLog { return &decisionLog{byName: map[string][]decided{}} }

func (l *decisionLog) wrap(decide DecideFunc) DecideFunc {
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

func (l *decisionLog) count(name string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.byName[name])
}

func (l *decisionLog) after(t *testing.T, name string, n int) decided {
	t.Helper()
	return testwait.Until(t, "a decision admitting "+name, func() (decided, bool) {
		l.mu.Lock()
		defer l.mu.Unlock()
		if len(l.byName[name]) <= n {
			return decided{}, false
		}
		return l.byName[name][len(l.byName[name])-1], true
	})
}

func requireOperatorDecision(t *testing.T, d decided, phase natsgrant.OperatorPhase) {
	t.Helper()
	require.Equal(t, noTagOperatorGrant(t, phase), d.Grant, "the operator was not answered with %s's grant", phase)
	require.False(t, d.Expires.After(d.done.Add(10*time.Minute)),
		"the operator's user expires %s after its decision, past 10 minutes", d.Expires.Sub(d.done))
}

var operatorName = "operator/" + operatorAccount

type operatorAdmission struct {
	urls      []string
	url       string
	decisions *decisionLog
	registry  *metrics.Registry
	listens   atomic.Int64
}

type operatorRig struct {
	*operatorAdmission
	cluster   *testnats.Cluster
	adminSeed string
	signer    holdSigner
	hold      *holdStub
	gen       uint64
}

func newOperatorRig(t *testing.T, read func(context.Context) (natshold.Reading, bool, error), sessions ...*session) *operatorRig {
	t.Helper()
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	cluster := startCalloutCluster(t, keys, adminKey)
	signer := newHoldSigner(t)
	hold := &holdStub{}
	if read == nil {
		read = hold.read
	}
	admission := startOperatorAdmission(t, cluster.URLs(), cluster.WithoutInterest, keys, read, signer, sessions...)
	return &operatorRig{operatorAdmission: admission, cluster: cluster, adminSeed: adminSeed, signer: signer, hold: hold}
}

func (r *operatorRig) setPhase(t *testing.T, phase natsgrant.OperatorPhase) {
	t.Helper()
	r.gen++
	r.hold.set(rowOf(r.signer.reading(t, r.gen, phase, "hold-1")))
}

func (r *operatorAdmission) listen(t *testing.T) error { return r.connectOnce(t, listenerAccount) }

func (r *operatorAdmission) operate(t *testing.T) error { return r.connectOnce(t, operatorAccount) }

func (r *operatorAdmission) connectOnce(t *testing.T, account string) error {
	member := r.urls[int(r.listens.Add(1))%len(r.urls)]
	nc, err := nats.Connect(member, nats.UserInfo(natscred.ServiceUser, unsignedServiceToken(account, time.Hour)),
		nats.NoReconnect(), nats.Timeout(testwait.UntilGiveUp(t)))
	if err == nil {
		nc.Close()
	}
	return err
}

func (r *operatorRig) admin(t *testing.T) (*nats.Conn, nats.JetStreamContext) {
	t.Helper()
	nc, err := testnats.ConnectSeed(t, r.cluster.URL(), r.adminSeed)
	require.NoError(t, err)
	t.Cleanup(nc.Close)
	js, err := nc.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	testnats.AwaitJetStream(t, nc)
	return nc, js
}

func kvBucket(bucket string) string { return "KV_" + bucket }

var (
	copiedBuckets       = []string{bus.InterestBucket, bus.RoleClaimBucket, bus.SessionBucket, bus.KnownSessionBucket, bus.CIStateBucket}
	sessionConsumers    = "envoy_session_consumers"
	otherProtected      = []string{bus.LegionAgentBucket, bus.MergeStateBucket, bus.DPoPProofBucket, bus.WebhookRedeliveryBucket}
	retiredHoldBucketKV = "$KV.envoy_maintenance.hold"
)

var rigBuckets = slices.Concat(copiedBuckets, []string{sessionConsumers}, otherProtected)

func (r *operatorRig) makeStreams(t *testing.T, entries, entryBytes, maxConsumers int) nats.JetStreamContext {
	t.Helper()
	admin, js := r.admin(t)
	for _, bucket := range rigBuckets {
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
	return js
}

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

type serverErrors struct {
	mu    sync.Mutex
	lines []string
}

func (e *serverErrors) handle(_ *nats.Conn, _ *nats.Subscription, err error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.lines = append(e.lines, err.Error())
}

func (e *serverErrors) String() string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return strings.Join(e.lines, "\n")
}

func (e *serverErrors) seen(want string) bool {
	return e.count(want) > 0
}

func (e *serverErrors) await(t *testing.T, want string) {
	t.Helper()
	testwait.Until(t, want, func() (string, bool) { return e.String(), e.seen(want) })
}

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

type operatorConn struct {
	*nats.Conn
	errs                      *serverErrors
	disconnected, reconnected chan struct{}
}

func (r *operatorAdmission) connectOperator(t *testing.T, reader natscred.TokenReader) *operatorConn {
	t.Helper()
	return connectService(t, r.url, reader, natsgrant.OperatorInbox)
}

func connectService(t *testing.T, url string, reader natscred.TokenReader, inbox string) *operatorConn {
	t.Helper()
	option, _ := natscred.Service(reader)
	return connectWith(t, url, option, inbox)
}

func connectWith(t *testing.T, url string, option nats.Option, inbox string) *operatorConn {
	t.Helper()
	o := &operatorConn{errs: &serverErrors{}, disconnected: make(chan struct{}, 16), reconnected: make(chan struct{}, 16)}
	signal := func(ch chan struct{}) {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	options := []nats.Option{option, nats.Timeout(testwait.UntilGiveUp(t)), nats.ErrorHandler(o.errs.handle),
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

func drain(ch chan struct{}) {
	for {
		select {
		case <-ch:
		default:
			return
		}
	}
}

func (o *operatorConn) reconnect(t *testing.T) {
	t.Helper()
	drain(o.reconnected)
	require.NoError(t, o.ForceReconnect())
	testwait.Receive(t, "the forced reconnect to reconnect", o.reconnected)
	drain(o.disconnected)
}

type apiAnswer struct {
	Error *struct {
		Code        int    `json:"code"`
		ErrCode     int    `json:"err_code"`
		Description string `json:"description"`
	} `json:"error"`
	raw []byte
}

const createResend = 30 * time.Second

const pollAsk = 10 * time.Second

func requestAnswer(ctx context.Context, t *testing.T, nc *nats.Conn, subject string, body any) (apiAnswer, error) {
	t.Helper()
	msg, err := nc.RequestWithContext(ctx, subject, encoded(t, body))
	if err != nil {
		return apiAnswer{}, err
	}
	answer := apiAnswer{raw: msg.Data}
	require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s answered %q", subject, msg.Data)
	return answer, nil
}

func answered(t *testing.T, nc *nats.Conn, subject string, body any) apiAnswer {
	t.Helper()
	answer, err := requestAnswer(testwait.Context(t), t, nc, subject, body)
	require.NoError(t, err, "%s got no answer", subject)
	return answer
}

func succeeds(t *testing.T, nc *nats.Conn, subject string, body any) apiAnswer {
	t.Helper()
	var answer apiAnswer
	testwait.UntilPolling(t, 250*time.Millisecond, subject+" to find its stream", func() (string, bool) {
		answer = answered(t, nc, subject, body)
		if answer.Error != nil && answer.Error.ErrCode == 10059 {
			t.Logf("%s answered %s; asking again", subject, answer.raw)
			return string(answer.raw), false
		}
		return string(answer.raw), true
	})
	require.Nil(t, answer.Error, "%s was refused: %s", subject, answer.raw)
	return answer
}

func createsStream(t *testing.T, nc *nats.Conn, subject string, config map[string]any) {
	t.Helper()
	err := testnats.SendCreate(t, nc, subject, createResend, []string{subject}, func() error {
		ctx, cancel := context.WithTimeout(t.Context(), createResend)
		defer cancel()
		answer, err := requestAnswer(ctx, t, nc, subject, config)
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

func (o *operatorConn) refused(t *testing.T, subject string, body any) {
	t.Helper()
	require.NoError(t, o.outcome(t, subject, body))
}

func (o *operatorConn) answers(t *testing.T, subject string, call func(context.Context) error) {
	t.Helper()
	refused, err := o.refusedFirst(t, subject, call)
	require.False(t, refused, "the server refused the publish on %s: %s", subject, o.errs)
	require.NoError(t, err, "%s", subject)
}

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

func streamConfig(t *testing.T, nc *nats.Conn, stream string) map[string]any {
	t.Helper()
	var info struct {
		Config map[string]any `json:"config"`
	}
	require.NoError(t, json.Unmarshal(succeeds(t, nc, "$JS.API.STREAM.INFO."+stream, nil).raw, &info))
	return info.Config
}

type protectedKey struct {
	subject  string
	sequence uint64
	value    string
}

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

func (k protectedKey) checkUnchanged(t *testing.T, js nats.JetStreamContext) {
	t.Helper()
	msg, err := js.GetLastMsg(kvBucket(bus.SessionBucket), k.subject)
	require.NoError(t, err, "read %s", k.subject)
	if msg.Sequence != k.sequence || string(msg.Data) != k.value {
		t.Errorf("the protected key %s was written: sequence %d (%q) became sequence %d (%q, headers %v)",
			k.subject, k.sequence, k.value, msg.Sequence, msg.Data, msg.Header)
	}
}

type storedMessage struct {
	Subject string    `json:"subject"`
	Seq     uint64    `json:"seq"`
	Header  []byte    `json:"hdrs"`
	Data    []byte    `json:"data"`
	Time    time.Time `json:"time"`
}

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

func mapped(in []string, f func(string) string) []string {
	out := make([]string, len(in))
	for index, each := range in {
		out[index] = f(each)
	}
	return out
}

func startCalloutCluster(t *testing.T, keys testnats.CalloutKeys, adminKey string) *testnats.Cluster {
	t.Helper()
	cluster := testnats.StartClusterWithCallout(t, 3, keys, testnats.StaticUser{NKey: adminKey, Publish: []string{">"}, Subscribe: []string{">"}})
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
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

func startOperatorAdmission(t *testing.T, urls []string, withoutInterest func(string) []string, keys testnats.CalloutKeys, read func(context.Context) (natshold.Reading, bool, error), signer holdSigner, sessions ...*session) *operatorAdmission {
	t.Helper()
	r := &operatorAdmission{urls: urls, url: strings.Join(urls, ","), decisions: newDecisionLog(), registry: metrics.New()}
	metrics := NewMetrics(r.registry)
	// The rig's broker reads the hold row and, as one whose hub's programs read their streams and
	// make none (BROKER_NATS_STREAMS_OPERATOR_MADE on), answers every other client but a topology
	// service without a stream call.
	deps := Deps{Introspect: introspector(sessions...), ServiceToken: readUnsignedToken, Metrics: metrics,
		Hold: NewHoldView(read, signer.HoldKeys, nil, metrics), StreamsOperatorMade: true}
	startReplica(t, urls, withoutInterest, keys, deps, r.decisions.wrap(Decide))
	return r
}
