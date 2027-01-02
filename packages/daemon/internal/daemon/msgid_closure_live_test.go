package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/envoy/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testbuild"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testenvoy"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testnats"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const (
	msgidEnforce = "enforce"
	msgidObserve = "observe"
)

type msgidCaller string

const (
	msgidSharedBearer msgidCaller = "shared_bearer"
	msgidNoIdentity   msgidCaller = "no_identity"
)

type msgidFamily string

const (
	msgidOutbox    msgidFamily = "outbox"
	msgidUpdateAsk msgidFamily = "update_ask"
)

func msgidCases(t *testing.T, each func(t *testing.T, family msgidFamily, caller msgidCaller)) {
	for _, family := range []msgidFamily{msgidOutbox, msgidUpdateAsk} {
		t.Run(string(family), func(t *testing.T) {
			t.Parallel()
			for _, caller := range []msgidCaller{msgidSharedBearer, msgidNoIdentity} {
				t.Run(string(caller), func(t *testing.T) {
					t.Parallel()
					each(t, family, caller)
				})
			}
		})
	}
}

// TestMsgIDClosureControlFirstCallerWins is the control: with the strict refusal absent on one
// listener, another caller who gives the exact inputs of a daemon publish stores first, and the
// daemon's own publish through the other listener on the same stream is answered as a duplicate of
// that caller's copy (the listener's record of the publish names it) and adds no frame to the
// server: the stream keeps the first caller's copy, at its sequence, and no second copy under any
// key.
func TestMsgIDClosureControlFirstCallerWins(t *testing.T) {
	t.Parallel()
	msgidCases(t, func(t *testing.T, family msgidFamily, caller msgidCaller) {
		r := newMsgidRig(t)
		permissive := r.listener(msgidObserve, caller)
		fixed := r.listener(msgidEnforce, caller)
		send := r.send(family, 1)
		daemonOutbox := r.queue(send)
		r.holdRole(permissive, send.role)
		held := daemonOutbox.claim(time.Now())

		if _, err := r.caller(permissive, caller).Publish(t.Context(), send.topic, send.message, send.payload, send.key); err != nil {
			t.Fatalf("the %s publish of %s through the permissive listener: %v; want it stored, as the attack the refusal closes", caller, send.key, err)
		}
		firstRequest := lastPublish(t, permissive.front.exchanges())
		step := fmt.Sprintf("the %s publish of %s through the permissive listener", caller, send.key)
		first := r.forwardOf(t, step, r.added(t, step), firstRequest, send.forward)
		answered := len(fixed.front.exchanges())
		daemonErr := daemonOutbox.run(held, fixed)
		daemon := fixed.front.exchanges()[answered:]
		if daemonErr != nil || len(daemon) == 0 || daemon[len(daemon)-1].credential != "dpop" || !daemon[len(daemon)-1].duplicateAnswer() {
			t.Fatalf("the daemon's run of its %s row through the enforcing listener returned %v, exchanges %+v; the control expects a DPoP publish answered 200 as a duplicate", family, daemonErr, daemon)
		}
		if sent := publishes(daemon); len(sent) != 1 {
			t.Errorf("the daemon's run made %d publish requests through the enforcing listener's front, want one: %+v", len(sent), sent)
		}
		if daemonRequest := lastPublish(t, daemon); !bytes.Equal(daemonRequest, firstRequest) {
			t.Errorf("the daemon's run sent %s and the first caller sent %s: the control needs the first caller to send the daemon's exact request", daemonRequest, firstRequest)
		}
		r.answersCopy(t, "the daemon's run", daemon[len(daemon)-1], first, true)
		if named := fixed.daemonAnswerCopy(t, 0); named != first.eventID {
			t.Errorf("the enforcing listener's record of the daemon's publish names the copy %q, want the first caller's copy %s at sequence %d", named, first.eventID, first.seq)
		}
		r.addedNone(t, fmt.Sprintf("the daemon's run of its %s row", family))
		if !t.Failed() {
			t.Logf("control holds: %s stored %s first as %v; the daemon's publish was answered as a duplicate of that copy and added no frame to the server", caller, send.key, first)
		}
	})
}

// TestMsgIDClosureRefusedCallersLeaveNoFrame: on the listener with the strict refusal, the same
// calls, with the daemon's exact inputs not kept and kept, get the reserved-key refusal and add no
// frame to the server; publishes of the same caller under an ordinary key, not kept and kept, still
// store; and the verified daemon then stores one copy, not as a duplicate, with one publish request
// that the listener records as its one accepted publish, and adds no other frame.
func TestMsgIDClosureRefusedCallersLeaveNoFrame(t *testing.T) {
	t.Parallel()
	msgidCases(t, func(t *testing.T, family msgidFamily, caller msgidCaller) {
		r := newMsgidRig(t)
		fixed := r.listener(msgidEnforce, caller)
		r.listener(msgidObserve, caller)
		send := r.send(family, 1)
		daemonOutbox := r.queue(send)
		r.holdRole(fixed, send.role)
		held := daemonOutbox.claim(time.Now())

		refusedRequest := r.refused(t, fixed, caller, send, "before the daemon's run")
		r.ordinary(t, fixed, caller, send.topic, false, "before the daemon's run")
		r.ordinary(t, fixed, caller, send.topic, true, "before the daemon's run")
		r.ordinaryWithoutSession(t, fixed, caller, send.topic, "before the daemon's run")

		seen := len(fixed.front.exchanges())
		if err := daemonOutbox.run(held, fixed); err != nil {
			t.Fatalf("the daemon's run of its %s row with the key %s: %v, want it stored", family, send.key, err)
		}
		daemon := fixed.front.exchanges()[seen:]
		if len(daemon) == 0 || daemon[len(daemon)-1].credential != "dpop" || !daemon[len(daemon)-1].storedAnswer() {
			t.Fatalf("the daemon's publish exchanges %+v, want a DPoP publish answered 200 with a publish answer, not as a duplicate", daemon)
		}
		if sent := publishes(daemon); len(sent) != 1 {
			t.Errorf("the daemon's run made %d publish requests through the listener's front, want one: %+v", len(sent), sent)
		}
		daemonRequest := lastPublish(t, daemon)
		if !bytes.Equal(refusedRequest, daemonRequest) {
			t.Errorf("the refused %s publish sent %s and the daemon's run sent %s: the refusal is shown only for the daemon's exact request", caller, refusedRequest, daemonRequest)
		}
		step := fmt.Sprintf("the daemon's run of its %s row", family)
		stored := r.forwardOf(t, step, r.added(t, step), daemonRequest, send.forward)
		r.answersCopy(t, step, daemon[len(daemon)-1], stored, false)
		if named := fixed.daemonAnswerCopy(t, 0); named != stored.eventID {
			t.Errorf("the listener's record of the daemon's publish names the copy %q, want the copy it stored, %s at sequence %d", named, stored.eventID, stored.seq)
		}
		r.addedNone(t, "the wait for the listener's record of the daemon's publish")
	})
}

