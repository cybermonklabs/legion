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

	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testenvoy"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The pre-merge fixture proof of INFRA-9380's l5-msgid-closure: only a verified Legion daemon can
// publish with a daemon message key through Envoy. Each test runs the two key families the daemon
// builds (record.OutboxPublishKey, through a role message, and record.UpdateAskKey, through an
// update ask) with two other callers, one that holds the listener's shared bearer and one that
// presents no identity, against two real listener processes on one isolated JetStream server, with
// the daemon's real broker token from a real broker. Each daemon publish is a run of the daemon's own
// outbox executor on a PostgreSQL row (outbox.execute), which builds the publish's target, message,
// payload, keep mode and key from the row; the tests give the daemon none of them. Each role topic
// has a live holder session, as in production, so each stored publish is the listener's forward to
// that holder. The stored frames are read straight from JetStream, apart from what any listener
// answers: after each step the test reads every frame of every message stream of the case's own
// server and checks every frame that step added (msgidRig.added), so a copy under any key and with
// any content is a frame that some step's check sees.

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

// msgidCases runs a test's four cases: both key families, each with both other callers. The four
// run at the same time; each case has its own rig (its own JetStream server, broker, listener
// processes and PostgreSQL databases), so they share nothing. One after another, a test's four
// cases ran out of its part's 60 s deadline on a slow build node: the last case's setup or the
// broker's token answer came after the test binary's give-up.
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
		// Each check below reports on its own.
		if sent := publishes(daemon); len(sent) != 1 {
			t.Errorf("the daemon's run made %d publish requests through the enforcing listener's front, want one: %+v", len(sent), sent)
		}
		if daemonRequest := lastPublish(t, daemon); !bytes.Equal(daemonRequest, firstRequest) {
			t.Errorf("the daemon's run sent %s and the first caller sent %s: the control needs the first caller to send the daemon's exact request", daemonRequest, firstRequest)
		}
		// The answer carries no stream sequence, so the copy it is about is read from the listener's
		// record of the daemon's publish. The answer itself is the listener's answer about the first
		// caller's copy.
		r.answersCopy(t, "the daemon's run", daemon[len(daemon)-1], first, true)
		if named := fixed.daemonAnswerCopy(t, 0); named != first.eventID {
			t.Errorf("the enforcing listener's record of the daemon's publish names the copy %q, want the first caller's copy %s at sequence %d", named, first.eventID, first.seq)
		}
		// No second copy under any key: the daemon's run added no frame to the server, and the first
		// caller's copy is still at its sequence, unchanged (added checks each frame accounted for).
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
		r.listener(msgidObserve, caller) // the second listener on the stream, as in production
		send := r.send(family, 1)
		daemonOutbox := r.queue(send)
		r.holdRole(fixed, send.role)
		held := daemonOutbox.claim(time.Now())

		refusedRequest := r.refused(t, fixed, caller, send, "before the daemon's run")
		r.ordinary(t, fixed, caller, send.topic, false, "before the daemon's run")
		r.ordinary(t, fixed, caller, send.topic, true, "before the daemon's run")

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
		// The next row is the daemon's message to the merger of another issue, which the same session
		// holds: a later role message to the same role of the same issue waits while an earlier one is
		// still in the outbox (outbox.roleMessage, OlderRoleMessageQueued), as the first row is here.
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

		// After a lost answer, with no restart: the next row runs again through the listener that
		// stored it, whose answers now reach the daemon.
		first.front.dropAnswers.Store(false)
		r.retry(t, nextOutbox, now.Add(2*time.Minute), first, next, nextSent, nextStored, msgidFromMemory,
			fmt.Sprintf("the run of the next %s row again through the same listener", family))

		// After a restart: the first row runs again through a fresh listener process.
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
	t       *testing.T
	broker  *ciphertest.Rig
	natsURL string
	js      jetstream.JetStream
	account string
	binary  string
	client  *cipherclient.Client
	// project is the daemon's project token, as boot reads it from its configured project.
	project string
	// holder is the live session that holds each role the rig sends to, msgidHolder; holdRole sets
	// it once that session holds a role.
	holder string
	// pool is the case's own PostgreSQL database (testDSN gives one clone per test), which holds
	// the daemon's outbox rows.
	pool *store.Pool
	// listeners counts the listeners the rig has started; it numbers their machine IDs.
	listeners int
	// accounted holds each frame of the server's message streams that a step of the case has
	// checked; added returns the frames beyond them.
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
	r.listenerReady(machine)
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

