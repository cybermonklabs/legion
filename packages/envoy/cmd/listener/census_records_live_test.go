package main

// census_records_live_test.go is l-v-census-records: the census records (docs/architecture.md,
// "Census records") of listener processes of the census records' test build, on a NATS server of
// the test's own, with every listener line kept: registrations of each body and refusal, the two
// panics each with the record wrapper and without it, five relay sockets of two sessions, a
// graceful shutdown, a restart under the same replica, three short-budget runs each with the exit
// hold, a listener that serves no relay sockets, and a windowed run of five lifetimes. The docs'
// query files read every run's kept lines with the pinned DuckDB (internal/linequery). The build is
// an observation build, which holds a step at each of the census records' hooks once the test arms
// it through the build's control server (census_record_hooks_control.go).

import (
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/linequery"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	// recordsInterval is the process-record interval of the build.
	recordsInterval = 2 * time.Second
	// recordsMarkInterval is the build's interval between the listener's mark lines, below the
	// process-record interval, so the windowed run finds marks on both sides of each bound.
	recordsMarkInterval = time.Second
	// recordsStopGrace is the build's first part of the stop (stopHTTPGraceBuild): a step held
	// through the shutdown outlasts it.
	recordsStopGrace = 3 * time.Second
	// recordsStopTolerance is how far apart the moments HTTP stops accepting may be in the first
	// short-budget run with a socket held and with none: a wait for the held socket inside the
	// stop would move the first by up to recordsStopGrace.
	recordsStopTolerance = time.Second
	// recordsTailBound is the bound the docs give a tail after a stopping record that starts one:
	// every listener exits within it.
	recordsTailBound = 60 * time.Second
	// recordsCopyWindow is the window a run's copy is read over, from the run's start: the 5-minute
	// window of live_sessions.sql, so its reading is one window, and longer than every run.
	recordsCopyWindow = 5 * time.Minute
	// recordsReplica is the replica the graceful run and its restart share.
	recordsReplica = "records-replica"
	// recordsBodyMarker, recordsFrameMarker: text a registration's body and a client's frame carry,
	// which no record may hold.
	recordsBodyMarker  = "records-body-marker"
	recordsFrameMarker = "records-frame-marker"
)

// censusRecordsBinary is the census records' test build: the observation build, a process record
// each recordsInterval, a first part of the stop of recordsStopGrace and a mark line each
// recordsMarkInterval.
func censusRecordsBinary(t *testing.T) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
		"main.censusProcessRecordIntervalBuild=" + recordsInterval.String(),
		"main.stopHTTPGraceBuild=" + recordsStopGrace.String(),
		"main.eventMarkIntervalBuild=" + recordsMarkInterval.String(),
	}})
}

// recordsRig is the run's server, the stub broker that answers the edge listeners' tokens, the
// caller whose key signs each DPoP proof, and every token it issued.
type recordsRig struct {
	binary, uri string
	broker      *ciphertokentest.StubBroker
	caller      *ciphertokentest.Caller
	account     string
	mu          sync.Mutex
	tokens      []string
}

// newRecordsRig makes the rig, with the stream and buckets an edge listener starts against made by
// a shared listener of the same build.
func newRecordsRig(t *testing.T) *recordsRig {
	t.Helper()
	r := &recordsRig{binary: censusRecordsBinary(t), uri: testnats.URL(t), broker: ciphertokentest.NewStubBroker(t), caller: ciphertokentest.NewCaller(t)}
	r.account = filepath.Join(t.TempDir(), "account-token")
	if err := os.WriteFile(r.account, []byte(edgeAccountToken), 0o600); err != nil {
		t.Fatal(err)
	}
	shared := listenertest.Start(t, listenertest.Options{Binary: r.binary, NATSURL: r.uri, MachineID: "records-shared", Token: listenerTestToken})
	(&listenerProcess{Process: shared.Process, port: shared.Port}).waitHealthy(t)
	return r
}

// token is a live token of session the broker answers for, listing the edge's project.
func (r *recordsRig) token(session string) string {
	token := "access-token-of-" + session
	r.broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: session, Person: "records-person@example.test",
		ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{edgeProject},
		ClientID: ciphertoken.ExchangeClientID, Thumbprint: r.caller.JKT(), ExpiresAt: time.Now().Add(time.Hour).Unix(),
	})
	r.mu.Lock()
	r.tokens = append(r.tokens, token)
	r.mu.Unlock()
	return token
}

// recordsListener is a listener process of the build and its replica.
type recordsListener struct {
	*listenertest.Listener
	name    string
	replica string
}

// startEdge starts an edge listener of the build as machine, replica replica, with its control
// server.
func (r *recordsRig) startEdge(t *testing.T, machine, replica string) *recordsListener {
	t.Helper()
	started := listenertest.Start(t, listenertest.Options{Binary: r.binary, NATSURL: r.uri, MachineID: machine, Observe: true, Env: []string{
		config.EdgeProjectsEnvVar + "=" + edgeProject,
		EnvBrokerURL + "=" + r.broker.Server.URL,
		EnvBrokerAccountTokenFile + "=" + r.account,
		EnvPublicURL + "=" + listenerBrokerOrigin,
		"ENVOY_INSTANCE_ID=" + replica,
		// The relay log too, whose records name the same lifetime as their process id.
		config.RelayLogEnvVar + "=1",
	}})
	return startRecordsListener(t, started, machine, replica)
}

// startShared starts a listener of the build that serves no relay sockets, as machine and
// replica replica, admitting the shared token.
func (r *recordsRig) startShared(t *testing.T, replica string) *recordsListener {
	t.Helper()
	started := listenertest.Start(t, listenertest.Options{Binary: r.binary, NATSURL: r.uri, MachineID: replica, Token: listenerTestToken,
		Env: []string{"ENVOY_INSTANCE_ID=" + replica}})
	return startRecordsListener(t, started, replica, replica)
}

// startRecordsListener waits for started to answer healthy.
func startRecordsListener(t *testing.T, started *listenertest.Listener, name, replica string) *recordsListener {
	t.Helper()
	l := &recordsListener{Listener: started, name: name, replica: replica}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener %s:\n%s", name, started.Output.String())
		}
	})
	(&listenerProcess{Process: started.Process, port: started.Port}).waitHealthy(t)
	return l
}

// records is every census record the listener's log holds.
func (l *recordsListener) records(t *testing.T) []map[string]any {
	t.Helper()
	return censusRecordsOf(t, l.Output.String())
}

// recordSeq is a record's record_seq.
func recordSeq(record map[string]any) uint64 {
	seq, _ := record["record_seq"].(float64)
	return uint64(seq)
}

// hookLines is how many lines of the census records' hook at step the listener wrote.
func (l *recordsListener) hookLines(hook, step string) int {
	return strings.Count(l.Output.Lines(`"msg":"`+listenertest.CensusHookLine+`"`), `"hook":"`+hook+`","step":"`+step+`"`)
}

// arm arms the census records' hook through the listener's control server.
func (l *recordsListener) arm(t *testing.T, hook string) {
	t.Helper()
	l.Control.ArmCensusHook(t, hook)
}

// awaitHeld waits until a reach of hook is held.
func (l *recordsListener) awaitHeld(t *testing.T, hook string, times int) {
	t.Helper()
	testwait.Until(t, l.name+" to hold at "+hook, func() (int, bool) {
		n := l.hookLines(hook, "held")
		return n, n >= times
	})
}

// release releases hook.
func (l *recordsListener) release(t *testing.T, hook string) {
	t.Helper()
	l.Control.ReleaseCensusHook(t, hook)
}

// awaitSocketLeft waits for the line the build writes once the handler of the relay socket opened
// under pairing has returned (listenertest.CensusHookSocketLeft).
func (l *recordsListener) awaitSocketLeft(t *testing.T, pairing any) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to say the socket of pairing %v returned", l.name, pairing), func() (string, bool) {
		lines := l.Output.Lines(`"hook":"` + listenertest.CensusHookSocketLeft + `","step":"signalled"`)
		for line := range strings.Lines(lines) {
			var signal map[string]any
			if json.Unmarshal([]byte(line), &signal) == nil && signal["pairing"] == pairing {
				return lines, true
			}
		}
		return lines, false
	})
}

// awaitRecord waits for a record of the listener that match matches, and answers it.
func (l *recordsListener) awaitRecord(t *testing.T, what string, match func(map[string]any) bool) map[string]any {
	t.Helper()
	return testwait.Until(t, l.name+" to write "+what, func() (map[string]any, bool) {
		for _, record := range l.records(t) {
			if match(record) {
				return record, true
			}
		}
		return nil, false
	})
}

// recordsAfterEvidence bounds the wait for a record once the evidence of its event is in: a
// socket's own close, seen by its client or made by the run. The listener writes the record
// within milliseconds of that event, so a record still missing after this is not written.
const recordsAfterEvidence = 5 * time.Second

// awaitRecordAfter waits recordsAfterEvidence at most for a record of the listener that match
// matches, once the run holds the evidence of its event, and fails the test when none comes.
func (l *recordsListener) awaitRecordAfter(t *testing.T, what string, match func(map[string]any) bool) map[string]any {
	t.Helper()
	for deadline := time.Now().Add(recordsAfterEvidence); ; time.Sleep(20 * time.Millisecond) {
		for _, record := range l.records(t) {
			if match(record) {
				return record
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s wrote no %s within %s of the evidence of its event", l.name, what, recordsAfterEvidence)
		}
	}
}

// kindIs matches a record of kind whose fields hold where.
func kindIs(kind string, where map[string]any) func(map[string]any) bool {
	return func(record map[string]any) bool {
		if record["kind"] != kind {
			return false
		}
		for key, want := range where {
			if record[key] != want {
				return false
			}
		}
		return true
	}
}

// keptLine is one line of a listener's output that the copy keeps and a query file reads: a census
// record or an eventline line, as the listener wrote it, and its keys.
type keptLine struct {
	raw  string
	keys map[string]any
}

func (k keptLine) record() bool { return k.keys["msg"] == censusRecordMessage }

func (k keptLine) seq() uint64 { return recordSeq(k.keys) }

// number is an eventline line's line number.
func (k keptLine) number() uint64 {
	n, _ := k.keys["line"].(float64)
	return uint64(n)
}

func (k keptLine) event() string {
	event, _ := k.keys["event"].(string)
	return event
}

func (k keptLine) lifetime() string { return fmt.Sprint(k.keys["lifetime_id"]) }

func (k keptLine) at(t *testing.T) time.Time {
	t.Helper()
	return recordTime(t, k.keys, "time")
}

// keptLines is every census record and every eventline line in the listener's output, in the
// order written.
func (l *recordsListener) keptLines(t *testing.T) []keptLine {
	t.Helper()
	var kept []keptLine
	for line := range strings.Lines(l.Output.String()) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var keys map[string]any
		if json.Unmarshal([]byte(line), &keys) != nil {
			continue
		}
		k := keptLine{raw: line, keys: keys}
		if _, numbered := keys["line"]; k.record() || (strings.HasPrefix(k.event(), "envoy.") && numbered) {
			kept = append(kept, k)
		}
	}
	return kept
}

