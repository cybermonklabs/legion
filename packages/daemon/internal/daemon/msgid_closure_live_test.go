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

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	msgidEnforce     = "enforce"
	msgidMachine     = "msgid-closure"
	msgidSharedToken = "msgid-closure-shared-token"
	msgidHolder      = "ses-msgid-holder"
	msgidText        = "the msgid closure proof"
)

type msgidCaller string

const (
	msgidSharedBearer msgidCaller = "shared_bearer"
	msgidNoIdentity   msgidCaller = "no_identity"
)

// TestMsgIDClosureKeepsOneCopyOfADaemonsRow: a caller that is no daemon gives the exact inputs of a
// daemon's publish and gets the reserved-key refusal, before the daemon's run and after a restart of the
// listener, and stores nothing. The daemon's run stores one copy and its answer is lost. The run after
// the restart sends the same bytes, stores nothing and is answered with the first copy.
func TestMsgIDClosureKeepsOneCopyOfADaemonsRow(t *testing.T) {
	t.Parallel()
	for _, caller := range []msgidCaller{msgidSharedBearer, msgidNoIdentity} {
		t.Run(string(caller), func(t *testing.T) {
			t.Parallel()
			r := newMsgidRig(t, caller)
			sends := []msgidSend{r.outboxSend(), r.updateAskSend()}
			rows := make([]*msgidDaemonOutbox, len(sends))
			for i, send := range sends {
				rows[i] = r.queue(send)
				if err := r.holder.claim(send.role); err != nil {
					t.Fatal(err)
				}
			}
			given := make([][]byte, len(sends))
			for i, send := range sends {
				given[i] = r.refused(t, send, "before the daemon's run")
			}
			r.ordinary(t, sends[0].topic, false)
			r.ordinary(t, sends[0].topic, true)

			now := time.Now()
			stored := make([]msgidCopy, len(sends))
			r.front.dropAnswers.Store(true)
			for i, send := range sends {
				stored[i] = r.lostRun(t, rows[i], now, send, given[i])
			}
			r.front.dropAnswers.Store(false)
			r.restartListener()
			for i, send := range sends {
				if again := r.refused(t, send, "after the restart"); !bytes.Equal(again, given[i]) {
					t.Errorf("the %s publish after the restart sent %s, want the bytes of the daemon's own, %s", caller, again, given[i])
				}
			}
			for i, send := range sends {
				r.runAgain(t, rows[i], now.Add(2*time.Minute), send, given[i], stored[i])
			}
		})
	}
}

type msgidRig struct {
	t         *testing.T
	caller    msgidCaller
	natsURL   string
	js        jetstream.JetStream
	front     *msgidFront
	env       []string
	listener  *idleRigListener
	holder    *rigSession
	client    *cipherclient.Client
	project   string
	pool      *store.Pool
	accounted map[msgidPlace]msgidCopy
}

func newMsgidRig(t *testing.T, caller msgidCaller) *msgidRig {
	t.Helper()
	broker := newBrokerRig(t)
	r := &msgidRig{t: t, caller: caller, front: newMsgidFront(t), accounted: map[msgidPlace]msgidCopy{}}
	r.natsURL = testnats.StartEndingServiceLogins(t)
	conn := testnats.Connect(t, r.natsURL)
	var err error
	if r.js, err = jetstream.New(conn); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	account := filepath.Join(dir, "listener-account-token")
	subject := filepath.Join(dir, "daemon-exchange-token")
	for path, token := range map[string]string{
		account: broker.ListenerToken,
		subject: broker.MintSubjectToken(t, ciphertest.DaemonExchangeAccount, "msgid-daemon-pod"),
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
		cipherclient.BrokerURLVar: broker.URL, cipherclient.IdentityVar: cipherclient.IdentityKubernetes,
		cipherclient.MachineTokenFileVar: subject,
	}), quietLogger()); err != nil {
		t.Fatalf("the daemon's broker client: %v", err)
	}
	dsn := testDSN(t)
	st := openTestStore(t, config.Config{PostgresDSN: dsn})
	migrateTestStore(t, t.Context(), dsn, st)
	r.pool = st.Pool()

	shared := ""
	if caller == msgidSharedBearer {
		shared = msgidSharedToken
	}
	r.env = []string{
		"ENVOY_AGENT_SECRETS_URL=" + broker.URL,
		"ENVOY_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + account,
		"ENVOY_PUBLIC_URL=" + r.front.URL,
		"ENVOY_LEGION_KEY_POLICY=" + msgidEnforce,
		"ENVOY_API_TOKEN=" + shared,
	}
	r.serve(startIdleRigListener(t, r.natsURL, msgidMachine, r.env...))
	r.holder = newRigSession(conn, msgidHolder, nil)
	t.Cleanup(func() { _ = r.holder.end() })
	if err := r.holder.open(false); err != nil {
		t.Fatal(err)
	}
	if err := r.holder.beat(); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *msgidRig) serve(listener *idleRigListener) {
	r.t.Helper()
	target, err := url.Parse(listener.url)
	if err != nil {
		r.t.Fatal(err)
	}
	r.listener = listener
	r.front.target.Store(target)
}

