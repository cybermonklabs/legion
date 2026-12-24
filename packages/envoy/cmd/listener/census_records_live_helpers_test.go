package main

// The rig of l-v-census-records (census_records_live_test.go): its listener processes and their
// census records, the requests and sockets its runs make, and its readings of the kept lines with
// the docs' query files.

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
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/linequery"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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
	// recordsStopBudget is the build's whole stop, stopBudget with recordsStopGrace for its first
	// part: a stopping record comes within it of the signal.
	recordsStopBudget = stopBudget - stopHTTPGrace + recordsStopGrace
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
// socket's own close, seen by its client or made by the run, or a request's answer, seen by its
// client. The listener writes the record within milliseconds of that event, so a record still
// missing after this is not written.
const recordsAfterEvidence = 5 * time.Second

// awaitRecordAfter waits recordsAfterEvidence at most for a record of the listener that match
// matches, once the run holds the evidence of its event, and fails the test when none comes.
func (l *recordsListener) awaitRecordAfter(t *testing.T, what string, match func(map[string]any) bool) map[string]any {
	t.Helper()
	return l.awaitRecordWithin(t, what, time.Now(), recordsAfterEvidence, "the evidence of its event", match)
}

// awaitRecordWithin waits until within after from, the moment since names, for a record of the
// listener that match matches, and fails the test when none comes by then.
func (l *recordsListener) awaitRecordWithin(t *testing.T, what string, from time.Time, within time.Duration, since string, match func(map[string]any) bool) map[string]any {
	t.Helper()
	deadline := from.Add(within)
	record := testwait.Until(t, l.name+" to write "+what, func() (map[string]any, bool) {
		for _, record := range l.records(t) {
			if match(record) {
				return record, true
			}
		}
		return nil, time.Now().After(deadline)
	})
	if record == nil {
		t.Fatalf("%s wrote no %s within %s of %s", l.name, what, within, since)
	}
	return record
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

// socketKeys are the keys of the socket whose opened record is opened: its session and its
// pairing number, so a number given to sockets of two sessions fails where the run requires five
// numbers for five sockets, not where one socket's record is taken for the other's.
func socketKeys(opened map[string]any) map[string]any {
	return map[string]any{"session_id": opened["session_id"], "pairing": opened["pairing"]}
}

// stoppingCloseOf matches the closed record of session's socket that the listener's stop closed:
// ended by the listener, with the stopping close's code and reason.
func stoppingCloseOf(session string) func(map[string]any) bool {
	return kindIs(censusRecordSocketClosed, map[string]any{"session_id": session, "ended_by": censusSocketEndedByListener,
		"code": float64(websocket.CloseServiceRestart), "reason": relaySocketReasonStopping})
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
	deadline := time.Now().Add(within)
	found := false
	kept := testwait.Until(t, l.name+" to write "+what, func() (keptLine, bool) {
		for _, line := range l.keptLines(t) {
			if match(line) && line.at(t).After(from) {
				found = true
				return line, true
			}
		}
		return keptLine{}, time.Now().After(deadline)
	})
	if !found {
		t.Fatalf("%s did not write %s within %s of waiting for it", l.name, what, within)
	}
	return kept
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

// stopAccepting asks the listener's /metrics on a new connection from signalled on until an ask
// is refused, and answers how long after signalled that was.
func stopAccepting(t *testing.T, l *recordsListener, signalled time.Time) time.Duration {
	t.Helper()
	client := http.Client{Timeout: time.Second, Transport: &http.Transport{DisableKeepAlives: true}}
	return testwait.Until(t, "HTTP to stop accepting", func() (time.Duration, bool) {
		response, err := client.Get(l.URL + "/metrics")
		if err != nil {
			return time.Since(signalled), true
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		return 0, false
	})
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

// isAcceptedRecord reports whether keys are an accepted registration record's: committed, with
// status 200.
func isAcceptedRecord(keys map[string]any) bool {
	return keys["msg"] == censusRecordMessage && keys["kind"] == censusRecordRegistration &&
		keys["committed"] == true && keys["status"] == float64(http.StatusOK)
}

// requireR10Counts runs the docs' query files that read R10's registration records over in, with
// its first accepted registration record inside the window fed twice, as a copy can repeat an
// entry, and fails unless each answers the counts of caused, the accepted registrations, in the
// order sent, whose records in keeps within its window, and absent_population.sql answers as
// requireAbsentPopulation says. A window of 5 minutes at most is one window of live_sessions.sql.
func requireR10Counts(t *testing.T, in linequery.Input, caused []causedRegistration) {
	t.Helper()
	if in.WindowEnd.Sub(in.WindowStart) > recordsCopyWindow {
		t.Fatalf("the window %s to %s is longer than one 5-minute window", in.WindowStart, in.WindowEnd)
	}
	twice := slices.IndexFunc(in.Entries, func(e linequery.Entry) bool {
		var keys map[string]any
		if json.Unmarshal([]byte(e.Line), &keys) != nil || !isAcceptedRecord(keys) {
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

	requireAbsentPopulation(t, in)
}

// requireAbsentPopulation runs absent_population.sql over in, with the repeated registry read that
// in's accepted registration records wrote, and fails unless it answers each minute of the window
// with the sessions the copy shows absent there. In a window of 5 minutes at most, a session with
// an accepted registration record before a minute registered within the 300 seconds before it, so
// it is present; a session the copy shows only by its relay sockets is absent at a minute where no
// socket of it is open in a lifetime whose records reach that minute. Where some minute finds a
// registered session with no such socket, the copy of the file that takes presence from relay
// sockets alone answers otherwise.
func requireAbsentPopulation(t *testing.T, in linequery.Input) {
	t.Helper()
	type socket struct {
		session, lifetime, pair string
		opened                  time.Time
	}
	registered := map[string][]time.Time{}
	firstSeen := map[string]time.Time{}
	var sockets []socket
	closed := map[string]time.Time{}
	runsUntil := map[string]time.Time{}
	for _, e := range in.Entries {
		var keys map[string]any
		if json.Unmarshal([]byte(e.Line), &keys) != nil || keys["msg"] != censusRecordMessage {
			continue
		}
		// DuckDB reads each time to the microsecond.
		at := recordTime(t, keys, "time").Truncate(time.Microsecond)
		lifetime, session := fmt.Sprint(keys["lifetime_id"]), fmt.Sprint(keys["session_id"])
		pair := fmt.Sprintf("%s/%v", lifetime, keys["pairing"])
		seen := true
		switch kind := keys["kind"]; {
		case isAcceptedRecord(keys):
			registered[session] = append(registered[session], at)
		case kind == censusRecordSocketOpened:
			sockets = append(sockets, socket{session, lifetime, pair, at})
		case kind == censusRecordSocketClosed:
			if c, ok := closed[pair]; !ok || at.Before(c) {
				closed[pair] = at
			}
		default:
			seen = false
			if (kind == censusRecordProcess || kind == censusRecordStopping) && at.After(runsUntil[lifetime]) {
				runsUntil[lifetime] = at
			}
		}
		if first, ok := firstSeen[session]; seen && (!ok || at.Before(first)) {
			firstSeen[session] = at
		}
	}
	socketOpen := func(session string, minute time.Time) bool {
		return slices.ContainsFunc(sockets, func(s socket) bool {
			c, ok := closed[s.pair]
			return s.session == session && !s.opened.After(minute) && (!ok || c.After(minute)) && !runsUntil[s.lifetime].Before(minute)
		})
	}

	// DuckDB keeps microseconds, and the file's minutes start at the window's start.
	start, end := in.WindowStart.Truncate(time.Microsecond), in.WindowEnd.Truncate(time.Microsecond)
	var want []string
	socketsAlone := false
	for minute := start; !minute.Add(time.Minute).After(end); minute = minute.Add(time.Minute) {
		absent := 0
		for session, first := range firstSeen {
			if first.After(minute) {
				continue
			}
			var latest time.Time
			for _, at := range registered[session] {
				if !at.After(minute) && at.After(latest) {
					latest = at
				}
			}
			switch {
			case latest.IsZero():
				if !socketOpen(session, minute) {
					absent++
				}
			case latest.Before(minute.Add(-contracts.SessionLiveWindow)):
				t.Fatalf("the copy holds %s's registration at %s, more than %s before the minute %s: a window of 5 minutes at most does not",
					session, latest.Format(time.RFC3339Nano), contracts.SessionLiveWindow, minute.Format(time.RFC3339Nano))
			default:
				in.Registry = append(in.Registry, linequery.RegistryEntry{ReadTime: minute, SessionID: session, UpdatedAt: latest})
				socketsAlone = socketsAlone || !socketOpen(session, minute)
			}
		}
		want = append(want, fmt.Sprintf(`{"minute":%q,"absent":%d}`, duckMinute(minute), absent))
	}
	if got := linequery.Run(t, "absent_population.sql", in); !slices.Equal(got, want) {
		t.Errorf("absent_population.sql answers %v, want %v", got, want)
	}
	if socketsAlone {
		t.Run("control: take presence from relay sockets alone", func(t *testing.T) {
			if slices.Equal(controlCopy(t, "absent_population.sql", in, [2]string{"WHERE written_at <= minute", "WHERE false AND written_at <= minute"}), want) {
				t.Fatal("the copy of absent_population.sql that takes presence from relay sockets alone answers the minutes too, so the run does not show registrations make sessions present")
			}
		})
	}
}

// duckMinute is minute as DuckDB prints a TIMESTAMPTZ in UTC.
func duckMinute(minute time.Time) string {
	return minute.UTC().Format("2006-01-02 15:04:05.999999") + "+00"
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
	tailFromLastKept = [2]string{"SELECT 'unproven_tail', s.lifetime_id, NULL, NULL, s.stopped_at,", "SELECT 'unproven_tail', s.lifetime_id, NULL, NULL, (SELECT last_kept_at FROM lifetimes WHERE lifetimes.lifetime_id = s.lifetime_id),"}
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
