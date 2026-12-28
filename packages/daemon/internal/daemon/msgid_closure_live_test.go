package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

// The pre-merge fixture proof of INFRA-9380's l5-msgid-closure: only a verified Legion daemon can
// publish with a daemon message key through Envoy. Each test runs the two key families the daemon
// builds (record.OutboxPublishKey and record.UpdateAskKey) with two other callers, one that holds
// the listener's shared bearer and one that presents no identity, against two real listener
// processes on one isolated JetStream server, with the daemon's real broker token from a real broker.
// Each role topic has a live holder session, as in production, so each stored publish is the
// listener's forward to that holder. The stored copies are read straight from JetStream, apart from
// what any listener answers.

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

// msgidCases runs a test's four cases: both key families, each with both other callers. With
// atOnce the four run at the same time; each case has its own rig (its own JetStream server,
// broker, listener processes and PostgreSQL databases), so they share nothing.
func msgidCases(t *testing.T, atOnce bool, each func(t *testing.T, family msgidFamily, caller msgidCaller)) {
	for _, family := range []msgidFamily{msgidOutbox, msgidUpdateAsk} {
		t.Run(string(family), func(t *testing.T) {
			if atOnce {
				t.Parallel()
			}
			for _, caller := range []msgidCaller{msgidSharedBearer, msgidNoIdentity} {
				t.Run(string(caller), func(t *testing.T) {
					if atOnce {
						t.Parallel()
					}
					each(t, family, caller)
				})
			}
		})
	}
}

// TestMsgIDClosureControlFirstCallerWins is the control: with the strict refusal absent on one
// listener, another caller who gives the exact inputs of a daemon publish stores first, and the
// daemon's own publish through the other listener on the same stream is answered as a duplicate of
// that caller's copy (the listener's record of the publish names it) and stores nothing: the
// stream keeps the first caller's copy, at its sequence, and no second copy under any key.
func TestMsgIDClosureControlFirstCallerWins(t *testing.T) {
	msgidCases(t, false, func(t *testing.T, family msgidFamily, caller msgidCaller) {
		r := newMsgidRig(t)
		permissive := r.listener(msgidObserve, caller)
		fixed := r.listener(msgidEnforce, caller)
		send := r.send(family)
		r.holdRole(permissive, send.role)

		if _, _, err := r.caller(permissive, caller).PublishKept(t.Context(), send.topic, send.message, send.payload, send.key); err != nil {
			t.Fatalf("the %s publish of %s through the permissive listener: %v; want it stored, as the attack the refusal closes", caller, send.key, err)
		}
		// Every count of the message's copies is a count under any key: a copy that names the key, or
		// that carries the payload the first caller sent.
		firstRequest, payload := lastPublish(t, permissive.front.exchanges())
		first := r.copiesOf(t, send.key, payload)
		r.forwardedOnce(t, send.key, first)
		if first[0].payload != payload {
			t.Fatalf("the stored copy carries the payload %q and the first caller sent %q: the count by payload would see no copy under another key", first[0].payload, payload)
		}
		answered := len(fixed.front.exchanges())
		_, _, daemonErr := r.daemon(fixed).PublishKept(t.Context(), send.topic, send.message, send.payload, send.key)
		daemon := fixed.front.exchanges()[answered:]
		if daemonErr != nil || len(daemon) == 0 || daemon[len(daemon)-1].credential != "dpop" || !daemon[len(daemon)-1].duplicate {
			t.Fatalf("the daemon's publish through the enforcing listener answered %v, exchanges %+v; the control expects a DPoP publish answered as a duplicate", daemonErr, daemon)
		}
		// Each check below reports on its own. The daemon's publish is one request: a second frame of
		// the daemon under another key and with other content, which no count of copies sees, fails here.
		if sent := publishes(daemon); len(sent) != 1 {
			t.Errorf("the daemon's publish made %d publish requests through the enforcing listener's front, want one: %+v", len(sent), sent)
		}
		if daemonRequest, _ := lastPublish(t, daemon); !bytes.Equal(daemonRequest, firstRequest) {
			t.Errorf("the daemon's publish sent %s and the first caller sent %s: the control needs the first caller to send the daemon's exact request", daemonRequest, firstRequest)
		}
		// The answer carries no stream sequence, so the copy it is about is read from the listener's
		// record of the daemon's publish.
		if named := fixed.daemonAnswerCopy(t); named != first[0].eventID {
			t.Errorf("the enforcing listener's record of the daemon's publish names the copy %q, want the first caller's copy %s at sequence %d", named, first[0].eventID, first[0].seq)
		}
		if all := r.copiesOf(t, send.key, payload); len(all) != 1 || !sameCopy(all[0], first[0]) {
			t.Errorf("after the daemon's publish the stream holds %d copies of the message under any key: %+v; the control expects the first caller's copy %+v alone", len(all), all, first)
		}
		if !t.Failed() {
			t.Logf("control holds: %s stored %s first at %+v; the daemon's publish was answered as a duplicate of that copy and stored no copy of its own under any key", caller, send.key, first)
		}
	})
}