// TestMsgIDClosureRestartAcksOriginalSequence: the daemon's outbox runs a row, the listener stores
// it and answers it with success, and that answer is lost; this happens to two rows, the second to
// another issue's merger. Each row then runs again: the second through the same listener process,
// and the first after a restart through a fresh listener process, which no earlier answer of that
// send reached. Each retry sends its first run's bytes, to its target under its key, in one publish;
// the answer the daemon gets is a duplicate, and the listener's record of that answer names the
// original copy; and the retry adds no frame to the server, which keeps the original copy at its
// sequence, unchanged, and no second copy under any key. The same listener process must answer its
// retry from its own memory of the forward it stored (the key and the sequence JetStream
// acknowledged), reading the copy at that sequence, with no publish to JetStream; the fresh process
// has no such memory, so it must forward the retry once, and JetStream answers it as a duplicate of
// the copy at its sequence. The listener's log line of each settled send tells the two apart. A
// caller refused before the restarted run with the daemon's exact inputs, not kept and kept, adds
// no frame, while its publishes under an ordinary key still store.
func TestMsgIDClosureRestartAcksOriginalSequence(t *testing.T) {
	t.Parallel()
	msgidCases(t, func(t *testing.T, family msgidFamily, caller msgidCaller) {
		r := newMsgidRig(t)
		send := r.send(family, 1)
		daemonOutbox := r.queue(send)
		next := r.send(family, 2)
		nextOutbox := r.queue(next)

		first := r.listener(msgidEnforce, caller)
		r.holdRole(first, send.role)
		r.holdAlso(first, next.role)
		first.front.dropAnswers.Store(true)
		now := time.Now()
		held := daemonOutbox.claim(now)
		sent, stored := r.lostRun(t, daemonOutbox, held, first, send, fmt.Sprintf("the daemon's first run of its %s row", family))
		nextHeld := nextOutbox.claim(now)
		nextSent, nextStored := r.lostRun(t, nextOutbox, nextHeld, first, next, fmt.Sprintf("the daemon's first run of its next %s row", family))

		first.front.dropAnswers.Store(false)
		r.retry(t, nextOutbox, now.Add(2*time.Minute), first, next, nextSent, nextStored, msgidFromMemory,
			fmt.Sprintf("the run of the next %s row again through the same listener", family))

		fresh := r.listener(msgidEnforce, caller)
		if between := r.refused(t, fresh, caller, send, "between the runs"); !bytes.Equal(between, sent) {
			t.Errorf("the %s publish between the runs sent %s and the daemon's first run sent %s: the refusal is shown only for the daemon's exact request", caller, between, sent)
		}
		r.ordinary(t, fresh, caller, send.topic, false, "between the runs")
		r.ordinary(t, fresh, caller, send.topic, true, "between the runs")
		r.retry(t, daemonOutbox, now.Add(2*time.Minute), fresh, send, sent, stored, msgidThroughJetStream,
			fmt.Sprintf("the restarted run of the %s row through a fresh listener", family))
	})
}

type msgidRig struct {
	t         *testing.T
	broker    *ciphertest.Rig
	natsURL   string
	js        jetstream.JetStream
	account   string
	binary    string
	client    *cipherclient.Client
	project   string
	holder    string
	pool      *store.Pool
	listeners int
	accounted []msgidCopy
}

