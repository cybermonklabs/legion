package main

// event_lines_live_test.go is l-v-listener-lines: one listener process of the event lines build, on
// a NATS server of the test's own, with every line it writes kept, driven through each event the
// listener writes a line for (packages/envoy/docs/queries/schemas.md): each delivery outcome for a
// session recipient and a role recipient, a frame its session never confirms, a message a session
// publishes on a topic it follows, acknowledgements and naks on its own durable, webhook
// deliveries of each result and a check run's three observations, the delete route's answers,
// session starts and ends, role sends on every path and from every caller class, a role claim
// deleted before a mark, and a JetStream API error answer. The parent drives every event once and
// keeps a ledger of what it caused; each subtest then reads the kept lines of one event, and the
// last runs each query file of the docs over the lines in the copy's form, with the run's stream
// and consumer reads, against the ledger.

import (
	"bytes"
	"cmp"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/linequery"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	// linesMachine and linesReplica are the listener's machine id and the replica it logs as its
	// instance, which every line's stamp names.
	linesMachine = "lines-a"
	linesReplica = "lines-replica"
	// linesMarkEvery is the build's mark interval (main.eventMarkIntervalBuild), and linesKeepWindow
	// its kept-copy window (main.roleKeepWindowBuild), short so a kept copy expires within the run.
	linesMarkEvery  = 2 * time.Second
	linesKeepWindow = 10 * time.Second
	// linesProject is the Legion daemon's project, and linesDispatch the principal the listener
	// takes as Dispatch's (ENVOY_DISPATCH_PRINCIPAL).
	linesProject  = "LINES"
	linesDispatch = "system:serviceaccount:lines:dispatch"
	// The webhook routes' secrets and the GitHub hook id every delivery carries.
	linesGitHubSecret = "lines-github-secret"
	linesSlackSecret  = "lines-slack-secret"
	linesHook         = "424242"
	// linesBody begins every text a message, a webhook body or a frame of the run carries, which no
	// line may hold.
	linesBody = "lines-body-"
	// linesTeam is the team topic the session recipient follows and publishes on, and
	// linesUnfollowed one nobody follows.
	linesTeam       = "notifications.team.lines"
	linesUnfollowed = "notifications.team.lines-unfollowed"
	// The roles of the run: the live holder's, the silent holder's, one kept with no holder until
	// its copy expires, one kept and then forwarded, and one claimed and deleted.
	linesRole         = "lines-reviewer"
	linesSilentRole   = "lines-silent"
	linesUnheldRole   = "lines-unheld"
	linesKeptRole     = "lines-kept"
	linesReleasedRole = "lines-released"
)

// linesOwnLanes is the subject families of the listener's own lanes, which its durable never takes.
var linesOwnLanes = []string{"envoy_kept", "envoy_resume", "envoy_takeover"}

// eventLinesBinary is the event lines build: the observation build, whose presence observer steps
// on its controlled clock, with the store wait of the observation tests, a short kept-copy window
// and a short mark interval.
func eventLinesBinary(t *testing.T) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
		"main.storeRequestWaitBuild=150s",
		"main.roleKeepWindowBuild=" + linesKeepWindow.String(),
		"main.eventMarkIntervalBuild=" + linesMarkEvery.String(),
	}})
}

// linesRecipient is the recipient a delivery line names: its kind and the session id or role name.
type linesRecipient struct{ kind, name string }

func sessionRecipient(id string) linesRecipient { return linesRecipient{"session", id} }
func roleRecipient(role string) linesRecipient  { return linesRecipient{"role", role} }

// linesFrame is one frame a stand-in of the run received, with the replies its rule sent. notice
// is a frame the relay sent in place of a message too large to relay (publishTooLargeNotice).
type linesFrame struct {
	recipient linesRecipient
	seq       uint64
	subject   string
	delivered uint64
	words     []string
	notice    bool
}

// linesWebhook is one webhook delivery's line as the ledger expects it.
type linesWebhook struct {
	route, event, action, hook, result, observation string
	bodyBytes                                       int
}

// linesRoleSend is one role send's line as the ledger expects it.
type linesRoleSend struct{ path, role, class, caller string }

// linesHeld is one change of the role claims the run made: the count it leaves, between the moment
// its request was sent and the moment it was answered.
type linesHeld struct {
	sent, answered time.Time
	held           int
}

// linesLedger is what the run caused, which each subtest and query is held to.
type linesLedger struct {
	mu     sync.Mutex
	frames []linesFrame
	// recipients is the session and role recipients of each stored message the run caused, by its
	// stream sequence; a message stored on an agent or team subject that is not here is one the
	// run did not model.
	recipients map[uint64][]linesRecipient
	// expired is each many-message expiry and gap line, by session: the reason (or gap) and the
	// messages.
	many            []linesMany
	webhooks        []linesWebhook
	deregistrations map[[2]string]int
	starts          []string
	ends            [][2]string
	roleSends       []linesRoleSend
	held            []linesHeld
	// unconfirmed is the stream sequence of the frame the session recipient never confirmed.
	unconfirmed uint64
	// deleted is the sequences the run deleted from the stream.
	deleted []uint64
	// deletedAcked is, by subject family, the messages beside the gap's own that the gap case
	// deleted once the durable had taken them, so their acknowledgements count though the stream
	// read no longer holds them.
	deletedAcked map[string]int
	// keptExpired is the kept copy that expired with no holder, and its dead letter's sequence.
	keptExpired, deadLetter uint64
	// handoff is the hand-off the run stored, which the durable acknowledges unread.
	handoff uint64
	// durableAcked is a message on a session's agent subject, held for its consumer: a nak at its
	// first delivery to the durable and an ack at its next.
	durableAcked uint64
	// secrets is every credential and secret of the run, and markers every delivery id, which no
	// line may hold.
	secrets []string
}

// linesMany is one line of the many-message form.
type linesMany struct {
	session, outcome, reason string
	messages                 uint64
}

func (l *linesLedger) addFrame(f linesFrame) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.frames = append(l.frames, f)
}

func (l *linesLedger) caused(seq uint64, recipients ...linesRecipient) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recipients[seq] = append(l.recipients[seq], recipients...)
}

// linesRun is the run's server, its listener, the callers of every class and the ledger.
type linesRun struct {
	uri       string
	listener  *listenertest.Listener
	publisher *bus.Client
	broker    *ciphertokentest.StubBroker
	caller    *ciphertokentest.Caller
	dispatch  string
	ledger    *linesLedger
	started   time.Time
	// durableInfo is the server's 10014 answers to the reads of the listener's durable.
	durableInfo *durableInfoAnswers

	readsMu sync.Mutex
	reads   []linequery.Consumer
	// stopReads ends the consumer-list reads; readsDone closes once they have.
	stopReads chan struct{}
	readsDone chan struct{}
}

// newLinesRun starts the run's NATS server, with a max payload small enough that a frame of a
// stored message can be too large to relay, the stub broker and issuer, and the listener, which
// serves the shared token, broker tokens, Dispatch's projected token and both webhook routes, with
// a sender limit of one message a minute.
func newLinesRun(t *testing.T) *linesRun {
	t.Helper()
	r := &linesRun{ledger: &linesLedger{recipients: map[uint64][]linesRecipient{}, deregistrations: map[[2]string]int{}},
		stopReads: make(chan struct{}), readsDone: make(chan struct{})}
	r.started = time.Now().UTC()
	_, r.uri = testnats.StartConfig(t, "max_payload: 65536\n", []string{"-js"}, true)
	r.publisher = connectPublisher(t, r.uri)
	r.durableInfo = watchDurableInfo(t, r.uri, bus.ListenerDurable(linesMachine))
	r.broker = ciphertokentest.NewStubBroker(t)
	r.caller = ciphertokentest.NewCaller(t)
	account := filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(account, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatal(err)
	}
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "lines-key")
	r.dispatch = issuer.Mint(t, key, issuer.Claims(linesDispatch, listenerTestAudience))
	r.ledger.secrets = []string{listenerTestToken, edgeAccountToken, r.dispatch, linesGitHubSecret, linesSlackSecret}
	r.listener = listenertest.Start(t, listenertest.Options{Binary: eventLinesBinary(t), NATSURL: r.uri, MachineID: linesMachine,
		Token: listenerTestToken, Observe: true, Env: []string{
			"ENVOY_INSTANCE_ID=" + linesReplica,
			EnvBrokerURL + "=" + r.broker.Server.URL,
			EnvBrokerAccountTokenFile + "=" + account,
			EnvPublicURL + "=" + listenerBrokerOrigin,
			"ENVOY_OIDC_ISSUER=" + issuer.URL(),
			"ENVOY_OIDC_AUDIENCE=" + listenerTestAudience,
			"ENVOY_DISPATCH_PRINCIPAL=" + linesDispatch,
			"ENVOY_WEBHOOKS=github,slack",
			"ENVOY_GITHUB_WEBHOOK_SECRET=" + linesGitHubSecret,
			"ENVOY_VERDICT_APP_ID=1",
			"ENVOY_SLACK_SIGNING_SECRET=" + linesSlackSecret,
			bus.SenderMessagesPerMinuteEnvVar + "=1",
		}})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", r.listener.Output.String())
		}
	})
	(&listenerProcess{Process: r.listener.Process, port: r.listener.Port}).waitHealthy(t)
	go r.readConsumers(t)
	t.Cleanup(r.endReads)
	return r
}

// durableInfoAnswers is the server's answers of no such consumer (10014) to the CONSUMER.INFO
// requests for the listener's durable, as the server's API audit advisories report each request
// with its answer and the connection that sent it. A subscription to the replies themselves would
// be a wildcard over every inbox, whose interest keeps the server delivering to pull requests
// their callers have left.
type durableInfoAnswers struct {
	mu sync.Mutex
	// clients is the name of the connection each answer went to, in order.
	clients []string
}