// TestMsgIDClosureRefusedCallersLeaveNoFrame: on the listener with the strict refusal, the same
// calls get the reserved-key refusal and leave no frame under any key; an ordinary publish of the
// same caller still stores, and the verified daemon then stores one copy under any key, not as a
// duplicate, with one publish request that the listener records as its one accepted publish.
func TestMsgIDClosureRefusedCallersLeaveNoFrame(t *testing.T) {
	msgidCases(t, false, func(t *testing.T, family msgidFamily, caller msgidCaller) {
		r := newMsgidRig(t)
		fixed := r.listener(msgidEnforce, caller)
		r.listener(msgidObserve, caller) // the second listener on the stream, as in production
		send := r.send(family)
		r.holdRole(fixed, send.role)
		other := r.caller(fixed, caller)

		seen := len(fixed.front.exchanges())
		_, _, err := other.PublishKept(t.Context(), send.topic, send.message, send.payload, send.key)
		if err == nil {
			t.Fatalf("the %s publish of %s answered %v, want the listener's refusal", caller, send.key, err)
		}
		refused := fixed.front.exchanges()[seen:]
		if len(refused) != 1 || refused[0].status != http.StatusForbidden || refused[0].credential != string(caller) {
			t.Fatalf("the %s publish's exchanges %+v, want one 403 to that caller", caller, refused)
		}
		// Every count of the daemon's message is a count under any key: a copy that names the key, or
		// that carries the payload sent.
		_, refusedPayload := sentPublish(t, refused[0].request)
		if copies := r.copiesOf(t, send.key, refusedPayload); len(copies) != 0 {
			t.Fatalf("the refused %s publish of %s left %+v in the stream, want no frame under any key", caller, send.key, copies)
		}

		// The ordinary publish carries other content than the daemon's message, so the count of that
		// message under any key below does not take it for a copy.
		ordinary := "msgid-ordinary-" + strconv.FormatInt(time.Now().UnixNano(), 36)
		if _, _, err := other.PublishKept(t.Context(), send.topic, "msgid closure ordinary", map[string]string{"ordinary": ordinary}, ordinary); err != nil {
			t.Fatalf("the %s publish under the ordinary key %s: %v, want it stored", caller, ordinary, err)
		}
		if copies := r.stored(t, ordinary); len(copies) == 0 {
			t.Fatalf("the %s publish under the ordinary key %s left no copy (%s)", caller, ordinary, r.streams(t))
		}

		seen = len(fixed.front.exchanges())
		if _, _, err := r.daemon(fixed).PublishKept(t.Context(), send.topic, send.message, send.payload, send.key); err != nil {
			t.Fatalf("the daemon's publish of %s: %v, want it stored", send.key, err)
		}
		daemon := fixed.front.exchanges()[seen:]
		if len(daemon) == 0 || daemon[len(daemon)-1].credential != "dpop" || daemon[len(daemon)-1].duplicate {
			t.Fatalf("the daemon's publish exchanges %+v, want a DPoP publish answered as no duplicate", daemon)
		}
		// The daemon's publish is one request and one accepted record: a second frame of the daemon
		// under another key and with other content, which the count of copies below does not see, fails
		// the request count here or the record check at the end.
		if sent := publishes(daemon); len(sent) != 1 {
			t.Errorf("the daemon's publish made %d publish requests through the listener's front, want one: %+v", len(sent), sent)
		}
		_, payload := lastPublish(t, daemon)
		stored := r.copiesOf(t, send.key, payload)
		r.forwardedOnce(t, send.key, stored)
		if stored[0].payload != payload {
			t.Fatalf("the stored copy carries the payload %q and the daemon sent %q: the count by payload would see no copy under another key", stored[0].payload, payload)
		}
		if named := fixed.daemonAnswerCopy(t); named != stored[0].eventID {
			t.Errorf("the listener's record of the daemon's publish names the copy %q, want the copy it stored, %s at sequence %d", named, stored[0].eventID, stored[0].seq)
		}
	})
}