func newMsgidRig(t *testing.T) *msgidRig {
	t.Helper()
	r := &msgidRig{t: t, broker: newBrokerRig(t), binary: testbuild.EnvoyBinary(t, "./cmd/listener")}
	_, r.natsURL = testnats.StartInProcess(t)
	testbuild.ProvisionFixtureBuckets(t, r.natsURL)
	conn := testnats.Connect(t, r.natsURL)
	t.Cleanup(conn.Close)
	var err error
	if r.js, err = jetstream.New(conn); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	r.account = filepath.Join(dir, "listener-account-token")
	subject := filepath.Join(dir, "daemon-exchange-token")
	for path, token := range map[string]string{
		r.account: r.broker.ListenerToken,
		subject:   r.broker.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, "msgid-daemon-pod"),
	} {
		if err := os.WriteFile(path, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cfg := config.Config{Project: ciphertest.ExchangeProject, DispatchTokenBroker: true}
	if r.project, err = claim.ProjectToken(cfg.Project); err != nil {
		t.Fatal(err)
	}
	if r.client, _, err = daemonBrokerClient(cfg, brokerReason(cfg), getenvOf(map[string]string{
		cipherclient.BrokerURLVar: r.broker.URL, cipherclient.IdentityVar: cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: subject,
	}), quietLogger()); err != nil {
		t.Fatalf("the daemon's broker client: %v", err)
	}
	dsn := testDSN(t)
	st := openTestStore(t, config.Config{PostgresDSN: dsn})
	migrateTestStore(t, t.Context(), dsn, st)
	r.pool = st.Pool()
	r.accounted = r.frames(t)
	return r
}

type msgidListener struct {
	front    *msgidFront
	listener *testenvoy.Listener
	bearer   string
}

func (r *msgidRig) listener(policy string, caller msgidCaller) *msgidListener {
	r.t.Helper()
	front := newMsgidFront(r.t)
	env := []string{
		"ENVOY_AGENT_SECRETS_URL=" + r.broker.URL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + r.account,
		"ENVOY_PUBLIC_URL=" + front.URL,
		"ENVOY_LEGION_KEY_POLICY=" + policy,
	}
	if caller == msgidNoIdentity {
		env = append(env, "ENVOY_API_TOKEN=")
	}
	r.listeners++
	machine := fmt.Sprintf("msgid-%s-%d", policy, r.listeners)
	l := testenvoy.Start(r.t, r.binary, r.natsURL, testenvoy.Options{MachineID: machine, Env: env})
	target, err := url.Parse(l.BaseURL())
	if err != nil {
		r.t.Fatal(err)
	}
	front.target.Store(target)
	r.t.Cleanup(func() {
		if r.t.Failed() {
			r.t.Logf("the %s listener's output:\n%s", machine, l.Output())
		}
	})
	r.listenerReady(machine)
	bearer := l.Token()
	if caller == msgidNoIdentity {
		bearer = ""
	}
	return &msgidListener{front: front, listener: l, bearer: bearer}
}

func (r *msgidRig) holdRole(through *msgidListener, role string) {
	r.t.Helper()
	session := msgidHolder
	conn := testnats.Connect(r.t, r.natsURL)
	r.t.Cleanup(conn.Close)
	reply := func(msg *nats.Msg, word string) {
		if err := conn.Publish(msg.Reply, []byte(word)); err == nil {
			_ = conn.Flush()
		}
	}
	if _, err := conn.Subscribe(idleRigDeliverSubjectPrefix+session, func(msg *nats.Msg) {
		if msg.Reply == "" {
			return
		}
		if msg.Header.Get(idleRigProbeHeader) != "1" {
			reply(msg, idleRigRelayReceived)
		}
		reply(msg, idleRigRelayDone)
	}); err != nil {
		r.t.Fatalf("subscribe to the relay subject of %s: %v", session, err)
	}
	if err := conn.Flush(); err != nil {
		r.t.Fatalf("flush the subscription of %s: %v", session, err)
	}
	status, body := through.call(r.t, "/v1/interests/subscribe", map[string]any{
		"session_id": session, "dir": "/legion/workspaces/msgid-pod", "topics": []string{},
		"host": "127.0.0.1", "title": role, "self_subscribed": true, "capabilities": []string{"prompt_async"},
		"plugin": "msgid-closure", "plugin_version": "0",
		"delivery": map[string]any{"consumer": true, "epoch": fmt.Sprintf("msgid-closure-%d-%d", os.Getpid(), time.Now().UnixNano())},
	})
	var answer struct {
		Delivery *struct {
			Mode    string `json:"mode"`
			Subject string `json:"subject"`
		} `json:"delivery"`
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil || status != http.StatusOK || answer.Delivery == nil ||
		answer.Delivery.Mode != idleRigDeliveryConsumer || answer.Delivery.Subject != idleRigDeliverSubjectPrefix+session {
		r.t.Fatalf("the listener's registration of %s answered %d %s, want its own consumer relayed on %s", session, status, body, idleRigDeliverSubjectPrefix+session)
	}
	if status, body := through.call(r.t, "/v1/roles/set", map[string]any{"role": role, "session_id": session}); status != http.StatusOK {
		r.t.Fatalf("the listener's claim of the role %s by %s answered %d %s, want 200", role, session, status, body)
	}
	r.holder = session
	r.addedNone(r.t, fmt.Sprintf("the registration of the holder %s and its claim of %s", session, role))
}

func (r *msgidRig) holdAlso(through *msgidListener, role string) {
	r.t.Helper()
	if status, body := through.call(r.t, "/v1/roles/set", map[string]any{"role": role, "session_id": r.holder}); status != http.StatusOK {
		r.t.Fatalf("the listener's claim of the role %s by %s answered %d %s, want 200", role, r.holder, status, body)
	}
	r.addedNone(r.t, fmt.Sprintf("the claim of %s by the holder %s", role, r.holder))
}

func (l *msgidListener) call(t *testing.T, path string, body map[string]any) (int, string) {
	t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, l.listener.BaseURL()+path, bytes.NewReader(encoded))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if l.bearer != "" {
		request.Header.Set("Authorization", "Bearer "+l.bearer)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("POST %s: %v", path, err)
	}
	defer response.Body.Close()
	read, err := io.ReadAll(io.LimitReader(response.Body, 1<<20))
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, string(read)
}

func (r *msgidRig) daemon(through *msgidListener) *notify.HTTPPublisher {
	return listenerCredential{
		transport:     cipherclient.NewTokenTransport(r.client, http.DefaultTransport),
		sourceSession: dispatch.DaemonSession(ciphertest.ExchangeProject),
	}.publisher(through.front.URL)
}

func (r *msgidRig) caller(through *msgidListener, caller msgidCaller) *notify.HTTPPublisher {
	return r.callerAs(through, caller, dispatch.DaemonSession(ciphertest.ExchangeProject))
}

func (r *msgidRig) callerAs(through *msgidListener, caller msgidCaller, session string) *notify.HTTPPublisher {
	transport := http.RoundTripper(http.DefaultTransport)
	if caller == msgidSharedBearer {
		transport = msgidBearer{token: through.listener.Token(), next: http.DefaultTransport}
	}
	return notify.NewWithTransport(through.front.URL, transport, session)
}

type msgidBearer struct {
	token string
	next  http.RoundTripper
}

func (b msgidBearer) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(request)
}

type msgidSend struct {
	family                           msgidFamily
	row                              int64
	issue, topic, message, key, role string
	token                            claim.Token
	record                           record.OutboxPayload
	payload                          any
	forward                          msgidForward
}

var msgidRound = supervise.PodRound("msgid-pod")

var msgidQueuedAt = time.Date(2026, time.December, 29, 0, 0, 0, 0, time.UTC)

const (
	msgidHolder        = "ses-msgid-holder"
	msgidHolderSubject = "notifications.agent.ses-msgid-holder"
)