// awaitKept waits within for a kept line of the listener that match matches and that was written
// after from, and fails the test when none comes: each is due within an interval of the build.
func (l *recordsListener) awaitKept(t *testing.T, what string, from time.Time, within time.Duration, match func(keptLine) bool) keptLine {
	t.Helper()
	for deadline := time.Now().Add(within); ; time.Sleep(20 * time.Millisecond) {
		for _, line := range l.keptLines(t) {
			if match(line) && line.at(t).After(from) {
				return line
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s did not write %s within %s of waiting for it", l.name, what, within)
		}
	}
}

func isProcessRecord(k keptLine) bool { return k.record() && k.keys["kind"] == censusRecordProcess }

func isMark(k keptLine) bool { return k.event() == "envoy.mark" }

func isSessionStart(k keptLine) bool { return k.event() == "envoy.session_start" }

func isRegistrationRecord(k keptLine) bool {
	return k.record() && k.keys["kind"] == censusRecordRegistration
}

// recordsTopics is n topics a session of a listener that serves no relay sockets follows.
func recordsTopics(session string, n int) []string {
	return []string{contracts.LegacyAgentSubject(session), "notifications.team.records-a", "notifications.team.records-b"}[:n]
}

// recordsRegistration is a registration body of session in consumer mode, with the plugin, its
// version and the marker title, and client_instance_id set to instance unless instance is nil;
// extra replaces or adds keys.
func recordsRegistration(session string, instance any, extra map[string]any) string {
	body := map[string]any{
		"session_id": session, "self_subscribed": true, "topics": []string{},
		"delivery": map[string]any{"consumer": true, "epoch": "epoch-1"},
		"plugin":   "pi-envoy", "plugin_version": "9.9.9", "title": recordsBodyMarker,
	}
	if instance != nil {
		body["client_instance_id"] = instance
	}
	maps.Copy(body, extra)
	data, err := json.Marshal(body)
	if err != nil {
		panic(err)
	}
	return string(data)
}

// register sends body to the listener's registration route under a token of session.
func (r *recordsRig) register(t *testing.T, l *recordsListener, session, body string) (int, string, error) {
	t.Helper()
	return sendRegistration(t, l.URL, http.MethodPost, body, dpop(t, r.caller, listenerBrokerOrigin, r.token(session)))
}

// panicOutcome is what a client and the listener saw of one registration that panicked: the
// client's status, body and error, whether the request after it on the same client reused its
// connection, and net/http's panic line and the functions its stack unwound through (panicOf).
type panicOutcome struct {
	status    int
	body      string
	clientErr string
	reused    bool
	panicLine string
	frames    string
}

// registerThenProbe sends body to the listener's registration route under a token of session from
// a client of its own, then asks the listener's /metrics on the same client, and answers what that
// client saw.
func (r *recordsRig) registerThenProbe(t *testing.T, l *recordsListener, session, body string) panicOutcome {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{}, Timeout: 30 * time.Second}
	defer client.CloseIdleConnections()
	request, err := http.NewRequest(http.MethodPost, l.URL+subscribeRoute, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	dpop(t, r.caller, listenerBrokerOrigin, r.token(session))(request)
	var outcome panicOutcome
	response, err := client.Do(request)
	if err == nil {
		var answer []byte
		answer, err = io.ReadAll(response.Body)
		_ = response.Body.Close()
		outcome.status, outcome.body = response.StatusCode, string(answer)
	}
	if err != nil {
		outcome.clientErr = err.Error()
	}
	probe, err := http.NewRequest(http.MethodGet, l.URL+"/metrics", nil)
	if err != nil {
		t.Fatal(err)
	}
	probe = probe.WithContext(httptrace.WithClientTrace(probe.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { outcome.reused = info.Reused }}))
	answered, err := client.Do(probe)
	if err != nil {
		t.Fatalf("the probe after the registration of %s was not answered: %v", session, err)
	}
	_, _ = io.Copy(io.Discard, answered.Body)
	_ = answered.Body.Close()
	return outcome
}

// recordWrapperFrame begins the name of each function of the record wrapper in a stack.
const recordWrapperFrame = "main.(*censusRecords).registrationRoute"

// panicOf waits for the panic at hook that net/http logged in the listener's output past from, and
// answers its line, with the time and the client's address taken out, and the functions of the
// stack logged with it, one a line in order, without arguments, files and goroutine numbers and
// without the record wrapper's own (recordWrapperFrame): the native unwinding, which a wrapper with
// no recover leaves as it was.
func (l *recordsListener) panicOf(t *testing.T, from int, hook string) (string, string) {
	t.Helper()
	logged := testwait.Until(t, l.name+" to log the panic at "+hook, func() ([2]string, bool) {
		lines := strings.Split(l.Output.String()[from:], "\n")
		at := slices.IndexFunc(lines, func(line string) bool {
			return strings.Contains(line, "http: panic serving ") && strings.Contains(line, "census record hook: "+string(hook))
		})
		if at < 0 {
			return [2]string{}, false
		}
		_, served, _ := strings.Cut(lines[at], "http: panic serving ")
		var frames []string
		// The listener's own JSON lines can be written between the stack's lines.
		for _, line := range lines[at+1:] {
			switch {
			case line == "", strings.HasPrefix(line, "{"), strings.HasPrefix(line, "\t"), strings.HasPrefix(line, "goroutine "):
			case strings.HasPrefix(line, "created by "):
				creator, _, _ := strings.Cut(line, " in goroutine ")
				return [2]string{"http: panic serving " + loopbackAddr.ReplaceAllString(served, "CLIENT"), strings.Join(append(frames, creator), "\n")}, true
			default:
				function := line
				if args := strings.LastIndexByte(line, '('); args > 0 {
					function = line[:args]
				}
				if !strings.HasPrefix(function, recordWrapperFrame) {
					frames = append(frames, function)
				}
			}
		}
		return [2]string{}, false
	})
	return logged[0], logged[1]
}

// recordsSocket is a relay socket the run opened: its client, and the pairing its records name.
type recordsSocket struct {
	session string
	client  *relaySocketClient
}

// dial opens session's relay socket on the listener, answering the connection or the error.
func (r *recordsRig) dial(t *testing.T, l *recordsListener, session string) (*websocket.Conn, error) {
	t.Helper()
	signed := r.caller.Signed(t, http.MethodGet, listenerBrokerOrigin+relaySocketPath(session), r.token(session))
	header := http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}}
	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 60 * time.Second}
	conn, _, err := dialer.Dial("ws://127.0.0.1:"+strconv.Itoa(l.Port)+relaySocketPath(session), header)
	return conn, err
}

// open opens session's socket, failing the test unless it opens, and waits for its opened record.
func (r *recordsRig) open(t *testing.T, l *recordsListener, session string) (*recordsSocket, map[string]any) {
	t.Helper()
	before := len(slices.DeleteFunc(l.records(t), func(record map[string]any) bool { return record["kind"] != censusRecordSocketOpened }))
	conn, err := r.dial(t, l, session)
	if err != nil {
		t.Fatalf("open the relay socket of %s: %v", session, err)
	}
	opened := testwait.Until(t, "the opened record of the socket of "+session, func() (map[string]any, bool) {
		var all []map[string]any
		for _, record := range l.records(t) {
			if record["kind"] == censusRecordSocketOpened {
				all = append(all, record)
			}
		}
		if len(all) > before {
			return all[before], true
		}
		return nil, false
	})
	return &recordsSocket{session: session, client: startRelaySocketClient(t, conn)}, opened
}

// slowRequest is a registration whose head and half its body are sent, and whose rest finish
// sends, answering the status the listener answered.
type slowRequest struct {
	conn net.Conn
	rest string
}