// TestMsgIDClosureRestartAcksOriginalSequence: the daemon's outbox sends a row, the listener stores
// it and its answer is lost; the runner restarts from the same PostgreSQL row and retries through a
// fresh listener process, which no earlier answer of this send reached. The retry sends the first
// send's bytes under its key; the answer the daemon gets is a duplicate, and the listener's record
// of that answer names the original copy, the one it read at JetStream's sequence; and the stream
// keeps that one copy of the message under any key. A caller refused in between stores nothing
// under the key, while its publish under an ordinary key still stores.
//
// Its four cases run at once: one after another they took 32.6 s of Go time on a slow build node,
// where the part's 60 s deadline leaves its waits about 33 s, and its last case ran out of time.
func TestMsgIDClosureRestartAcksOriginalSequence(t *testing.T) {
	msgidCases(t, true, func(t *testing.T, family msgidFamily, caller msgidCaller) {
		r := newMsgidRig(t)
		ctx := t.Context()
		cfg := workflowConfig(t, r.natsURL)
		st := openTestStore(t, cfg)
		migrateTestStore(t, ctx, cfg.PostgresDSN, st)
		records := record.NewStore()
		send := r.send(family)
		row := mustOutboxRow(t, send.issue, send.record, time.Now())
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			row.ID, err = records.EnqueueID(ctx, tx, row)
			return err
		}); err != nil {
			t.Fatalf("enqueue the %s row: %v", family, err)
		}
		claimRow := func(now time.Time) record.OutboxRow {
			var claimed record.OutboxRow
			var ok bool
			if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				claimed, ok, err = records.ClaimRow(ctx, tx, row.ID, now, time.Minute)
				return err
			}); err != nil || !ok {
				t.Fatalf("claim outbox row %d at %s: claimed %t, %v", row.ID, now.Format(time.RFC3339), ok, err)
			}
			return claimed
		}
		runner := func(through *msgidListener) *outbox {
			return &outbox{pool: st.Pool(), records: records, notices: r.daemon(through), project: r.project,
				log: quietLogger(), now: time.Now, clock: supervise.RealClock{}}
		}

		first := r.listener(msgidEnforce, caller)
		r.holdRole(first, send.role)
		first.front.dropAnswers.Store(true)
		held := claimRow(time.Now())
		key, err := record.SendKey(held, send.record, r.project, false)
		if err != nil {
			t.Fatalf("the key of outbox row %d: %v", held.ID, err)
		}
		send.key = key
		if _, _, err := runner(first).sendAttempt(ctx, held, send.topic, send.message, send.record, true, nil, nil); err == nil {
			t.Fatal("the first send succeeded through a front that drops every answer")
		}
		firstSent := publishes(first.front.exchanges())
		if len(firstSent) != 1 {
			t.Fatalf("the first send made %d publishes through its front, want one: %+v", len(firstSent), firstSent)
		}
		// Every count of the message's copies is a count under any key: a copy that names the key, or
		// that carries the payload the first send sent.
		sent := firstSent[0].request
		_, payload := sentPublish(t, sent)
		stored := r.copiesOf(t, send.key, payload)
		r.forwardedOnce(t, send.key, stored)
		if stored[0].payload != payload {
			t.Fatalf("the stored copy carries the payload %q and the first send sent %q: the count by payload would see no copy under another key", stored[0].payload, payload)
		}

		fresh := r.listener(msgidEnforce, caller)
		seen := len(fresh.front.exchanges())
		if _, _, err := r.caller(fresh, caller).PublishKept(ctx, send.topic, send.message, send.payload, send.key); err == nil {
			t.Fatalf("the %s publish of %s between the attempts was stored, want the refusal", caller, send.key)
		}
		if between := fresh.front.exchanges()[seen:]; len(between) != 1 || between[0].status != http.StatusForbidden || between[0].credential != string(caller) {
			t.Fatalf("the %s publish between the attempts: exchanges %+v, want one 403 to that caller", caller, between)
		}
		if between := r.copiesOf(t, send.key, payload); !slices.EqualFunc(stored, between, sameCopy) {
			t.Fatalf("after the refused %s publish the stream holds %+v under any key, want the original %+v alone", caller, between, stored)
		}
		// The ordinary publish carries other content than the daemon's, so the count of the daemon's
		// message under any key below does not take it for a copy.
		ordinary := "msgid-ordinary-" + strconv.FormatInt(time.Now().UnixNano(), 36)
		if _, _, err := r.caller(fresh, caller).PublishKept(ctx, send.topic, "msgid closure ordinary", map[string]string{"ordinary": ordinary}, ordinary); err != nil {
			t.Fatalf("the %s publish under the ordinary key %s through the fresh listener: %v, want it stored", caller, ordinary, err)
		}
		if copies := r.stored(t, ordinary); len(copies) == 0 {
			t.Fatalf("the %s publish under the ordinary key %s left no copy (%s)", caller, ordinary, r.streams(t))
		}

		again := claimRow(time.Now().Add(2 * time.Minute))
		if again.FirstPublish == nil || again.FirstPublish.DedupeKey != send.key {
			t.Fatalf("the row read again keeps the first publish %+v, want its key %s", again.FirstPublish, send.key)
		}
		rebuilt, err := record.SendKey(again, send.record, r.project, false)
		if err != nil || rebuilt != send.key {
			t.Fatalf("the key built again from the row read back is %q (%v), want the unchanged %s", rebuilt, err, send.key)
		}
		seen = len(fresh.front.exchanges())
		_, _, retryErr := runner(fresh).sendAttempt(ctx, again, send.topic, send.message, send.record, true, nil, nil)
		retried := publishes(fresh.front.exchanges()[seen:])
		if len(retried) == 0 {
			t.Fatalf("the restarted send (%v) made no publish through the fresh listener's front", retryErr)
		}
		// Each check below reports on its own, so a fault shows every check it breaks.
		// What the retry sent: the first send's bytes, under its key.
		for _, e := range retried {
			if key, _ := sentPublish(t, e.request); key != send.key || !bytes.Equal(e.request, sent) {
				t.Errorf("the restarted send sent the key %s and the bytes %s; want the first send's key %s and bytes %s", key, e.request, send.key, sent)
			}
		}
		// What the retry got: the listener's answer, as the front relayed it to the daemon. The answer
		// carries no stream sequence, so the copy it is about is read from the listener's record of
		// that request, and the copies from the stream.
		answer := retried[len(retried)-1]
		if retryErr != nil || answer.credential != "dpop" || answer.status != http.StatusOK || !answer.duplicate {
			t.Errorf("the restarted send returned %v; its %s publish was answered %d %s; want a DPoP publish answered 200 as a duplicate", retryErr, answer.credential, answer.status, answer.body)
		}
		if answered := fresh.daemonAnswerCopy(t); answered != stored[0].eventID {
			t.Errorf("the fresh listener's record of the restarted send names the copy %q, want the original copy %s at sequence %d", answered, stored[0].eventID, stored[0].seq)
		}
		// What the stream holds: the original copy alone, under any key.
		after := r.copiesOf(t, send.key, payload)
		if len(after) != 1 || !sameCopy(after[0], stored[0]) || !bytes.Equal(after[0].data, stored[0].data) {
			t.Errorf("after the restarted send the stream holds %d copies of the message under any key: %+v; want the original %+v alone", len(after), after, stored)
		}
		if !t.Failed() {
			t.Logf("the restarted send sent the first send's bytes under %s, was answered as a duplicate of the copy at sequence %d, and stored nothing: %+v", send.key, stored[0].seq, after)
		}
	})
}