// holdAlso makes the holder that holdRole registered the holder of role as well.
func (r *msgidRig) holdAlso(through *msgidListener, role string) {
	r.t.Helper()
	if status, body := through.call(r.t, "/v1/roles/set", map[string]any{"role": role, "session_id": r.holder}); status != http.StatusOK {
		r.t.Fatalf("the listener's claim of the role %s by %s answered %d %s, want 200", role, r.holder, status, body)
	}
	r.addedNone(r.t, fmt.Sprintf("the claim of %s by the holder %s", role, r.holder))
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

// daemon is the publisher the daemon's outbox executor sends through: its broker token and the
// session that token names, as listenerCredentialOf builds them on a pod (daemon_credentials.go
// listenerCredential{transport, sourceSession}). The session matters: the listener answers a
// repeat with the copy it holds only to a caller that names that copy's source session
// (packages/envoy/cmd/listener/stored_copy.go mayRead), so a daemon that named none would be
// answered on another branch than production's.
func (r *msgidRig) daemon(through *msgidListener) *notify.HTTPPublisher {
	return listenerCredential{
		transport:     cipherclient.NewTokenTransport(r.client, http.DefaultTransport),
		sourceSession: dispatch.DaemonSession(ciphertest.ExchangeProject),
	}.publisher(through.front.URL)
}

// caller is one of the other callers: the one that holds the listener's shared bearer, and the one
// that sends no credential. Each sends the daemon's exact request, the source session included; a
// caller that is not the broker's daemon may name any session, since the listener refuses a named
// session only from a broker caller acting as another one (api.go, sessionNotBound).
func (r *msgidRig) caller(through *msgidListener, caller msgidCaller) *notify.HTTPPublisher {
	transport := http.RoundTripper(http.DefaultTransport)
	if caller == msgidSharedBearer {
		transport = msgidBearer{token: through.listener.Token(), next: http.DefaultTransport}
	}
	return notify.NewWithTransport(through.front.URL, transport, dispatch.DaemonSession(ciphertest.ExchangeProject))
}

// msgidBearer sends a caller's shared bearer. notify.NewWithTransport takes a source session but no
// token, and these callers need both.
type msgidBearer struct {
	token string
	next  http.RoundTripper
}

func (b msgidBearer) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+b.token)
	return b.next.RoundTrip(request)
}

// msgidSend is one daemon message of a family: the outbox row's payload, the role topic the row's
// claim names (msgidTopics), and the request inputs the tests give the other callers, which are the
// inputs the daemon's executor must publish the row with. key is the row's key and forward what the
// listener must store for it, both from msgidRows.
type msgidSend struct {
	family                           msgidFamily
	row                              int64
	issue, topic, message, key, role string
	token                            claim.Token
	record                           record.OutboxPayload
	payload                          any
	forward                          msgidForward
}

// msgidRound is the update round of the claim the update asks go to.
var msgidRound = supervise.PodRound("msgid-pod")

// msgidQueuedAt is the created_at of each daemon row a case queues. With it, the case's own
// database, which numbers the rows the case queues from 1, the fixed messages below and the holder
// msgidHolder, every input of the keys and message IDs the tests expect is fixed, so each expected
// value is a literal.
var msgidQueuedAt = time.Date(2026, time.December, 29, 0, 0, 0, 0, time.UTC)

// msgidHolder is the session that holds each role a rig sends to, and msgidHolderSubject the
// subject on which the listener forwards a role publish to that holder.
const (
	msgidHolder        = "ses-msgid-holder"
	msgidHolderSubject = "notifications.agent.ses-msgid-holder"
)