type msgidForward struct {
	request, key, msgID string
	message, payload    string
}

var msgidRows = map[msgidFamily][2]msgidForward{
	msgidOutbox: {
		{request: "legion-outbox:1:1798502400000000", key: "envoy.role.forward.legion-outbox:1:1798502400000000",
			msgID: "envoy.role.forward.legion-outbox:1:1798502400000000#5f9380eb35b128fde51674f85f2b4a57ce1b28c62f5b1db19d042e656749dd44:notifications.agent.ses-msgid-holder"},
		{request: "legion-outbox:2:1798502400000000", key: "envoy.role.forward.legion-outbox:2:1798502400000000",
			msgID: "envoy.role.forward.legion-outbox:2:1798502400000000#1e8fab852c995cae2378350dd46c9b9cb934991e5fba0528f23d7c52af6a68ec:notifications.agent.ses-msgid-holder"},
	},
	msgidUpdateAsk: {
		{request: "legion-update-ask:legion-example-example-1-merger:1:1798502400000000",
			key:   "envoy.role.forward.legion-update-ask:legion-example-example-1-merger:1:1798502400000000",
			msgID: "envoy.role.forward.legion-update-ask:legion-example-example-1-merger:1:1798502400000000:notifications.agent.ses-msgid-holder"},
		{request: "legion-update-ask:legion-example-example-2-merger:2:1798502400000000",
			key:   "envoy.role.forward.legion-update-ask:legion-example-example-2-merger:2:1798502400000000",
			msgID: "envoy.role.forward.legion-update-ask:legion-example-example-2-merger:2:1798502400000000:notifications.agent.ses-msgid-holder"},
	},
}

var msgidOrdinary = map[bool]msgidForward{
	false: {request: "msgid-ordinary-not-kept", key: "envoy.role.forward.msgid-ordinary-not-kept"},
	true:  {request: "msgid-ordinary-kept", key: "envoy.role.forward.msgid-ordinary-kept"},
}

var msgidOrdinaryNoSession = msgidForward{request: "msgid-ordinary-no-session", key: "envoy.role.forward.msgid-ordinary-no-session"}

var msgidTopics = [2]string{
	"notifications.role.legion-example-example-1-merger",
	"notifications.role.legion-example-example-2-merger",
}

func (r *msgidRig) send(family msgidFamily, n int) msgidSend {
	r.t.Helper()
	issue := ciphertest.ExchangeProject + "-" + strconv.Itoa(n)
	token, err := claim.NewToken(r.project, issue, claim.RoleMerger)
	if err != nil {
		r.t.Fatal(err)
	}
	want := msgidRows[family][n-1]
	s := msgidSend{family: family, row: int64(n), issue: issue, token: token, topic: msgidTopics[n-1], role: string(token),
		key: want.request}
	switch family {
	case msgidOutbox:
		body := "msgid closure to the merger of " + issue
		s.record = record.RoleMessage{Role: string(token), Body: body}
		s.message, s.payload = body, body
		want.message, want.payload = body, strconv.Quote(body)
	case msgidUpdateAsk:
		text := "the msgid closure proof"
		s.record = record.UpdateAsk{Role: claim.RoleMerger, Claim: token, Round: msgidRound, Pod: "msgid-pod", Text: text}
		s.message, s.payload = text, text
		want.message, want.payload = text, strconv.Quote(text)
	}
	s.forward = want
	return s
}

type msgidDaemonOutbox struct {
	r       *msgidRig
	pool    *store.Pool
	records record.Store
	sup     *supervisor
	id      int64
}

func (r *msgidRig) queue(send msgidSend) *msgidDaemonOutbox {
	t := r.t
	t.Helper()
	ctx := t.Context()
	o := &msgidDaemonOutbox{r: r, pool: r.pool, records: record.NewStore()}
	o.sup, _ = newOutboxSupervisor(t, r.project, t.TempDir())
	if _, _, err := createPinnedForTest(t, o.sup, ctx, supervise.Claim{Token: send.token, Project: r.project, Tree: send.issue, Issue: send.issue,
		Role: claim.RoleMerger, State: supervise.StateQueued, UpdateRound: msgidRound}); err != nil {
		t.Fatalf("the claim %s: %v", send.token, err)
	}
	row := mustOutboxRow(t, send.issue, send.record, time.Now())
	row.CreatedAt = msgidQueuedAt
	if err := store.Transact(ctx, o.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		o.id, err = o.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("enqueue the %s row: %v", send.family, err)
	}
	if o.id != send.row {
		t.Fatalf("the case's database numbered the %s row %d, want %d: the keys the test expects are those of row %d", send.family, o.id, send.row, send.row)
	}
	return o
}

func (o *msgidDaemonOutbox) claim(now time.Time) record.OutboxRow {
	t := o.r.t
	t.Helper()
	var claimed record.OutboxRow
	var ok bool
	if err := store.Transact(t.Context(), o.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		claimed, ok, err = o.records.ClaimRow(ctx, tx, o.id, now, time.Minute)
		return err
	}); err != nil || !ok {
		t.Fatalf("claim outbox row %d at %s: claimed %t, %v", o.id, now.Format(time.RFC3339), ok, err)
	}
	if claimed.Refusals != 0 {
		t.Fatalf("outbox row %d has %d refusals; the plan's key is the key of a row no listener refused", claimed.ID, claimed.Refusals)
	}
	return claimed
}