type msgidRig struct {
	t       *testing.T
	broker  *ciphertest.Rig
	natsURL string
	js      jetstream.JetStream
	account string
	binary  string
	client  *cipherclient.Client
	// project is the daemon's project token, as boot reads it from its configured project.
	project string
	// holder is the live session that holds each role the rig sends to; holdRole sets it.
	holder string
	// listeners counts the listeners the rig has started; it numbers their machine IDs.
	listeners int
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
	return r
}

type msgidListener struct {
	front    *msgidFront
	listener *testenvoy.Listener
	// bearer is the listener's shared bearer, or empty when it takes none.
	bearer string
}

// listener starts a listener process on the rig's stream under policy, behind a front whose URL is
// the listener's ENVOY_PUBLIC_URL. For the no_identity caller it takes no shared bearer, so a request
// without a credential reaches its routes, as on an open loopback listener. Each listener has a
// machine ID of its own, as each production listener does: a listener binds the durable named by
// its machine ID (bus.ListenerDurable) and is healthy only once it holds it, so a second live
// process with the same machine ID would wait on the first's durable and never come up.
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
	bearer := l.Token()
	if caller == msgidNoIdentity {
		bearer = ""
	}
	return &msgidListener{front: front, listener: l, bearer: bearer}
}

// holdRole makes one live session the holder of role, as a Legion agent claims its role: the
// session reads its relay subject and answers each relay, registers with its own consumer, and
// claims role. Sessions and roles are in the server's buckets, so every listener of the rig sees
// the holder. These calls go straight to the listener, not through the front, so the front records
// the publishes alone.
func (r *msgidRig) holdRole(through *msgidListener, role string) {
	r.t.Helper()
	session := fmt.Sprintf("ses-msgid-holder-%d", time.Now().UnixNano())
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
}

