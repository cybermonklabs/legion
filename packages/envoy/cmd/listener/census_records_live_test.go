package main

// census_records_live_test.go is l-v-census-records: the census records (docs/architecture.md,
// "Census records") of edge listener processes of the census records' test build, on a NATS server
// of the test's own, with every listener line kept: registrations of each body and refusal, the
// two panics each with the record wrapper and without it, five relay sockets of two sessions, a
// graceful shutdown, a restart under the same replica, the held record read at /metrics, four
// short-budget runs each with the exit hold, and the docs' reading rule applied to the kept lines
// and the reads. The build is an observation build, which holds a step at each of the census
// records' hooks once the test arms it through the build's control server
// (census_record_hooks_control.go).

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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	// recordsInterval is the process-record interval of the build, and the scrape's.
	recordsInterval = 2 * time.Second
	// recordsStopGrace is the build's first part of the stop (stopHTTPGraceBuild): a step held
	// through the shutdown outlasts it.
	recordsStopGrace = 3 * time.Second
	// recordsStopTolerance is how far apart the moments HTTP stops accepting may be in the first
	// short-budget run with a socket held and with none: a wait for the held socket inside the
	// stop would move the first by up to recordsStopGrace.
	recordsStopTolerance = time.Second
	// recordsReplica is the replica the graceful run and its restart share.
	recordsReplica = "records-replica"
	// recordsBodyMarker, recordsFrameMarker: text a registration's body and a client's frame carry,
	// which no record may hold.
	recordsBodyMarker  = "records-body-marker"
	recordsFrameMarker = "records-frame-marker"
)

// censusRecordsBinary is the census records' test build: the observation build, a process record
// each recordsInterval, and a first part of the stop of recordsStopGrace.
func censusRecordsBinary(t *testing.T) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}, X: []string{
		"main.censusProcessRecordIntervalBuild=" + recordsInterval.String(),
		"main.stopHTTPGraceBuild=" + recordsStopGrace.String(),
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

// recordsListener is a listener process of the build: its replica, and every read of its /metrics
// the scrape and the steps made.
type recordsListener struct {
	*listenertest.Listener
	name    string
	replica string
	mu      sync.Mutex
	reads   []recordsRead
	stop    chan struct{}
	scraped chan struct{}
}

// recordsRead is one read of a listener's census record series, with how many of its lines the
// log held just before the read.
type recordsRead struct {
	censusRecordRead
	before int
}

// startEdge starts an edge listener of the build as machine, replica replica, with its control
// server, and its scrape.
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

// startRecordsListener waits for started to answer healthy and starts its scrape.
func startRecordsListener(t *testing.T, started *listenertest.Listener, name, replica string) *recordsListener {
	t.Helper()
	l := &recordsListener{Listener: started, name: name, replica: replica, stop: make(chan struct{}), scraped: make(chan struct{})}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener %s:\n%s", name, started.Output.String())
		}
	})
	(&listenerProcess{Process: started.Process, port: started.Port}).waitHealthy(t)
	go func() {
		defer close(l.scraped)
		ticker := time.NewTicker(recordsInterval)
		defer ticker.Stop()
		for {
			select {
			case <-l.stop:
				return
			case <-started.Exited:
				return
			case <-ticker.C:
				l.tryRead()
			}
		}
	}()
	t.Cleanup(l.endScrape)
	return l
}

// endScrape ends the scrape, once.
func (l *recordsListener) endScrape() {
	select {
	case <-l.stop:
	default:
		close(l.stop)
	}
	<-l.scraped
}