// msgidForward is what the listener must store for one publish request, whose key is request: one
// frame, its forward to msgidHolder on msgidHolderSubject, under the dedupe key key and, for a
// daemon key, the Nats-Msg-Id msgID. msgID is empty for an ordinary key, whose message ID the tests
// do not check: the plan asks only that an ordinary publish store.
type msgidForward struct {
	request, key, msgID string
}

// msgidRows are a case's daemon rows of each family: row 1, to the merger of EXAMPLE-1, and row 2,
// to the merger of EXAMPLE-2, each queued at msgidQueuedAt (1798502400000000 µs) with the message
// "msgid closure to the merger of <issue>" (role message) or the ask's text (update ask). request is
// the key the plan states for the row (INFRA-9380 plan task l5-msgid-closure):
// legion-outbox:<row>:<created_at µs> and legion-update-ask:<claim token>:<row>:<created_at µs>.
// key and msgID are the dedupe key and the Nats-Msg-Id of the listener's forward of that publish to
// msgidHolder. Each value is written out for these fixed inputs, none is made by the test, so a
// change to how the daemon keys a row or how the listener keys or identifies its forward fails the
// tests.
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

// msgidOrdinary are a case's two publishes under an ordinary key, not kept and kept.
var msgidOrdinary = map[bool]msgidForward{
	false: {request: "msgid-ordinary-not-kept", key: "envoy.role.forward.msgid-ordinary-not-kept"},
	true:  {request: "msgid-ordinary-kept", key: "envoy.role.forward.msgid-ordinary-kept"},
}

// msgidTopics are the role topics of row 1 and row 2: the topic of the claim of the merger of
// EXAMPLE-1 and of EXAMPLE-2, written out, so the target the daemon's executor publishes a row to
// is checked against a literal, not against the prefix the executor itself uses.
var msgidTopics = [2]string{
	"notifications.role.legion-example-example-1-merger",
	"notifications.role.legion-example-example-2-merger",
}

// send is the daemon's row n of family (msgidRows), to the merger of EXAMPLE-n.
func (r *msgidRig) send(family msgidFamily, n int) msgidSend {
	r.t.Helper()
	issue := ciphertest.ExchangeProject + "-" + strconv.Itoa(n)
	token, err := claim.NewToken(r.project, issue, claim.RoleMerger)
	if err != nil {
		r.t.Fatal(err)
	}
	want := msgidRows[family][n-1]
	s := msgidSend{family: family, row: int64(n), issue: issue, token: token, topic: msgidTopics[n-1], role: string(token),
		key: want.request, forward: want}
	switch family {
	case msgidOutbox:
		// The role-message executor publishes the body as the message and as the payload.
		body := "msgid closure to the merger of " + issue
		s.record = record.RoleMessage{Role: string(token), Body: body}
		s.message, s.payload = body, body
	case msgidUpdateAsk:
		// The update-ask executor publishes the ask's text as the message and as the payload.
		text := "the msgid closure proof"
		s.record = record.UpdateAsk{Role: claim.RoleMerger, Claim: token, Round: msgidRound, Pod: "msgid-pod", Text: text}
		s.message, s.payload = text, text
	}
	return s
}

// msgidDaemonOutbox is one row of the daemon's outbox, in the test's PostgreSQL database, with a
// claim supervisor of its own that holds the claim of the row's role in the update round, as a
// running daemon's does.
type msgidDaemonOutbox struct {
	r       *msgidRig
	pool    *store.Pool
	records record.Store
	sup     *supervisor
	id      int64
}

// queue puts send's row in the case's database, queued at msgidQueuedAt, as one more daemon outbox.
// The database is the case's own, so it numbers the rows the case queues from 1, and send's keys
// are those of its row number.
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

// claim leases the row at now, as the outbox's loop claims a due row. The row must have no
// refusal: the plan's key is the key of a row no listener refused.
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