func (r *msgidRig) restartListener() {
	r.t.Helper()
	r.listener.stop()
	r.serve(startProvisionedListener(r.t, r.natsURL, msgidMachine, r.listener.socket, r.listener.port, r.env...))
}

func (r *msgidRig) daemon() *notify.HTTPPublisher {
	return listenerCredential{
		transport:     cipherclient.NewTokenTransport(r.client, http.DefaultTransport),
		sourceSession: dispatch.DaemonSession(ciphertest.ExchangeProject),
	}.publisher(r.front.URL)
}

func (r *msgidRig) callerAs(session string) *notify.HTTPPublisher {
	transport := http.RoundTripper(http.DefaultTransport)
	if r.caller == msgidSharedBearer {
		transport = msgidBearer{token: msgidSharedToken, next: http.DefaultTransport}
	}
	return notify.NewWithTransport(r.front.URL, transport, session)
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

var msgidRound = supervise.PodRound("msgid-pod")

var msgidQueuedAt = time.Date(2026, time.December, 29, 0, 0, 0, 0, time.UTC)

type msgidSend struct {
	row                     int64
	issue, topic, key, role string
	token                   claim.Token
	record                  record.OutboxPayload
}

func (r *msgidRig) outboxSend() msgidSend {
	r.t.Helper()
	s := r.sendTo(1, "legion-outbox:1:1798502400000000")
	s.record = record.RoleMessage{Role: s.role, Body: msgidText}
	return s
}

func (r *msgidRig) updateAskSend() msgidSend {
	r.t.Helper()
	s := r.sendTo(2, "legion-update-ask:legion-example-example-2-merger:2:1798502400000000")
	s.record = record.UpdateAsk{Role: claim.RoleMerger, Claim: s.token, Round: msgidRound, Pod: "msgid-pod", Text: msgidText}
	return s
}

func (r *msgidRig) sendTo(n int64, key string) msgidSend {
	r.t.Helper()
	issue := ciphertest.ExchangeProject + "-" + strconv.FormatInt(n, 10)
	token, err := claim.NewToken(r.project, issue, claim.RoleMerger)
	if err != nil {
		r.t.Fatal(err)
	}
	return msgidSend{row: n, issue: issue, topic: "notifications.role." + string(token), key: key, role: string(token), token: token}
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
		t.Fatalf("enqueue the row of %s: %v", send.key, err)
	}
	if o.id != send.row {
		t.Fatalf("the case's database numbered the row of %s %d, want %d, which its key names", send.key, o.id, send.row)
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
		t.Fatalf("outbox row %d has %d refusals; the key the test expects is that of a row no listener refused", claimed.ID, claimed.Refusals)
	}
	return claimed
}