func (r *recordsRig) startSlowRequest(t *testing.T, l *recordsListener, session string) *slowRequest {
	t.Helper()
	body := "not json, sent slowly"
	signed := r.caller.Signed(t, http.MethodPost, listenerBrokerOrigin+subscribeRoute, r.token(session))
	conn, err := net.DialTimeout("tcp", "127.0.0.1:"+strconv.Itoa(l.Port), 5*time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v", l.name, err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	half := len(body) / 2
	if _, err := fmt.Fprintf(conn, "POST %s HTTP/1.1\r\nHost: 127.0.0.1\r\nContent-Type: application/json\r\nAuthorization: %s\r\nDPoP: %s\r\nContent-Length: %d\r\n\r\n%s",
		subscribeRoute, signed.Header.Get("Authorization"), signed.Header.Get("DPoP"), len(body), body[:half]); err != nil {
		t.Fatalf("send the slow request's head: %v", err)
	}
	return &slowRequest{conn: conn, rest: body[half:]}
}

func (s *slowRequest) finish(t *testing.T) int {
	t.Helper()
	if err := s.conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(s.conn, s.rest); err != nil {
		t.Fatalf("send the slow request's rest: %v", err)
	}
	status, _ := readProxyTestResponse(t, s.conn)
	return status
}

// stopAccepting asks the listener's /metrics on a new connection every 20 ms from signalled on,
// and answers how long after signalled the first ask was refused.
func stopAccepting(l *recordsListener, signalled time.Time) <-chan time.Duration {
	out := make(chan time.Duration, 1)
	go func() {
		client := http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
		for {
			response, err := client.Get(l.URL + "/metrics")
			if err != nil {
				out <- time.Since(signalled)
				return
			}
			_, _ = io.Copy(io.Discard, response.Body)
			_ = response.Body.Close()
			time.Sleep(20 * time.Millisecond)
		}
	}()
	return out
}

// drainOutcome is how the listener's delivery drain ended: drained, or its warning's message.
func drainOutcome(l *recordsListener) string {
	for _, warning := range []string{"session consumer connection closed without a drain", "session consumer connection drain error"} {
		if strings.Contains(l.Output.String(), warning) {
			return warning
		}
	}
	return "drained"
}

// requireRecordsOfProcess fails unless every record of the listener carries the keys every record
// does, all of one lifetime of its replica, numbered 1, 2, 3 and so on with no gap and no repeat in
// record_seq order, and unless every eventline line of the listener carries the same replica and
// lifetime, the one stamp of the process; it answers the records in that order. That is the
// reading rule's order and not always the order written: each record's number is issued before it
// is written, and producers write at once.
func requireRecordsOfProcess(t *testing.T, l *recordsListener) []map[string]any {
	t.Helper()
	records := l.records(t)
	if len(records) == 0 {
		t.Fatalf("%s wrote no census record", l.name)
	}
	slices.SortStableFunc(records, func(a, b map[string]any) int { return cmp.Compare(recordSeq(a), recordSeq(b)) })
	lifetime, _ := records[0]["lifetime_id"].(string)
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(lifetime) {
		t.Fatalf("%s's first record names the lifetime %q, want 32 hexadecimal digits", l.name, lifetime)
	}
	for i, record := range records {
		if record["replica"] != l.replica || record["lifetime_id"] != lifetime || record["lifetime_start"] != records[0]["lifetime_start"] || record["time"] == nil {
			t.Fatalf("%s's record %v does not carry its time, replica %s and lifetime %s", l.name, record, l.replica, lifetime)
		}
		if _, err := time.Parse(time.RFC3339Nano, fmt.Sprint(record["lifetime_start"])); err != nil {
			t.Fatalf("%s's record %v names no lifetime start in RFC 3339: %v", l.name, record, err)
		}
		if got := recordSeq(record); got != uint64(i+1) {
			t.Fatalf("%s's record %d in record_seq order is numbered %d, want %d: %v", l.name, i+1, got, i+1, record)
		}
	}
	for _, line := range l.keptLines(t) {
		if !line.record() && (line.keys["replica"] != l.replica || line.keys["lifetime_id"] != lifetime || line.keys["lifetime_start"] != records[0]["lifetime_start"]) {
			t.Fatalf("%s's line %s names another stamp than its records' replica %s, lifetime %s started at %v", l.name, line.raw, l.replica, lifetime, records[0]["lifetime_start"])
		}
	}
	return records
}

// requireNoSecret fails when a census record of the listener holds any token the rig issued, a
// DPoP proof, an Authorization header, a registration's body or a frame.
func requireNoSecret(t *testing.T, r *recordsRig, l *recordsListener) {
	t.Helper()
	r.mu.Lock()
	forbidden := append(slices.Clone(r.tokens), "eyJ", "Authorization", "DPoP", recordsBodyMarker, recordsFrameMarker, edgeAccountToken)
	r.mu.Unlock()
	for line := range strings.Lines(l.Output.Lines(`"msg":"` + censusRecordMessage + `"`)) {
		for _, text := range forbidden {
			if strings.Contains(line, text) {
				t.Fatalf("a census record of %s holds %q: %s", l.name, text, line)
			}
		}
	}
}

// copyOf is the copy of lines that the query files read: the window of recordsCopyWindow from
// start, which every line lies in, and each line as the copy writes it.
func copyOf(t *testing.T, start time.Time, lines []keptLine) linequery.Input {
	t.Helper()
	end := start.Add(recordsCopyWindow)
	for _, line := range lines {
		if at := line.at(t); at.Before(start) || !at.Before(end) {
			t.Fatalf("the line %s lies outside the window %s to %s its copy is read over", line.raw, start.Format(time.RFC3339Nano), end.Format(time.RFC3339Nano))
		}
	}
	return linequery.Input{WindowStart: start, WindowEnd: end, Entries: entriesOf(lines)}
}

func entriesOf(lines []keptLine) []linequery.Entry {
	entries := make([]linequery.Entry, len(lines))
	for i, line := range lines {
		entries[i] = linequery.Entry{Line: line.raw}
	}
	return entries
}

// without is lines less each line out matches.
func without(lines []keptLine, out func(keptLine) bool) []keptLine {
	return slices.DeleteFunc(slices.Clone(lines), out)
}

// causedRegistration is an accepted registration a run caused: its session, the number of its
// topics and whether its client instance id is empty.
type causedRegistration struct {
	session string
	topics  int
	empty   bool
}

// requireR10Counts runs the docs' query files that read R10's registration records over in, with
// its first accepted registration record inside the window fed twice, as a copy can repeat an
// entry, and fails unless each answers the counts of caused, the accepted registrations, in the
// order sent, whose records in keeps within its window. A window of 5 minutes at most is one window
// of live_sessions.sql.
func requireR10Counts(t *testing.T, in linequery.Input, caused []causedRegistration) {
	t.Helper()
	if in.WindowEnd.Sub(in.WindowStart) > recordsCopyWindow {
		t.Fatalf("the window %s to %s is longer than one 5-minute window", in.WindowStart, in.WindowEnd)
	}
	twice := slices.IndexFunc(in.Entries, func(e linequery.Entry) bool {
		var keys map[string]any
		if json.Unmarshal([]byte(e.Line), &keys) != nil || keys["msg"] != censusRecordMessage || keys["kind"] != censusRecordRegistration ||
			keys["committed"] != true || keys["status"] != float64(http.StatusOK) {
			return false
		}
		at := recordTime(t, keys, "time")
		return !at.Before(in.WindowStart) && at.Before(in.WindowEnd)
	})
	if len(caused) > 0 {
		if twice < 0 {
			t.Fatal("the copy keeps no accepted registration record in its window to feed twice")
		}
		in.Entries = append(slices.Clone(in.Entries), in.Entries[twice])
	}

	sessions := map[string][]causedRegistration{}
	byFlag := map[bool]map[string]int{}
	for _, c := range caused {
		sessions[c.session] = append(sessions[c.session], c)
		if byFlag[c.empty] == nil {
			byFlag[c.empty] = map[string]int{}
		}
		byFlag[c.empty][c.session]++
	}
	names := slices.Sorted(maps.Keys(sessions))

	accepted := []string{fmt.Sprintf(`{"accepted":%d}`, len(caused))}
	if got := linequery.Run(t, "registrations_accepted.sql", in); !slices.Equal(got, accepted) {
		t.Errorf("registrations_accepted.sql answers %v, want %v", got, accepted)
	}
	if len(caused) > 0 {
		t.Run("control: count each accepted record without its pair of lifetime id and record sequence number", func(t *testing.T) {
			dedupe := [2]string{"SELECT DISTINCT ON (payload->>'lifetime_id', (payload->>'record_seq')::UBIGINT) written_at", "SELECT written_at"}
			if slices.Equal(controlCopy(t, "registrations_accepted.sql", in, dedupe), accepted) {
				t.Fatal("the copy of registrations_accepted.sql that counts each record answers the count too, so the record fed twice tells nothing")
			}
		})
	}

	var topics []string
	for _, name := range names {
		topics = append(topics, fmt.Sprintf(`{"session_id":%q,"topics":%d}`, name, sessions[name][len(sessions[name])-1].topics))
	}
	if got := linequery.Run(t, "topics_per_session.sql", in); !slices.Equal(got, topics) {
		t.Errorf("topics_per_session.sql answers %v, want %v", got, topics)
	}

	live := linequery.Run(t, "live_sessions.sql", in)
	var window struct {
		Live int `json:"live_sessions"`
	}
	if len(live) != 1 || json.Unmarshal([]byte(live[0]), &window) != nil || window.Live != len(names) {
		t.Errorf("live_sessions.sql answers %v, want one 5-minute window of %d sessions", live, len(names))
	}

	var empty []string
	for _, flag := range []bool{false, true} {
		if counts := byFlag[flag]; len(counts) > 0 {
			registrations := 0
			for _, n := range counts {
				registrations += n
			}
			empty = append(empty, fmt.Sprintf(`{"client_instance_id_empty":%t,"registrations":%d,"sessions":%d}`, flag, registrations, len(counts)))
		}
	}
	if got := linequery.Run(t, "empty_instance.sql", in); !slices.Equal(got, empty) {
		t.Errorf("empty_instance.sql answers %v, want %v", got, empty)
	}

	population := linequery.Run(t, "absent_population.sql", in)
	if len(population) != len(names) {
		t.Errorf("absent_population.sql answers %v, want one row for each of the sessions %v", population, names)
		return
	}
	for i, row := range population {
		var got struct {
			Session       string `json:"session_id"`
			Registrations int    `json:"registrations"`
		}
		if err := json.Unmarshal([]byte(row), &got); err != nil || got.Session != names[i] || got.Registrations != len(sessions[names[i]]) {
			t.Errorf("absent_population.sql's row %d is %s, want session %s with %d registrations", i+1, row, names[i], len(sessions[names[i]]))
		}
	}
}

// controlCopy is the answer of a copy of the query file name over in with the text of each edit,
// which the file holds once, replaced: a copy of a reading rule that the run must tell apart from
// the file.
func controlCopy(t *testing.T, name string, in linequery.Input, edits ...[2]string) []string {
	t.Helper()
	sql := linequery.Query(t, name)
	for _, e := range edits {
		if n := strings.Count(sql, e[0]); n != 1 {
			t.Fatalf("the control's text %q occurs %d times in %s, not once", e[0], n, name)
		}
		sql = strings.Replace(sql, e[0], e[1], 1)
	}
	rows, err := linequery.Rows(t, sql, in)
	if err != nil {
		t.Fatalf("the control's copy of %s does not run: %v", name, err)
	}
	return rows
}

// span is a part of the window a reading names: its kind (record_gaps_tails.sql's, or gap for
// line_gaps.sql's), the replica and lifetime, the number lost where a gap names one (one number in
// this test), and its bounds.
type span struct {
	kind, replica, lifetime string
	missing                 uint64
	from, to                time.Time
}

func (s span) String() string {
	return fmt.Sprintf("%s of %s lifetime %s at %d from %s to %s", s.kind, s.replica, s.lifetime, s.missing,
		s.from.UTC().Format(time.RFC3339Nano), s.to.UTC().Format(time.RFC3339Nano))
}

// readSpans is the answer of the reading file name over in. DuckDB keeps microseconds.
func readSpans(t *testing.T, rows []string) []span {
	t.Helper()
	var spans []span
	for _, row := range rows {
		var got struct {
			Kind         string  `json:"kind"`
			Program      string  `json:"program"`
			Replica      string  `json:"replica"`
			Lifetime     string  `json:"lifetime_id"`
			FirstMissing *uint64 `json:"first_missing"`
			LastMissing  *uint64 `json:"last_missing"`
			Start        string  `json:"span_start"`
			End          string  `json:"span_end"`
		}
		if err := json.Unmarshal([]byte(row), &got); err != nil {
			t.Fatalf("the reading's row %s is no JSON object: %v", row, err)
		}
		s := span{kind: cmp.Or(got.Kind, "gap"), replica: got.Replica, lifetime: got.Lifetime, from: duckTime(t, got.Start), to: duckTime(t, got.End)}
		if got.FirstMissing != nil {
			if got.LastMissing == nil || *got.LastMissing != *got.FirstMissing {
				t.Fatalf("the reading's row %s names more than one number lost", row)
			}
			s.missing = *got.FirstMissing
		}
		if got.Kind == "" && got.Program != "listener" {
			t.Fatalf("the reading's row %s names the program %q, want listener", row, got.Program)
		}
		spans = append(spans, s)
	}
	return spans
}

// duckTime is a time as DuckDB prints a TIMESTAMPTZ in UTC.
func duckTime(t *testing.T, text string) time.Time {
	t.Helper()
	at, err := time.Parse("2006-01-02 15:04:05.999999-07", text)
	if err != nil {
		t.Fatalf("DuckDB printed the time %q, which does not parse: %v", text, err)
	}
	return at
}

// spansMatch reports whether got names want's spans, each bound to DuckDB's microsecond.
func spansMatch(got, want []span) bool {
	order := func(a, b span) int {
		return cmp.Or(cmp.Compare(a.lifetime, b.lifetime), cmp.Compare(a.kind, b.kind), a.from.Compare(b.from))
	}
	got, want = slices.Clone(got), slices.Clone(want)
	slices.SortFunc(got, order)
	slices.SortFunc(want, order)
	return slices.EqualFunc(got, want, func(a, b span) bool {
		near := func(x, y time.Time) bool { return x.Sub(y).Abs() <= time.Microsecond }
		return a.kind == b.kind && a.replica == b.replica && a.lifetime == b.lifetime && a.missing == b.missing && near(a.from, b.from) && near(a.to, b.to)
	})
}

// requireReading fails unless the reading file name answers want over in.
func requireReading(t *testing.T, name string, in linequery.Input, want ...span) {
	t.Helper()
	if got := readSpans(t, linequery.Run(t, name, in)); !spansMatch(got, want) {
		t.Fatalf("%s names %v, want %v", name, got, want)
	}
}

// requireReadingControl fails unless the copy of the reading file name with edits answers other
// than want over in.
func requireReadingControl(t *testing.T, name string, in linequery.Input, want []span, edits ...[2]string) {
	t.Helper()
	if got := readSpans(t, controlCopy(t, name, in, edits...)); spansMatch(got, want) {
		t.Fatalf("the copy of %s names %v too, so the run does not tell the rule is there", name, got)
	}
}

// tailAfter is the reading's unproven tail of 60 seconds after the stopping record stopping.
func tailAfter(t *testing.T, stopping map[string]any) span {
	t.Helper()
	at := recordTime(t, stopping, "time")
	return span{kind: "unproven_tail", replica: fmt.Sprint(stopping["replica"]), lifetime: fmt.Sprint(stopping["lifetime_id"]), from: at, to: at.Add(recordsTailBound)}
}

// The reading's edits each SQL control below makes.
var (
	tailAtEveryStop  = [2]string{"WHERE NOT s.last_record", "WHERE true"}
	tailEndsAtStop   = [2]string{"least(s.stopped_at + INTERVAL 60 SECOND, n.next_start)", "s.stopped_at"}
	noTailOnFailure  = [2]string{"coalesce(shutdown_completed AND (NOT serves_relay_sockets OR relay_sockets_open = 0), false)", "coalesce(NOT serves_relay_sockets OR relay_sockets_open = 0, false)"}
	recordsAfterOut  = [2]string{"WHERE payload->>'msg' = 'envoy census record'\n),", "WHERE payload->>'msg' = 'envoy census record' AND written_at < getvariable('window_end')::TIMESTAMPTZ\n),"}
	recordsBeforeOut = [2]string{"WHERE payload->>'msg' = 'envoy census record'\n),", "WHERE payload->>'msg' = 'envoy census record' AND written_at >= getvariable('window_start')::TIMESTAMPTZ\n),"}
	startAtWindow    = [2]string{"greatest(window_start, lifetime_start), first_kept_at", "window_start, first_kept_at"}
	startAtFirstKept = [2]string{"greatest(window_start, lifetime_start), first_kept_at", "greatest(window_start, first_kept_at), first_kept_at"}
	linesInWindow    = [2]string{"WHERE payload->>'event' IN (", "WHERE written_at >= getvariable('window_start')::TIMESTAMPTZ AND written_at < getvariable('window_end')::TIMESTAMPTZ AND payload->>'event' IN ("}
	countsAnyTime    = [2]string{"WHERE written_at >= window_start AND written_at < window_end", "WHERE true"}
)

// shortRun is one short-budget run's listener and the moments it reports.
type shortRun struct {
	l         *recordsListener
	start     time.Time
	stopped   time.Duration
	inFlight  int
	drained   string
	stopping  map[string]any
	afterStop []map[string]any
	caused    []causedRegistration
}

// TestEveryCensusRecordIsWrittenOnceWithItsSequenceAndLifetime is l-v-census-records.
func TestEveryCensusRecordIsWrittenOnceWithItsSequenceAndLifetime(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	var restarted *recordsListener
	var firstRecords []map[string]any
	var firstLines []keptLine
	var gracefulStart time.Time

	graceful := t.Run("the graceful run and its restart", func(t *testing.T) {
		gracefulStart = time.Now()
		l := r.startEdge(t, "records-edge", recordsReplica)
		type registration struct {
			what    string
			session string
			body    string
			status  int
			text    string
			want    map[string]any
		}
		value, blanks := "instance-of-records", "   "
		const valueSession, omittedSession = "ses_records_value", "ses_records_omitted"
		seqZero := 0
		rows := []registration{
			{what: "an instance id", session: valueSession, status: http.StatusOK,
				body: recordsRegistration(valueSession, value, map[string]any{"topics": []string{contracts.LegacyAgentSubject(valueSession), contracts.AgentSubject(edgeProject, valueSession)}}),
				want: map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": valueSession, "plugin": "pi-envoy", "plugin_version": "9.9.9", "topics": float64(2), "resume": false, "client_instance_id_empty": false}},
			{what: "an omitted instance id, with a resume point", session: omittedSession, status: http.StatusOK,
				body: recordsRegistration(omittedSession, nil, map[string]any{"delivery": map[string]any{"consumer": true, "epoch": "epoch-1", "resume": map[string]any{"seq": seqZero}}}),
				want: map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": omittedSession, "topics": float64(0), "resume": true, "client_instance_id_empty": true}},
			{what: "an empty instance id", session: "ses_records_empty_id", body: recordsRegistration("ses_records_empty_id", "", nil), status: http.StatusOK,
				want: map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": "ses_records_empty_id", "topics": float64(0), "resume": false, "client_instance_id_empty": true}},
			{what: "a blank instance id", session: "ses_records_blank_id", body: recordsRegistration("ses_records_blank_id", blanks, nil), status: http.StatusOK,
				want: map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": "ses_records_blank_id", "topics": float64(0), "resume": false, "client_instance_id_empty": true}},
			{what: "invalid JSON", session: "ses_records_invalid", body: "not json " + recordsBodyMarker, status: http.StatusBadRequest, text: "invalid json",
				want: map[string]any{"committed": true, "status": float64(400), "body": censusBodyUndecoded}},
			{what: "an empty session id", session: "ses_records_unnamed", body: recordsRegistration("", value, nil), status: http.StatusBadRequest, text: "session_id is required",
				want: map[string]any{"committed": true, "status": float64(400), "body": censusBodyDecoded, "session_id": "", "refusal_fields": []any{"session_id"}}},
			{what: "a session-binding refusal", session: "ses_records_bound_a", body: recordsRegistration("ses_records_bound_b", value, nil), status: http.StatusForbidden,
				want: map[string]any{"committed": true, "status": float64(403), "body": censusBodyDecoded, "session_id": "ses_records_bound_b", "refusal_fields": []any{"session_id"}}},
			{what: "a serving-port refusal", session: "ses_records_port", body: recordsRegistration("ses_records_port", value, map[string]any{"port": 1}), status: http.StatusBadRequest, text: "port is not supported",
				want: map[string]any{"committed": true, "status": float64(400), "body": censusBodyDecoded, "session_id": "ses_records_port", "refusal_fields": []any{"port"}}},
		}
		var wanted []map[string]any
		caused := []causedRegistration{{valueSession, 2, false}, {omittedSession, 0, true}, {"ses_records_empty_id", 0, true}, {"ses_records_blank_id", 0, true}}
		for _, row := range rows {
			status, body, err := r.register(t, l, row.session, row.body)
			if err != nil || status != row.status || !strings.Contains(body, row.text) {
				t.Fatalf("%s: answered %d %s (%v), want %d naming %q", row.what, status, body, err, row.status, row.text)
			}
			wanted = append(wanted, row.want)
		}

		// The two panics: one after its 200 is written, one before any status, each sent through
		// the record wrapper and then to the same handler without it (CensusHookWithoutWrapper), on
		// real connections. Each ends the client's connection with no answer, as net/http's own
		// panic handling does, and logs the server's panic line once. With the wrapper and without
		// it the client sees the same and the hook's panic unwinds alike to net/http's recover;
		// only the wrapped one is recorded.
		for _, row := range []struct {
			hook      string
			session   string
			committed bool
		}{{listenertest.CensusHookPanicAfterCommit, "ses_records_panic_after", true}, {listenertest.CensusHookPanicBeforeStatus, "ses_records_panic_before", false}} {
			outcomes := map[bool]panicOutcome{}
			for _, wrapped := range []bool{true, false} {
				session := row.session
				if !wrapped {
					session += "_unwrapped"
					l.arm(t, listenertest.CensusHookWithoutWrapper)
				}
				l.arm(t, row.hook)
				from := l.Output.Len()
				outcome := r.registerThenProbe(t, l, session, recordsRegistration(session, value, nil))
				if outcome.clientErr == "" {
					t.Fatalf("the registration that panics at %s, wrapped %t, was answered %d %s, want its connection ended", row.hook, wrapped, outcome.status, outcome.body)
				}
				outcome.panicLine, outcome.frames = l.panicOf(t, from, row.hook)
				if n := strings.Count(l.Output.String()[from:], "http: panic serving "); n != 1 {
					t.Fatalf("the registration that panics at %s, wrapped %t, logged %d panic lines, want one", row.hook, wrapped, n)
				}
				outcomes[wrapped] = outcome
			}
			native := strings.Split(outcomes[false].frames, "\n")
			if len(native) < 3 || !strings.HasPrefix(native[0], "net/http.(*conn).serve") || native[1] != "panic" || native[2] != "main.(*censusRecordHolds).panicAt" {
				t.Fatalf("without the record wrapper the panic at %s unwound through %q, want the hook's panic recovered by net/http's connection", row.hook, native)
			}
			if outcomes[true] != outcomes[false] {
				t.Fatalf("the registration that panics at %s came to %+v with the record wrapper and to %+v without it, want the same", row.hook, outcomes[true], outcomes[false])
			}
			want := map[string]any{"committed": row.committed, "body": censusBodyDecoded, "session_id": row.session, "topics": float64(0), "resume": false}
			if row.committed {
				want["status"] = float64(200)
				caused = append(caused, causedRegistration{row.session, 0, false})
			}
			wanted = append(wanted, want)
		}

		// Five sockets of two sessions: the listener closes the first, the client closes the
		// second, the run drops the third's connection, and the client closes the fourth, of
		// another session, once a frame reached it; the fifth is held after its upgrade.
		const sessionA, sessionB = "ses_records_sock_a", "ses_records_sock_b"
		type socketWant struct {
			opened  map[string]any
			endedBy string
			code    float64
		}
		var sockets []socketWant
		sock1, opened := r.open(t, l, sessionA)
		sock1.client.sendRaw(websocket.BinaryMessage, []byte(recordsFrameMarker))
		if code, text := sock1.client.closeCode(10 * time.Second); code != websocket.CloseUnsupportedData || text != relaySocketReasonTextOnly {
			t.Fatalf("the first socket was closed %d %q, want %d %q", code, text, websocket.CloseUnsupportedData, relaySocketReasonTextOnly)
		}
		sockets = append(sockets, socketWant{opened, censusSocketEndedByListener, websocket.CloseUnsupportedData})
		sock2, opened := r.open(t, l, sessionA)
		if err := sock2.client.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "the client closes"), time.Now().Add(5*time.Second)); err != nil {
			t.Fatalf("close the second socket: %v", err)
		}
		// The evidence of the second socket's end: the listener's answer to its client's close.
		sock2.client.closeCode(10 * time.Second)
		sockets = append(sockets, socketWant{opened, censusSocketEndedByClient, 0})
		sock3, opened := r.open(t, l, sessionA)
		_ = sock3.client.conn.NetConn().Close()
		sockets = append(sockets, socketWant{opened, censusSocketEndedByClient, 0})
		sock4, opened := r.open(t, l, sessionB)
		sock4.client.subscribeOwn(sessionB)
		publishRelayFrame(t, r.uri, sessionB, nil)
		if frame := sock4.client.next(10 * time.Second); frame.Op != "msg" {
			t.Fatalf("the fourth socket was sent %s, want the relay frame", frame.raw)
		}
		if err := sock4.client.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "the client closes"), time.Now().Add(5*time.Second)); err != nil {
			t.Fatalf("close the fourth socket: %v", err)
		}
		sock4.client.closeCode(10 * time.Second)
		sockets = append(sockets, socketWant{opened, censusSocketEndedByClient, 0})
		for i, socket := range sockets {
			pairing := socket.opened["pairing"]
			l.awaitRecordAfter(t, fmt.Sprintf("closed record of socket %d", i+1), kindIs(censusRecordSocketClosed, map[string]any{"pairing": pairing}))
		}

		l.arm(t, listenertest.CensusHookSocketBeforeAttach)
		fifthConn := make(chan *websocket.Conn, 1)
		go func() {
			conn, err := r.dial(t, l, sessionB)
			if err != nil {
				t.Errorf("open the fifth socket: %v", err)
			}
			fifthConn <- conn
		}()
		l.awaitHeld(t, listenertest.CensusHookSocketBeforeAttach, 1)
		fifth := startRelaySocketClient(t, testwait.Receive(t, "the fifth socket's upgrade", fifthConn))
		// The fifth socket's opened record was written before the hold caught it: the newest
		// opened record of its session, after the fourth socket's.
		fifthOpened := l.awaitRecordAfter(t, "opened record of the fifth socket", func(record map[string]any) bool {
			return record["kind"] == censusRecordSocketOpened && record["session_id"] == sessionB && recordSeq(record) > recordSeq(sockets[3].opened)
		})
		sockets = append(sockets, socketWant{fifthOpened, censusSocketEndedByListener, websocket.CloseServiceRestart})
		// Several process records before the shutdown, each due within an interval of the one
		// before it.
		processRecords := func() int {
			return len(slices.DeleteFunc(l.records(t), func(record map[string]any) bool { return record["kind"] != censusRecordProcess }))
		}
		deadline := time.Now().Add(time.Duration(5-processRecords()+2) * recordsInterval)
		for processRecords() < 5 {
			if time.Now().After(deadline) {
				t.Fatalf("%s wrote %d process records, want 5 by now, one each %s", l.name, processRecords(), recordsInterval)
			}
			time.Sleep(50 * time.Millisecond)
		}

		// The graceful shutdown, with the fifth socket released once the sockets' stop has begun.
		// The stopping record is held until every socket's handler has returned, after its closed
		// record, so it is the process's last record and counts no open socket.
		l.arm(t, listenertest.CensusHookStoppingBeforeRecord)
		l.Terminate(t)
		l.WaitForOutput(t, "connection closed name=envoy-relay-sockets")
		l.release(t, listenertest.CensusHookSocketBeforeAttach)
		if code, text := fifth.closeCode(10 * time.Second); code != websocket.CloseServiceRestart || text != relaySocketReasonStopping {
			t.Fatalf("the fifth socket was closed %d %q, want the stopping close %d %q", code, text, websocket.CloseServiceRestart, relaySocketReasonStopping)
		}
		if fifthClosed := l.awaitRecordAfter(t, "closed record of the fifth socket", kindIs(censusRecordSocketClosed, map[string]any{"pairing": fifthOpened["pairing"]})); fifthClosed["reason"] != relaySocketReasonStopping {
			t.Fatalf("the fifth socket's closed record is %v, want the listener's stopping close", fifthClosed)
		}
		for _, socket := range sockets {
			l.awaitSocketLeft(t, socket.opened["pairing"])
		}
		l.awaitHeld(t, listenertest.CensusHookStoppingBeforeRecord, 1)
		l.release(t, listenertest.CensusHookStoppingBeforeRecord)
		l.WaitExit(t, "SIGTERM")

		records := requireRecordsOfProcess(t, l)
		// The relay log's records and the census records name the one lifetime of the process.
		relayRecords := 0
		for line := range strings.Lines(l.Output.Lines(`"msg":"` + relayLogRecord + `"`)) {
			var relayRecord map[string]any
			if err := json.Unmarshal([]byte(line), &relayRecord); err != nil || relayRecord["process_id"] != records[0]["lifetime_id"] {
				t.Fatalf("a relay log record of %s names the process %v, want the census records' lifetime %v: %s", l.name, relayRecord["process_id"], records[0]["lifetime_id"], line)
			}
			relayRecords++
		}
		if relayRecords == 0 {
			t.Fatalf("%s wrote no relay log record to compare its lifetime with", l.name)
		}
		var registrations []map[string]any
		for _, record := range records {
			if record["kind"] == censusRecordRegistration {
				registrations = append(registrations, record)
			}
		}
		firstRecords, firstLines = records, l.keptLines(t)

		// The restart under the same replica: a new lifetime, started later, numbered from 1.
		again := r.startEdge(t, "records-edge", recordsReplica)
		restarted = again
		if status, body, err := r.register(t, again, "ses_records_restart", recordsRegistration("ses_records_restart", value, nil)); err != nil || status != http.StatusOK {
			t.Fatalf("the registration after the restart answered %d %s (%v), want 200", status, body, err)
		}
		caused = append(caused, causedRegistration{"ses_records_restart", 0, false})
		again.Terminate(t)
		again.WaitExit(t, "SIGTERM")
		restartRecords := requireRecordsOfProcess(t, again)

		t.Run("control: record registrations only after the session check", func(t *testing.T) {
			if len(registrations) != len(wanted) {
				t.Fatalf("%s wrote %d registration records, want one for each of the %d registrations: %v", l.name, len(registrations), len(wanted), registrations)
			}
			for i, want := range wanted {
				for key, value := range want {
					if fmt.Sprint(registrations[i][key]) != fmt.Sprint(value) {
						t.Fatalf("registration record %d holds %s %v, want %v: %v", i+1, key, registrations[i][key], value, registrations[i])
					}
				}
			}
		})
		t.Run("control: give an undecoded-body record a true empty flag", func(t *testing.T) {
			for i, got := range registrations {
				if got["body"] != censusBodyUndecoded {
					continue
				}
				for _, key := range []string{"session_id", "plugin", "plugin_version", "topics", "resume", "client_instance_id_empty"} {
					if _, holds := got[key]; holds {
						t.Fatalf("the undecoded registration record %d holds %s: %v", i+1, key, got)
					}
				}
			}
		})
		t.Run("control: emit the registration record only after the handler returns", func(t *testing.T) {
			if !slices.ContainsFunc(registrations, kindIs(censusRecordRegistration, map[string]any{"session_id": "ses_records_panic_after", "committed": true, "status": float64(200)})) {
				t.Fatalf("the registration that panicked after its 200 has no committed record: %v", registrations)
			}
		})
		t.Run("control: record a pre-commit panic as accepted 200", func(t *testing.T) {
			before := slices.IndexFunc(registrations, kindIs(censusRecordRegistration, map[string]any{"session_id": "ses_records_panic_before"}))
			if before < 0 || registrations[before]["committed"] != false || registrations[before]["status"] != nil {
				t.Fatalf("the registration that panicked before any status has no uncommitted record with no status: %v", registrations)
			}
		})

		t.Run("control: record closes only when the listener initiates them", func(t *testing.T) {
			for i, socket := range sockets {
				pairing := socket.opened["pairing"].(float64)
				var openedRecords, closedRecords []map[string]any
				for _, record := range records {
					if record["pairing"] == pairing {
						switch record["kind"] {
						case censusRecordSocketOpened:
							openedRecords = append(openedRecords, record)
						case censusRecordSocketClosed:
							closedRecords = append(closedRecords, record)
						}
					}
				}
				if len(openedRecords) != 1 || len(closedRecords) != 1 {
					t.Fatalf("socket %d (pairing %v) wrote %d opened and %d closed records, want one of each", i+1, pairing, len(openedRecords), len(closedRecords))
				}
				closed := closedRecords[0]
				if closed["session_id"] != socket.opened["session_id"] || closed["replica"] != socket.opened["replica"] || closed["lifetime_id"] != socket.opened["lifetime_id"] {
					t.Fatalf("socket %d's records do not pair: %v and %v", i+1, socket.opened, closed)
				}
				if closed["ended_by"] != socket.endedBy || (socket.code != 0 && closed["code"] != socket.code) || (socket.code == 0 && closed["code"] != nil) {
					t.Fatalf("socket %d's closed record is %v, want ended by %s with code %v", i+1, closed, socket.endedBy, socket.code)
				}
			}
		})
		t.Run("control: emit the opened record only after attach succeeds", func(t *testing.T) {
			if fifthOpened["session_id"] != sessionB || fifthOpened["pairing"] == nil {
				t.Fatalf("the socket held before its attach has no opened record: %v", fifthOpened)
			}
		})
		t.Run("control: use pairing counters that start independently for each session", func(t *testing.T) {
			pairings := map[float64]bool{}
			for _, socket := range sockets {
				pairings[socket.opened["pairing"].(float64)] = true
			}
			if len(pairings) != 5 {
				t.Fatalf("the five sockets of two sessions were paired under %v, want five numbers", pairings)
			}
		})
		t.Run("control: use the socket pairing number as the record sequence", func(t *testing.T) {
			if !slices.ContainsFunc(sockets, func(socket socketWant) bool {
				return recordSeq(socket.opened) != uint64(socket.opened["pairing"].(float64))
			}) {
				t.Fatalf("every opened record is numbered its pairing number: want the two series apart")
			}
		})
		t.Run("control: log the Authorization header in the registration record", func(t *testing.T) {
			requireNoSecret(t, r, l)
			requireNoSecret(t, r, again)
		})
		t.Run("control: take the lifetime id from the replica name", func(t *testing.T) {
			startAt, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(records[0]["lifetime_start"]))
			restartStart, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(restartRecords[0]["lifetime_start"]))
			if restartRecords[0]["replica"] != recordsReplica || restartRecords[0]["lifetime_id"] == records[0]["lifetime_id"] || !restartStart.After(startAt) || recordSeq(restartRecords[0]) != 1 {
				t.Fatalf("the restarted process's first record is %v, want the same replica, a new lifetime started after %s, numbered 1", restartRecords[0], startAt)
			}
		})
		t.Run("control: write no process record", func(t *testing.T) {
			var processAt []time.Time
			for _, record := range records {
				if record["kind"] == censusRecordProcess {
					processAt = append(processAt, recordTime(t, record, "time"))
				}
			}
			startAt, lastAt := recordTime(t, records[0], "lifetime_start"), recordTime(t, records[len(records)-1], "time")
			if want := int(lastAt.Sub(startAt)/recordsInterval) - 1; len(processAt) < want {
				t.Fatalf("%s wrote %d process records in %s, want one each %s", l.name, len(processAt), lastAt.Sub(startAt), recordsInterval)
			}
			for i := 1; i < len(processAt); i++ {
				if gap := processAt[i].Sub(processAt[i-1]); gap < recordsInterval/2 || gap > 2*recordsInterval {
					t.Fatalf("%s's process records %d and %d are %s apart, want one each %s", l.name, i, i+1, gap, recordsInterval)
				}
			}
		})
		t.Run("control: write no stopping record", func(t *testing.T) {
			last := records[len(records)-1]
			if last["kind"] != censusRecordStopping || last["shutdown_completed"] != true || last["serves_relay_sockets"] != true || last["relay_sockets_open"] != float64(0) ||
				last["pending"] != nil || last["final"] != nil {
				t.Fatalf("%s's last record is %v, want a stopping record that says Shutdown completed, that the listener serves relay sockets and that none was open, and names no pending count and no final", l.name, last)
			}
			if written := l.records(t); recordSeq(written[len(written)-1]) != recordSeq(last) {
				t.Fatalf("%s wrote %v after its stopping record, which carries the latest number %d", l.name, written[len(written)-1], recordSeq(last))
			}
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			requireR10Counts(t, copyOf(t, gracefulStart, slices.Concat(firstLines, again.keptLines(t))), caused)
		})
	})

	// Every other run does not depend on the graceful run, so it runs whatever that came to; the
	// reading rule reads the graceful run's records.
	t.Run("the reading rule", func(t *testing.T) {
		if !graceful {
			t.Fatal("the graceful run failed, so there are no records of it to read")
		}
		restartLines := restarted.keptLines(t)
		all := copyOf(t, gracefulStart, slices.Concat(firstLines, restartLines))
		t.Run("every kept record", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", all)
		})
		lifetime := fmt.Sprint(firstRecords[0]["lifetime_id"])
		t.Run("control: give registration records no record sequence number", func(t *testing.T) {
			at := 1 + slices.IndexFunc(firstRecords[1:], func(record map[string]any) bool { return record["kind"] == censusRecordRegistration })
			if at < 1 || at == len(firstRecords)-1 {
				t.Fatalf("the graceful run wrote no registration record between two others: %v", firstRecords)
			}
			out := recordSeq(firstRecords[at])
			in := copyOf(t, gracefulStart, slices.Concat(without(firstLines, func(k keptLine) bool { return k.record() && k.seq() == out }), restartLines))
			requireReading(t, "record_gaps_tails.sql", in, span{kind: "gap", replica: recordsReplica, lifetime: lifetime, missing: out,
				from: recordTime(t, firstRecords[at-1], "time"), to: recordTime(t, firstRecords[at+1], "time")})
		})
		t.Run("the records after a process record taken out", func(t *testing.T) {
			at := slices.IndexFunc(firstRecords, func(record map[string]any) bool { return record["kind"] == censusRecordProcess })
			kept := recordSeq(firstRecords[at])
			in := copyOf(t, gracefulStart, slices.Concat(without(firstLines, func(k keptLine) bool { return k.record() && k.seq() > kept }), restartLines))
			restartStart, err := time.Parse(time.RFC3339Nano, fmt.Sprint(restartLines[0].keys["lifetime_start"]))
			if err != nil {
				t.Fatal(err)
			}
			requireReading(t, "record_gaps_tails.sql", in, span{kind: "unproven_tail", replica: recordsReplica, lifetime: lifetime,
				from: recordTime(t, firstRecords[at], "time"), to: restartStart})
		})
	})

	t.Run("the known-session warning", func(t *testing.T) {
		start := time.Now()
		seed, public := testnats.User(t)
		deny := []string{"STREAM.INFO", "STREAM.CREATE", "STREAM.UPDATE"}
		for i, verb := range deny {
			deny[i] = "$JS.API." + verb + ".KV_" + bus.KnownSessionBucket
		}
		uri := testnats.StartNkeyDenied(t, public, deny...)
		// The server's admin, which a connection without credentials is, provisions it, since the
		// listener's user may not read the known-session bucket it then cannot open.
		listenertest.Provision(t, uri, nil)
		started := listenertest.Start(t, listenertest.Options{Binary: r.binary, NATSURL: uri, MachineID: "records-warned", Token: listenerTestToken,
			Env: []string{"NATS_NKEY_SEED=" + seed, "ENVOY_INSTANCE_ID=records-warned"}, Unprovisioned: true})
		l := startRecordsListener(t, started, "records-warned", "records-warned")
		status, body := postRegistration(t, l.URL, http.MethodPost, recordsRegistration("ses_records_warned", "instance-warned", nil), bearer(listenerTestToken))
		var answer listenerwire.SubscribeResponse
		if status != http.StatusOK || json.Unmarshal([]byte(body), &answer) != nil || !slices.Contains(answer.Warnings, knownBucketNotOpenWarning) {
			t.Fatalf("the registration through the listener whose known-session bucket is shut answered %d %s, want 200 with %q", status, body, knownBucketNotOpenWarning)
		}
		record := l.awaitRecord(t, "the warned registration's record", kindIs(censusRecordRegistration, map[string]any{"session_id": "ses_records_warned"}))
		if record["committed"] != true || record["status"] != float64(200) || record["client_instance_id_empty"] != false {
			t.Fatalf("the warned registration's record is %v, want a committed 200", record)
		}
		requireRecordsOfProcess(t, l)
		requireR10Counts(t, copyOf(t, start, l.keptLines(t)), []causedRegistration{{"ses_records_warned", 0, false}})
	})

	t.Run("a listener that serves no relay sockets", func(t *testing.T) {
		start := time.Now()
		l := r.startShared(t, "records-no-sockets")
		rows := []struct {
			caused   causedRegistration
			instance any
			delivery map[string]any
		}{
			{causedRegistration{"ses_records_shared_value", 2, false}, "instance-shared", nil},
			{causedRegistration{"ses_records_shared_omitted", 0, true}, nil, nil},
			{causedRegistration{"ses_records_shared_blank", 1, true}, "  ", map[string]any{"consumer": true, "epoch": "epoch-1", "resume": map[string]any{"seq": 0}}},
		}
		var caused []causedRegistration
		for _, row := range rows {
			extra := map[string]any{"topics": recordsTopics(row.caused.session, row.caused.topics)}
			if row.delivery != nil {
				extra["delivery"] = row.delivery
			}
			if status, answer := postRegistration(t, l.URL, http.MethodPost, recordsRegistration(row.caused.session, row.instance, extra), bearer(listenerTestToken)); status != http.StatusOK {
				t.Fatalf("the registration of %s answered %d %s, want 200", row.caused.session, status, answer)
			}
			caused = append(caused, row.caused)
		}
		if status, answer := postRegistration(t, l.URL, http.MethodPost, "not json", bearer(listenerTestToken)); status != http.StatusBadRequest {
			t.Fatalf("the invalid registration answered %d %s, want 400", status, answer)
		}
		l.Terminate(t)
		l.WaitExit(t, "SIGTERM")
		records := requireRecordsOfProcess(t, l)
		last := records[len(records)-1]
		if _, counts := last["relay_sockets_open"]; last["kind"] != censusRecordStopping || last["shutdown_completed"] != true || last["serves_relay_sockets"] != false || counts {
			t.Fatalf("%s's last record is %v, want a stopping record that says Shutdown completed and that the listener serves no relay sockets, with no count of them", l.name, last)
		}
		in := copyOf(t, start, l.keptLines(t))
		t.Run("the reading of R10's records", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", in)
		})
		t.Run("control: start a tail at every stopping record", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", in, nil, tailAtEveryStop)
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			requireR10Counts(t, in, caused)
		})
	})

	// register sends one accepted registration of session to the edge listener l, the run's own
	// that its copy feeds twice.
	register := func(t *testing.T, l *recordsListener, session string) causedRegistration {
		t.Helper()
		if status, body, err := r.register(t, l, session, recordsRegistration(session, "instance-"+session, nil)); err != nil || status != http.StatusOK {
			t.Fatalf("the registration of %s answered %d %s (%v), want 200", session, status, body, err)
		}
		return causedRegistration{session, 0, false}
	}
	// shortStop signals l with the exit hold armed, waits for its stopping record and its held
	// exit, runs released, then releases the exit and waits for the process to end. It answers
	// the stopping record and every record after it.
	shortStop := func(t *testing.T, l *recordsListener, during func(signalled time.Time), released func()) shortRun {
		t.Helper()
		l.arm(t, listenertest.CensusHookExit)
		signalled := l.Terminate(t)
		if during != nil {
			during(signalled)
		}
		stopping := l.awaitRecord(t, "the stopping record", kindIs(censusRecordStopping, nil))
		l.awaitHeld(t, listenertest.CensusHookExit, 1)
		if released != nil {
			released()
		}
		l.release(t, listenertest.CensusHookExit)
		l.WaitExit(t, "the exit hold's release")
		records := requireRecordsOfProcess(t, l)
		requireNoSecret(t, r, l)
		run := shortRun{l: l, stopping: stopping, drained: drainOutcome(l)}
		for _, record := range records {
			if recordSeq(record) > recordSeq(stopping) {
				run.afterStop = append(run.afterStop, record)
			}
		}
		return run
	}
	// pairRun is the first short-budget run and its pair: an in-flight request when the shutdown
	// starts, new requests during it, and the drain, with a socket held between its upgrade and
	// attach or with none.
	pairRun := func(t *testing.T, machine string, holdSocket bool) shortRun {
		t.Helper()
		start := time.Now()
		l := r.startEdge(t, machine, machine)
		caused := register(t, l, "ses_records_"+strings.ReplaceAll(machine, "-", "_"))
		var held chan *websocket.Conn
		if holdSocket {
			l.arm(t, listenertest.CensusHookSocketBeforeAttach)
			held = make(chan *websocket.Conn, 1)
			go func() {
				conn, err := r.dial(t, l, "ses_records_short_socket")
				if err != nil {
					t.Errorf("open the held socket: %v", err)
				}
				held <- conn
			}()
			l.awaitHeld(t, listenertest.CensusHookSocketBeforeAttach, 1)
		}
		slow := r.startSlowRequest(t, l, "ses_records_in_flight")
		var stopped time.Duration
		var inFlight int
		run := shortStop(t, l, func(signalled time.Time) {
			stopped = testwait.Receive(t, "HTTP to stop accepting", stopAccepting(l, signalled))
			inFlight = slow.finish(t)
		}, func() {
			if holdSocket {
				client := startRelaySocketClient(t, testwait.Receive(t, "the held socket's upgrade", held))
				l.release(t, listenertest.CensusHookSocketBeforeAttach)
				if code, text := client.closeCode(10 * time.Second); code != websocket.CloseServiceRestart || text != relaySocketReasonStopping {
					t.Fatalf("the held socket was closed %d %q, want the stopping close", code, text)
				}
				l.awaitRecordAfter(t, "closed record of the held socket", kindIs(censusRecordSocketClosed, map[string]any{"session_id": "ses_records_short_socket"}))
			}
		})
		run.start, run.stopped, run.inFlight, run.caused = start, stopped, inFlight, []causedRegistration{caused}
		return run
	}

	t.Run("the first short-budget run and its pair with no socket held", func(t *testing.T) {
		held := pairRun(t, "records-short-1", true)
		none := pairRun(t, "records-short-1-none", false)
		t.Logf("HTTP stopped accepting %s after SIGTERM with a socket held and %s with none (tolerance %s); in flight %d and %d; drain %q and %q",
			held.stopped, none.stopped, recordsStopTolerance, held.inFlight, none.inFlight, held.drained, none.drained)
		t.Run("control: wait in relaySockets.stop for the held socket before the shutdown goes on", func(t *testing.T) {
			if gap := held.stopped - none.stopped; gap > recordsStopTolerance || -gap > recordsStopTolerance {
				t.Fatalf("HTTP stopped accepting %s after SIGTERM with a socket held and %s with none, want within %s", held.stopped, none.stopped, recordsStopTolerance)
			}
			if held.inFlight != none.inFlight || held.inFlight == 0 {
				t.Fatalf("the request in flight at the shutdown was answered %d with a socket held and %d with none, want the same answer", held.inFlight, none.inFlight)
			}
			if held.drained != none.drained {
				t.Fatalf("the delivery drain ended %q with a socket held and %q with none, want the same", held.drained, none.drained)
			}
		})
		t.Run("the stopping record counts the held socket", func(t *testing.T) {
			if held.stopping["shutdown_completed"] != true || held.stopping["serves_relay_sockets"] != true || held.stopping["relay_sockets_open"] != float64(1) {
				t.Fatalf("with a socket held the stopping record is %v, want Shutdown completed and the one socket open", held.stopping)
			}
			if none.stopping["shutdown_completed"] != true || none.stopping["serves_relay_sockets"] != true || none.stopping["relay_sockets_open"] != float64(0) || len(none.afterStop) != 0 {
				t.Fatalf("with no socket held the stopping record is %v and %v follow it, want Shutdown completed, no socket open and nothing after it", none.stopping, none.afterStop)
			}
		})
		t.Run("control: write no R10 record after the stopping record", func(t *testing.T) {
			if len(held.afterStop) != 1 || held.afterStop[0]["kind"] != censusRecordSocketClosed {
				t.Fatalf("with a socket held the records after the stopping record are %v, want the socket's closed record alone", held.afterStop)
			}
		})
		heldIn := copyOf(t, held.start, held.l.keptLines(t))
		noneIn := copyOf(t, none.start, none.l.keptLines(t))
		t.Run("the reading of R10's records", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", heldIn, tailAfter(t, held.stopping))
			requireReading(t, "record_gaps_tails.sql", noneIn)
		})
		t.Run("control: end each tail at its stopping record", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", heldIn, []span{tailAfter(t, held.stopping)}, tailEndsAtStop)
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			requireR10Counts(t, heldIn, held.caused)
			requireR10Counts(t, noneIn, none.caused)
		})
	})

	t.Run("the second short-budget run, a request held before the wrapper", func(t *testing.T) {
		start := time.Now()
		l := r.startEdge(t, "records-short-2", "records-short-2")
		caused := []causedRegistration{register(t, l, "ses_records_short_2")}
		l.arm(t, listenertest.CensusHookBeforeWrapper)
		answered := make(chan int, 1)
		go func() {
			status, _, _ := r.register(t, l, "ses_records_unwrapped", recordsRegistration("ses_records_unwrapped", "instance-unwrapped", nil))
			answered <- status
		}()
		l.awaitHeld(t, listenertest.CensusHookBeforeWrapper, 1)
		var status int
		run := shortStop(t, l, nil, func() {
			l.release(t, listenertest.CensusHookBeforeWrapper)
			l.awaitRecord(t, "the held request's record", kindIs(censusRecordRegistration, map[string]any{"session_id": "ses_records_unwrapped"}))
			status = testwait.Receive(t, "the held request's answer", answered)
		})
		if status == http.StatusOK {
			caused = append(caused, causedRegistration{"ses_records_unwrapped", 0, false})
		}
		t.Run("control: write the stopping record without the result of Shutdown", func(t *testing.T) {
			if run.stopping["shutdown_completed"] != false || run.stopping["serves_relay_sockets"] != true || run.stopping["relay_sockets_open"] != float64(0) {
				t.Fatalf("with a request held before the wrapper the stopping record is %v, want Shutdown not completed and no socket open", run.stopping)
			}
			if len(run.afterStop) != 1 || run.afterStop[0]["session_id"] != "ses_records_unwrapped" {
				t.Fatalf("after the stopping record come %v, want the held request's record", run.afterStop)
			}
		})
		lines := l.keptLines(t)
		heldOut := copyOf(t, start, without(lines, func(k keptLine) bool {
			return isRegistrationRecord(k) && k.keys["session_id"] == "ses_records_unwrapped"
		}))
		t.Run("the reading of R10's records with the held request's record taken out", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", heldOut, tailAfter(t, run.stopping))
		})
		t.Run("control: start no tail at a stopping record whose Shutdown failed", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", heldOut, []span{tailAfter(t, run.stopping)}, noTailOnFailure)
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			requireR10Counts(t, copyOf(t, start, lines), caused)
		})
	})

	t.Run("the third short-budget run, a socket held inside its upgrade", func(t *testing.T) {
		start := time.Now()
		l := r.startEdge(t, "records-short-3", "records-short-3")
		caused := []causedRegistration{register(t, l, "ses_records_short_3")}
		l.arm(t, listenertest.CensusHookSocketInUpgrade)
		upgraded := make(chan *websocket.Conn, 1)
		go func() {
			conn, err := r.dial(t, l, "ses_records_upgrading")
			if err != nil {
				t.Errorf("open the socket held in its upgrade: %v", err)
			}
			upgraded <- conn
		}()
		l.awaitHeld(t, listenertest.CensusHookSocketInUpgrade, 1)
		run := shortStop(t, l, nil, func() {
			l.release(t, listenertest.CensusHookSocketInUpgrade)
			client := startRelaySocketClient(t, testwait.Receive(t, "the held upgrade", upgraded))
			if code, text := client.closeCode(10 * time.Second); code != websocket.CloseServiceRestart || text != relaySocketReasonStopping {
				t.Fatalf("the socket held in its upgrade was closed %d %q, want the stopping close", code, text)
			}
			l.awaitRecordAfter(t, "closed record of the socket held in its upgrade", kindIs(censusRecordSocketClosed, map[string]any{"session_id": "ses_records_upgrading"}))
		})
		t.Run("control: count only the sockets whose upgrade has succeeded", func(t *testing.T) {
			if open, _ := run.stopping["relay_sockets_open"].(float64); open == 0 || run.stopping["serves_relay_sockets"] != true {
				t.Fatalf("with a socket held inside its upgrade the stopping record is %v, want a count of open sockets that is not zero", run.stopping)
			}
			var kinds []any
			for _, record := range run.afterStop {
				kinds = append(kinds, record["kind"])
			}
			if !slices.Equal(kinds, []any{censusRecordSocketOpened, censusRecordSocketClosed}) {
				t.Fatalf("after the stopping record come %v, want every record of the held socket", run.afterStop)
			}
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			requireR10Counts(t, copyOf(t, start, l.keptLines(t)), caused)
		})
	})

	t.Run("the windowed run of five lifetimes", func(t *testing.T) {
		type sent struct {
			l      *recordsListener
			caused causedRegistration
			inside bool
		}
		var registered []sent
		registerShared := func(l *recordsListener, session string, topics int, inside bool) {
			t.Helper()
			body := recordsRegistration(session, "instance-"+session, map[string]any{"topics": recordsTopics(session, topics)})
			if status, answer := postRegistration(t, l.URL, http.MethodPost, body, bearer(listenerTestToken)); status != http.StatusOK {
				t.Fatalf("the registration of %s answered %d %s, want 200", session, status, answer)
			}
			registered = append(registered, sent{l, causedRegistration{session, topics, false}, inside})
		}
		within := 3 * max(recordsInterval, recordsMarkInterval)

		first, second, fifth := r.startShared(t, "records-win-1"), r.startShared(t, "records-win-2"), r.startShared(t, "records-win-5")
		registerShared(first, "ses_records_win_1_before", 1, false)
		registerShared(second, "ses_records_win_2_before", 1, false)
		for _, l := range []*recordsListener{first, second, fifth} {
			l.awaitKept(t, "a process record", time.Time{}, within, isProcessRecord)
		}
		first.awaitKept(t, "a mark line", time.Time{}, within, isMark)

		windowStart := time.Now()
		registerShared(first, "ses_records_win_1_inside", 3, true)
		registerShared(second, "ses_records_win_2_inside", 2, true)
		// The third lifetime starts inside the window by its stamp too, which gives its start to
		// the second.
		time.Sleep(time.Until(windowStart.Add(time.Second + 100*time.Millisecond)))
		third := r.startShared(t, "records-win-3")
		registerShared(third, "ses_records_win_3_first", 1, true)
		registerShared(third, "ses_records_win_3_second", 2, true)
		fifthProcess := fifth.awaitKept(t, "a process record inside the window", windowStart, within, isProcessRecord)
		registerShared(fifth, "ses_records_win_5_after_process", 1, true)
		fifth.Signal(t, syscall.SIGKILL)
		fifth.WaitExit(t, "SIGKILL")
		first.awaitKept(t, "a process record inside the window", windowStart, within, isProcessRecord)
		first.awaitKept(t, "a mark line inside the window", windowStart, within, isMark)
		second.awaitKept(t, "a process record inside the window", windowStart, within, isProcessRecord)
		windowEnd := time.Now()

		registerShared(first, "ses_records_win_1_after", 1, false)
		time.Sleep(time.Until(windowEnd.Add(time.Second + 100*time.Millisecond)))
		fourth := r.startShared(t, "records-win-4")
		registerShared(fourth, "ses_records_win_4", 1, false)
		fourth.awaitKept(t, "its second record", time.Time{}, within, func(k keptLine) bool { return k.record() && k.seq() == 2 })
		first.awaitKept(t, "a process record after the window", windowEnd, within, isProcessRecord)
		first.awaitKept(t, "a mark line after the window", windowEnd, within, isMark)
		stopped := []*recordsListener{first, second, third, fourth}
		for _, l := range stopped {
			l.Terminate(t)
		}
		for _, l := range stopped {
			l.WaitExit(t, "SIGTERM")
		}
		lifetimes := []*recordsListener{first, second, third, fourth, fifth}
		kept := map[*recordsListener][]keptLine{}
		lifetimeOf := map[*recordsListener]string{}
		for _, l := range lifetimes {
			records := requireRecordsOfProcess(t, l)
			kept[l], lifetimeOf[l] = l.keptLines(t), fmt.Sprint(records[0]["lifetime_id"])
		}

		// The first lifetime runs across both bounds with registrations, records, session-start
		// lines and marks on each side of each.
		side := func(at time.Time) int {
			switch {
			case at.Before(windowStart):
				return 0
			case at.Before(windowEnd):
				return 1
			}
			return 2
		}
		for what, match := range map[string]func(keptLine) bool{"registration record": isRegistrationRecord, "process record": isProcessRecord, "session-start line": isSessionStart, "mark line": isMark} {
			var sides [3]int
			for _, line := range kept[first] {
				if match(line) {
					sides[side(line.at(t))]++
				}
			}
			if slices.Contains(sides[:], 0) {
				t.Fatalf("%s wrote %v of its %ss before, inside and after the window, want some on each side of each bound", first.name, sides, what)
			}
		}

		// What the run takes out of the copy.
		firstInside := func(match func(keptLine) bool) keptLine {
			at := slices.IndexFunc(kept[first], func(k keptLine) bool { return match(k) && !k.at(t).Before(windowStart) })
			return kept[first][at]
		}
		lostRecord := firstInside(keptLine.record)
		lostLine := firstInside(func(k keptLine) bool { return !k.record() })
		takenOut := map[*recordsListener]func(keptLine) bool{
			first: func(k keptLine) bool {
				return k.record() && k.seq() == lostRecord.seq() || !k.record() && k.number() == lostLine.number()
			},
			second: func(k keptLine) bool { return k.record() && k.at(t).Before(windowStart) },
			third:  func(k keptLine) bool { return k.record() && k.seq() == 1 },
			fourth: func(k keptLine) bool { return k.record() && k.seq() == 1 },
			fifth:  func(k keptLine) bool { return k.record() && k.seq() > fifthProcess.seq() },
		}
		var fed []keptLine
		feeds := map[*recordsListener][]keptLine{}
		for _, l := range lifetimes {
			feeds[l] = without(kept[l], takenOut[l])
			fed = append(fed, feeds[l]...)
		}
		in := linequery.Input{WindowStart: windowStart, WindowEnd: windowEnd, Entries: entriesOf(fed)}
		recordsOf := func(l *recordsListener) []keptLine {
			return slices.DeleteFunc(slices.Clone(feeds[l]), func(k keptLine) bool { return !k.record() })
		}
		linesOf := func(l *recordsListener) []keptLine { return slices.DeleteFunc(slices.Clone(feeds[l]), keptLine.record) }
		// around is the span between the kept neighbours of a number lost from ordered, within the
		// window.
		around := func(ordered []keptLine, lost uint64, number func(keptLine) uint64) (time.Time, time.Time) {
			slices.SortFunc(ordered, func(a, b keptLine) int { return cmp.Compare(number(a), number(b)) })
			next := slices.IndexFunc(ordered, func(k keptLine) bool { return number(k) > lost })
			from, to := ordered[next-1].at(t), ordered[next].at(t)
			if from.Before(windowStart) {
				from = windowStart
			}
			if to.After(windowEnd) {
				to = windowEnd
			}
			return from, to
		}
		firstKept := func(l *recordsListener) keptLine {
			records := recordsOf(l)
			slices.SortFunc(records, func(a, b keptLine) int { return cmp.Compare(a.seq(), b.seq()) })
			return records[0]
		}
		thirdStart, err := time.Parse(time.RFC3339Nano, fmt.Sprint(firstKept(third).keys["lifetime_start"]))
		if err != nil {
			t.Fatal(err)
		}
		gapFrom, gapTo := around(recordsOf(first), lostRecord.seq(), keptLine.seq)
		reading := []span{
			{kind: "gap", replica: first.replica, lifetime: lifetimeOf[first], missing: lostRecord.seq(), from: gapFrom, to: gapTo},
			{kind: "unproven_start", replica: second.replica, lifetime: lifetimeOf[second], from: windowStart, to: firstKept(second).at(t)},
			{kind: "unproven_start", replica: third.replica, lifetime: lifetimeOf[third], from: thirdStart, to: firstKept(third).at(t)},
			{kind: "unproven_tail", replica: fifth.replica, lifetime: lifetimeOf[fifth], from: fifthProcess.at(t), to: windowEnd},
		}
		lineFrom, lineTo := around(linesOf(first), lostLine.number(), keptLine.number)
		lineGaps := []span{{kind: "gap", replica: first.replica, lifetime: lifetimeOf[first], missing: lostLine.number(), from: lineFrom, to: lineTo}}

		t.Run("the reading of R10's records", func(t *testing.T) {
			requireReading(t, "record_gaps_tails.sql", in, reading...)
		})
		t.Run("the gaps over the lines and marks", func(t *testing.T) {
			requireReading(t, "line_gaps.sql", in, lineGaps...)
		})
		t.Run("the session starts", func(t *testing.T) {
			starts := 0
			for _, s := range registered {
				if s.inside {
					starts++
				}
			}
			if isSessionStart(lostLine) {
				starts--
			}
			want := []string{fmt.Sprintf(`{"event":"envoy.session_start","how":"registered","lines":%d}`, starts)}
			if got := linequery.Run(t, "session_starts_ends.sql", in); !slices.Equal(got, want) {
				t.Fatalf("session_starts_ends.sql answers %v, want %v", got, want)
			}
			t.Run("control: ignore the window's bounds in the session-start query file", func(t *testing.T) {
				if slices.Equal(controlCopy(t, "session_starts_ends.sql", in, countsAnyTime), want) {
					t.Fatal("the copy of session_starts_ends.sql that ignores the window answers the count too")
				}
			})
		})
		t.Run("the counts of R10's records", func(t *testing.T) {
			var caused []causedRegistration
			for _, s := range registered {
				out := slices.ContainsFunc(kept[s.l], func(k keptLine) bool {
					return isRegistrationRecord(k) && k.keys["session_id"] == s.caused.session && takenOut[s.l](k)
				})
				if s.inside && !out {
					caused = append(caused, s.caused)
				}
			}
			requireR10Counts(t, in, caused)
			t.Run("control: ignore the window's bounds in an R10 query file", func(t *testing.T) {
				if slices.Equal(controlCopy(t, "registrations_accepted.sql", in, countsAnyTime), []string{fmt.Sprintf(`{"accepted":%d}`, len(caused))}) {
					t.Fatal("the copy of registrations_accepted.sql that ignores the window answers the count too")
				}
			})
		})
		t.Run("control: drop the entries after the window before the reading of R10's records", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", in, reading, recordsAfterOut)
		})
		t.Run("control: drop the entries before the window before the reading of R10's records", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", in, reading, recordsBeforeOut)
		})
		t.Run("control: start each unproven span at the window's start alone", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", in, reading, startAtWindow)
		})
		t.Run("control: take the second lifetime's first kept record in the window as its start", func(t *testing.T) {
			requireReadingControl(t, "record_gaps_tails.sql", in, reading, startAtFirstKept)
		})
		t.Run("control: look for gaps only between kept lines inside the window", func(t *testing.T) {
			requireReadingControl(t, "line_gaps.sql", in, lineGaps, linesInWindow)
		})
	})
}