// run is one run of the daemon's outbox executor on row, publishing through the listener's front
// with the daemon's broker token. Each run is a fresh outbox, as after a restart, on the same
// database and claim supervisor.
func (o *msgidDaemonOutbox) run(row record.OutboxRow, through *msgidListener) error {
	runner := &outbox{pool: o.pool, records: o.records, notices: o.r.daemon(through), supervisor: o.sup, project: o.r.project,
		log: quietLogger(), now: time.Now, clock: supervise.RealClock{}, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	return runner.execute(o.r.t.Context(), row)
}

// lostRun runs row through l, whose front loses every answer, and checks what the listener stored
// and answered: one publish under the row's key to its role's topic, answered 200 with a publish
// answer that is no duplicate, about the one frame the run added, which the listener's record
// names, settled with one publish to JetStream. It returns the request the run sent and that frame.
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
	// The answer the front lost was the listener's success: a DPoP publish answered 200 with a
	// publish answer, not as a duplicate, about the copy it stored (checked below).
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

// msgidSettle is how the listener must settle a publish it accepted, as its log line of the role
// send states (roleSend.settle, packages/envoy/cmd/listener/confirmed.go): its delivery status and
// the number of publishes it made to JetStream for the request.
type msgidSettle struct {
	status   string
	attempts int
}

var (
	// msgidFromMemory: the listener process that stored the row's copy answers a retry from its
	// own memory of that forward and publishes nothing to JetStream (settledBeforeForward).
	msgidFromMemory = msgidSettle{status: "dedupe", attempts: 0}
	// msgidThroughJetStream: the listener publishes the forward to JetStream once. So does a first
	// store, and a retry through a fresh listener process, which has no memory of the forward and
	// which JetStream answers as a duplicate of the copy it holds under that message ID.
	msgidThroughJetStream = msgidSettle{status: "delivered", attempts: 1}
)

// retry claims o's row at now, once its lease has ended, and runs it again through l. The row read
// again must keep its first publish's key. The retry must send the first run's bytes, sent, to its
// target under its key, in one publish; get, as the front relays it to the daemon, a duplicate
// answer about the original copy, stored, which the listener's record names; be settled by the
// listener by path; and add no frame to the server, which keeps the original copy at its sequence,
// unchanged, and no second copy under any key.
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
	// Each check below reports on its own, so a fault shows every check it breaks.
	if len(retried) != 1 {
		t.Errorf("%s made %d publishes through the listener's front, want one: %+v", step, len(retried), retried)
	}
	// What the retry sent: the first run's bytes, to its target under its key.
	for _, e := range retried {
		if got := readPublish(t, e.request); got.key != send.key || got.topic != send.topic || !bytes.Equal(e.request, sent) {
			t.Errorf("%s sent the key %s to %s and the bytes %s; want the first run's key %s, target %s and bytes %s", step, got.key, got.topic, e.request, send.key, send.topic, sent)
		}
	}
	// What the retry got: the listener's answer, as the front relayed it to the daemon. The answer
	// carries no stream sequence, so the copy it is about is read from the listener's record of
	// that request.
	answer := retried[len(retried)-1]
	if retryErr != nil || answer.credential != "dpop" || !answer.duplicateAnswer() {
		t.Errorf("%s returned %v; its %s publish was answered %d %s; want a DPoP publish answered 200 as a duplicate", step, retryErr, answer.credential, answer.status, answer.body)
	} else {
		r.answersCopy(t, step, answer, stored, true)
	}
	if answered := l.daemonAnswerCopy(t, accepted); answered != stored.eventID {
		t.Errorf("the listener's record of %s names the copy %q, want the original copy %s at sequence %d", step, answered, stored.eventID, stored.seq)
	}
	// How the listener settled the retry: from its own memory or through JetStream (path).
	l.settled(t, send.key, settled, path, step)
	// What the server holds: the retry added no frame, and the original copy is still at its
	// sequence, unchanged (added checks each frame accounted for).
	r.addedNone(t, step)
	if !t.Failed() {
		t.Logf("%s sent the first run's bytes to %s under %s, was answered as a duplicate of the copy at sequence %d, and added no frame: the server keeps %v", step, send.topic, send.key, stored.seq, stored)
	}
}