// call posts body to the listener itself, with its shared bearer when it takes one.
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
	return listenerCredential{transport: cipherclient.NewTokenTransport(r.client, http.DefaultTransport)}.publisher(through.front.URL)
}

func (r *msgidRig) caller(through *msgidListener, caller msgidCaller) notify.Publisher {
	if caller == msgidSharedBearer {
		return notify.New(through.front.URL, through.listener.Token())
	}
	return notify.New(through.front.URL, "")
}

type msgidSend struct {
	issue, topic, message, key, role string
	record                           record.OutboxPayload
	payload                          any
}

// send is one daemon publish of family, with the key the daemon's own builder makes.
func (r *msgidRig) send(family msgidFamily) msgidSend {
	r.t.Helper()
	issue := ciphertest.ExchangeProject + "-1"
	token, err := claim.NewToken(r.project, issue, claim.RoleMerger)
	if err != nil {
		r.t.Fatal(err)
	}
	row := record.OutboxRow{ID: time.Now().UnixNano() % 1_000_000, Issue: issue, CreatedAt: time.Now().UTC().Truncate(time.Microsecond)}
	s := msgidSend{issue: issue, topic: notify.RoleTopicPrefix + string(token), role: string(token), message: "msgid closure " + string(family)}
	switch family {
	case msgidOutbox:
		s.record = record.Notice{Kind: "phase-finished", Role: claim.RoleMerger, Phase: phase.Merging, Reason: "the msgid closure proof"}
	case msgidUpdateAsk:
		s.record = record.UpdateAsk{Role: claim.RoleMerger, Claim: token, Round: supervise.PodRound("msgid-pod"), Pod: "msgid-pod", Text: "the msgid closure proof"}
	}
	s.payload = s.record
	if s.key, err = record.SendKey(row, s.record, r.project, false); err != nil {
		r.t.Fatal(err)
	}
	prefix := map[msgidFamily]string{msgidOutbox: "legion-outbox:", msgidUpdateAsk: "legion-update-ask:"}[family]
	if !strings.HasPrefix(s.key, prefix) {
		r.t.Fatalf("the %s builder made the key %s, want one that begins %s", family, s.key, prefix)
	}
	return s
}

type msgidCopy struct {
	stream, subject, msgID, eventID string
	dedupeKey, summary, payload     string
	seq                             uint64
	data                            []byte
}

func sameCopy(a, b msgidCopy) bool {
	return a.stream == b.stream && a.subject == b.subject && a.seq == b.seq && a.msgID == b.msgID && a.eventID == b.eventID
}