func (o *msgidDaemonOutbox) run(row record.OutboxRow, through *msgidListener) error {
	runner := &outbox{pool: o.pool, records: o.records, notices: o.r.daemon(through), supervisor: o.sup, project: o.r.project,
		log: quietLogger(), now: time.Now, clock: supervise.RealClock{}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	return runner.execute(o.r.t.Context(), row)
}

func (r *msgidRig) lostRun(t *testing.T, o *msgidDaemonOutbox, row record.OutboxRow, l *msgidListener, send msgidSend, step string) ([]byte, msgidCopy) {
	t.Helper()
	seen, accepted, settled := len(l.front.exchanges()), len(l.daemonAccepted()), len(l.roleSends(send.key))
	if err := o.run(row, l); err == nil {
		t.Fatalf("%s succeeded through a front that drops every answer", step)
	}
	sent := publishes(l.front.exchanges()[seen:])
	if len(sent) != 1 {
		t.Fatalf("%s made %d publishes through its front, want one: %+v", step, len(sent), sent)
	}
	if lost := sent[0]; lost.credential != "dpop" || !lost.storedAnswer() {
		t.Fatalf("the listener answered the %s publish of %s %d %s, which the front dropped; want 200 with a publish answer, not as a duplicate", lost.credential, step, lost.status, lost.body)
	}
	request := sent[0].request
	if got := readPublish(t, request); got.key != send.key || got.topic != send.topic {
		t.Fatalf("%s sent the key %s to %s, want the row's key %s to its role's topic %s", step, got.key, got.topic, send.key, send.topic)
	}
	stored := r.forwardOf(t, step, r.added(t, step), request, send.forward)
	r.answersCopy(t, step+", whose answer the front dropped", sent[0], stored, false)
	if named := l.daemonAnswerCopy(t, accepted); named != stored.eventID {
		t.Errorf("the listener's record of %s names the copy %q, want the copy it stored, %s at sequence %d", step, named, stored.eventID, stored.seq)
	}
	l.settled(t, send.key, settled, msgidThroughJetStream, step)
	return request, stored
}

type msgidSettle struct {
	status   string
	attempts int
}

var (
	msgidFromMemory       = msgidSettle{status: "dedupe", attempts: 0}
	msgidThroughJetStream = msgidSettle{status: "delivered", attempts: 1}
)

func (r *msgidRig) retry(t *testing.T, o *msgidDaemonOutbox, now time.Time, l *msgidListener, send msgidSend, sent []byte, stored msgidCopy, path msgidSettle, step string) {
	t.Helper()
	again := o.claim(now)
	if again.FirstPublish == nil || again.FirstPublish.DedupeKey != send.key {
		t.Fatalf("the row read again for %s keeps the first publish %+v, want its key %s", step, again.FirstPublish, send.key)
	}
	seen, accepted, settled := len(l.front.exchanges()), len(l.daemonAccepted()), len(l.roleSends(send.key))
	retryErr := o.run(again, l)
	retried := publishes(l.front.exchanges()[seen:])
	if len(retried) == 0 {
		t.Fatalf("%s (%v) made no publish through the listener's front", step, retryErr)
	}
	if len(retried) != 1 {
		t.Errorf("%s made %d publishes through the listener's front, want one: %+v", step, len(retried), retried)
	}
	for _, e := range retried {
		if got := readPublish(t, e.request); got.key != send.key || got.topic != send.topic || !bytes.Equal(e.request, sent) {
			t.Errorf("%s sent the key %s to %s and the bytes %s; want the first run's key %s, target %s and bytes %s", step, got.key, got.topic, e.request, send.key, send.topic, sent)
		}
	}
	answer := retried[len(retried)-1]
	if retryErr != nil || answer.credential != "dpop" || !answer.duplicateAnswer() {
		t.Errorf("%s returned %v; its %s publish was answered %d %s; want a DPoP publish answered 200 as a duplicate", step, retryErr, answer.credential, answer.status, answer.body)
	} else {
		r.answersCopy(t, step, answer, stored, true)
	}
	if answered := l.daemonAnswerCopy(t, accepted); answered != stored.eventID {
		t.Errorf("the listener's record of %s names the copy %q, want the original copy %s at sequence %d", step, answered, stored.eventID, stored.seq)
	}
	l.settled(t, send.key, settled, path, step)
	r.addedNone(t, step)
	if !t.Failed() {
		t.Logf("%s sent the first run's bytes to %s under %s, was answered as a duplicate of the copy at sequence %d, and added no frame: the server keeps %v", step, send.topic, send.key, stored.seq, stored)
	}
}

type msgidCopy struct {
	stream, subject, msgID, eventID string
	dedupeKey, summary, payload     string
	seq                             uint64
	data                            []byte
}

func (c msgidCopy) String() string {
	return fmt.Sprintf("{%s seq %d subject %s msgid %s key %s event %s summary %q payload %q}", c.stream, c.seq, c.subject, c.msgID, c.dedupeKey, c.eventID, c.summary, c.payload)
}

func (c msgidCopy) place() string {
	return c.stream + "/" + strconv.FormatUint(c.seq, 10)
}

func sameCopy(a, b msgidCopy) bool {
	return a.stream == b.stream && a.subject == b.subject && a.seq == b.seq && a.msgID == b.msgID && a.eventID == b.eventID
}

func (r *msgidRig) frames(t *testing.T) []msgidCopy {
	t.Helper()
	ctx := t.Context()
	var all []msgidCopy
	read := 0
	for _, name := range r.streamNames(t) {
		if strings.HasPrefix(name, "KV_") || strings.HasPrefix(name, "OBJ_") {
			continue
		}
		read++
		stream, err := r.js.Stream(ctx, name)
		if err != nil {
			t.Fatalf("read stream %s: %v", name, err)
		}
		state := stream.CachedInfo().State
		for seq := state.FirstSeq; state.Msgs > 0 && seq <= state.LastSeq; seq++ {
			msg, err := stream.GetMsg(ctx, seq)
			if errors.Is(err, jetstream.ErrMsgNotFound) {
				continue
			}
			if err != nil {
				t.Fatalf("read message %d of %s: %v", seq, name, err)
			}
			var envelope struct {
				EventID        string `json:"event_id"`
				DedupeKey      string `json:"dedupe_key"`
				PayloadSummary string `json:"payload_summary"`
				Payload        string `json:"payload"`
			}
			_ = json.Unmarshal(msg.Data, &envelope)
			all = append(all, msgidCopy{stream: name, subject: msg.Subject, msgID: msg.Header.Get(nats.MsgIdHdr), eventID: envelope.EventID,
				dedupeKey: envelope.DedupeKey, summary: envelope.PayloadSummary, payload: envelope.Payload, seq: msg.Sequence, data: msg.Data})
		}
	}
	if read == 0 && r.listeners > 0 {
		t.Fatalf("the server has no message stream (%s): the census would see no frame", r.streams(t))
	}
	return all
}

func (r *msgidRig) added(t *testing.T, step string) []msgidCopy {
	t.Helper()
	now := r.frames(t)
	at := make(map[string]msgidCopy, len(now))
	for _, c := range now {
		at[c.place()] = c
	}
	for _, c := range r.accounted {
		got, ok := at[c.place()]
		if !ok || !sameCopy(got, c) || !bytes.Equal(got.data, c.data) {
			t.Errorf("after %s the frame at sequence %d of %s that the case accounted for is %v (on the server: %t), want it unchanged: %v", step, c.seq, c.stream, got, ok, c)
		}
		delete(at, c.place())
	}
	var fresh []msgidCopy
	for _, c := range now {
		if _, ok := at[c.place()]; ok {
			fresh = append(fresh, c)
		}
	}
	r.accounted = append(r.accounted, fresh...)
	return fresh
}

func (r *msgidRig) addedNone(t *testing.T, step string) {
	t.Helper()
	if fresh := r.added(t, step); len(fresh) != 0 {
		t.Errorf("%s added %d frames to the server, want none: %v", step, len(fresh), fresh)
	}
}

const msgidWakeSubject = "notifications.legion.wake"

func (r *msgidRig) listenerReady(machine string) {
	t := r.t
	t.Helper()
	step := "the start of the listener " + machine
	fresh := testwait.Until(t, step+" to add a frame to the server", func() ([]msgidCopy, bool) {
		fresh := r.added(t, step)
		return fresh, len(fresh) != 0
	})
	var report struct {
		Kind string `json:"kind"`
	}
	if len(fresh) != 1 || fresh[0].subject != msgidWakeSubject || json.Unmarshal([]byte(fresh[0].payload), &report) != nil || report.Kind != "listener_ready" {
		t.Fatalf("%s added %d frames to the server: %v; want its one listener_ready wake report on %s", step, len(fresh), fresh, msgidWakeSubject)
	}
}

func (r *msgidRig) streamNames(t *testing.T) []string {
	t.Helper()
	names := r.js.StreamNames(t.Context())
	var all []string
	for name := range names.Name() {
		all = append(all, name)
	}
	if err := names.Err(); err != nil {
		t.Fatalf("list the streams: %v", err)
	}
	if len(all) == 0 {
		t.Fatal("the NATS server has no stream: the read would see nothing")
	}
	slices.Sort(all)
	return all
}

func (r *msgidRig) streams(t *testing.T) string {
	return "streams: " + strings.Join(r.streamNames(t), ", ")
}

func (r *msgidRig) forwardOf(t *testing.T, step string, frames []msgidCopy, request []byte, want msgidForward) msgidCopy {
	t.Helper()
	sent := readPublish(t, request)
	if len(frames) != 1 {
		t.Fatalf("%s added %d frames to the server, want the one forward of %s to %s: %v (%s)", step, len(frames), sent.key, msgidHolder, frames, r.streams(t))
	}
	if strings.ContainsAny(want.message, "\r\n") || utf8.RuneCountInString(want.message) > 160 {
		t.Fatalf("%s expects the message %q; the fixture sends one line of at most 160 characters, which the listener keeps whole as the summary (contracts.OneLineSummary)", step, want.message)
	}
	if sent.key != want.request || sent.message != want.message || sent.payload != want.payload {
		t.Fatalf("%s sent the key %s with the message %q and the payload %q; want the queued row's key %s, message %q and payload %q",
			step, sent.key, sent.message, sent.payload, want.request, want.message, want.payload)
	}
	c := frames[0]
	if c.subject != msgidHolderSubject || c.dedupeKey != want.key || c.summary != want.message || c.payload != want.payload ||
		(want.msgID != "" && c.msgID != want.msgID) {
		t.Fatalf("%s added %v; want the frame on %s under the key %s and the message ID %q (none checked if empty), with the queued row's message %q as its summary and its payload %q",
			step, c, msgidHolderSubject, want.key, want.msgID, want.message, want.payload)
	}
	return c
}

func (r *msgidRig) answersCopy(t *testing.T, step string, e msgidExchange, c msgidCopy, duplicate bool) {
	t.Helper()
	envelope, err := listenerwire.DecodeEnvelope(c.data)
	if err != nil {
		t.Errorf("%s: the frame %v does not read as an envelope: %v", step, c, err)
		return
	}
	envelope.DedupeKey = readPublish(t, e.request).key
	want := listenerwire.PublishResponse{Envelope: envelope, Holder: r.holder, HolderState: listenerwire.SessionState("live"),
		Duplicate: duplicate, Warnings: e.answer.Warnings}
	if !e.answered || !reflect.DeepEqual(e.answer, want) {
		t.Errorf("%s: the listener answered %d %s; want the answer about the copy %v: %+v", step, e.status, e.body, c, want)
	}
}

func (r *msgidRig) refused(t *testing.T, l *msgidListener, caller msgidCaller, send msgidSend, when string) []byte {
	t.Helper()
	other := r.caller(l, caller)
	var notKept []byte
	for _, keep := range []bool{false, true} {
		step := fmt.Sprintf("the %s publish of %s with keep %t %s", caller, send.key, keep, when)
		seen, recorded := len(l.front.exchanges()), len(l.publishRecords())
		var err error
		if keep {
			_, err = other.PublishKept(t.Context(), send.topic, send.message, send.payload, send.key)
		} else {
			_, err = other.Publish(t.Context(), send.topic, send.message, send.payload, send.key)
		}
		got := l.front.exchanges()[seen:]
		if err == nil || len(got) != 1 || got[0].status != http.StatusForbidden || got[0].credential != string(caller) {
			t.Errorf("%s returned %v with the exchanges %+v, want one 403 to that caller", step, err, got)
		}
		r.addedNone(t, step)
		rec := l.recordOf(t, recorded, step)
		if rec.Credential != caller.listenerLabel() || rec.Topic != send.topic || rec.Outcome != "capability_refused" || rec.Status != http.StatusForbidden ||
			rec.Policy != msgidEnforce || rec.Verdict != "refuse" {
			t.Errorf("the listener recorded %s as %+v; want the reserved-key refusal: credential %s, topic %s, outcome capability_refused, status 403, legion_key_policy %s, legion_key_verdict refuse",
				step, rec, caller.listenerLabel(), send.topic, msgidEnforce)
		}
		if len(got) != 1 {
			continue
		}
		var answer struct {
			Expected []string `json:"expected"`
		}
		if json.Unmarshal([]byte(got[0].body), &answer) != nil || !slices.Contains(answer.Expected, "dedupe_key") {
			t.Errorf("%s was answered %d %s; want the reserved-key refusal, which names dedupe_key in expected", step, got[0].status, got[0].body)
		}
		if sent := readPublish(t, got[0].request); sent.key != send.key || sent.topic != send.topic || sent.keep == nil || *sent.keep != keep {
			t.Errorf("%s sent %s, want the key %s to %s with keep %t", step, got[0].request, send.key, send.topic, keep)
		}
		if !keep {
			notKept = got[0].request
		} else if notKept != nil && !sameButKeep(t, got[0].request, notKept) {
			t.Errorf("%s sent %s and the call that was not kept sent %s; want the same request apart from keep, payload included, so the kept call too gives the daemon's exact inputs", step, got[0].request, notKept)
		}
	}
	return notKept
}

func sameButKeep(t *testing.T, a, b []byte) bool {
	t.Helper()
	var members [2]map[string]json.RawMessage
	for i, body := range [][]byte{a, b} {
		if err := json.Unmarshal(body, &members[i]); err != nil {
			t.Fatalf("decode the publish request %s: %v", body, err)
		}
		delete(members[i], "keep")
	}
	return reflect.DeepEqual(members[0], members[1])
}

func (r *msgidRig) ordinary(t *testing.T, l *msgidListener, caller msgidCaller, topic string, keep bool, when string) {
	t.Helper()
	r.ordinaryFrom(t, l, caller, r.caller(l, caller), msgidOrdinary[keep], dispatch.DaemonSession(ciphertest.ExchangeProject), topic, keep, when)
}

func (r *msgidRig) ordinaryWithoutSession(t *testing.T, l *msgidListener, caller msgidCaller, topic string, when string) {
	t.Helper()
	r.ordinaryFrom(t, l, caller, r.callerAs(l, caller, ""), msgidOrdinaryNoSession, "", topic, false, when+", naming no session")
}

func (r *msgidRig) ordinaryFrom(t *testing.T, l *msgidListener, caller msgidCaller, other *notify.HTTPPublisher, want msgidForward, session, topic string, keep bool, when string) {
	t.Helper()
	key := want.request
	step := fmt.Sprintf("the %s publish under the ordinary key %s with keep %t %s", caller, key, keep, when)
	want.message = "msgid closure ordinary"
	want.payload = `{"ordinary":` + strconv.Quote(key) + `}`
	payload := map[string]string{"ordinary": key}
	seen := len(l.front.exchanges())
	var err error
	if keep {
		_, err = other.PublishKept(t.Context(), topic, want.message, payload, key)
	} else {
		_, err = other.Publish(t.Context(), topic, want.message, payload, key)
	}
	got := l.front.exchanges()[seen:]
	if err != nil || len(got) != 1 || got[0].status/100 != 2 || got[0].credential != string(caller) {
		t.Fatalf("%s returned %v with the exchanges %+v, want one 2xx answer to that caller", step, err, got)
	}
	if sent := readPublish(t, got[0].request); sent.keep == nil || *sent.keep != keep || sent.session != session {
		t.Errorf("%s sent %s, want keep %t and the source session %q", step, got[0].request, keep, session)
	}
	r.forwardOf(t, step, r.added(t, step), got[0].request, want)
}

type msgidFront struct {
	*httptest.Server
	target      atomic.Pointer[url.URL]
	dropAnswers atomic.Bool

	mu   sync.Mutex
	seen []msgidExchange
}

type msgidExchange struct {
	method, path, credential string
	request                  []byte
	status                   int
	body                     string
	answered                 bool
	answer                   listenerwire.PublishResponse
}

func (e msgidExchange) storedAnswer() bool {
	return e.status == http.StatusOK && e.answered && !e.answer.Duplicate
}

func (e msgidExchange) duplicateAnswer() bool {
	return e.status == http.StatusOK && e.answered && e.answer.Duplicate
}

type msgidRequestBody struct{}

var errMsgidDropped = errors.New("the front dropped the listener's answer")

func newMsgidFront(t *testing.T) *msgidFront {
	t.Helper()
	f := &msgidFront{}
	proxy := &httputil.ReverseProxy{
		Rewrite: func(pr *httputil.ProxyRequest) { pr.SetURL(f.target.Load()) },
		ModifyResponse: func(response *http.Response) error {
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				return err
			}
			response.Body = io.NopCloser(bytes.NewReader(body))
			sent, _ := response.Request.Context().Value(msgidRequestBody{}).([]byte)
			answer, answered := publishAnswerOf(sent, body)
			f.note(msgidExchange{method: response.Request.Method, path: response.Request.URL.Path, credential: credentialClass(response.Request),
				request: sent, status: response.StatusCode, body: string(body), answered: answered, answer: answer})
			if f.dropAnswers.Load() && response.Request.Method == http.MethodPost {
				return errMsgidDropped
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, fmt.Sprintf("front: %v", err), http.StatusBadGateway)
		},
	}
	f.Server = loopbackServer(t, http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		sent, err := io.ReadAll(request.Body)
		if err != nil {
			http.Error(w, fmt.Sprintf("front: read the request: %v", err), http.StatusBadGateway)
			return
		}
		request.Body = io.NopCloser(bytes.NewReader(sent))
		proxy.ServeHTTP(w, request.WithContext(context.WithValue(request.Context(), msgidRequestBody{}, sent)))
	}))
	return f
}