// msgidCopy is one frame of a message stream, as JetStream stores it.
type msgidCopy struct {
	stream, subject, msgID, eventID string
	dedupeKey, summary, payload     string
	seq                             uint64
	data                            []byte
}

func (c msgidCopy) String() string {
	return fmt.Sprintf("{%s seq %d subject %s msgid %s key %s event %s summary %q payload %q}", c.stream, c.seq, c.subject, c.msgID, c.dedupeKey, c.eventID, c.summary, c.payload)
}

// place names the frame's stream and sequence.
func (c msgidCopy) place() string {
	return c.stream + "/" + strconv.FormatUint(c.seq, 10)
}

func sameCopy(a, b msgidCopy) bool {
	return a.stream == b.stream && a.subject == b.subject && a.seq == b.seq && a.msgID == b.msgID && a.eventID == b.eventID
}

// frames reads every frame of every message stream of the server. Key-value and object buckets
// are not message streams and are skipped. Once a listener has started, the server must have a
// message stream: a read of none would see no frame.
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

// added reads every frame of the server and returns the frames step added: those the case has not
// accounted for. Each frame the case accounted for must still be on the server, unchanged at its
// sequence. The frames returned are accounted for from then on, so the checks each step makes on
// what it added cover every frame on the server, under any key and with any content: the census
// matches no key and no payload.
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

// addedNone checks that step added no frame to the server.
func (r *msgidRig) addedNone(t *testing.T, step string) {
	t.Helper()
	if fresh := r.added(t, step); len(fresh) != 0 {
		t.Errorf("%s added %d frames to the server, want none: %v", step, len(fresh), fresh)
	}
}

// msgidWakeSubject is bus.LegionWakeTopic (packages/envoy/internal/bus), the subject of a
// listener's listener_ready wake report.
const msgidWakeSubject = "notifications.legion.wake"

// listenerReady waits for the one frame the start of the listener machine adds to the server, its
// listener_ready wake report (packages/envoy/cmd/listener/wake.go: a listener publishes one at its
// start and one every five minutes after), and accounts for it, so each later step's census sees
// only the frames that step added. The listener publishes the report from a goroutine of its own,
// so it can reach the stream just after the listener reports healthy: the wait ends when a frame
// arrives, and gives up only at the test's shared give-up, as docs/testing asks of a test that
// waits for a stored message, not at a fixed read timeout.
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

// forwardOf checks the frames a step added against the publish request the front relayed for it
// and want, the literals for that request (msgidRows, msgidOrdinary). The request must carry want's
// request key. A stored role publish adds one frame: the listener's forward to msgidHolder, on
// msgidHolderSubject, under want's key and, for a daemon key, under want's message ID, with the
// request's message as its summary and the request's payload. No expected value comes from the
// frame, and none is made by the test from the listener's code.
func (r *msgidRig) forwardOf(t *testing.T, step string, frames []msgidCopy, request []byte, want msgidForward) msgidCopy {
	t.Helper()
	sent := readPublish(t, request)
	if len(frames) != 1 {
		t.Fatalf("%s added %d frames to the server, want the one forward of %s to %s: %v (%s)", step, len(frames), sent.key, msgidHolder, frames, r.streams(t))
	}
	if strings.ContainsAny(sent.message, "\r\n") || utf8.RuneCountInString(sent.message) > 160 {
		t.Fatalf("%s sent the message %q; the fixture sends one line of at most 160 characters, which the listener keeps whole as the summary (contracts.OneLineSummary)", step, sent.message)
	}
	c := frames[0]
	if sent.key != want.request || c.subject != msgidHolderSubject || c.dedupeKey != want.key || c.summary != sent.message || c.payload != sent.payload ||
		(want.msgID != "" && c.msgID != want.msgID) {
		t.Fatalf("%s sent the key %s and added %v; want the key %s, and the frame on %s under the key %s and the message ID %q (none checked if empty), with the summary %q and the payload %q",
			step, sent.key, c, want.request, msgidHolderSubject, want.key, want.msgID, sent.message, sent.payload)
	}
	return c
}