// stored reads every message stream of the server and returns each message whose envelope or
// message ID names key, as it is or as the key of a role forward. Key-value and object buckets are
// not message streams and are skipped. The tests read ordinary keys with it; each count of a daemon
// message's copies uses copiesOf, which also sees a copy under another key.
func (r *msgidRig) stored(t *testing.T, key string) []msgidCopy {
	t.Helper()
	return r.scan(t, func(c msgidCopy) bool { return namesKey(c, key) })
}

// copiesOf returns every copy of a message in the server's message streams under any key: each
// message stored returns, and each message whose envelope carries payload, whatever its key.
func (r *msgidRig) copiesOf(t *testing.T, key, payload string) []msgidCopy {
	t.Helper()
	if payload == "" {
		t.Fatal("copiesOf needs the message's payload: an empty one would match every message that carries none")
	}
	return r.scan(t, func(c msgidCopy) bool { return namesKey(c, key) || c.payload == payload })
}

func namesKey(c msgidCopy, key string) bool {
	return bytes.Contains(c.data, []byte(strconv.Quote(key))) || bytes.Contains(c.data, []byte(strconv.Quote(msgidRoleForwardPrefix+key))) ||
		strings.Contains(c.msgID, key)
}

func (r *msgidRig) scan(t *testing.T, match func(msgidCopy) bool) []msgidCopy {
	t.Helper()
	ctx := t.Context()
	var copies []msgidCopy
	for _, name := range r.streamNames(t) {
		if strings.HasPrefix(name, "KV_") || strings.HasPrefix(name, "OBJ_") {
			continue
		}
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
			c := msgidCopy{stream: name, subject: msg.Subject, msgID: msg.Header.Get(nats.MsgIdHdr), eventID: envelope.EventID,
				dedupeKey: envelope.DedupeKey, summary: envelope.PayloadSummary, payload: envelope.Payload, seq: msg.Sequence, data: msg.Data}
			if match(c) {
				copies = append(copies, c)
			}
		}
	}
	return copies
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

// msgidRoleForwardPrefix is contracts.RoleForwardDedupePrefix (packages/envoy/internal/contracts/dedupe.go),
// which the listener puts before the key of a role publish it forwards to the holder.
const msgidRoleForwardPrefix = "envoy.role.forward."

// forwardMsgID is the Nats-Msg-Id the listener gives its forward of a daemon-keyed role publish to
// the rig's holder, made as the listener makes it: pastWithdrawn.forward (role_forward_retry.go) is
// bus.KeyedMsgID(forwarded, contracts.LegacyAgentSubject(holder)), roleSend.forwarded (confirmed.go)
// puts msgidRoleForwardPrefix before the key, and bus.MsgIDKey (internal/bus/nats.go) keeps a
// legion- key as it is and follows a legion-outbox: key with '#' and the hex SHA-256 of the decimal
// byte length of the summary, ':', the summary and the payload. The summary and the payload are the
// stored envelope's, as the listener built them from the publish.
func (r *msgidRig) forwardMsgID(key, summary, payload string) string {
	base := msgidRoleForwardPrefix + key
	if strings.HasPrefix(key, "legion-outbox:") {
		sum := sha256.Sum256([]byte(strconv.Itoa(len(summary)) + ":" + summary + payload))
		base += "#" + hex.EncodeToString(sum[:])
	}
	return base + ":" + r.holderSubject()
}

func (r *msgidRig) holderSubject() string {
	return "notifications.agent." + r.holder
}

// forwardedOnce holds when the stream keeps one copy under key: the listener's forward to the rig's
// holder, on the holder's subject, under the forward's key and the message ID the listener makes.
func (r *msgidRig) forwardedOnce(t *testing.T, key string, copies []msgidCopy) {
	t.Helper()
	if len(copies) != 1 {
		t.Fatalf("%d copies of %s, want the one forward to %s: %+v (%s)", len(copies), key, r.holder, copies, r.streams(t))
	}
	c := copies[0]
	want := r.forwardMsgID(key, c.summary, c.payload)
	if c.subject != r.holderSubject() || c.dedupeKey != msgidRoleForwardPrefix+key || c.msgID != want {
		t.Fatalf("the copy of %s is on %s under the key %s and the message ID %s, want %s, %s and %s",
			key, c.subject, c.dedupeKey, c.msgID, r.holderSubject(), msgidRoleForwardPrefix+key, want)
	}
}