func loopbackServer(t *testing.T, handler http.Handler) *httptest.Server {
	t.Helper()
	server := httptest.NewUnstartedServer(handler)
	_ = server.Listener.Close()
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen on a loopback address: %v", err)
	}
	server.Listener = listener
	server.Start()
	t.Cleanup(server.Close)
	return server
}

func publishAnswerOf(sent, body []byte) (answer listenerwire.PublishResponse, ok bool) {
	var request listenerwire.PublishRequest
	if json.Unmarshal(sent, &request) != nil {
		return listenerwire.PublishResponse{}, false
	}
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&answer) != nil || decoder.Decode(&struct{}{}) != io.EOF {
		return listenerwire.PublishResponse{}, false
	}
	envelope, err := listenerwire.DecodeEnvelope(body)
	if err != nil {
		return listenerwire.PublishResponse{}, false
	}
	answer.Envelope = envelope
	return answer, answer.Topic == request.Topic && answer.DedupeKey == request.DedupeKey
}

func credentialClass(request *http.Request) string {
	switch authorization := request.Header.Get("Authorization"); {
	case authorization == "":
		return string(msgidNoIdentity)
	case strings.HasPrefix(authorization, "DPoP "):
		return "dpop"
	case strings.HasPrefix(authorization, "Bearer "):
		return string(msgidSharedBearer)
	default:
		return "other"
	}
}