// watchDurableInfo starts hearing the answers of no such consumer to the requests for durable's
// info.
func watchDurableInfo(t *testing.T, uri, durable string) *durableInfoAnswers {
	t.Helper()
	conn := testnats.Connect(t, uri)
	subject := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + durable
	w := &durableInfoAnswers{}
	if _, err := conn.Subscribe("$JS.EVENT.ADVISORY.API", func(m *natsgo.Msg) {
		var audit struct {
			Subject  string `json:"subject"`
			Response string `json:"response"`
			Client   struct {
				Name string `json:"name"`
			} `json:"client"`
		}
		if json.Unmarshal(m.Data, &audit) != nil || audit.Subject != subject {
			return
		}
		var answer struct {
			Error *struct {
				Code int `json:"err_code"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(audit.Response), &answer) == nil && answer.Error != nil && answer.Error.Code == 10014 {
			w.mu.Lock()
			defer w.mu.Unlock()
			w.clients = append(w.clients, audit.Client.Name)
		}
	}); err != nil {
		t.Fatalf("hear the server's API audit advisories: %v", err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	return w
}

// listener is how many answers went to the listener's own connection, which names itself
// envoy-listener, and the client of every answer.
func (w *durableInfoAnswers) listener() (int, []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	for _, client := range w.clients {
		if strings.HasPrefix(client, "envoy-listener") {
			n++
		}
	}
	return n, slices.Clone(w.clients)
}

// readConsumers reads the stream's consumer list every few seconds, more often than the
// measurement's each minute, so every minute of the run holds reads, until the run ends them.
func (r *linesRun) readConsumers(t *testing.T) {
	defer close(r.readsDone)
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		r.readConsumerList(t)
		select {
		case <-r.stopReads:
			return
		case <-ticker.C:
		}
	}
}

// readConsumerList reads the consumer list once, in schemas.md's rows.
func (r *linesRun) readConsumerList(t *testing.T) {
	at := time.Now().UTC()
	var rows []linequery.Consumer
	for info := range r.publisher.JS().ConsumersInfo(bus.Stream, natsgo.Context(testwait.Context(t))) {
		filters := info.Config.FilterSubjects
		if info.Config.FilterSubject != "" {
			filters = []string{info.Config.FilterSubject}
		}
		rows = append(rows, linequery.Consumer{ReadTime: at, Name: info.Name, Created: info.Created.UTC(), Filters: filters,
			Metadata: info.Config.Metadata, DeliveredStreamSeq: info.Delivered.Stream, AckFloorStreamSeq: info.AckFloor.Stream})
	}
	r.readsMu.Lock()
	r.reads = append(r.reads, rows...)
	r.readsMu.Unlock()
}

// endReads ends the consumer-list reads, once.
func (r *linesRun) endReads() {
	select {
	case <-r.stopReads:
	default:
		close(r.stopReads)
	}
	<-r.readsDone
}

// linesCredential is how a call of the run presents itself.
type linesCredential func(t *testing.T, request *http.Request)

// sharedToken is the shared bearer.
func sharedToken() linesCredential {
	return func(_ *testing.T, request *http.Request) {
		request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	}
}

// projectedToken presents a projected token, Dispatch's.
func projectedToken(token string) linesCredential {
	return func(_ *testing.T, request *http.Request) {
		request.Header.Set("Authorization", "Bearer "+token)
	}
}

// brokerToken presents token under DPoP, its proof signed for the listener's public origin.
func (r *linesRun) brokerToken(token string) linesCredential {
	return func(t *testing.T, request *http.Request) {
		signed := r.caller.Signed(t, request.Method, listenerBrokerOrigin+request.URL.Path, token)
		request.Header.Set("Authorization", signed.Header.Get("Authorization"))
		request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}
}

// sessionToken is a broker token of session.
func (r *linesRun) sessionToken(session string) linesCredential {
	token := "access-token-of-" + session
	r.broker.Says(token, sessionAnswer(session, "lines-person@example.test", r.caller.JKT()))
	r.ledger.secrets = append(r.ledger.secrets, token)
	return r.brokerToken(token)
}

// daemonToken is the Legion daemon's own broker token of linesProject.
func (r *linesRun) daemonToken() linesCredential {
	const token = "access-token-of-the-lines-daemon"
	r.broker.Says(token, daemonAnswer(linesProject, "lines-person@example.test", r.caller.JKT()))
	r.ledger.secrets = append(r.ledger.secrets, token)
	return r.brokerToken(token)
}

// call makes one call of a /v1 route and answers its status and body.
func (r *linesRun) call(t *testing.T, credential linesCredential, method, path string, body any) (int, string) {
	t.Helper()
	var data []byte
	if body != nil {
		var err error
		if data, err = json.Marshal(body); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := callContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, method, r.listener.URL+path, bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	credential(t, request)
	return do(t, request)
}

// must makes one call and fails the test unless it answers want.
func (r *linesRun) must(t *testing.T, credential linesCredential, method, path string, body any, want int) string {
	t.Helper()
	status, answer := r.call(t, credential, method, path, body)
	if status != want {
		t.Fatalf("%s %s answered %d %s, want %d", method, path, status, answer, want)
	}
	return answer
}

// standIn starts a stand-in of session that answers by rule, as recipient, recording each frame in
// the ledger, and registers the session through the shared token, with topics: one start. It
// returns once the session's relay has made its first pull, so its stream's hand-over boundary
// is set and each message the case stores after has its received line, not a hand-over receipt.
func (r *linesRun) standIn(t *testing.T, session string, recipient linesRecipient, rule listenertest.Rule, topics ...string) *listenertest.StandIn {
	t.Helper()
	stand := listenertest.StartStandIn(t, testnats.Connect(t, r.uri), session, func(f listenertest.Frame) []string {
		words := rule(f)
		seq, _ := strconv.ParseUint(f.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
		delivered, _ := strconv.ParseUint(f.Msg.Header.Get(bus.RelayHeaderDelivered), 10, 64)
		var item contracts.Envelope
		var payload relayTooLargePayload
		notice := json.Unmarshal(f.Msg.Data, &item) == nil && item.Source == "envoy" &&
			json.Unmarshal([]byte(item.Payload), &payload) == nil && payload.Reason == relayTooLargeReason
		r.ledger.addFrame(linesFrame{recipient: recipient, seq: seq, subject: f.Msg.Header.Get(bus.RelayHeaderSubject), delivered: delivered, words: words, notice: notice})
		return words
	})
	seq := r.listener.Control.Seq(t)
	r.register(t, session, consumerRegistration(session, "epoch-1", topics...))
	r.listener.Control.Await(t, seq, session+"'s first pull", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventPullRequest && e.SessionID == session
	})
	return stand
}

// register registers session with body through the shared token, a new session: one start.
func (r *linesRun) register(t *testing.T, session, body string) {
	t.Helper()
	registerAnswer(t, r.listener.Port, body)
	r.ledger.mu.Lock()
	r.ledger.starts = append(r.ledger.starts, session)
	r.ledger.mu.Unlock()
}

// claim claims role for session through the shared token.
func (r *linesRun) claim(t *testing.T, session, role string, held int) {
	t.Helper()
	sent := time.Now().UTC()
	r.must(t, sharedToken(), http.MethodPost, "/v1/roles/set", map[string]string{"session_id": session, "role": role}, http.StatusOK)
	r.ledger.mu.Lock()
	r.ledger.held = append(r.ledger.held, linesHeld{sent: sent, answered: time.Now().UTC(), held: held})
	r.ledger.mu.Unlock()
}

// deregister sends DELETE /v1/sessions/<session> with query and credential, expects want, and
// records the answer's line: result and caller, and the end where the delete took a stored entry.
func (r *linesRun) deregister(t *testing.T, credential linesCredential, session, query string, want int, result, caller string, ended bool) string {
	t.Helper()
	path := "/v1/sessions/" + session
	if query != "" {
		path += "?" + query
	}
	answer := r.must(t, credential, http.MethodDelete, path, nil, want)
	r.ledger.mu.Lock()
	r.ledger.deregistrations[[2]string{result, caller}]++
	if ended {
		r.ledger.ends = append(r.ledger.ends, [2]string{session, "clean_stop"})
	}
	r.ledger.mu.Unlock()
	return answer
}

// publish publishes message on topic as session through credential, expects want, and records its
// role send where topic is a role's.
func (r *linesRun) publish(t *testing.T, credential linesCredential, topic, source, session, text string, want int, send *linesRoleSend) string {
	t.Helper()
	body := map[string]any{"topic": topic, "message": linesBody + text}
	if source != "" {
		body["source"] = source
	}
	if session != "" {
		body["source_session"] = session
	}
	answer := r.must(t, credential, http.MethodPost, "/v1/messages/publish", body, want)
	if send != nil {
		r.roleSent(*send)
	}
	return answer
}

func (r *linesRun) roleSent(send linesRoleSend) {
	r.ledger.mu.Lock()
	r.ledger.roleSends = append(r.ledger.roleSends, send)
	r.ledger.mu.Unlock()
}

func (r *linesRun) many(m linesMany) {
	r.ledger.mu.Lock()
	r.ledger.many = append(r.ledger.many, m)
	r.ledger.mu.Unlock()
}

// store stores text on subject through the test's own connection: a message to that subject's
// session, as recipient.
func (r *linesRun) store(t *testing.T, subject, text string, recipient linesRecipient) uint64 {
	t.Helper()
	seq := storeFor(t, r.publisher, subject, linesBody+text)
	r.ledger.caused(seq, recipient)
	return seq
}

// storeRoleMarked stores, on holder's agent subject, a message marked with role, as a forward of a
// role's message is, which the relay delivers to role's recipient.
func (r *linesRun) storeRoleMarked(t *testing.T, holder, role, text string, size int) uint64 {
	t.Helper()
	subject := contracts.LegacyAgentSubject(holder)
	item := newEnvelope("agent", subject, linesBody+text)
	item.Role = role
	if size > 0 {
		item.Payload += strings.Repeat("p", size-len(marshalListenerEnvelope(t, item)))
	}
	ack, err := r.publisher.JS().Publish(subject, marshalListenerEnvelope(t, item), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store %q on %s: %v", text, subject, err)
	}
	r.ledger.caused(ack.Sequence, roleRecipient(role))
	return ack.Sequence
}

// tooLarge stores on subject a message whose own size fits the server's max payload and whose
// frame, with the relay's headers, does not.
func (r *linesRun) tooLarge(t *testing.T, subject string, recipient linesRecipient) uint64 {
	t.Helper()
	item := newEnvelope("agent", subject, linesBody+"too large to relay")
	size := int(r.publisher.Conn.MaxPayload()) - 64
	item.Payload += strings.Repeat("p", size-len(marshalListenerEnvelope(t, item)))
	ack, err := r.publisher.JS().Publish(subject, marshalListenerEnvelope(t, item), natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("store the message too large to relay: %v", err)
	}
	r.ledger.caused(ack.Sequence, recipient)
	return ack.Sequence
}

// textRule answers each frame by the first entry of answers whose text the frame carries, and
// done where none does.
func textRule(answers map[string][]string) listenertest.Rule {
	return func(f listenertest.Frame) []string {
		data := string(f.Msg.Data)
		for text, words := range answers {
			if strings.Contains(data, text) {
				return words
			}
		}
		return listenertest.Done(f)
	}
}

// drive drives every event of the run, in order: the frame gap first, on the stream as the server
// made it.
func (r *linesRun) drive(t *testing.T) {
	t.Helper()
	r.gap(t)
	r.sessionOutcomes(t)
	r.roleRecipients(t)
	r.keptCopies(t)
	r.limited(t)
	r.releasedClaim(t)
	r.webhooks(t)
	r.deregistrations(t)
	r.handoff(t)
	r.settle(t)
}

// gap: the relay of session G pauses on m0 and its probe sends m0 again; m1 and m2 are stored and
// the stream's first messages through m1 are deleted, as l-v-delivery-outcomes' O6 does. The
// restart at the ack floor marks m2 with a gap, and the presence observer expires m0, a framed
// copy the stream removed: one gap line and one stream_removed line for G, of one message each.
func (r *linesRun) gap(t *testing.T) {
	t.Helper()
	const id = "ses_lines_gap"
	var answer atomic.Bool
	control := r.listener.Control
	stand := r.standIn(t, id, sessionRecipient(id), func(f listenertest.Frame) []string {
		if answer.Load() {
			return listenertest.Done(f)
		}
		return nil
	})
	hold := control.Arm(t, barrierRelayBeforeRestart, listenertest.Selector{SessionID: id})
	subject := contracts.LegacyAgentSubject(id)
	m0 := storeFor(t, r.publisher, subject, linesBody+"gap m0")
	nextOf(t, stand, "gap m0")
	nextOf(t, stand, "gap m0")
	m1 := storeFor(t, r.publisher, subject, linesBody+"gap m1")
	m2 := r.store(t, subject, "gap m2", sessionRecipient(id))
	// The listener stores messages of its own, its ready wake report first: once the durable has
	// taken each before the prefix through m1 goes, each has its one acknowledgement line, which
	// the stream read no longer shows.
	first := streamFirstSeq(t, r.publisher)
	awaitDurableDelivered(t, r.publisher, m1)
	r.ledger.mu.Lock()
	r.ledger.deletedAcked = map[string]int{}
	for seq := first; seq <= m1; seq++ {
		if seq == m0 || seq == m1 {
			continue
		}
		if m, err := r.publisher.JS().GetMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err == nil {
			if family := eventline.SubjectFamily(m.Subject); !slices.Contains(linesOwnLanes, family) {
				r.ledger.deletedAcked[family]++
			}
		}
	}
	r.ledger.deleted = append(r.ledger.deleted, m0, m1)
	r.ledger.mu.Unlock()
	for seq := first; seq <= m1; seq++ {
		if err := r.publisher.JS().DeleteMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t))); err != nil {
			t.Fatalf("delete sequence %d: %v", seq, err)
		}
	}
	control.AwaitReached(t, 0, hold)
	answer.Store(true)
	control.Release(t, hold.ID)
	if frame := nextOf(t, stand, "gap m2"); frame.Msg.Header.Get(bus.RelayHeaderGap) != "true" {
		t.Fatalf("m2 carries Envoy-Gap %q, want true", frame.Msg.Header.Get(bus.RelayHeaderGap))
	}
	awaitConsumerFloor(t, r.publisher, id, m2)
	stepPresence(t, control)
	r.many(linesMany{session: id, outcome: "gap", messages: 1})
	r.many(linesMany{session: id, outcome: "expired", reason: "stream_removed", messages: 1})
}

// awaitDurableDelivered waits for the listener's durable to have taken every message through seq.
func awaitDurableDelivered(t *testing.T, publisher *bus.Client, seq uint64) {
	t.Helper()
	testwait.Until(t, "the listener's durable to take every message through "+strconv.FormatUint(seq, 10), func() (string, bool) {
		info, err := publisher.JS().ConsumerInfo(bus.Stream, bus.ListenerDurable(linesMachine), natsgo.Context(testwait.Context(t)))
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("delivered %d", info.Delivered.Stream), info.Delivered.Stream >= seq
	})
}

// awaitConsumerFloor waits for session's consumer to have every message through seq acknowledged.
func awaitConsumerFloor(t *testing.T, publisher *bus.Client, session string, seq uint64) {
	t.Helper()
	testwait.Until(t, session+"'s consumer to acknowledge through "+strconv.FormatUint(seq, 10), func() (string, bool) {
		info := sessionConsumerInfo(t, publisher, session)
		return fmt.Sprintf("floor %d, pending acks %d", info.AckFloor.Stream, info.NumAckPending), info.AckFloor.Stream >= seq && info.NumAckPending == 0
	})
}

// sessionRecipient: session S follows the team topic. A message it confirms, one it naks once and
// then confirms, one too large to relay, a message it publishes itself on the topic it follows,
// which its own consumer delivers to it, and last one it never confirms, which its relay sends
// again as its pause's probe. Its clean stop then expires the unconfirmed message (session_gone),
// and a second stop ends nothing.
func (r *linesRun) sessionOutcomes(t *testing.T) {
	t.Helper()
	const id = "ses_lines_session"
	recipient := sessionRecipient(id)
	nakked := map[uint64]bool{}
	var mu sync.Mutex
	stand := r.standIn(t, id, recipient, func(f listenertest.Frame) []string {
		data := string(f.Msg.Data)
		switch {
		case strings.Contains(data, "session silent"):
			return nil
		case strings.Contains(data, "session nak"):
			seq, _ := strconv.ParseUint(f.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
			mu.Lock()
			defer mu.Unlock()
			if !nakked[seq] {
				nakked[seq] = true
				return []string{bus.RelayReplyNak}
			}
		}
		return listenertest.Done(f)
	}, linesTeam)
	subject := contracts.LegacyAgentSubject(id)
	done := r.store(t, subject, "session done", recipient)
	nextOf(t, stand, "session done")
	r.ledger.mu.Lock()
	r.ledger.durableAcked = done
	r.ledger.mu.Unlock()
	nak := r.store(t, subject, "session nak", recipient)
	nextOf(t, stand, "session nak")
	nextOf(t, stand, "session nak")
	awaitConsumerFloor(t, r.publisher, id, nak)
	r.tooLarge(t, subject, recipient)
	marker := r.store(t, subject, "session after the refused frame", recipient)
	nextOf(t, stand, "session after the refused frame")
	awaitConsumerFloor(t, r.publisher, id, marker)
	r.publish(t, sharedToken(), linesTeam, "agent", id, "session team", http.StatusOK, nil)
	own := nextOf(t, stand, "session team")
	seq, _ := strconv.ParseUint(own.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	r.ledger.caused(seq, recipient)
	awaitConsumerFloor(t, r.publisher, id, seq)
	silent := r.store(t, subject, "session silent", recipient)
	r.ledger.mu.Lock()
	r.ledger.unconfirmed = silent
	r.ledger.mu.Unlock()
	nextOf(t, stand, "session silent")
	nextOf(t, stand, "session silent")
	r.deregister(t, sharedToken(), id, "", http.StatusOK, "deleted", "session", true)
	r.many(linesMany{session: id, outcome: "expired", reason: "session_gone", messages: 1})
	awaitLinesConsumerGone(t, r.publisher, id)
	r.deregister(t, sharedToken(), id, "", http.StatusOK, "deleted", "session", false)
}

// awaitLinesConsumerGone waits for session's consumer to be deleted, which the clean stop does after
// its answer.
func awaitLinesConsumerGone(t *testing.T, publisher *bus.Client, session string) {
	t.Helper()
	testwait.Until(t, session+"'s consumer to be deleted", func() (string, bool) {
		name, _ := bus.SessionConsumerName(session)
		_, err := publisher.JS().ConsumerInfo(bus.Stream, name, natsgo.Context(testwait.Context(t)))
		return fmt.Sprint(err), err != nil
	})
}

// roleRecipients: session H holds linesRole and confirms each of its messages but one it naks
// once; the role's messages are sent through the publish route by a session, by the daemon, by
// Dispatch and under the shared token, on the role lane of core NATS, and through the send route
// marked with the role to a session that does not hold it, which the role's kept lane walk then
// forwards; a role-marked message too large to relay is refused. Session H4 holds linesSilentRole
// and never confirms its role message, which its relay sends again as its pause's probe; its
// clean stop expires it.
func (r *linesRun) roleRecipients(t *testing.T) {
	t.Helper()
	const holder, silent = "ses_lines_holder", "ses_lines_silent_holder"
	nakked := atomic.Bool{}
	stand := r.standIn(t, holder, roleRecipient(linesRole), func(f listenertest.Frame) []string {
		if strings.Contains(string(f.Msg.Data), "role nak") && nakked.CompareAndSwap(false, true) {
			return []string{bus.RelayReplyNak}
		}
		return listenertest.Done(f)
	})
	r.claim(t, holder, linesRole, 1)
	forward := func(text string) {
		frame := nextOf(t, stand, text)
		seq, _ := strconv.ParseUint(frame.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
		r.ledger.caused(seq, roleRecipient(linesRole))
		awaitConsumerFloor(t, r.publisher, holder, seq)
	}
	const sender, shared, core = "ses_lines_role_sender", "ses_lines_shared_sender", "ses_lines_core_sender"
	r.publish(t, r.sessionToken(sender), contracts.RoleTopicPrefix+linesRole, "agent", sender, "role from a session", http.StatusOK,
		&linesRoleSend{"publish", linesRole, "session", sender})
	forward("role from a session")
	r.publish(t, r.daemonToken(), contracts.RoleTopicPrefix+linesRole, "agent", "", "role from the daemon", http.StatusOK,
		&linesRoleSend{"publish", linesRole, "daemon", ciphertoken.LegionDaemonSessionPrefix + linesProject})
	forward("role from the daemon")
	r.publish(t, projectedToken(r.dispatch), contracts.RoleTopicPrefix+linesRole, "agent", "", "role from dispatch", http.StatusOK,
		&linesRoleSend{"publish", linesRole, "dispatch", linesDispatch})
	forward("role from dispatch")
	r.publish(t, sharedToken(), contracts.RoleTopicPrefix+linesRole, "agent", shared, "role under the shared token", http.StatusOK,
		&linesRoleSend{"publish", linesRole, "shared_token", shared})
	forward("role under the shared token")
	item := newEnvelope("agent", contracts.RoleTopicPrefix+linesRole, linesBody+"role on the core lane")
	item.SourceSession = core
	publish(t, r.publisher, item)
	r.roleSent(linesRoleSend{"core_lane", linesRole, "core_unverified", core})
	forward("role on the core lane")
	r.must(t, projectedToken(r.dispatch), http.MethodPost, "/v1/messages/send", map[string]any{
		"target_session": "ses_lines_not_the_holder", "role": linesRole, "source": "dispatch", "message": linesBody + "role marked send",
	}, http.StatusAccepted)
	r.roleSent(linesRoleSend{"send", linesRole, "dispatch", linesDispatch})
	forward("role marked send")
	nak := r.storeRoleMarked(t, holder, linesRole, "role nak", 0)
	nextOf(t, stand, "role nak")
	nextOf(t, stand, "role nak")
	awaitConsumerFloor(t, r.publisher, holder, nak)
	r.storeRoleMarked(t, holder, linesRole, "role too large", int(r.publisher.Conn.MaxPayload())-64)
	marker := r.storeRoleMarked(t, holder, linesRole, "role after the refused frame", 0)
	nextOf(t, stand, "role after the refused frame")
	awaitConsumerFloor(t, r.publisher, holder, marker)

	silentStand := r.standIn(t, silent, roleRecipient(linesSilentRole), listenertest.Nothing)
	r.claim(t, silent, linesSilentRole, 2)
	r.storeRoleMarked(t, silent, linesSilentRole, "role silent", 0)
	nextOf(t, silentStand, "role silent")
	nextOf(t, silentStand, "role silent")
	r.deregister(t, sharedToken(), silent, "", http.StatusOK, "deleted", "session", true)
	r.many(linesMany{session: silent, outcome: "expired", reason: "session_gone", messages: 1})
	awaitLinesConsumerGone(t, r.publisher, silent)
}

// keptCopies: a role publish to linesUnheld with no holder is kept, and expires once its window has
// passed before H3 claims the role: its kept copy expires (kept_hour) and its dead letter is
// stored for its sender K. A role publish to linesKept with no holder is kept and forwarded to H2
// once H2 claims the role, by the kept lane's walk, which writes no role send of its own.
func (r *linesRun) keptCopies(t *testing.T) {
	t.Helper()
	const sender, keptSender, lateHolder, keptHolder = "ses_lines_kept_sender", "ses_lines_kept_forward_sender", "ses_lines_late_holder", "ses_lines_kept_holder"
	senderStand := r.standIn(t, sender, sessionRecipient(sender), listenertest.Done)
	lateStand := r.standIn(t, lateHolder, roleRecipient(linesUnheldRole), listenertest.Done)
	keptStand := r.standIn(t, keptHolder, roleRecipient(linesKeptRole), listenertest.Done)
	var kept struct {
		Kept      bool  `json:"kept"`
		KeptUntil int64 `json:"kept_until"`
	}
	answer := r.publish(t, sharedToken(), contracts.RoleTopicPrefix+linesUnheldRole, "agent", sender, "kept with no holder", http.StatusAccepted,
		&linesRoleSend{"publish", linesUnheldRole, "shared_token", sender})
	if err := json.Unmarshal([]byte(answer), &kept); err != nil || !kept.Kept {
		t.Fatalf("the publish to a role with no holder was not kept: %s (%v)", answer, err)
	}
	r.publish(t, sharedToken(), contracts.RoleTopicPrefix+linesKeptRole, "agent", keptSender, "kept then forwarded", http.StatusAccepted,
		&linesRoleSend{"publish", linesKeptRole, "shared_token", keptSender})
	r.claim(t, keptHolder, linesKeptRole, 3)
	frame := nextOf(t, keptStand, "kept then forwarded")
	seq, _ := strconv.ParseUint(frame.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	r.ledger.caused(seq, roleRecipient(linesKeptRole))
	awaitConsumerFloor(t, r.publisher, keptHolder, seq)
	// This timer measures the keep window being proved; it is not synchronization with a worker.
	deadline := time.UnixMilli(kept.KeptUntil)
	timer := time.NewTimer(time.Until(deadline.Add(time.Second)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-testwait.Context(t).Done():
		t.Fatal("the kept copy's window outlasted the test")
	}
	r.claim(t, lateHolder, linesUnheldRole, 4)
	dead := nextOf(t, senderStand, "")
	deadSeq, _ := strconv.ParseUint(dead.Msg.Header.Get(bus.RelayHeaderStreamSeq), 10, 64)
	r.ledger.caused(deadSeq, sessionRecipient(sender))
	awaitConsumerFloor(t, r.publisher, sender, deadSeq)
	copySeq := keptCopySeq(t, r.publisher, linesUnheldRole)
	r.ledger.caused(copySeq, roleRecipient(linesUnheldRole))
	r.ledger.mu.Lock()
	r.ledger.keptExpired, r.ledger.deadLetter = copySeq, deadSeq
	r.ledger.mu.Unlock()
	if got := lateStand.Frames(); got != 0 {
		t.Errorf("the role's late holder received %d frames of the expired copy, want none", got)
	}
}

// keptCopySeq is the stream sequence of the one copy role's kept lane holds, as the test's own read
// of the stream finds it: the stored message on the lane whose envelope names the role's topic.
func keptCopySeq(t *testing.T, publisher *bus.Client, role string) uint64 {
	t.Helper()
	var seqs []uint64
	for _, m := range readStream(t, publisher) {
		if eventline.SubjectFamily(m.Subject) != "envoy_kept" || !strings.Contains(string(m.Data), contracts.RoleTopicPrefix+role) {
			continue
		}
		seqs = append(seqs, m.Sequence)
	}
	if len(seqs) != 1 {
		t.Fatalf("UNKNOWN: role %s's kept lane holds copies at %v, want one", role, seqs)
	}
	return seqs[0]
}

// readStream reads every message the stream holds, oldest first.
func readStream(t *testing.T, publisher *bus.Client) []*natsgo.RawStreamMsg {
	t.Helper()
	info, err := publisher.JS().StreamInfo(bus.Stream, natsgo.Context(testwait.Context(t)))
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	var messages []*natsgo.RawStreamMsg
	for seq := info.State.FirstSeq; seq <= info.State.LastSeq && info.State.Msgs > 0; seq++ {
		m, err := publisher.JS().GetMsg(bus.Stream, seq, natsgo.Context(testwait.Context(t)))
		if err != nil {
			continue
		}
		messages = append(messages, m)
	}
	return messages
}

// limited: session V's publish to a topic nobody follows takes its one message of the minute, and
// its role publish after it is refused past the sender's limit, with its role send all the same.
func (r *linesRun) limited(t *testing.T) {
	t.Helper()
	const sender = "ses_lines_limited"
	r.publish(t, sharedToken(), linesUnfollowed, "agent", sender, "limited first", http.StatusOK, nil)
	r.publish(t, sharedToken(), contracts.RoleTopicPrefix+linesRole, "agent", sender, "limited role", http.StatusTooManyRequests,
		&linesRoleSend{"publish", linesRole, "shared_token", sender})
}

// releasedClaim: session X claims linesReleasedRole and its claim is deleted, before a mark. The
// claim names no client instance, so the hand-back route, which frees only a named process's
// claims, cannot free it; the administrator's removal of X's interests does.
func (r *linesRun) releasedClaim(t *testing.T) {
	t.Helper()
	const id = "ses_lines_released"
	r.standIn(t, id, sessionRecipient(id), listenertest.Done)
	r.claim(t, id, linesReleasedRole, 5)
	sent := time.Now().UTC()
	r.must(t, sharedToken(), http.MethodDelete, "/v1/interests/"+id, nil, http.StatusNoContent)
	r.ledger.mu.Lock()
	r.ledger.held = append(r.ledger.held, linesHeld{sent: sent, answered: time.Now().UTC(), held: 4})
	r.ledger.mu.Unlock()
}

// webhook sends body to the route with its headers, expects want, and records the delivery's line
// where it has one.
func (r *linesRun) webhook(t *testing.T, route string, headers map[string]string, body string, want int, line *linesWebhook) {
	t.Helper()
	ctx, cancel := callContext(t)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, r.listener.URL+"/webhook/"+route, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	if status, answer := do(t, request); status != want {
		t.Fatalf("the %s delivery %s answered %d %s, want %d", route, body, status, answer, want)
	}
	if line != nil {
		line.bodyBytes = len(body)
		r.ledger.mu.Lock()
		r.ledger.webhooks = append(r.ledger.webhooks, *line)
		r.ledger.mu.Unlock()
	}
}

// github is a GitHub delivery of event, signed with secret.
func (r *linesRun) github(t *testing.T, delivery, event, secret, body string, want int, line *linesWebhook) {
	t.Helper()
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(body))
	r.ledger.mu.Lock()
	r.ledger.secrets = append(r.ledger.secrets, delivery)
	r.ledger.mu.Unlock()
	r.webhook(t, "github", map[string]string{
		"X-GitHub-Delivery": delivery, "X-GitHub-Event": event, "X-GitHub-Hook-ID": linesHook,
		"X-Hub-Signature-256": "sha256=" + hex.EncodeToString(mac.Sum(nil)),
	}, body, want, line)
}

// webhooks: GitHub deliveries stored, a duplicate, refused, ignored, a bad signature, and a check
// run new, then changed, then delivered again; and a Slack message stored.
func (r *linesRun) webhooks(t *testing.T) {
	t.Helper()
	comment := `{"action":"created","issue":{"number":7,"title":"` + linesBody + `issue"},"comment":{"id":70,"body":"` + linesBody +
		`comment","user":{"login":"lines-user","type":"User"}},"repository":{"name":"lines","full_name":"acme/lines","owner":{"login":"acme"}},` +
		`"sender":{"login":"lines-user","type":"User"}}`
	r.github(t, "11111111-1111-4111-8111-111111111111", "issue_comment", linesGitHubSecret, comment, http.StatusOK,
		&linesWebhook{route: "github", event: "issue_comment", action: "created", hook: linesHook, result: "stored"})
	r.github(t, "11111111-1111-4111-8111-111111111111", "issue_comment", linesGitHubSecret, comment, http.StatusOK,
		&linesWebhook{route: "github", event: "issue_comment", action: "created", hook: linesHook, result: "duplicate"})
	r.github(t, "22222222-2222-4222-8222-222222222222", "issue_comment", linesGitHubSecret, "{"+linesBody, http.StatusBadRequest,
		&linesWebhook{route: "github", event: "issue_comment", hook: linesHook, result: "refused"})
	r.github(t, "33333333-3333-4333-8333-333333333333", "ping", linesGitHubSecret, `{"zen":"`+linesBody+`ping","hook_id":1}`, http.StatusOK,
		&linesWebhook{route: "github", event: "ping", hook: linesHook, result: "ignored"})
	r.github(t, "44444444-4444-4444-8444-444444444444", "issue_comment", "not-the-secret", comment, http.StatusUnauthorized, nil)
	checkRun := func(action, status, conclusion, stamp string) string {
		return `{"action":"` + action + `","check_run":{"id":600,"name":"build","status":"` + status + `","conclusion":` + conclusion +
			`,"started_at":"2026-12-22T00:00:00Z","completed_at":` + stamp + `,"head_sha":"` + strings.Repeat("a", 40) + `","app":{"id":15368},` +
			`"pull_requests":[{"number":42}]},"repository":{"name":"lines","full_name":"acme/lines","owner":{"login":"acme"}}}`
	}
	r.github(t, "55555555-5555-4555-8555-555555555555", "check_run", linesGitHubSecret, checkRun("created", "in_progress", "null", "null"), http.StatusOK,
		&linesWebhook{route: "github", event: "check_run", action: "created", hook: linesHook, result: "stored", observation: "new"})
	completed := checkRun("completed", "completed", `"success"`, `"2026-12-22T00:01:00Z"`)
	r.github(t, "66666666-6666-4666-8666-666666666666", "check_run", linesGitHubSecret, completed, http.StatusOK,
		&linesWebhook{route: "github", event: "check_run", action: "completed", hook: linesHook, result: "stored", observation: "change"})
	r.github(t, "77777777-7777-4777-8777-777777777777", "check_run", linesGitHubSecret, completed, http.StatusOK,
		&linesWebhook{route: "github", event: "check_run", action: "completed", hook: linesHook, result: "duplicate", observation: "redelivery"})

	slack := `{"type":"event_callback","event_id":"EvLINES1","team_id":"TLINES","event":{"type":"message","channel":"CLINES","user":"ULINES",` +
		`"text":"` + linesBody + `slack","ts":"1766361600.000100"}}`
	stamp := strconv.FormatInt(time.Now().Unix(), 10)
	mac := hmac.New(sha256.New, []byte(linesSlackSecret))
	mac.Write([]byte("v0:" + stamp + ":" + slack))
	r.webhook(t, "slack", map[string]string{"X-Slack-Request-Timestamp": stamp, "X-Slack-Signature": "v0=" + hex.EncodeToString(mac.Sum(nil))},
		slack, http.StatusOK, &linesWebhook{route: "slack", event: "message", result: "stored"})
}

// deregistrations: the daemon's clean stop of a session, a stop of another client instance's
// registration, a stop of a registration written after the stop's moment, a stop whose moment is
// no number, and a session's token acting as another session.
func (r *linesRun) deregistrations(t *testing.T) {
	t.Helper()
	const stopped, instance = "ses_lines_daemon_stopped", "ses_lines_instance"
	r.standIn(t, stopped, sessionRecipient(stopped), listenertest.Done)
	now := strconv.FormatInt(time.Now().UnixMilli(), 10)
	r.deregister(t, r.daemonToken(), stopped, "if_not_registered_after="+now, http.StatusOK, "deleted", "daemon_clean_stop", true)
	awaitLinesConsumerGone(t, r.publisher, stopped)

	before := strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10)
	body := map[string]any{"session_id": instance, "self_subscribed": true, "topics": []string{}, "client_instance_id": "instance-a",
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"}}
	data, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	listenertest.StartStandIn(t, testnats.Connect(t, r.uri), instance, listenertest.Done)
	r.register(t, instance, string(data))
	r.deregister(t, sharedToken(), instance, "client_instance_id=instance-b", http.StatusOK, "kept_another_instance", "session", false)
	r.deregister(t, sharedToken(), instance, "if_not_registered_after="+before, http.StatusOK, "kept_later_registration", "session", false)
	r.deregister(t, sharedToken(), instance, "if_not_registered_after=yesterday", http.StatusBadRequest, "refused", "session", false)
	r.deregister(t, r.sessionToken("ses_lines_other"), instance, "", http.StatusForbidden, "refused", "session", false)
}

// handoff stores a Legion hand-off, which every listener's durable acknowledges unread.
func (r *linesRun) handoff(t *testing.T) {
	t.Helper()
	seq := storeFor(t, r.publisher, legionHandoffPrefix+linesProject+legionHandoffAgents+"ses_lines_handed", linesBody+"hand-off")
	r.ledger.mu.Lock()
	r.ledger.handoff = seq
	r.ledger.mu.Unlock()
}

// settle waits for the listener's durable to have acknowledged every message the stream holds for
// it, and then two of the build's mark intervals, so a mark follows every event.
func (r *linesRun) settle(t *testing.T) {
	t.Helper()
	durable := bus.ListenerDurable(linesMachine)
	testwait.Until(t, "the listener's durable to acknowledge every message", func() (string, bool) {
		info, err := r.publisher.JS().ConsumerInfo(bus.Stream, durable, natsgo.Context(testwait.Context(t)))
		if err != nil {
			return err.Error(), false
		}
		return fmt.Sprintf("pending %d, pending acks %d, delivered %d", info.NumPending, info.NumAckPending, info.Delivered.Stream),
			info.NumPending == 0 && info.NumAckPending == 0
	})
	// This timer measures the marks being proved; it is not synchronization with a worker.
	timer := time.NewTimer(2*linesMarkEvery + time.Second)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-testwait.Context(t).Done():
		t.Fatal("the run's last marks outlasted the test")
	}
}

// listenerEventLines is every line the listener wrote through its event Log, in order, decoded.
func listenerEventLines(t *testing.T, output string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(output) {
		if !strings.Contains(line, `"event":"envoy.`) {
			continue
		}
		var decoded map[string]any
		if err := json.Unmarshal([]byte(line), &decoded); err != nil {
			t.Fatalf("the listener wrote %q, which is no JSON object: %v", line, err)
		}
		lines = append(lines, decoded)
	}
	return lines
}

// linesOf is the lines of event among lines whose keys hold every pair of where.
func linesOf(lines []map[string]any, event string, where map[string]any) []map[string]any {
	var matched []map[string]any
	for _, line := range lines {
		if line["event"] != event {
			continue
		}
		ok := true
		for key, value := range where {
			if line[key] != value {
				ok = false
				break
			}
		}
		if ok {
			matched = append(matched, line)
		}
	}
	return matched
}

// stampKeys is the keys every line carries.
var stampKeys = []string{"time", "severity", "message", "event", "program", "replica", "lifetime_id", "lifetime_start", "line"}

// requireKeys fails t unless line holds exactly the stamp's keys and keys.
func requireKeys(t *testing.T, line map[string]any, keys ...string) {
	t.Helper()
	want := append(slices.Clone(stampKeys), keys...)
	slices.Sort(want)
	got := slices.Sorted(maps.Keys(line))
	if !slices.Equal(got, want) {
		t.Errorf("the %v line %v holds keys %v, want %v", line["event"], line, got, want)
	}
}

// number is a line's number value.
func number(line map[string]any, key string) uint64 {
	value, _ := line[key].(float64)
	return uint64(value)
}

func TestTheListenerWritesOneLineForEachEvent(t *testing.T) {
	t.Parallel()
	r := newLinesRun(t)
	r.drive(t)
	windowEnd := time.Now().UTC().Add(time.Second)
	r.endReads()
	r.readConsumerList(t)
	output := r.listener.Output.String()
	lines := listenerEventLines(t, output)
	ledger := r.ledger

	t.Run("stamp", func(t *testing.T) {
		if len(lines) == 0 {
			t.Fatal("the listener wrote no event line")
		}
		lifetime, _ := lines[0]["lifetime_id"].(string)
		start, _ := lines[0]["lifetime_start"].(string)
		if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(lifetime) {
			t.Errorf("the lifetime id %q is not 32 lower-case hexadecimal digits", lifetime)
		}
		if _, err := time.Parse(time.RFC3339, start); err != nil {
			t.Errorf("the lifetime start %q is no RFC 3339 time: %v", start, err)
		}
		// A line takes its number before it is written, so two goroutines' lines can reach standard
		// error in the other order: the numbers, sorted, run 1, 2, 3 with no gap and no repeat.
		numbers := make([]uint64, 0, len(lines))
		for _, line := range lines {
			if line["program"] != "listener" || line["replica"] != linesReplica || line["lifetime_id"] != lifetime ||
				line["lifetime_start"] != start || line["severity"] != "INFO" || line["message"] != line["event"] {
				t.Errorf("line %v does not carry the process's stamp", line)
			}
			numbers = append(numbers, number(line, "line"))
		}
		slices.Sort(numbers)
		for i, got := range numbers {
			if got != uint64(i+1) {
				t.Fatalf("the %d-th line by number is numbered %d: the sequence has a gap or a repeat", i+1, got)
			}
		}
		// One sequence numbers every kind, the marks among them.
		for _, event := range []string{"envoy.delivery", "envoy.durable_ack", "envoy.mark", "envoy.webhook", "envoy.deregistration",
			"envoy.session_start", "envoy.session_end", "envoy.role_send", "envoy.jetstream_api_error"} {
			if len(linesOf(lines, event, nil)) == 0 {
				t.Errorf("the run's lines number no %s line", event)
			}
		}
	})

	t.Run("no secret", func(t *testing.T) {
		for _, line := range lines {
			raw, err := json.Marshal(line)
			if err != nil {
				t.Fatal(err)
			}
			text := string(raw)
			for _, forbidden := range append([]string{linesBody, "notifications.", "Bearer", "DPoP", "/webhook/"}, ledger.secrets...) {
				if strings.Contains(text, forbidden) {
					t.Errorf("the line %s holds %q", text, forbidden)
				}
			}
		}
	})

	t.Run("envoy.delivery", func(t *testing.T) {
		deliveries := linesOf(lines, "envoy.delivery", nil)
		got := map[linesKey][]map[string]any{}
		var many []linesMany
		for _, line := range deliveries {
			recipient := linesRecipient{line["recipient_kind"].(string), line["recipient"].(string)}
			if _, ok := line["messages"]; ok {
				requireKeys(t, line, append([]string{"messages", "recipient_kind", "recipient", "outcome"}, reasonKey(line)...)...)
				reason, _ := line["reason"].(string)
				many = append(many, linesMany{session: recipient.name, outcome: line["outcome"].(string), reason: reason, messages: number(line, "messages")})
				continue
			}
			requireKeys(t, line, append([]string{"stream_seq", "subject_family", "recipient_kind", "recipient", "outcome", "delivery_count"}, reasonKey(line)...)...)
			k := linesKey{recipient, number(line, "stream_seq"), line["outcome"].(string)}
			got[k] = append(got[k], line)
		}
		want := expectedDeliveryLines(ledger)
		for k, lines := range want {
			gotLines := got[k]
			counts := func(lines []map[string]any) []string {
				var out []string
				for _, line := range lines {
					out = append(out, fmt.Sprintf("%v/%v/%d", line["subject_family"], line["reason"], number(line, "delivery_count")))
				}
				return out
			}
			if !slices.Equal(counts(gotLines), counts(lines)) {
				t.Errorf("%s of %v at %d: lines %v, want %v", k.outcome, k.recipient, k.seq, counts(gotLines), counts(lines))
			}
		}
		for k, lines := range got {
			if _, ok := want[k]; !ok {
				t.Errorf("%s of %v at %d: %d lines the run caused none of: %v", k.outcome, k.recipient, k.seq, len(lines), lines)
			}
		}
		slices.SortFunc(many, compareMany)
		wantMany := slices.Clone(ledger.many)
		slices.SortFunc(wantMany, compareMany)
		if !slices.Equal(many, wantMany) {
			t.Errorf("the lines of many messages are %+v, want %+v", many, wantMany)
		}
		for _, line := range deliveries {
			if line["recipient"] == "ses_lines_session" && number(line, "stream_seq") == ledger.unconfirmed &&
				(line["outcome"] == "received" || line["outcome"] == "done") {
				t.Errorf("the frame the session never confirmed has the line %v", line)
			}
		}
	})

	t.Run("envoy.durable_ack", func(t *testing.T) {
		durable := bus.ListenerDurable(linesMachine)
		for _, line := range linesOf(lines, "envoy.durable_ack", nil) {
			requireKeys(t, line, "durable", "stream_seq", "subject_family", "outcome", "delivery_count")
			if line["durable"] != durable {
				t.Errorf("the line %v names durable %v, want %s", line, line["durable"], durable)
			}
		}
		summary := func(seq uint64) []string {
			var out []string
			for _, line := range linesOf(lines, "envoy.durable_ack", map[string]any{"stream_seq": float64(seq)}) {
				out = append(out, fmt.Sprintf("%v/%v/%d", line["outcome"], line["subject_family"], number(line, "delivery_count")))
			}
			return out
		}
		if got, want := summary(ledger.durableAcked), []string{"nak/agent/1", "ack/agent/2"}; !slices.Equal(got, want) {
			t.Errorf("the message held for its session's consumer has durable lines %v, want %v", got, want)
		}
		if got, want := summary(ledger.handoff), []string{"ack/legion/1"}; !slices.Equal(got, want) {
			t.Errorf("the hand-off has durable lines %v, want %v", got, want)
		}
	})

	t.Run("envoy.webhook", func(t *testing.T) {
		var got []linesWebhook
		for _, line := range linesOf(lines, "envoy.webhook", nil) {
			keys := []string{"route", "webhook_event", "action", "hook", "result", "body_bytes"}
			observation, observed := line["observation"].(string)
			if observed {
				keys = append(keys, "observation")
			}
			requireKeys(t, line, keys...)
			got = append(got, linesWebhook{route: line["route"].(string), event: line["webhook_event"].(string), action: line["action"].(string),
				hook: line["hook"].(string), result: line["result"].(string), observation: observation, bodyBytes: int(number(line, "body_bytes"))})
		}
		if !slices.Equal(got, ledger.webhooks) {
			t.Errorf("the webhook lines are\n%+v\nwant\n%+v", got, ledger.webhooks)
		}
	})

	t.Run("envoy.deregistration", func(t *testing.T) {
		got := map[[2]string]int{}
		for _, line := range linesOf(lines, "envoy.deregistration", nil) {
			requireKeys(t, line, "result", "caller")
			got[[2]string{line["result"].(string), line["caller"].(string)}]++
		}
		if !maps.Equal(got, ledger.deregistrations) {
			t.Errorf("the deregistration lines are %v, want %v", got, ledger.deregistrations)
		}
	})

	t.Run("envoy.session_start", func(t *testing.T) {
		var got []string
		for _, line := range linesOf(lines, "envoy.session_start", nil) {
			requireKeys(t, line, "session", "how")
			if line["how"] != "registered" {
				t.Errorf("the start %v is not how registered", line)
			}
			got = append(got, line["session"].(string))
		}
		if want := slices.Sorted(slices.Values(ledger.starts)); !slices.Equal(slices.Sorted(slices.Values(got)), want) {
			t.Errorf("the session starts are %v, want %v", slices.Sorted(slices.Values(got)), want)
		}
	})

	t.Run("envoy.session_end", func(t *testing.T) {
		var got [][2]string
		for _, line := range linesOf(lines, "envoy.session_end", nil) {
			requireKeys(t, line, "session", "how")
			got = append(got, [2]string{line["session"].(string), line["how"].(string)})
		}
		if !slices.Equal(got, ledger.ends) {
			t.Errorf("the session ends are %v, want %v: one for each delete that took a stored entry, none for the repeated stop", got, ledger.ends)
		}
	})

	t.Run("envoy.role_send", func(t *testing.T) {
		var got []linesRoleSend
		for _, line := range linesOf(lines, "envoy.role_send", nil) {
			requireKeys(t, line, "path", "role", "caller_class", "caller")
			got = append(got, linesRoleSend{line["path"].(string), line["role"].(string), line["caller_class"].(string), line["caller"].(string)})
		}
		if !slices.Equal(got, ledger.roleSends) {
			t.Errorf("the role sends are\n%+v\nwant one each, where it entered:\n%+v", got, ledger.roleSends)
		}
	})

	t.Run("envoy.mark", func(t *testing.T) {
		marks := linesOf(lines, "envoy.mark", nil)
		if len(marks) < 2 {
			t.Fatalf("the listener wrote %d marks, want one each %s", len(marks), linesMarkEvery)
		}
		for _, mark := range marks {
			requireKeys(t, mark, "last_line", "roles_held")
			if number(mark, "last_line") != number(mark, "line")-1 {
				t.Errorf("the mark %v names last_line %d, want the number before its own", mark, number(mark, "last_line"))
			}
		}
		last := marks[len(marks)-1]
		if got := number(last, "roles_held"); got != 4 {
			t.Errorf("the last mark holds %d roles, want the four the run left claimed, not the claim it deleted", got)
		}
		if lines[len(lines)-1]["event"] != "envoy.mark" {
			t.Errorf("the last line %v is no mark: a mark follows every event the run drove", lines[len(lines)-1])
		}
	})

	t.Run("envoy.jetstream_api_error", func(t *testing.T) {
		errorsGot := linesOf(lines, "envoy.jetstream_api_error", nil)
		for _, line := range errorsGot {
			requireKeys(t, line, "family", "code", "caller")
		}
		// The start reads its durable, missing on the run's fresh server, through
		// bus.Client.ConsumerInfoWithTime, its create reads it again first (bus refusalReads'
		// AddConsumer, which the listener calls for its durable alone), and its other readers read
		// it through durableInfo: each answer of no such consumer the listener got has its line.
		// Other reads of the start answer 10014 too, so the lines are matched by their callers.
		answers, clients := r.durableInfo.listener()
		if answers == 0 {
			t.Fatalf("UNKNOWN: the server answered no read of the listener's durable by the listener with 10014; it answered %v", clients)
		}
		var got []map[string]any
		for _, caller := range []string{"Client.ConsumerInfoWithTime", "refusalReads.AddConsumer", "durableInfo"} {
			got = append(got, linesOf(errorsGot, "envoy.jetstream_api_error", map[string]any{"family": "CONSUMER.INFO", "code": float64(10014), "caller": caller})...)
		}
		if len(got) != answers {
			t.Errorf("the listener's reads of its missing durable wrote %d lines, want one for each of its %d answers of no such consumer (the answers went to %v): %v",
				len(got), answers, clients, errorsGot)
		}
	})

	t.Run("queries", func(t *testing.T) {
		r.queries(t, output, lines, windowEnd)
	})
}

// reasonKey is the reason key a delivery line carries: an expiry's alone.
func reasonKey(line map[string]any) []string {
	if line["outcome"] == "expired" {
		return []string{"reason"}
	}
	return nil
}

func compareMany(a, b linesMany) int {
	return strings.Compare(fmt.Sprint(a), fmt.Sprint(b))
}

// linesKey names the delivery lines of one recipient, stream sequence and outcome.
type linesKey = struct {
	recipient linesRecipient
	seq       uint64
	outcome   string
}

// expectedDeliveryLines is the one-message delivery lines the ledger's frames, refusals and kept
// copies cause, by recipient, sequence and outcome: each copy sent, each copy again but the one
// after the recipient's nak redelivered, a nak for each nak, the first receipt received and the
// first completion done, each at the delivery count of its copy; a refusal for each message too
// large to relay, at its first notice, whose receipts and completions count nothing; and the
// expired copy's kept_hour and dead letter.
func expectedDeliveryLines(ledger *linesLedger) map[linesKey][]map[string]any {
	want := map[linesKey][]map[string]any{}
	add := func(recipient linesRecipient, seq uint64, outcome, family, reason string, count uint64) {
		k := linesKey{recipient, seq, outcome}
		line := map[string]any{"subject_family": family, "delivery_count": float64(count)}
		if reason != "" {
			line["reason"] = reason
		}
		want[k] = append(want[k], line)
	}
	type message struct {
		recipient linesRecipient
		seq       uint64
	}
	byMessage := map[message][]linesFrame{}
	var order []message
	for _, f := range ledger.frames {
		m := message{f.recipient, f.seq}
		if _, ok := byMessage[m]; !ok {
			order = append(order, m)
		}
		byMessage[m] = append(byMessage[m], f)
	}
	for _, m := range order {
		frames := byMessage[m]
		family := eventline.SubjectFamily(frames[0].subject)
		afterNak, received, done, refused := false, false, false, false
		var last uint64
		for i, f := range frames {
			add(m.recipient, m.seq, "sent", family, "", f.delivered)
			if !afterNak && (i > 0 || f.delivered > 1) {
				add(m.recipient, m.seq, "redelivered", family, "", f.delivered)
			}
			afterNak = false
			last = f.delivered
			if f.notice && !refused {
				refused = true
				add(m.recipient, m.seq, "refused", family, "", f.delivered)
			}
			for _, word := range f.words {
				if f.notice && word != bus.RelayReplyNak {
					continue
				}
				switch word {
				case bus.RelayReplyNak:
					add(m.recipient, m.seq, "nak", family, "", f.delivered)
					afterNak = true
				case bus.RelayReplyReceived:
					if !received {
						received = true
						add(m.recipient, m.seq, "received", family, "", last)
					}
				case bus.RelayReplyDone:
					if !received {
						received = true
						add(m.recipient, m.seq, "received", family, "", last)
					}
					if !done {
						done = true
						add(m.recipient, m.seq, "done", family, "", last)
					}
				}
			}
		}
	}
	for seq, recipients := range ledger.recipients {
		if slices.Contains(ledger.deleted, seq) || seq == ledger.keptExpired {
			continue
		}
		for _, recipient := range recipients {
			if _, framed := byMessage[message{recipient, seq}]; framed {
				continue
			}
			if seq == ledger.keptExpired || seq == ledger.deadLetter {
				continue
			}
			add(recipient, seq, "refused", "agent", "", 1)
		}
	}
	if ledger.keptExpired != 0 {
		add(roleRecipient(linesUnheldRole), ledger.keptExpired, "expired", "envoy_kept", "kept_hour", 0)
		add(roleRecipient(linesUnheldRole), ledger.keptExpired, "dead_letter", "envoy_kept", "", 0)
	}
	return want
}

// queries runs each query file whose lines the listener writes over the run's kept lines in the
// copy's form, one webhook line fed twice, the run's stream read and consumer reads, with the
// run's bounds as the window, and holds each answer to what the ledger caused; then each control,
// a copy of a query file with one rule changed, answers otherwise.
func (r *linesRun) queries(t *testing.T, output string, lines []map[string]any, windowEnd time.Time) {
	var entries []linequery.Entry
	duplicated := false
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") || !json.Valid([]byte(line)) {
			continue
		}
		entries = append(entries, linequery.Entry{Line: line})
		if !duplicated && strings.Contains(line, `"event":"envoy.webhook"`) {
			entries = append(entries, linequery.Entry{Line: line})
			duplicated = true
		}
	}
	stream := readStream(t, r.publisher)
	var stored []linequery.StoredMessage
	for _, m := range stream {
		stored = append(stored, linequery.StoredMessage{Seq: m.Sequence, Time: m.Time.UTC(), Subject: m.Subject,
			Family: eventline.SubjectFamily(m.Subject), DataBytes: uint64(len(m.Data))})
	}
	r.readsMu.Lock()
	consumers := slices.Clone(r.reads)
	r.readsMu.Unlock()
	in := linequery.Input{WindowStart: r.started, WindowEnd: windowEnd, Entries: entries, Stream: stored, Consumers: consumers}
	ledger := r.ledger
	durable := bus.ListenerDurable(linesMachine)

	run := func(t *testing.T, file string) []map[string]any {
		t.Helper()
		return decodeRows(t, linequery.Run(t, file, in))
	}
	control := func(t *testing.T, file, name, from, to string, differs func(rows []map[string]any) bool) {
		t.Helper()
		sql := linequery.Query(t, file)
		if strings.Count(sql, from) != 1 {
			t.Fatalf("the control %s's text %q is not in %s once", name, from, file)
		}
		got, err := linequery.Rows(t, strings.Replace(sql, from, to, 1), in)
		if err != nil {
			t.Fatalf("the control %s: %v", name, err)
		}
		if !differs(decodeRows(t, got)) {
			t.Errorf("the control %s of %s answers as the file does", name, file)
		}
	}

	// The eligible recipients of each stored message: the durable for every family its filter
	// takes, the sessions and roles the run caused, and the durables the listener makes as it
	// starts (otherDurablesOf), each left out as recipients.sql's rules say or else a recipient.
	type recipientsKey struct{ family, kind string }
	recipients := map[recipientsKey]int{}
	messages := map[string]int{}
	sessionRecipients := map[string]int{}
	bytesTimes := map[string]int{}
	dataBytes := map[string]int{}
	roleHolders := map[string]int{}
	leftOut := map[[2]string]int{}
	furthest := map[string]uint64{}
	for _, c := range consumers {
		furthest[c.Name] = max(furthest[c.Name], c.DeliveredStreamSeq)
	}
	var unmodeled []string
	for _, m := range stored {
		messages[m.Family]++
		dataBytes[m.Family] += int(m.DataBytes)
		if !slices.Contains(linesOwnLanes, m.Family) {
			recipients[recipientsKey{m.Family, "durable"}]++
		}
		caused := ledger.recipients[m.Seq]
		if len(caused) == 0 && (m.Family == "agent" || m.Family == "team") && !strings.HasPrefix(m.Subject, linesUnfollowed) {
			unmodeled = append(unmodeled, fmt.Sprintf("%d %s", m.Seq, m.Subject))
		}
		for _, recipient := range caused {
			recipients[recipientsKey{m.Family, recipient.kind}]++
			sessionRecipients[m.Family]++
			bytesTimes[m.Family] += int(m.DataBytes)
			// The holder's consumer is left out where a read of the minute shows it, as for any
			// consumer: the forward is stored on the holder's agent subject.
			if recipient.kind == "role" && m.Family == "agent" {
				holder := strings.TrimPrefix(m.Subject, contracts.AgentTopicPrefix)
				if consumer, _ := bus.SessionConsumerName(holder); matchedBy(m, consumers, consumer) {
					roleHolders[holder]++
				}
			}
		}
		for _, name := range otherDurablesOf(m, consumers, durable) {
			switch {
			case strings.HasPrefix(name, "keep-to-max-age-g"):
				leftOut[[2]string{name, "retention_durable"}]++
			case furthest[name] < m.Seq:
				leftOut[[2]string{name, "never_delivered"}]++
			default:
				recipients[recipientsKey{m.Family, "durable"}]++
			}
		}
	}
	for holder, n := range roleHolders {
		consumer, _ := bus.SessionConsumerName(holder)
		leftOut[[2]string{consumer, "role_holder"}] += n
	}
	if len(unmodeled) > 0 {
		t.Fatalf("UNKNOWN: the stream holds messages on agent and team subjects the run did not model: %v", unmodeled)
	}

	t.Run("recipients.sql", func(t *testing.T) {
		got := run(t, "recipients.sql")
		// The file orders its left_out rows, which name no family, before its recipients rows.
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(leftOut), func(a, b [2]string) int {
			return cmp.Or(strings.Compare(a[0], b[0]), strings.Compare(a[1], b[1]))
		}) {
			want = append(want, map[string]any{"part": "left_out", "family": nil, "recipient_kind": nil,
				"messages": float64(leftOut[k]), "recipients": nil, "consumer": k[0], "reason": k[1]})
		}
		for _, k := range slices.SortedFunc(maps.Keys(recipients), func(a, b recipientsKey) int {
			return strings.Compare(a.family+"/"+a.kind, b.family+"/"+b.kind)
		}) {
			want = append(want, map[string]any{"part": "recipients", "family": k.family, "recipient_kind": k.kind,
				"messages": float64(messages[k.family]), "recipients": float64(recipients[k]), "consumer": nil, "reason": nil})
		}
		requireRows(t, "recipients.sql", got, want)
		control(t, "recipients.sql", "leave the sender's own consumer out", "GROUP BY s.family, r.recipient_kind, fm.messages",
			"WHERE r.recipient <> 'ses_lines_session'\nGROUP BY s.family, r.recipient_kind, fm.messages",
			func(rows []map[string]any) bool { return !rowsEqual(rows, want) })
		control(t, "recipients.sql", "read the keys at the top level of the entry", "e.jsonPayload AS payload", "to_json(e) AS payload",
			func(rows []map[string]any) bool { return !rowsEqual(rows, want) })
	})

	t.Run("fanout_bytes.sql", func(t *testing.T) {
		got := run(t, "fanout_bytes.sql")
		var want []map[string]any
		for _, family := range slices.Sorted(maps.Keys(messages)) {
			want = append(want, map[string]any{"family": family, "messages": float64(messages[family]), "data_bytes": float64(dataBytes[family]),
				"session_recipients": float64(sessionRecipients[family]), "bytes_times_recipients": float64(bytesTimes[family])})
		}
		requireRows(t, "fanout_bytes.sql", got, want)
	})

	t.Run("deliveries.sql", func(t *testing.T) {
		type deliveryKey struct {
			recipient linesRecipient
			seq       uint64
		}
		confirmed := map[deliveryKey]string{}
		for _, f := range ledger.frames {
			if !f.notice && (slices.Contains(f.words, bus.RelayReplyReceived) || slices.Contains(f.words, bus.RelayReplyDone)) {
				confirmed[deliveryKey{f.recipient, f.seq}] = eventline.SubjectFamily(f.subject)
			}
		}
		counts := map[recipientsKey]int{}
		for k, family := range confirmed {
			counts[recipientsKey{family, k.recipient.kind}]++
		}
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(counts), func(a, b recipientsKey) int {
			return strings.Compare(a.family+"/"+a.kind, b.family+"/"+b.kind)
		}) {
			want = append(want, map[string]any{"subject_family": k.family, "recipient_kind": k.kind, "deliveries": float64(counts[k])})
		}
		requireRows(t, "deliveries.sql", run(t, "deliveries.sql"), want)
		control(t, "deliveries.sql", "count every received and done line", "GROUP BY recipient_kind, recipient, stream_seq",
			"GROUP BY recipient_kind, recipient, stream_seq, written_at", func(rows []map[string]any) bool { return !rowsEqual(rows, want) })
	})

	t.Run("durable_acks.sql", func(t *testing.T) {
		acked := map[string]int{}
		for _, m := range stored {
			if !slices.Contains(linesOwnLanes, m.Family) {
				acked[m.Family]++
			}
		}
		for family, n := range ledger.deletedAcked {
			acked[family] += n
		}
		var want []map[string]any
		for _, family := range slices.Sorted(maps.Keys(acked)) {
			want = append(want, map[string]any{"durable": durable, "subject_family": family, "acks": float64(acked[family])})
		}
		requireRows(t, "durable_acks.sql", run(t, "durable_acks.sql"), want)
	})

	t.Run("webhooks.sql", func(t *testing.T) {
		type webhookKey struct{ route, event, action, hook, result, observation string }
		counts := map[webhookKey][2]int{}
		for _, w := range ledger.webhooks {
			k := webhookKey{w.route, w.event, w.action, w.hook, w.result, w.observation}
			c := counts[k]
			counts[k] = [2]int{c[0] + 1, c[1] + w.bodyBytes}
		}
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(counts), func(a, b webhookKey) int {
			return strings.Compare(fmt.Sprint(a.route, "\x00", a.event, "\x00", a.action, "\x00", a.hook, "\x00", a.result, "\x00", a.observation),
				fmt.Sprint(b.route, "\x00", b.event, "\x00", b.action, "\x00", b.hook, "\x00", b.result, "\x00", b.observation))
		}) {
			var observation any
			if k.observation != "" {
				observation = k.observation
			}
			want = append(want, map[string]any{"program": "listener", "route": k.route, "webhook_event": k.event, "action": k.action, "hook": k.hook,
				"result": k.result, "observation": observation, "deliveries": float64(counts[k][0]), "body_bytes": float64(counts[k][1])})
		}
		requireRows(t, "webhooks.sql", run(t, "webhooks.sql"), want)
		control(t, "webhooks.sql", "count each line, not each pair of lifetime id and line number",
			"SELECT DISTINCT ON (payload->>'lifetime_id', (payload->>'line')::UBIGINT)", "SELECT",
			func(rows []map[string]any) bool { return !rowsEqual(rows, want) })
	})

	t.Run("deregistrations.sql", func(t *testing.T) {
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(ledger.deregistrations), func(a, b [2]string) int {
			return strings.Compare(a[0]+"/"+a[1], b[0]+"/"+b[1])
		}) {
			want = append(want, map[string]any{"result": k[0], "caller": k[1], "deregistrations": float64(ledger.deregistrations[k])})
		}
		requireRows(t, "deregistrations.sql", run(t, "deregistrations.sql"), want)
	})

	t.Run("session_starts_ends.sql", func(t *testing.T) {
		counts := map[[2]string]int{{"envoy.session_start", "registered"}: len(ledger.starts)}
		for _, end := range ledger.ends {
			counts[[2]string{"envoy.session_end", end[1]}]++
		}
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(counts), func(a, b [2]string) int { return strings.Compare(a[0]+"/"+a[1], b[0]+"/"+b[1]) }) {
			want = append(want, map[string]any{"event": k[0], "how": k[1], "lines": float64(counts[k])})
		}
		requireRows(t, "session_starts_ends.sql", run(t, "session_starts_ends.sql"), want)
	})

	t.Run("role_sends.sql", func(t *testing.T) {
		counts := map[linesRoleSend]int{}
		for _, send := range ledger.roleSends {
			counts[send]++
		}
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(counts), func(a, b linesRoleSend) int {
			return strings.Compare(a.path+"\x00"+a.role+"\x00"+a.class+"\x00"+a.caller, b.path+"\x00"+b.role+"\x00"+b.class+"\x00"+b.caller)
		}) {
			want = append(want, map[string]any{"path": k.path, "role": k.role, "caller_class": k.class, "caller": k.caller, "sends": float64(counts[k])})
		}
		requireRows(t, "role_sends.sql", run(t, "role_sends.sql"), want)
	})

	t.Run("roles_held.sql", func(t *testing.T) {
		got := run(t, "roles_held.sql")
		latest := map[string]map[string]any{}
		for _, mark := range linesOf(lines, "envoy.mark", nil) {
			at, err := time.Parse(time.RFC3339Nano, mark["time"].(string))
			if err != nil {
				t.Fatal(err)
			}
			if at.Before(r.started) || !at.Before(windowEnd) {
				continue
			}
			minute := at.UTC().Truncate(time.Minute).Format("2006-01-02 15:04:05") + "+00"
			latest[minute] = map[string]any{"at": at}
		}
		if len(got) != len(latest) {
			t.Fatalf("roles_held.sql answers %d minutes, want the %d minutes the marks fall in: %v", len(got), len(latest), got)
		}
		for _, row := range got {
			minute, _ := row["minute"].(string)
			if _, ok := latest[minute]; !ok {
				t.Errorf("roles_held.sql answers minute %s, which holds no mark", minute)
				continue
			}
			if row["replica"] != linesReplica {
				t.Errorf("roles_held.sql's minute %s names replica %v", minute, row["replica"])
			}
			held := number(row, "roles_held")
			at := lastMarkIn(t, lines, minute)
			if allowed := heldAt(ledger.held, at); !slices.Contains(allowed, held) {
				t.Errorf("roles_held.sql's minute %s holds %d, want %v, the claims standing at its last mark %s", minute, held, allowed, at)
			}
		}
	})

	t.Run("jetstream_api_errors.sql", func(t *testing.T) {
		// The run's other lookups answer error codes of their own; the query counts every line.
		type apiError struct {
			family, caller string
			code           float64
		}
		counts := map[apiError]int{}
		for _, line := range linesOf(lines, "envoy.jetstream_api_error", nil) {
			family, _ := line["family"].(string)
			caller, _ := line["caller"].(string)
			code, _ := line["code"].(float64)
			counts[apiError{family: family, caller: caller, code: code}]++
		}
		var want []map[string]any
		for _, k := range slices.SortedFunc(maps.Keys(counts), func(a, b apiError) int {
			return cmp.Or(strings.Compare(a.family, b.family), cmp.Compare(a.code, b.code), strings.Compare(a.caller, b.caller))
		}) {
			want = append(want, map[string]any{"program": "listener", "family": k.family, "code": k.code, "caller": k.caller, "errors": float64(counts[k])})
		}
		requireRows(t, "jetstream_api_errors.sql", run(t, "jetstream_api_errors.sql"), want)
	})

	t.Run("line_gaps.sql", func(t *testing.T) {
		requireRows(t, "line_gaps.sql", run(t, "line_gaps.sql"), nil)
	})
}