// tryRead reads the listener's /metrics as a scrape does, keeping the read when it was answered.
func (l *recordsListener) tryRead() (recordsRead, bool) {
	before := strings.Count(l.Output.String(), "\n")
	client := http.Client{Timeout: 2 * time.Second}
	response, err := client.Get(l.URL + "/metrics")
	if err != nil {
		return recordsRead{}, false
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil || response.StatusCode != http.StatusOK {
		return recordsRead{}, false
	}
	read, ok := parseCensusRecordRead(string(body))
	if !ok {
		return recordsRead{}, false
	}
	kept := recordsRead{censusRecordRead: read, before: before}
	l.mu.Lock()
	l.reads = append(l.reads, kept)
	l.mu.Unlock()
	return kept, true
}

// scrape reads the listener's /metrics after a step, failing the test when it is not answered,
// and requires the read to serve no number below a record the log held before it.
func (l *recordsListener) scrape(t *testing.T, step string) recordsRead {
	t.Helper()
	read, ok := l.tryRead()
	if !ok {
		t.Fatalf("%s: the /metrics of %s was not answered with the census record series", step, l.name)
	}
	lines := strings.SplitAfter(l.Output.String(), "\n")
	for _, record := range censusRecordsOf(t, strings.Join(lines[:min(read.before, len(lines))], "")) {
		if seq := recordSeq(record); seq > read.sequence {
			t.Fatalf("%s: %s served the sequence %d, below the record %d its log held before the read", step, l.name, read.sequence, seq)
		}
	}
	return read
}

// requireLifetimeServedOnce fails unless the listener's /metrics serves each part of
// envoy_jetstream_api_lifetime_id and envoy_jetstream_api_lifetime_start_seconds once, the parts
// giving back lifetime, the id its census records name.
func requireLifetimeServedOnce(t *testing.T, l *recordsListener, lifetime string) {
	t.Helper()
	response, err := http.Get(l.URL + "/metrics")
	if err != nil {
		t.Fatalf("read the /metrics of %s: %v", l.name, err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	series := []string{metrics.LifetimeStartMetric + " "}
	for _, part := range metrics.LifetimeParts {
		series = append(series, metrics.LifetimeIDMetric+`{part="`+part+`"} `)
	}
	for _, one := range series {
		if n := strings.Count(string(body), "\n"+one); n != 1 {
			t.Fatalf("%s serves %q %d times, want once", l.name, one, n)
		}
	}
	if read := censusRecordReadOf(t, string(body)); read.lifetime != lifetime {
		t.Fatalf("%s serves the lifetime %s, want the %s its census records name", l.name, read.lifetime, lifetime)
	}
}

// readsOf is every read of the listener's /metrics so far.
func (l *recordsListener) readsOf() []recordsRead {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.reads)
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

// awaitSocketLeft waits for the line the build writes once the relay socket opened under pairing
// has left the pending count (listenertest.CensusHookSocketLeft).
func (l *recordsListener) awaitSocketLeft(t *testing.T, pairing any) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s to say the socket of pairing %v left the pending count", l.name, pairing), func() (string, bool) {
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

// recordsRegistration is a registration body of session in consumer mode, with the plugin, its
// version and the marker title, and client_instance_id set to instance unless instance is nil.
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
// record_seq order; it answers the records in that order. That is the reading rule's order and not
// always the order written: each record's number is issued before it is written, and producers
// write at once.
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
	return records
}

// requireReadsOfProcess fails unless every read of the listener's /metrics served its lifetime and
// start, and a number no record it then held was above.
func requireReadsOfProcess(t *testing.T, l *recordsListener, records []map[string]any) {
	t.Helper()
	lifetime := records[0]["lifetime_id"]
	start, err := time.Parse(time.RFC3339Nano, fmt.Sprint(records[0]["lifetime_start"]))
	if err != nil {
		t.Fatal(err)
	}
	for _, read := range l.readsOf() {
		if read.lifetime != lifetime || read.start-float64(start.UnixNano())/1e9 > 1e-6 || float64(start.UnixNano())/1e9-read.start > 1e-6 {
			t.Fatalf("%s served the lifetime %s started at %v, want its records' %s started %s", l.name, read.lifetime, read.start, lifetime, start)
		}
		if read.sequence > uint64(len(records)) {
			t.Fatalf("%s served the sequence %d, above its last record %d", l.name, read.sequence, len(records))
		}
	}
}

// requireQuietCut waits for a read of the listener's /metrics that serves the number of the last
// record its log holds, read before and after.
func requireQuietCut(t *testing.T, l *recordsListener, step string) {
	t.Helper()
	testwait.Until(t, step+": a quiet cut of "+l.name, func() (string, bool) {
		before := len(l.records(t))
		read := l.scrape(t, step)
		after := len(l.records(t))
		return fmt.Sprintf("records %d then %d, served %d", before, after, read.sequence), before == after && read.sequence == uint64(after)
	})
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

// censusReading is the docs' reading rule over kept records and scraped reads: each lifetime's
// gaps, the numbers missing between its first and its last kept record, from 1; its lost tail,
// the numbers a read served above its last kept record; and the lifetimes the reads show that no
// kept record names.
type censusReading struct {
	gaps    map[string][]uint64
	tails   map[string][2]uint64
	missing []string
}

func readCensus(kept []map[string]any, reads []censusRecordRead) censusReading {
	reading := censusReading{gaps: map[string][]uint64{}, tails: map[string][2]uint64{}}
	seqs := map[string]map[uint64]bool{}
	last := map[string]uint64{}
	for _, record := range kept {
		lifetime := fmt.Sprint(record["lifetime_id"])
		if seqs[lifetime] == nil {
			seqs[lifetime] = map[uint64]bool{}
		}
		seq := recordSeq(record)
		seqs[lifetime][seq] = true
		last[lifetime] = max(last[lifetime], seq)
	}
	for lifetime, held := range seqs {
		for seq := uint64(1); seq < last[lifetime]; seq++ {
			if !held[seq] {
				reading.gaps[lifetime] = append(reading.gaps[lifetime], seq)
			}
		}
	}
	for _, read := range reads {
		if seqs[read.lifetime] == nil {
			if !slices.Contains(reading.missing, read.lifetime) {
				reading.missing = append(reading.missing, read.lifetime)
			}
			continue
		}
		if read.sequence > last[read.lifetime] {
			tail := reading.tails[read.lifetime]
			reading.tails[read.lifetime] = [2]uint64{last[read.lifetime], max(tail[1], read.sequence)}
		}
	}
	return reading
}

// shortRun is one short-budget run's listener and the moments it reports.
type shortRun struct {
	l         *recordsListener
	stopped   time.Duration
	inFlight  int
	drained   string
	stopping  map[string]any
	afterStop []map[string]any
}

// TestEveryCensusRecordIsWrittenOnceWithItsSequenceAndLifetime is l-v-census-records.
func TestEveryCensusRecordIsWrittenOnceWithItsSequenceAndLifetime(t *testing.T) {
	t.Parallel()
	r := newRecordsRig(t)
	var restarted *recordsListener
	var first []map[string]any
	var firstReads []recordsRead
	var firstListener *recordsListener

	graceful := t.Run("the graceful run and its restart", func(t *testing.T) {
		l := r.startEdge(t, "records-edge", recordsReplica)
		firstListener = l
		l.scrape(t, "the start")
		type registration struct {
			what    string
			session string
			body    string
			status  int
			text    string
			want    map[string]any
		}
		value, blanks := "instance-of-records", "   "
		rows := []registration{
			{what: "an instance id", session: "ses_records_value", body: recordsRegistration("ses_records_value", value, nil), status: http.StatusOK,
				want: map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": "ses_records_value", "plugin": "pi-envoy", "plugin_version": "9.9.9", "client_instance_id_empty": false}},
			{what: "an omitted instance id", session: "ses_records_omitted", body: recordsRegistration("ses_records_omitted", nil, nil), status: http.StatusOK,
				want: map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": "ses_records_omitted", "client_instance_id_empty": true}},
			{what: "an empty instance id", session: "ses_records_empty_id", body: recordsRegistration("ses_records_empty_id", "", nil), status: http.StatusOK,
				want: map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": "ses_records_empty_id", "client_instance_id_empty": true}},
			{what: "a blank instance id", session: "ses_records_blank_id", body: recordsRegistration("ses_records_blank_id", blanks, nil), status: http.StatusOK,
				want: map[string]any{"committed": true, "status": float64(200), "body": censusBodyDecoded, "session_id": "ses_records_blank_id", "client_instance_id_empty": true}},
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
		for _, row := range rows {
			status, body, err := r.register(t, l, row.session, row.body)
			if err != nil || status != row.status || !strings.Contains(body, row.text) {
				t.Fatalf("%s: answered %d %s (%v), want %d naming %q", row.what, status, body, err, row.status, row.text)
			}
			wanted = append(wanted, row.want)
			l.scrape(t, row.what)
		}
		requireLifetimeServedOnce(t, l, fmt.Sprint(l.records(t)[0]["lifetime_id"]))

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
				l.scrape(t, fmt.Sprintf("the panic at %s, wrapped %t", row.hook, wrapped))
			}
			native := strings.Split(outcomes[false].frames, "\n")
			if len(native) < 3 || !strings.HasPrefix(native[0], "net/http.(*conn).serve") || native[1] != "panic" || native[2] != "main.(*censusRecordHolds).panicAt" {
				t.Fatalf("without the record wrapper the panic at %s unwound through %q, want the hook's panic recovered by net/http's connection", row.hook, native)
			}
			if outcomes[true] != outcomes[false] {
				t.Fatalf("the registration that panics at %s came to %+v with the record wrapper and to %+v without it, want the same", row.hook, outcomes[true], outcomes[false])
			}
			want := map[string]any{"committed": row.committed, "body": censusBodyDecoded, "session_id": row.session}
			if row.committed {
				want["status"] = float64(200)
			}
			wanted = append(wanted, want)
		}

		// The held record, read at /metrics, in a fixed order: the process-record ticker is held
		// once it has written a process record, so no other record takes a number until the step
		// ends; a registration's record is then held after its number is issued, the served
		// number is that number, one above the last record written, and after the release the
		// record carries it.
		processRecords := func() int {
			return len(slices.DeleteFunc(l.records(t), func(record map[string]any) bool { return record["kind"] != censusRecordProcess }))
		}
		// awaitProcessRecords waits for want process records, each due within an interval of the
		// one before it, and fails the test once two intervals more than that have passed.
		awaitProcessRecords := func(want int) {
			t.Helper()
			deadline := time.Now().Add(time.Duration(want-processRecords()+2) * recordsInterval)
			for processRecords() < want {
				if time.Now().After(deadline) {
					t.Fatalf("%s wrote %d process records, want %d by now, one each %s", l.name, processRecords(), want, recordsInterval)
				}
				time.Sleep(50 * time.Millisecond)
			}
		}
		nextProcess := processRecords() + 1
		l.arm(t, listenertest.CensusHookProcessTicker)
		awaitProcessRecords(nextProcess)
		l.awaitHeld(t, listenertest.CensusHookProcessTicker, 1)
		// The ticker writes no process record while held, so the last one written is the one it
		// holds after.
		var tickerHeld map[string]any
		for _, record := range l.records(t) {
			if record["kind"] == censusRecordProcess && (tickerHeld == nil || recordSeq(record) > recordSeq(tickerHeld)) {
				tickerHeld = record
			}
		}
		l.arm(t, listenertest.CensusHookRecordHeld)
		answered := make(chan int, 1)
		go func() {
			status, _, _ := r.register(t, l, "ses_records_held", recordsRegistration("ses_records_held", value, nil))
			answered <- status
		}()
		l.awaitHeld(t, listenertest.CensusHookRecordHeld, 1)
		written := len(l.records(t))
		held := l.scrape(t, "the held record")
		if held.sequence != uint64(written)+1 || len(l.records(t)) != written {
			t.Fatalf("while the registration record is held, %s serves %d with %d records written, want one above them", l.name, held.sequence, written)
		}
		l.release(t, listenertest.CensusHookRecordHeld)
		if status := testwait.Receive(t, "the held registration's answer", answered); status != http.StatusOK {
			t.Fatalf("the registration whose record was held was answered %d, want 200", status)
		}
		heldRecord := l.awaitRecord(t, "the held registration's record", kindIs(censusRecordRegistration, map[string]any{"session_id": "ses_records_held"}))
		if recordSeq(heldRecord) != held.sequence {
			t.Fatalf("the held registration's record is numbered %d, want the %d served while it was held", recordSeq(heldRecord), held.sequence)
		}
		l.release(t, listenertest.CensusHookProcessTicker)
		tickerReleased := time.Now()
		wanted = append(wanted, map[string]any{"committed": true, "status": float64(200), "session_id": "ses_records_held"})
		requireQuietCut(t, l, "after the held record")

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
		l.scrape(t, "the four sockets")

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
		l.scrape(t, "the fifth socket held")
		// Several process records, each read at its interval by the scrape, before the shutdown.
		awaitProcessRecords(5)
		requireQuietCut(t, l, "before the shutdown")

		// The graceful shutdown, with the fifth socket released once the sockets' stop has begun.
		// The stopping record is held before it reads the pending count until every socket has
		// left it: a socket's closed record is written before its deferred leave, so the hold is
		// released only on the line that leave writes.
		l.arm(t, listenertest.CensusHookStoppingBeforePending)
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
		l.awaitHeld(t, listenertest.CensusHookStoppingBeforePending, 1)
		l.release(t, listenertest.CensusHookStoppingBeforePending)
		l.WaitExit(t, "SIGTERM")
		l.endScrape()

		records := requireRecordsOfProcess(t, l)
		requireReadsOfProcess(t, l, records)
		requireNoSecret(t, r, l)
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
		if len(registrations) != len(wanted) {
			t.Fatalf("%s wrote %d registration records, want one for each of the %d registrations: %v", l.name, len(registrations), len(wanted), registrations)
		}
		decodedKeys := []string{"session_id", "plugin", "plugin_version", "client_instance_id_empty"}
		for i, want := range wanted {
			got := registrations[i]
			for key, value := range want {
				if fmt.Sprint(got[key]) != fmt.Sprint(value) {
					t.Fatalf("registration record %d holds %s %v, want %v: %v", i+1, key, got[key], value, got)
				}
			}
			if got["committed"] == false && got["status"] != nil {
				t.Fatalf("registration record %d is uncommitted and names a status: %v", i+1, got)
			}
			if got["body"] == censusBodyUndecoded {
				for _, key := range decodedKeys {
					if _, holds := got[key]; holds {
						t.Fatalf("the undecoded registration record %d holds %s: %v", i+1, key, got)
					}
				}
			}
		}

		pairings := map[float64]bool{}
		openedSeqs := []uint64{}
		for i, socket := range sockets {
			pairing := socket.opened["pairing"].(float64)
			pairings[pairing] = true
			openedSeqs = append(openedSeqs, recordSeq(socket.opened))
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
		if len(pairings) != 5 {
			t.Fatalf("the five sockets were paired under %v, want five numbers", pairings)
		}
		if slices.Equal(openedSeqs, []uint64{1, 2, 3, 4, 5}) {
			t.Fatalf("the opened records are numbered %v, the pairing numbers: want the two series apart", openedSeqs)
		}

		var processSeen []time.Time
		heldIndex := -1
		for _, record := range records {
			if record["kind"] == censusRecordProcess {
				at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(record["time"]))
				if err != nil {
					t.Fatal(err)
				}
				if recordSeq(record) == recordSeq(tickerHeld) {
					heldIndex = len(processSeen)
				}
				processSeen = append(processSeen, at)
			}
		}
		lived := records[len(records)-1]["time"]
		lastAt, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(lived))
		startAt, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(records[0]["lifetime_start"]))
		if want := int(lastAt.Sub(startAt)/recordsInterval) - 1; len(processSeen) < want {
			t.Fatalf("%s wrote %d process records in %s, want one each %s", l.name, len(processSeen), lastAt.Sub(startAt), recordsInterval)
		}
		if heldIndex < 0 {
			t.Fatalf("%s's records hold no process record %d, the one its ticker was held after", l.name, recordSeq(tickerHeld))
		}
		// The ticker was held after process record heldIndex until tickerReleased. Its next record
		// comes at its next tick or, where the hold outlasted that tick, at the release, so the hold
		// bounds that gap; a record written at the release is off the ticker's schedule, and the
		// one after it comes at the ticker's next tick, which can follow at once.
		hold := tickerReleased.Sub(processSeen[heldIndex])
		for i := 1; i < len(processSeen); i++ {
			low, high := recordsInterval/2, 2*recordsInterval
			switch i - 1 {
			case heldIndex:
				high = hold + recordsInterval
			case heldIndex + 1:
				low = 0
			}
			if gap := processSeen[i].Sub(processSeen[i-1]); gap < low || gap > high {
				t.Fatalf("%s's process records %d and %d are %s apart, want %s to %s", l.name, i, i+1, gap, low, high)
			}
		}

		last := records[len(records)-1]
		if last["kind"] != censusRecordStopping || last["pending"] != float64(0) || last["shutdown_completed"] != true || last["final"] != true {
			t.Fatalf("%s's last record is %v, want a final stopping record with nothing pending and Shutdown completed", l.name, last)
		}
		first, firstReads = records, l.readsOf()

		// The restart under the same replica: a new lifetime, started later, numbered from 1.
		again := r.startEdge(t, "records-edge", recordsReplica)
		restarted = again
		if status, body, err := r.register(t, again, "ses_records_restart", recordsRegistration("ses_records_restart", value, nil)); err != nil || status != http.StatusOK {
			t.Fatalf("the registration after the restart answered %d %s (%v), want 200", status, body, err)
		}
		requireQuietCut(t, again, "after the restart")
		again.Terminate(t)
		again.WaitExit(t, "SIGTERM")
		again.endScrape()
		restartRecords := requireRecordsOfProcess(t, again)
		requireReadsOfProcess(t, again, restartRecords)
		requireNoSecret(t, r, again)
		restartStart, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(restartRecords[0]["lifetime_start"]))
		if restartRecords[0]["replica"] != recordsReplica || restartRecords[0]["lifetime_id"] == records[0]["lifetime_id"] || !restartStart.After(startAt) || recordSeq(restartRecords[0]) != 1 {
			t.Fatalf("the restarted process's first record is %v, want the same replica, a new lifetime started after %s, numbered 1", restartRecords[0], startAt)
		}
	})

	// The short-budget runs and the warned listener do not depend on the graceful run, so they run
	// whatever it came to; the reading rule reads its records.
	t.Run("the reading rule", func(t *testing.T) {
		if !graceful {
			t.Fatal("the graceful run failed, so there are no records of it to read")
		}
		allReads := func(listeners ...*recordsListener) []censusRecordRead {
			var reads []censusRecordRead
			for _, l := range listeners {
				for _, read := range l.readsOf() {
					reads = append(reads, read.censusRecordRead)
				}
			}
			return reads
		}
		restartRecords := restarted.records(t)
		kept := slices.Concat(first, restartRecords)
		whole := readCensus(kept, allReads(firstListener, restarted))
		if len(whole.gaps) != 0 || len(whole.missing) != 0 {
			t.Fatalf("over every kept record the reading finds the gaps %v and the missing lifetimes %v, want none", whole.gaps, whole.missing)
		}
		lifetime := fmt.Sprint(first[0]["lifetime_id"])

		// One registration record taken out: a gap at its number.
		at := slices.IndexFunc(first, func(record map[string]any) bool { return record["kind"] == censusRecordRegistration })
		withoutOne := slices.Concat(slices.Delete(slices.Clone(first), at, at+1), restartRecords)
		if gaps := readCensus(withoutOne, allReads(firstListener, restarted)).gaps[lifetime]; !slices.Equal(gaps, []uint64{recordSeq(first[at])}) {
			t.Fatalf("with registration record %d taken out the reading finds the gaps %v, want that number alone", recordSeq(first[at]), gaps)
		}

		// The first process's last several process records, and every record between and after
		// them, taken out: the last read serves a number above the last kept record.
		lastRead := firstReads[len(firstReads)-1]
		var processBelowRead []int
		for i, record := range first {
			if record["kind"] == censusRecordProcess && recordSeq(record) <= lastRead.sequence {
				processBelowRead = append(processBelowRead, i)
			}
		}
		if len(processBelowRead) < 3 {
			t.Fatalf("the first process wrote %d process records up to its last read %d, want several", len(processBelowRead), lastRead.sequence)
		}
		cut := processBelowRead[len(processBelowRead)-3]
		tail := readCensus(slices.Concat(first[:cut], restartRecords), allReads(firstListener, restarted)).tails[lifetime]
		if tail[0] != recordSeq(first[cut-1]) || tail[1] < lastRead.sequence || tail[1] <= tail[0] {
			t.Fatalf("with the records from %d on taken out the reading finds the tail %v, want the last kept %d below the last read %d", recordSeq(first[cut]), tail, recordSeq(first[cut-1]), lastRead.sequence)
		}

		// Every kept record of the restarted process taken out: its reads name a missing lifetime.
		missing := readCensus(first, allReads(firstListener, restarted)).missing
		if len(missing) != 1 || missing[0] != restartRecords[0]["lifetime_id"] {
			t.Fatalf("with the restarted process's records taken out the reading names the missing lifetimes %v, want %v", missing, restartRecords[0]["lifetime_id"])
		}
	})

	t.Run("the known-session warning", func(t *testing.T) {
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
	})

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
		l.endScrape()
		records := requireRecordsOfProcess(t, l)
		requireReadsOfProcess(t, l, records)
		requireNoSecret(t, r, l)
		run := shortRun{l: l, stopping: stopping, drained: drainOutcome(l)}
		for _, record := range records {
			if recordSeq(record) > recordSeq(stopping) {
				run.afterStop = append(run.afterStop, record)
			}
		}
		return run
	}
	// pairRun is run 1 and its pair: an in-flight request when the shutdown starts, new requests
	// during it, and the drain, with a socket held between its upgrade and attach or with none.
	pairRun := func(t *testing.T, machine string, holdSocket bool) shortRun {
		t.Helper()
		l := r.startEdge(t, machine, machine)
		var fifth chan *websocket.Conn
		if holdSocket {
			l.arm(t, listenertest.CensusHookSocketBeforeAttach)
			fifth = make(chan *websocket.Conn, 1)
			go func() {
				conn, err := r.dial(t, l, "ses_records_short_socket")
				if err != nil {
					t.Errorf("open the held socket: %v", err)
				}
				fifth <- conn
			}()
			l.awaitHeld(t, listenertest.CensusHookSocketBeforeAttach, 1)
		}
		slow := r.startSlowRequest(t, l, "ses_records_in_flight")
		var stopped time.Duration
		var inFlight int
		var client *relaySocketClient
		run := shortStop(t, l, func(signalled time.Time) {
			stopped = testwait.Receive(t, "HTTP to stop accepting", stopAccepting(l, signalled))
			inFlight = slow.finish(t)
		}, func() {
			if holdSocket {
				client = startRelaySocketClient(t, testwait.Receive(t, "the held socket's upgrade", fifth))
				l.release(t, listenertest.CensusHookSocketBeforeAttach)
				if code, text := client.closeCode(10 * time.Second); code != websocket.CloseServiceRestart || text != relaySocketReasonStopping {
					t.Fatalf("the held socket was closed %d %q, want the stopping close", code, text)
				}
				l.awaitRecordAfter(t, "closed record of the held socket", kindIs(censusRecordSocketClosed, map[string]any{"session_id": "ses_records_short_socket"}))
			}
		})
		run.stopped, run.inFlight = stopped, inFlight
		return run
	}

	t.Run("the first short-budget run and its pair with no socket held", func(t *testing.T) {
		held := pairRun(t, "records-short-1", true)
		none := pairRun(t, "records-short-1-none", false)
		// The comparison first: a held socket changes neither when HTTP stops accepting, nor the
		// answer of the request in flight, nor the drain.
		t.Logf("HTTP stopped accepting %s after SIGTERM with a socket held and %s with none (tolerance %s); in flight %d and %d; drain %q and %q",
			held.stopped, none.stopped, recordsStopTolerance, held.inFlight, none.inFlight, held.drained, none.drained)
		if gap := held.stopped - none.stopped; gap > recordsStopTolerance || -gap > recordsStopTolerance {
			t.Fatalf("HTTP stopped accepting %s after SIGTERM with a socket held and %s with none, want within %s", held.stopped, none.stopped, recordsStopTolerance)
		}
		if held.inFlight != none.inFlight || held.inFlight == 0 {
			t.Fatalf("the request in flight at the shutdown was answered %d with a socket held and %d with none, want the same answer", held.inFlight, none.inFlight)
		}
		if held.drained != none.drained {
			t.Fatalf("the delivery drain ended %q with a socket held and %q with none, want the same", held.drained, none.drained)
		}
		if held.stopping["pending"] != float64(1) || held.stopping["final"] != false || held.stopping["shutdown_completed"] != true {
			t.Fatalf("with a socket held the stopping record is %v, want one pending, Shutdown completed and final false", held.stopping)
		}
		if len(held.afterStop) != 1 || held.afterStop[0]["kind"] != censusRecordSocketClosed {
			t.Fatalf("with a socket held the records after the stopping record are %v, want the socket's closed record alone", held.afterStop)
		}
		if none.stopping["pending"] != float64(0) || none.stopping["final"] != true || len(none.afterStop) != 0 {
			t.Fatalf("with no socket held the stopping record is %v and %v follow it, want a final one with nothing after it", none.stopping, none.afterStop)
		}
	})

	t.Run("the second short-budget run, a socket held inside its upgrade", func(t *testing.T) {
		l := r.startEdge(t, "records-short-2", "records-short-2")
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
		if run.stopping["pending"] == float64(0) || run.stopping["final"] != false {
			t.Fatalf("with a socket held in its upgrade the stopping record is %v, want a count that is not zero and final false", run.stopping)
		}
		var kinds []any
		for _, record := range run.afterStop {
			kinds = append(kinds, record["kind"])
		}
		if !slices.Equal(kinds, []any{censusRecordSocketOpened, censusRecordSocketClosed}) {
			t.Fatalf("after the stopping record come %v, want every record of the held socket", run.afterStop)
		}
	})

	t.Run("the third short-budget run, a registration held before its number", func(t *testing.T) {
		l := r.startEdge(t, "records-short-3", "records-short-3")
		l.arm(t, listenertest.CensusHookBeforeIssue)
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			_, _, _ = r.register(t, l, "ses_records_unissued", recordsRegistration("ses_records_unissued", "instance-unissued", nil))
		}()
		l.awaitHeld(t, listenertest.CensusHookBeforeIssue, 1)
		run := shortStop(t, l, nil, func() {
			l.release(t, listenertest.CensusHookBeforeIssue)
			l.awaitRecord(t, "the held registration's record", kindIs(censusRecordRegistration, map[string]any{"session_id": "ses_records_unissued"}))
			testwait.Receive(t, "the held registration's answer", answered)
		})
		if run.stopping["pending"] == float64(0) || run.stopping["final"] != false {
			t.Fatalf("with a registration held before its number the stopping record is %v, want a count that is not zero and final false", run.stopping)
		}
		if len(run.afterStop) != 1 || run.afterStop[0]["session_id"] != "ses_records_unissued" {
			t.Fatalf("after the stopping record come %v, want the held registration's record", run.afterStop)
		}
	})

	t.Run("the fourth short-budget run, a request held before the wrapper", func(t *testing.T) {
		l := r.startEdge(t, "records-short-4", "records-short-4")
		l.arm(t, listenertest.CensusHookBeforeWrapper)
		answered := make(chan struct{})
		go func() {
			defer close(answered)
			_, _, _ = r.register(t, l, "ses_records_unwrapped", recordsRegistration("ses_records_unwrapped", "instance-unwrapped", nil))
		}()
		l.awaitHeld(t, listenertest.CensusHookBeforeWrapper, 1)
		run := shortStop(t, l, nil, func() {
			l.release(t, listenertest.CensusHookBeforeWrapper)
			l.awaitRecord(t, "the held request's record", kindIs(censusRecordRegistration, map[string]any{"session_id": "ses_records_unwrapped"}))
			testwait.Receive(t, "the held request's answer", answered)
		})
		// The request is held outside the wrapper, so nothing is pending, and final is false only
		// because the held request kept Shutdown from completing.
		if run.stopping["pending"] != float64(0) || run.stopping["shutdown_completed"] != false || run.stopping["final"] != false {
			t.Fatalf("with a request held before the wrapper the stopping record is %v, want nothing pending, Shutdown not completed and final false", run.stopping)
		}
		if len(run.afterStop) != 1 || run.afterStop[0]["session_id"] != "ses_records_unwrapped" {
			t.Fatalf("after the stopping record come %v, want the held request's record", run.afterStop)
		}
	})
}