func (f *msgidFront) note(exchange msgidExchange) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seen = append(f.seen, exchange)
}

func (f *msgidFront) exchanges() []msgidExchange {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.seen)
}

func publishes(exchanges []msgidExchange) []msgidExchange {
	var sent []msgidExchange
	for _, e := range exchanges {
		if e.method == http.MethodPost && e.path == "/v1/messages/publish" {
			sent = append(sent, e)
		}
	}
	return sent
}

func lastPublish(t *testing.T, exchanges []msgidExchange) []byte {
	t.Helper()
	sent := publishes(exchanges)
	if len(sent) == 0 {
		t.Fatalf("no publish request among the front's exchanges %+v", exchanges)
	}
	return sent[len(sent)-1].request
}

type msgidPublish struct {
	key, topic, message, payload, session string
	keep                                  *bool
}

func readPublish(t *testing.T, body []byte) msgidPublish {
	t.Helper()
	var request listenerwire.PublishRequest
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("decode the publish request %s: %v", body, err)
	}
	var payload string
	if request.Payload != nil {
		payload = *request.Payload
	}
	return msgidPublish{key: request.DedupeKey, topic: request.Topic, message: request.Message, payload: payload, session: request.SourceSession, keep: request.Keep}
}

type msgidRecord struct {
	Msg        string `json:"msg"`
	Credential string `json:"credential"`
	Topic      string `json:"topic"`
	EventID    string `json:"event_id"`
	Outcome    string `json:"outcome"`
	Status     int    `json:"status"`
	Policy     string `json:"legion_key_policy"`
	Verdict    string `json:"legion_key_verdict"`
}