func (o *msgidDaemonOutbox) run(t *testing.T, row record.OutboxRow, send msgidSend) (msgidExchange, error) {
	t.Helper()
	runner := &outbox{pool: o.pool, records: o.records, notices: o.r.daemon(), supervisor: o.sup, project: o.r.project,
		log: quietLogger(), now: time.Now, clock: supervise.RealClock{}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	seen := len(o.r.front.exchanges())
	err := runner.execute(t.Context(), row)
	sent := publishes(o.r.front.exchanges()[seen:])
	if len(sent) != 1 {
		t.Fatalf("the daemon's run of %s (%v) made %d publishes, want one: %+v", send.key, err, len(sent), sent)
	}
	if sent[0].credential != "dpop" || sent[0].status != http.StatusOK {
		t.Fatalf("the daemon's run of %s published with %s and was answered %d %s, want a DPoP publish answered 200", send.key, sent[0].credential, sent[0].status, sent[0].body)
	}
	return sent[0], err
}

func (r *msgidRig) lostRun(t *testing.T, o *msgidDaemonOutbox, now time.Time, send msgidSend, given []byte) msgidCopy {
	t.Helper()
	sent, err := o.run(t, o.claim(now), send)
	if err == nil {
		t.Fatalf("the daemon's run of %s succeeded through a front that drops every answer", send.key)
	}
	if !bytes.Equal(sent.request, given) {
		t.Errorf("the daemon's run of %s sent %s and the refused %s publish sent %s: the refusal is shown only for the daemon's exact request", send.key, sent.request, r.caller, given)
	}
	stored := r.addedOne(t, "the daemon's run of "+send.key)
	if stored.key != send.key || stored.topic != send.topic || stored.summary != msgidText || stored.payload != strconv.Quote(msgidText) {
		t.Fatalf("the daemon's run of %s stored %+v, want the row's text under its key and topic", send.key, stored)
	}
	r.answersCopy(t, sent, stored)
	return stored
}

func (r *msgidRig) runAgain(t *testing.T, o *msgidDaemonOutbox, now time.Time, send msgidSend, given []byte, stored msgidCopy) {
	t.Helper()
	row := o.claim(now)
	if row.FirstPublish == nil || row.FirstPublish.DedupeKey != send.key {
		t.Fatalf("the row read again keeps the first publish %+v, want its key %s", row.FirstPublish, send.key)
	}
	sent, err := o.run(t, row, send)
	if err != nil {
		t.Errorf("the second run of %s: %v, want it answered with the stored copy", send.key, err)
	}
	if !bytes.Equal(sent.request, given) {
		t.Errorf("the second run of %s sent %s, want the first run's bytes %s", send.key, sent.request, given)
	}
	r.addedNone(t, "the second run of "+send.key)
	r.answersCopy(t, sent, stored)
}

func (r *msgidRig) answersCopy(t *testing.T, e msgidExchange, c msgidCopy) {
	t.Helper()
	var answer struct {
		EventID     string `json:"event_id"`
		Topic       string `json:"topic"`
		DedupeKey   string `json:"dedupe_key"`
		Holder      string `json:"holder"`
		HolderState string `json:"holder_state"`
		Kept        bool   `json:"kept"`
	}
	if err := json.Unmarshal([]byte(e.body), &answer); err != nil || answer.EventID != c.eventID || answer.Topic != c.topic ||
		answer.DedupeKey != c.key || answer.Holder != msgidHolder || answer.HolderState != "live" || answer.Kept {
		t.Errorf("the listener answered %d %s (%v), want the stored copy %+v, delivered to the live holder %s", e.status, e.body, err, c, msgidHolder)
	}
}

type msgidPlace struct {
	stream topology.RoleMailStream
	seq    uint64
}

type msgidCopy struct {
	eventID, topic, key, summary, payload string
}

func (r *msgidRig) copies(t *testing.T) map[msgidPlace]msgidCopy {
	t.Helper()
	ctx := t.Context()
	log, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	if info, err := log.Info(ctx, jetstream.WithSubjectFilter("notifications.agent."+msgidHolder)); err != nil || len(info.State.Subjects) != 0 {
		t.Fatalf("the holder's own queue: %+v, %v; want no message of a role there", info, err)
	}
	all := map[msgidPlace]msgidCopy{}
	for n := range topology.RoleMailStreams {
		mailboxes, err := r.js.Stream(ctx, n.Name())
		if err != nil {
			t.Fatalf("read the role mailboxes %s: %v", n.Name(), err)
		}
		state := mailboxes.CachedInfo().State
		for seq := state.FirstSeq; state.Msgs > 0 && seq <= state.LastSeq; seq++ {
			message, err := mailboxes.GetMsg(ctx, seq)
			if errors.Is(err, jetstream.ErrMsgNotFound) {
				continue
			}
			if err != nil {
				t.Fatalf("read message %d of %s: %v", seq, n.Name(), err)
			}
			var item struct {
				EventID        string `json:"event_id"`
				Topic          string `json:"topic"`
				DedupeKey      string `json:"dedupe_key"`
				PayloadSummary string `json:"payload_summary"`
				Payload        string `json:"payload"`
			}
			if json.Unmarshal(message.Data, &item) == nil && item.DedupeKey != "" {
				all[msgidPlace{n, seq}] = msgidCopy{eventID: item.EventID, topic: item.Topic, key: item.DedupeKey, summary: item.PayloadSummary, payload: item.Payload}
			}
		}
	}
	return all
}

func (r *msgidRig) added(t *testing.T, step string) []msgidCopy {
	t.Helper()
	now := r.copies(t)
	var fresh []msgidCopy
	for place, c := range now {
		if _, known := r.accounted[place]; !known {
			fresh = append(fresh, c)
		}
	}
	for place, c := range r.accounted {
		if now[place] != c {
			t.Errorf("after %s the role mailboxes hold %+v at %+v, want the earlier copy unchanged: %+v", step, now[place], place, c)
		}
	}
	r.accounted = now
	return fresh
}

func (r *msgidRig) addedNone(t *testing.T, step string) {
	t.Helper()
	if fresh := r.added(t, step); len(fresh) != 0 {
		t.Errorf("%s stored %+v, want nothing", step, fresh)
	}
}

func (r *msgidRig) addedOne(t *testing.T, step string) msgidCopy {
	t.Helper()
	fresh := r.added(t, step)
	if len(fresh) != 1 {
		t.Fatalf("%s stored %+v, want one copy", step, fresh)
	}
	return fresh[0]
}

func (r *msgidRig) refused(t *testing.T, send msgidSend, when string) []byte {
	t.Helper()
	other := r.callerAs(dispatch.DaemonSession(ciphertest.ExchangeProject))
	var notKept []byte
	for _, keep := range []bool{false, true} {
		step := fmt.Sprintf("the %s publish of %s with keep %t %s", r.caller, send.key, keep, when)
		seen, recorded := len(r.front.exchanges()), len(r.publishRecords(t))
		publish := other.Publish
		if keep {
			publish = other.PublishKept
		}
		_, err := publish(t.Context(), send.topic, msgidText, msgidText, send.key)
		got := r.front.exchanges()[seen:]
		if err == nil || len(got) != 1 || got[0].status != http.StatusForbidden || got[0].credential != string(r.caller) {
			t.Fatalf("%s returned %v with the exchanges %+v, want one 403 to that caller", step, err, got)
		}
		r.addedNone(t, step)
		rec := r.recordOf(t, recorded, step)
		if rec.Credential != r.caller.listenerLabel() || rec.Topic != send.topic || rec.Outcome != "capability_refused" || rec.Status != http.StatusForbidden ||
			rec.Policy != msgidEnforce || rec.Verdict != "refuse" {
			t.Errorf("the listener recorded %s as %+v; want the reserved-key refusal: credential %s, topic %s, outcome capability_refused, status 403, legion_key_policy %s, legion_key_verdict refuse",
				step, rec, r.caller.listenerLabel(), send.topic, msgidEnforce)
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
		} else if !sameButKeep(t, got[0].request, notKept) {
			t.Errorf("%s sent %s and the call that was not kept sent %s; want the same request apart from keep", step, got[0].request, notKept)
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

func (r *msgidRig) ordinary(t *testing.T, topic string, keep bool) {
	t.Helper()
	key := "msgid-ordinary-" + strconv.FormatBool(keep)
	other := r.callerAs("")
	publish := other.Publish
	if keep {
		publish = other.PublishKept
	}
	seen := len(r.front.exchanges())
	_, err := publish(t.Context(), topic, key, map[string]string{"ordinary": key}, key)
	got := r.front.exchanges()[seen:]
	if err != nil || len(got) != 1 || got[0].status != http.StatusOK || got[0].credential != string(r.caller) {
		t.Fatalf("the %s publish under %s returned %v with the exchanges %+v, want one 200 to that caller", r.caller, key, err, got)
	}
	if stored := r.addedOne(t, "the publish under "+key); stored.topic != topic || stored.summary != key {
		t.Errorf("the publish under %s stored %+v, want its text on %s", key, stored, topic)
	}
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
			f.note(msgidExchange{method: response.Request.Method, path: response.Request.URL.Path, credential: credentialClass(response.Request),
				request: sent, status: response.StatusCode, body: string(body)})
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

type msgidPublish struct {
	key, topic string
	keep       *bool
}

func readPublish(t *testing.T, body []byte) msgidPublish {
	t.Helper()
	var request listenerwire.PublishRequest
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("decode the publish request %s: %v", body, err)
	}
	return msgidPublish{key: request.DedupeKey, topic: request.Topic, keep: request.Keep}
}

type msgidRecord struct {
	Msg        string `json:"msg"`
	Credential string `json:"credential"`
	Topic      string `json:"topic"`
	Outcome    string `json:"outcome"`
	Status     int    `json:"status"`
	Policy     string `json:"legion_key_policy"`
	Verdict    string `json:"legion_key_verdict"`
}

func (r *msgidRig) publishRecords(t *testing.T) []msgidRecord {
	t.Helper()
	log, err := os.ReadFile(r.listener.log)
	if err != nil {
		t.Fatalf("read the listener's log: %v", err)
	}
	var all []msgidRecord
	for line := range bytes.Lines(log) {
		var record msgidRecord
		if json.Unmarshal(line, &record) == nil && record.Msg == "listener publish" {
			all = append(all, record)
		}
	}
	return all
}

func (r *msgidRig) recordOf(t *testing.T, before int, step string) msgidRecord {
	t.Helper()
	all := testwait.Until(t, "the listener's record of "+step, func() ([]msgidRecord, bool) {
		all := r.publishRecords(t)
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
