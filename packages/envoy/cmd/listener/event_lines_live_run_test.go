package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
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
	linesMachine      = "lines-a"
	linesReplica      = "lines-replica"
	linesMarkEvery    = 2 * time.Second
	linesKeepWindow   = 10 * time.Second
	linesProject      = "LINES"
	linesDispatch     = "system:serviceaccount:lines:dispatch"
	linesGitHubSecret = "lines-github-secret"
	linesSlackSecret  = "lines-slack-secret"
	linesHook         = "424242"
	linesHookURL      = "https://hooks.example.test/listener-lines"
	linesBody         = "lines-body-"
	linesTeam         = "notifications.team.lines"
	linesUnfollowed   = "notifications.team.lines-unfollowed"
	linesMinuteTeam   = "notifications.team.lines-minute"
	linesRole         = "lines-reviewer"
	linesSilentRole   = "lines-silent"
	linesUnheldRole   = "lines-unheld"
	linesKeptRole     = "lines-kept"
	linesReleasedRole = "lines-released"
)

var linesOwnLanes = []string{"envoy_kept", "envoy_resume", "envoy_takeover"}

func eventLinesBinary(t *testing.T) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
		"main.storeRequestWaitBuild=150s",
		"main.roleKeepWindowBuild=" + linesKeepWindow.String(),
		"main.eventMarkIntervalBuild=" + linesMarkEvery.String(),
		"main.identityGiveUpBuild=none",
	}})
}

type linesRecipient struct{ kind, name string }

func sessionRecipient(id string) linesRecipient { return linesRecipient{"session", id} }
func roleRecipient(role string) linesRecipient  { return linesRecipient{"role", role} }

type linesReceipt struct {
	recipient linesRecipient
	seq       uint64
}

type linesFrame struct {
	recipient linesRecipient
	seq       uint64
	subject   string
	delivered uint64
	words     []string
	notice    bool
}

type linesWebhook struct {
	route, event, action, hook, result, observation string
	bodyBytes                                       int
}

type linesRoleSend struct{ path, role, class, caller string }

type linesHeld struct {
	sent, answered time.Time
	held           int
}

type linesLedger struct {
	mu                      sync.Mutex
	frames                  []linesFrame
	recipients              map[uint64][]linesRecipient
	many                    []linesMany
	webhooks                []linesWebhook
	deregistrations         map[[2]string]int
	starts                  []string
	ends                    [][2]string
	roleSends               []linesRoleSend
	held                    []linesHeld
	holding                 int
	unconfirmed             []uint64
	ownPublish              uint64
	deleted                 []uint64
	deletedAcked            map[string]int
	keptExpired, deadLetter uint64
	handoff                 uint64
	handovers               []linesReceipt
	durableAcked            uint64
	secrets                 []string
}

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

func (l *linesLedger) heldChanged(sent time.Time, change int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.holding += change
	l.held = append(l.held, linesHeld{sent: sent, answered: time.Now().UTC(), held: l.holding})
}

type linesRun struct {
	uri       string
	listener  *listenertest.Listener
	publisher *bus.Client
	broker    *ciphertokentest.StubBroker
	caller    *ciphertokentest.Caller
	dispatch  string
	ledger    *linesLedger
	started   time.Time
	apiErrors *apiErrorAnswers

	readsMu   sync.Mutex
	reads     []linesRead
	selected  map[time.Time]linesRead
	readErrs  []string
	stopReads chan struct{}
	readsDone chan struct{}
}

type linesRead struct {
	at   time.Time
	rows []linequery.Consumer
}