// otherDurablesOf is the consumers of the reads that are neither a session's nor durable, the
// listener's own, and that match m (matches): the durables the listener makes as it starts, the
// ClickHouse reader's and the retention durable.
func otherDurablesOf(m linequery.StoredMessage, consumers []linequery.Consumer, durable string) []string {
	var names []string
	for _, c := range consumers {
		if c.Metadata["envoy.session_id"] != "" || strings.HasPrefix(c.Name, "s-") || cmp.Or(c.Metadata["envoy.logical"], c.Name) == durable ||
			slices.Contains(names, c.Name) || !matches(c, m) {
			continue
		}
		names = append(names, c.Name)
	}
	return names
}

// matchedBy reports whether a read shows consumer name matching m (matches).
func matchedBy(m linequery.StoredMessage, consumers []linequery.Consumer, name string) bool {
	return slices.ContainsFunc(consumers, func(c linequery.Consumer) bool { return c.Name == name && matches(c, m) })
}

// matches is recipients.sql's match of a read c and a stored message m: c was read in m's minute,
// made at or before m, with a filter that takes m's subject, no filter taking every subject.
func matches(c linequery.Consumer, m linequery.StoredMessage) bool {
	if !c.ReadTime.Truncate(time.Minute).Equal(m.Time.Truncate(time.Minute)) || c.Created.After(m.Time) {
		return false
	}
	filters := c.Filters
	if len(filters) == 0 {
		filters = []string{">"}
	}
	return slices.ContainsFunc(filters, func(filter string) bool { return subjectMatches(filter, m.Subject) })
}