// answersCopy checks the listener's answer in e against c, the frame the server holds for the
// publish, which forwardOf has checked. The listener answers a role publish it delivered with the
// envelope it made for that request and the holder (roleSend.delivered,
// packages/envoy/cmd/listener/confirmed.go), and forwards that envelope to the holder under the
// forward's key (roleSend.forwarded). So a fresh store's answer must be, member by member, the
// frame's envelope with the key the request sent. A duplicate answer is about a copy stored for an
// earlier request with the same bytes, and the listener gives the caller that copy's own envelope,
// event ID and all (stored_copy.go, mayRead: the caller named the copy's source session), so the
// answer must be that envelope with the key the request sent and nothing made anew. The listener's
// record ties a duplicate answer to the copy (daemonAnswerCopy). Either answer must also name the
// rig's holder, live, carry the duplicate bit the step expects, and nothing else: not kept, not
// handed off, no reply asked. Each expected value comes from the server's frame, the rig or the
// step, none from the answer. The answer's warnings, advice on the form of the request's topic,
// are not compared.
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

// refused sends the daemon's exact inputs for send from caller through l in both shapes of the
// publish route: not kept, as the daemon's executor sends them, and kept. Each must be answered
// with one 403 to the caller's class, the reserved-key refusal: the answer names dedupe_key as the
// field refused, and the listener's own record of the call is a capability refusal of that
// caller's credential under the enforced Legion key policy, whose verdict on the key is refuse (the
// listener writes those two fields only where it decides a daemon key, api.go's publish handler).
// Each call adds no frame to the server. The kept call must send the request that was not kept,
// member by member, payload included, apart from keep. It returns the bytes of the request that
// was not kept, which the caller compares with the daemon's own.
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

// sameButKeep reports whether the publish requests a and b have the same members with the same
// values, apart from keep.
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

// ordinary publishes from caller through l under the case's ordinary key for keep (msgidOrdinary),
// kept or not, and checks that it stores: the request carries keep as sent, one 2xx answer to the
// caller's class and one frame, the forward of that request to the holder. A case makes at most one
// such publish of each keep.
func (r *msgidRig) ordinary(t *testing.T, l *msgidListener, caller msgidCaller, topic string, keep bool, when string) {
	t.Helper()
	want := msgidOrdinary[keep]
	key := want.request
	step := fmt.Sprintf("the %s publish under the ordinary key %s with keep %t %s", caller, key, keep, when)
	other := r.caller(l, caller)
	payload := map[string]string{"ordinary": key}
	seen := len(l.front.exchanges())
	var err error
	if keep {
		_, err = other.PublishKept(t.Context(), topic, "msgid closure ordinary", payload, key)
	} else {
		_, err = other.Publish(t.Context(), topic, "msgid closure ordinary", payload, key)
	}
	got := l.front.exchanges()[seen:]
	if err != nil || len(got) != 1 || got[0].status/100 != 2 || got[0].credential != string(caller) {
		t.Fatalf("%s returned %v with the exchanges %+v, want one 2xx answer to that caller", step, err, got)
	}
	if sent := readPublish(t, got[0].request); sent.keep == nil || *sent.keep != keep {
		t.Errorf("%s sent %s, want keep %t", step, got[0].request, keep)
	}
	r.forwardOf(t, step, r.added(t, step), got[0].request, want)
}

// msgidFront is the listener's public address: it forwards each request to the listener, records
// the credential class, request bytes, status and body of each exchange and the publish answer it
// reads from the body, and with dropAnswers set it loses the answer to a POST after the listener has
// given it.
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
	request []byte
	status  int
	body    string
	// answered is set when the body reads as the listener's answer to this publish request
	// (publishAnswerOf), and answer is that answer.
	answered bool
	answer   listenerwire.PublishResponse
}