func newLinesRun(t *testing.T) *linesRun {
	t.Helper()
	r := &linesRun{ledger: &linesLedger{recipients: map[uint64][]linesRecipient{}, deregistrations: map[[2]string]int{}},
		selected: map[time.Time]linesRead{}, stopReads: make(chan struct{}), readsDone: make(chan struct{})}
	r.started = time.Now().UTC()
	_, r.uri = testnats.StartConfig(t, "max_payload: 65536\n", []string{"-js"}, true)
	r.publisher = connectPublisher(t, r.uri)
	r.apiErrors = watchAPIErrors(t, r.uri)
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

// apiErrorKind is the family and code an envoy.jetstream_api_error line names, the family read from
// the request's $JS.API subject.
type apiErrorKind struct {
	family string
	code   int
}

type apiErrorAnswer struct {
	apiErrorKind
	subject, client string
	at              time.Time
}

// apiErrorAnswers holds each error answer of the JetStream API that the server's audit advisories
// report, so the run can match each of the listener's API-error lines to an answer the server sent.
type apiErrorAnswers struct {
	conn    *natsgo.Conn
	mu      sync.Mutex
	answers []apiErrorAnswer
	marks   int
}

const apiAuditClient = "lines-api-audit"

// apiAnswerWindow is how long before its line a line's error answer may be audited. In 22 runs of
// this test in a shared pod on 2026-12-27 the largest lag of a matched line was 0.66 ms to 41.7 ms a
// run, so 1 s is 24 times the largest lag measured. nats.go's bind of a KV bucket sends STREAM.INFO
// on its KV_ stream and keeps the answer, so those answers have no line; match leaves them out of
// the STREAM.INFO pool. An extra line of a family and code that the server also answers without a
// line within the window can claim such an answer, and is not seen. Two things show there was none
// to claim: with the KV_ answers out, the run at 7def8395 that logged every answer and line held no
// answer without a line, in any family and code; and a control that doubles the lines of
// CONSUMER.INFO 10014, STREAM.INFO 10059 or STREAM.MSG.GET 10037 leaves over as many as it adds,
// which shows it for that kind inside those lines' windows. Each run logs apiErrorMatch.unclaimed.
const apiAnswerWindow = time.Second

// apiAuditAfterLine is how long after its line a line's error answer may be audited. nats-server
// v2.15.4's sendAPIErrResponse sends the answer and only then stamps its audit with time.Now()
// (server/jetstream_api.go:1208-1213, :6038-6043), so a stall of that goroutine between the two lets
// the listener receive the answer and write its line first. In the run at 7def8395 on 2026-12-27
// that logged every answer and line, the 110 lines trailed their audits by 0.206 ms at least and
// 0.355 ms at the median, so a stall of a millisecond reaches past the line; 50 ms covers a stall on
// a loaded runner.
const apiAuditAfterLine = 50 * time.Millisecond

func watchAPIErrors(t *testing.T, uri string) *apiErrorAnswers {
	t.Helper()
	w := &apiErrorAnswers{conn: testnats.Connect(t, uri, natsgo.Name(apiAuditClient))}
	if _, err := w.conn.Subscribe("$JS.EVENT.ADVISORY.API", func(m *natsgo.Msg) {
		var audit struct {
			Time     time.Time `json:"timestamp"`
			Subject  string    `json:"subject"`
			Response string    `json:"response"`
			Client   struct {
				Name string `json:"name"`
			} `json:"client"`
		}
		if json.Unmarshal(m.Data, &audit) != nil {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		if audit.Client.Name == apiAuditClient {
			w.marks++
			return
		}
		var answer struct {
			Error *struct {
				Code int `json:"err_code"`
			} `json:"error"`
		}
		if json.Unmarshal([]byte(audit.Response), &answer) == nil && answer.Error != nil {
			w.answers = append(w.answers, apiErrorAnswer{apiErrorKind: apiErrorKind{family: apiFamily(audit.Subject), code: answer.Error.Code},
				subject: audit.Subject, client: audit.Client.Name, at: audit.Time})
		}
	}); err != nil {
		t.Fatalf("hear the server's API audit advisories: %v", err)
	}
	if err := w.conn.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	return w
}

// apiFamilies names each request family of the JetStream API, by its subject's tokens after $JS.API.,
// as the call sites name it; the longest match names a subject's family.
var apiFamilies = map[string]string{
	"INFO":                    "INFO",
	"STREAM.CREATE":           "STREAM.CREATE",
	"STREAM.UPDATE":           "STREAM.UPDATE",
	"STREAM.NAMES":            "STREAM.NAMES",
	"STREAM.LIST":             "STREAM.LIST",
	"STREAM.INFO":             "STREAM.INFO",
	"STREAM.DELETE":           "STREAM.DELETE",
	"STREAM.PURGE":            "STREAM.PURGE",
	"STREAM.MSG.GET":          "STREAM.MSG.GET",
	"STREAM.MSG.DELETE":       "STREAM.MSG.DELETE",
	"CONSUMER.CREATE":         "CONSUMER.CREATE",
	"CONSUMER.DURABLE.CREATE": "CONSUMER.CREATE",
	"CONSUMER.NAMES":          "CONSUMER.NAMES",
	"CONSUMER.LIST":           "CONSUMER.LIST",
	"CONSUMER.INFO":           "CONSUMER.INFO",
	"CONSUMER.DELETE":         "CONSUMER.DELETE",
}

func apiFamily(subject string) string {
	tokens := strings.Split(strings.TrimPrefix(subject, "$JS.API."), ".")
	for n := min(len(tokens), 3); n > 0; n-- {
		if family, ok := apiFamilies[strings.Join(tokens[:n], ".")]; ok {
			return family
		}
	}
	return subject
}

// settle waits for the audit advisories of the answers made before it is called. The server's API
// workers run in parallel and each queues an answer's audit right after the answer, so the audit of
// the watcher's own $JS.API.INFO, which the server takes only once its queue of other requests is
// empty, comes after them unless a worker paused between an answer and its audit for longer than
// the time from that answer to this call.
func (w *apiErrorAnswers) settle(t *testing.T) {
	t.Helper()
	w.mu.Lock()
	want := w.marks + 1
	w.mu.Unlock()
	if _, err := w.conn.RequestWithContext(testwait.Context(t), "$JS.API.INFO", nil); err != nil {
		t.Fatalf("UNKNOWN: ask the server for the account's info to settle its audit advisories: %v", err)
	}
	testwait.Until(t, "the audit advisory of the watcher's own request", func() (int, bool) {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.marks, w.marks >= want
	})
}

// isListenerClient reports whether client is the name of one of the listener's connections: its edge
// connection names its instance (edge_nats.go), and its bus connections name their roles.
func isListenerClient(client string) bool {
	return strings.HasPrefix(client, "envoy-listener ") ||
		slices.Contains([]string{"envoy-session-consumers", "envoy-role-lane", "envoy-relay-sockets"}, client)
}

// durableInfo counts the answers of no such consumer to the listener's reads of its own durable, and
// names the clients every such answer went to.
func (w *apiErrorAnswers) durableInfo(durable string) (int, []string) {
	subject := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + durable
	w.mu.Lock()
	defer w.mu.Unlock()
	n := 0
	var clients []string
	for _, answer := range w.answers {
		if answer.subject != subject || answer.code != 10014 {
			continue
		}
		clients = append(clients, answer.client)
		if isListenerClient(answer.client) {
			n++
		}
	}
	return n, clients
}

// unansweredLine is an API-error line that no recorded answer is left for, with the streams of the
// left-out STREAM.INFO answers on KV_ streams that lay within its window.
type unansweredLine struct {
	line     map[string]any
	kvNearby []string
}

// apiErrorMatch is how the listener's API-error lines pair with the error answers it was sent.
type apiErrorMatch struct {
	// left holds the lines no answer is left for.
	left []unansweredLine
	// lag is the longest a matched line was written after its answer's audit, and lead the longest
	// before it. Where no line is left over, a lead over 0 is a line that needed apiAuditAfterLine;
	// an extra line can also lead, by taking a later line's answer.
	lag, lead time.Duration
	// unclaimed counts the answers of each family and code that no line claimed, KV_ stream answers
	// left out. It is no fault: nats.go handles some answers inside itself, and they reach no call
	// site. An answer sent after the listener's output was read counts too.
	unclaimed map[apiErrorKind]int
}

// match pairs each API-error line with a distinct error answer of its family and code that the
// server's audit shows it sent a listener connection within the line's window, from apiAnswerWindow
// before the line to apiAuditAfterLine after it, taking the earliest such answer still free. Lines
// taken in time order and each given the earliest answer still in its window find a pairing whenever
// one exists. A STREAM.INFO answer on a KV_ stream is left out (apiAnswerWindow), so a line of one
// is left over, naming the stream.
func (w *apiErrorAnswers) match(t *testing.T, lines []map[string]any) apiErrorMatch {
	t.Helper()
	type kvAnswer struct {
		at     time.Time
		stream string
	}
	m := apiErrorMatch{unclaimed: map[apiErrorKind]int{}}
	w.mu.Lock()
	answered := map[apiErrorKind][]time.Time{}
	kvOut := map[apiErrorKind][]kvAnswer{}
	for _, answer := range w.answers {
		if !isListenerClient(answer.client) {
			continue
		}
		if stream, kv := strings.CutPrefix(answer.subject, "$JS.API.STREAM.INFO."); kv && strings.HasPrefix(stream, "KV_") {
			kvOut[answer.apiErrorKind] = append(kvOut[answer.apiErrorKind], kvAnswer{at: answer.at, stream: stream})
			continue
		}
		answered[answer.apiErrorKind] = append(answered[answer.apiErrorKind], answer.at)
		m.unclaimed[answer.apiErrorKind]++
	}
	w.mu.Unlock()
	type written struct {
		at   time.Time
		line map[string]any
	}
	byKind := map[apiErrorKind][]written{}
	for _, line := range lines {
		family, _ := line["family"].(string)
		stamp, _ := line["time"].(string)
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			t.Fatalf("the API-error line %v has no time: %v", line, err)
		}
		kind := apiErrorKind{family: family, code: int(number(line, "code"))}
		byKind[kind] = append(byKind[kind], written{at: at, line: line})
	}
	for kind, ws := range byKind {
		answers := answered[kind]
		slices.SortFunc(answers, time.Time.Compare)
		slices.SortFunc(ws, func(a, b written) int { return a.at.Compare(b.at) })
		next := 0
		for _, w := range ws {
			for next < len(answers) && w.at.Sub(answers[next]) > apiAnswerWindow {
				next++
			}
			if next == len(answers) || answers[next].After(w.at.Add(apiAuditAfterLine)) {
				missing := unansweredLine{line: w.line}
				for _, out := range kvOut[kind] {
					if !out.at.After(w.at.Add(apiAuditAfterLine)) && w.at.Sub(out.at) <= apiAnswerWindow {
						missing.kvNearby = append(missing.kvNearby, out.stream)
					}
				}
				m.left = append(m.left, missing)
				continue
			}
			m.lag = max(m.lag, w.at.Sub(answers[next]))
			m.lead = max(m.lead, answers[next].Sub(w.at))
			m.unclaimed[kind]--
			next++
		}
	}
	return m
}

func (r *linesRun) readConsumers(t *testing.T) {
	defer close(r.readsDone)
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()
	for {
		if _, err := r.readConsumerList(t); err != nil {
			r.readsMu.Lock()
			r.readErrs = append(r.readErrs, time.Now().UTC().Format(time.RFC3339Nano)+": "+err.Error())
			r.readsMu.Unlock()
		}
		select {
		case <-r.stopReads:
			return
		case <-ticker.C:
		}
	}
}

func (r *linesRun) requireMinuteReads(t *testing.T, stored []linequery.StoredMessage, windowEnd time.Time) {
	t.Helper()
	r.readsMu.Lock()
	defer r.readsMu.Unlock()
	read := map[time.Time]bool{}
	for minute := range r.selected {
		read[minute] = true
	}
	for _, each := range r.reads {
		read[each.at.Truncate(time.Minute)] = true
	}
	var missing []string
	for _, m := range stored {
		if m.Time.Before(r.started) || !m.Time.Before(windowEnd) {
			continue
		}
		if !read[m.Time.UTC().Truncate(time.Minute)] {
			missing = append(missing, fmt.Sprintf("%d at %s", m.Seq, m.Time.UTC().Format(time.RFC3339Nano)))
		}
	}
	if len(missing) > 0 {
		t.Fatalf("UNKNOWN: the minutes of the window's stored messages %v have no complete consumer-list read, so the queries cannot judge their recipients; the reads that failed: %q", missing, r.readErrs)
	}
}

func (r *linesRun) readConsumerList(t *testing.T) (linesRead, error) {
	read := linesRead{at: time.Now().UTC()}
	infos, err := bus.ListConsumers(testwait.Context(t), r.publisher.Conn, bus.Stream)
	if err != nil {
		return linesRead{}, err
	}
	for _, info := range infos {
		filters := info.Config.FilterSubjects
		if info.Config.FilterSubject != "" {
			filters = []string{info.Config.FilterSubject}
		}
		read.rows = append(read.rows, linequery.Consumer{ReadTime: read.at, Name: info.Name, Created: info.Created.UTC(), Filters: filters,
			Metadata: info.Config.Metadata, DeliveredStreamSeq: info.Delivered.Stream, AckFloorStreamSeq: info.AckFloor.Stream})
	}
	r.readsMu.Lock()
	r.reads = append(r.reads, read)
	r.readsMu.Unlock()
	return read, nil
}

// selectRead makes one complete read its minute's read for the queries, as the measurement reads
// the consumer list once a minute: a later read in that minute does not take its place.
func (r *linesRun) selectRead(t *testing.T) linesRead {
	t.Helper()
	read, err := r.readConsumerList(t)
	if err != nil {
		t.Fatalf("read the consumer list: %v", err)
	}
	minute := read.at.Truncate(time.Minute)
	r.readsMu.Lock()
	defer r.readsMu.Unlock()
	if _, ok := r.selected[minute]; ok {
		t.Fatalf("UNKNOWN: a second read was selected for the minute %s", minute)
	}
	r.selected[minute] = read
	return read
}

// minuteReads is the queries' consumer list: for each UTC minute, its selected read, else its
// latest complete read.
func (r *linesRun) minuteReads() []linequery.Consumer {
	r.readsMu.Lock()
	defer r.readsMu.Unlock()
	byMinute := maps.Clone(r.selected)
	for _, read := range r.reads {
		minute := read.at.Truncate(time.Minute)
		if _, chosen := r.selected[minute]; chosen {
			continue
		}
		if latest, ok := byMinute[minute]; !ok || read.at.After(latest.at) {
			byMinute[minute] = read
		}
	}
	var rows []linequery.Consumer
	for _, minute := range slices.SortedFunc(maps.Keys(byMinute), time.Time.Compare) {
		rows = append(rows, byMinute[minute].rows...)
	}
	return rows
}

func (r *linesRun) endReads() {
	select {
	case <-r.stopReads:
	default:
		close(r.stopReads)
	}
	<-r.readsDone
}

type linesCredential func(t *testing.T, request *http.Request)

func sharedToken() linesCredential {
	return func(_ *testing.T, request *http.Request) {
		request.Header.Set("Authorization", "Bearer "+listenerTestToken)
	}
}

func projectedToken(token string) linesCredential {
	return func(_ *testing.T, request *http.Request) {
		request.Header.Set("Authorization", "Bearer "+token)
	}
}

func (r *linesRun) brokerToken(token string) linesCredential {
	return func(t *testing.T, request *http.Request) {
		signed := r.caller.Signed(t, request.Method, listenerBrokerOrigin+request.URL.Path, token)
		request.Header.Set("Authorization", signed.Header.Get("Authorization"))
		request.Header.Set("DPoP", signed.Header.Get("DPoP"))
	}
}

func (r *linesRun) sessionToken(session string) linesCredential {
	token := "access-token-of-" + session
	r.broker.Says(token, sessionAnswer(session, "lines-person@example.test", r.caller.JKT()))
	r.ledger.secrets = append(r.ledger.secrets, token)
	return r.brokerToken(token)
}

func (r *linesRun) daemonToken() linesCredential {
	const token = "access-token-of-the-lines-daemon"
	r.broker.Says(token, daemonAnswer(linesProject, "lines-person@example.test", r.caller.JKT()))
	r.ledger.secrets = append(r.ledger.secrets, token)
	return r.brokerToken(token)
}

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

func (r *linesRun) must(t *testing.T, credential linesCredential, method, path string, body any, want int) string {
	t.Helper()
	status, answer := r.call(t, credential, method, path, body)
	if status != want {
		t.Fatalf("%s %s answered %d %s, want %d", method, path, status, answer, want)
	}
	return answer
}

func (r *linesRun) standIn(t *testing.T, session string, recipient linesRecipient, rule listenertest.Rule, topics ...string) *listenertest.StandIn {
	t.Helper()
	stand := r.recordingStandIn(t, session, recipient, rule)
	seq := r.listener.Control.Seq(t)
	r.register(t, session, consumerRegistration(session, "epoch-1", topics...))
	r.listener.Control.Await(t, seq, session+"'s first pull", func(e listenertest.Event) bool {
		return e.Kind == listenertest.EventPullRequest && e.SessionID == session
	})
	return stand
}

func (r *linesRun) recordingStandIn(t *testing.T, session string, recipient linesRecipient, rule listenertest.Rule) *listenertest.StandIn {
	t.Helper()
	return listenertest.StartStandIn(t, testnats.Connect(t, r.uri), session, func(f listenertest.Frame) []string {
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
}

func (r *linesRun) register(t *testing.T, session, body string) {
	t.Helper()
	registerAnswer(t, r.listener.Port, body)
	r.ledger.mu.Lock()
	r.ledger.starts = append(r.ledger.starts, session)
	r.ledger.mu.Unlock()
}

func (r *linesRun) claim(t *testing.T, session, role string) {
	t.Helper()
	sent := time.Now().UTC()
	r.must(t, sharedToken(), http.MethodPost, "/v1/roles/set", map[string]string{"session_id": session, "role": role}, http.StatusOK)
	r.ledger.heldChanged(sent, 1)
}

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

func (r *linesRun) store(t *testing.T, subject, text string, recipient linesRecipient) uint64 {
	t.Helper()
	seq := storeFor(t, r.publisher, subject, linesBody+text)
	r.ledger.caused(seq, recipient)
	return seq
}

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