// lastMarkIn is the time of the last mark of lines in minute.
func lastMarkIn(t *testing.T, lines []map[string]any, minute string) time.Time {
	t.Helper()
	var last time.Time
	for _, mark := range linesOf(lines, "envoy.mark", nil) {
		at, err := time.Parse(time.RFC3339Nano, mark["time"].(string))
		if err != nil {
			t.Fatal(err)
		}
		if at.UTC().Truncate(time.Minute).Format("2006-01-02 15:04:05")+"+00" == minute && at.After(last) {
			last = at
		}
	}
	return last
}

// heldAt is the roles held at at by the run's claim changes: the count the last change answered
// before at left, and also the next change's where at falls while its request was on its way.
func heldAt(changes []linesHeld, at time.Time) []uint64 {
	held := []uint64{0}
	for _, change := range changes {
		switch {
		case change.answered.Before(at):
			held = []uint64{uint64(change.held)}
		case !change.sent.After(at):
			held = append(held, uint64(change.held))
		}
	}
	return held
}

// decodeRows decodes each JSON row DuckDB printed.
func decodeRows(t *testing.T, rows []string) []map[string]any {
	t.Helper()
	decoded := make([]map[string]any, 0, len(rows))
	for _, row := range rows {
		var value map[string]any
		if err := json.Unmarshal([]byte(row), &value); err != nil {
			t.Fatalf("the row %s is no JSON object: %v", row, err)
		}
		decoded = append(decoded, value)
	}
	return decoded
}

// rowsEqual reports whether got and want hold the same rows in the same order.
func rowsEqual(got, want []map[string]any) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if fmt.Sprint(sortedRow(got[i])) != fmt.Sprint(sortedRow(want[i])) {
			return false
		}
	}
	return true
}

func sortedRow(row map[string]any) []string {
	var out []string
	for _, key := range slices.Sorted(maps.Keys(row)) {
		out = append(out, fmt.Sprintf("%s=%v", key, row[key]))
	}
	sort.Strings(out)
	return out
}

// requireRows fails t unless file answered want.
func requireRows(t *testing.T, file string, got, want []map[string]any) {
	t.Helper()
	if !rowsEqual(got, want) {
		var g, w []string
		for _, row := range got {
			g = append(g, fmt.Sprint(sortedRow(row)))
		}
		for _, row := range want {
			w = append(w, fmt.Sprint(sortedRow(row)))
		}
		t.Errorf("%s answers\n%s\nwant\n%s", file, strings.Join(g, "\n"), strings.Join(w, "\n"))
	}
}