func (l *msgidListener) publishRecords() []msgidRecord {
	var all []msgidRecord
	for line := range strings.Lines(l.listener.Output()) {
		var record msgidRecord
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == "listener publish" {
			all = append(all, record)
		}
	}
	return all
}

func (l *msgidListener) recordOf(t *testing.T, before int, step string) msgidRecord {
	t.Helper()
	all := testwait.Until(t, "the listener's record of "+step, func() ([]msgidRecord, bool) {
		all := l.publishRecords()
		return all, len(all) > before
	})
	if len(all) != before+1 {
		t.Errorf("the listener wrote %d records of %s, want one: %+v", len(all)-before, step, all[before:])
	}
	return all[before]
}

func (c msgidCaller) listenerLabel() string {
	if c == msgidSharedBearer {
		return "shared_token"
	}
	return "none"
}

func (l *msgidListener) daemonAccepted() []string {
	var named []string
	for _, record := range l.publishRecords() {
		if record.Credential == "broker" && record.Outcome == "accepted" {
			named = append(named, record.EventID)
		}
	}
	return named
}

func (l *msgidListener) daemonAnswerCopy(t *testing.T, before int) string {
	t.Helper()
	named := testwait.Until(t, "the listener's record of the daemon's accepted publish", func() ([]string, bool) {
		named := l.daemonAccepted()
		return named, len(named) > before
	})
	if len(named) != before+1 {
		t.Errorf("the listener recorded %d accepted publishes of the daemon after the first %d, want one: %q", len(named)-before, before, named)
		return ""
	}
	return named[before]
}

type msgidRoleSend struct {
	Msg       string `json:"msg"`
	DedupeKey string `json:"dedupe_key"`
	Status    string `json:"delivery_status"`
	Attempts  *int   `json:"attempts"`
}

func (s msgidRoleSend) String() string {
	attempts := "no attempts member"
	if s.Attempts != nil {
		attempts = strconv.Itoa(*s.Attempts)
	}
	return fmt.Sprintf("{key %s delivery_status %s attempts %s}", s.DedupeKey, s.Status, attempts)
}

func (l *msgidListener) roleSends(key string) []msgidRoleSend {
	var all []msgidRoleSend
	for line := range strings.Lines(l.listener.Output()) {
		var send msgidRoleSend
		if json.Unmarshal([]byte(line), &send) == nil && send.Msg == "listener publish role send" && send.DedupeKey == key {
			all = append(all, send)
		}
	}
	return all
}

func (l *msgidListener) settled(t *testing.T, key string, before int, want msgidSettle, step string) {
	t.Helper()
	all := testwait.Until(t, "the listener's role send line of "+step, func() ([]msgidRoleSend, bool) {
		all := l.roleSends(key)
		return all, len(all) > before
	})
	if got := all[before:]; len(got) != 1 || got[0].Status != want.status || got[0].Attempts == nil || *got[0].Attempts != want.attempts {
		t.Errorf("the listener settled %s under %s as %v; want one role send line, delivery status %s after %d publishes to JetStream", step, key, got, want.status, want.attempts)
	}
}