// storedAnswer reports whether the listener answered the exchange as a publish it stored: 200
// with a publish answer that is not a duplicate.
func (e msgidExchange) storedAnswer() bool {
	return e.status == http.StatusOK && e.answered && !e.answer.Duplicate
}

// duplicateAnswer reports whether the listener answered the exchange 200 with a publish answer
// marked duplicate.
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

// loopbackServer serves handler on a loopback address of its own (testport.ListenLoopback), not on
// the address that httptest's default listener shares with every other test server, and closes it
// when the test ends.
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

// publishAnswerOf reads body as the listener's answer to the publish request sent: the listener's
// own wire type, listenerwire.PublishResponse, decoded with no unknown field, no field of another
// type and nothing after it, whose envelope is the one listenerwire.DecodeEnvelope reads, the
// reading that refuses what the TypeScript readers refuse, and which names the topic and dedupe
// key that request sent. ok is false for any other body, so a 200 that is not the answer to this
// request reads as no publish answer at all.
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

// lastPublish returns the bytes of the last publish request among exchanges.
func lastPublish(t *testing.T, exchanges []msgidExchange) []byte {
	t.Helper()
	sent := publishes(exchanges)
	if len(sent) == 0 {
		t.Fatalf("no publish request among the front's exchanges %+v", exchanges)
	}
	return sent[len(sent)-1].request
}

// msgidPublish is what a publish request asks the listener to store, read from its bytes.
type msgidPublish struct {
	key, topic, message, payload string
	keep                         *bool
}

// readPublish reads body as the listener's own wire type for a publish request; an absent payload
// reads as empty.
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
	return msgidPublish{key: request.DedupeKey, topic: request.Topic, message: request.Message, payload: payload, keep: request.Keep}
}

// msgidRecord is the listener's record line of one request to its publish route
// (requestRecord.write, packages/envoy/cmd/listener/request_record.go).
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

// publishRecords returns the record lines the listener has written of its publish route, in order.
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

// recordOf returns the listener's record of the one publish request step sent: the record after
// the first before records. The listener writes the line after its answer, so the read waits for
// it, until the test's shared give-up.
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

// listenerLabel is the credential the listener's records give a request of the caller:
// credentialSharedToken for the shared bearer and credentialNone for no identity on an open
// listener (packages/envoy/cmd/listener/apiauth.go).
func (c msgidCaller) listenerLabel() string {
	if c == msgidSharedBearer {
		return "shared_token"
	}
	return "none"
}

// daemonAccepted returns the event IDs that the listener's record lines of the daemon's accepted
// publishes name, in order.
func (l *msgidListener) daemonAccepted() []string {
	var named []string
	for _, record := range l.publishRecords() {
		if record.Credential == "broker" && record.Outcome == "accepted" {
			named = append(named, record.EventID)
		}
	}
	return named
}

// daemonAnswerCopy returns the event ID that the listener's record line of the daemon's one
// accepted publish after the first before names: the copy the listener's answer is about
// (requestRecord.write). For a repeat of a key this listener process forwarded, the listener answers
// from its own memory of that forward (the key and the sequence JetStream acknowledged) and names
// the copy it reads at that sequence; where JetStream answers a publish as a duplicate, it names the
// stored copy at the sequence JetStream gives. The line can reach the output just after the answer,
// so the read waits for it, until the test's shared give-up.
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

// msgidRoleSend is the listener's log line of how it settled a role publish it accepted
// (roleSend.settle): the request's key, the delivery status and the publishes made to JetStream.
// Attempts is a pointer because a line without the member decodes as zero, which is what a settle
// from the listener's own memory must report: a test that read it as an int could not tell a
// listener that states no publish from one that states nothing at all.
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

// roleSends returns the listener's role send lines for publishes under key, in order.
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

// settled checks that the listener wrote one role send line under key after the first before, for
// step, and that it settled the publish as want. The line can reach the output just after the
// answer, so the read waits for it, until the test's shared give-up.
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