// msgidFront is the listener's public address: it forwards each request to the listener, records
// the credential class, request bytes, status and body of each exchange, and with dropAnswers set
// it loses the answer to a POST after the listener has given it.
type msgidFront struct {
	*httptest.Server
	target      atomic.Pointer[url.URL]
	dropAnswers atomic.Bool

	mu   sync.Mutex
	seen []msgidExchange
}

type msgidExchange struct {
	method, path, credential string
	// request is the body the front forwarded to the listener.
	request   []byte
	status    int
	body      string
	duplicate bool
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
			var answer struct {
				Duplicate bool `json:"duplicate"`
			}
			_ = json.Unmarshal(body, &answer)
			sent, _ := response.Request.Context().Value(msgidRequestBody{}).([]byte)
			f.note(msgidExchange{method: response.Request.Method, path: response.Request.URL.Path, credential: credentialClass(response.Request),
				request: sent, status: response.StatusCode, body: string(body), duplicate: answer.Duplicate})
			if f.dropAnswers.Load() && response.Request.Method == http.MethodPost {
				return errMsgidDropped
			}
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
			http.Error(w, fmt.Sprintf("front: %v", err), http.StatusBadGateway)
		},
	}
	f.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		sent, err := io.ReadAll(request.Body)
		if err != nil {
			http.Error(w, fmt.Sprintf("front: read the request: %v", err), http.StatusBadGateway)
			return
		}
		request.Body = io.NopCloser(bytes.NewReader(sent))
		proxy.ServeHTTP(w, request.WithContext(context.WithValue(request.Context(), msgidRequestBody{}, sent)))
	}))
	t.Cleanup(f.Close)
	return f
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

// publishes returns the publish requests among exchanges.
func publishes(exchanges []msgidExchange) []msgidExchange {
	var sent []msgidExchange
	for _, e := range exchanges {
		if e.method == http.MethodPost && e.path == "/v1/messages/publish" {
			sent = append(sent, e)
		}
	}
	return sent
}

// lastPublish returns the bytes and the payload text of the last publish request among exchanges.
func lastPublish(t *testing.T, exchanges []msgidExchange) (request []byte, payload string) {
	t.Helper()
	sent := publishes(exchanges)
	if len(sent) == 0 {
		t.Fatalf("no publish request among the front's exchanges %+v", exchanges)
	}
	request = sent[len(sent)-1].request
	_, payload = sentPublish(t, request)
	return request, payload
}

// sentPublish reads the message key and the payload text from the bytes of a publish request.
func sentPublish(t *testing.T, body []byte) (key, payload string) {
	t.Helper()
	var request struct {
		DedupeKey string `json:"dedupe_key"`
		Payload   string `json:"payload"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("decode the publish request %s: %v", body, err)
	}
	return request.DedupeKey, request.Payload
}

// daemonAnswerCopy returns the event ID that the listener's record line of the daemon's one
// accepted publish names. Where JetStream answers that publish as a duplicate, the listener reads
// the stored copy at the sequence JetStream names and records that copy's event ID
// (requestRecord.answerStored and requestRecord.write), so the line names the copy the answer is
// about. The line can reach the output just after the answer, so the read waits for it.
func (l *msgidListener) daemonAnswerCopy(t *testing.T) string {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		var named []string
		for line := range strings.Lines(l.listener.Output()) {
			var record struct {
				Msg        string `json:"msg"`
				Credential string `json:"credential"`
				Outcome    string `json:"outcome"`
				EventID    string `json:"event_id"`
			}
			if json.Unmarshal([]byte(line), &record) == nil && record.Msg == "listener publish" && record.Credential == "broker" && record.Outcome == "accepted" {
				named = append(named, record.EventID)
			}
		}
		if len(named) == 1 {
			return named[0]
		}
		if len(named) > 1 || time.Now().After(deadline) {
			t.Errorf("the listener recorded %d accepted publishes of the daemon, want one: %q", len(named), named)
			return ""
		}
		time.Sleep(50 * time.Millisecond)
	}
}
