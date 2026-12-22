package main

// The run of l-v-listener-lines (event_lines_live_test.go): its constants, the ledger of what it
// caused, its server and listener, and the calls each caller class makes of the listener.

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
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
	// The webhook routes' secrets, the GitHub hook id every delivery carries, and the hook's URL a
	// ping's body carries, as GitHub's does (hook.config.url), which no line may hold.
	linesGitHubSecret = "lines-github-secret"
	linesSlackSecret  = "lines-slack-secret"
	linesHook         = "424242"
	linesHookURL      = "https://hooks.example.test/listener-lines"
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
	// ownPublish is the stream sequence of the message the session recipient published on the
	// topic it follows, which its own consumer delivers to it.
	ownPublish uint64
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
	// secrets is every credential and secret of the run, markers every delivery id, and every
	// GitHub delivery's signature, which no line may hold.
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
