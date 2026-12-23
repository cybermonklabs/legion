package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"os/exec"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// newTestCensusRecords is a census record writer of a process of its own on a logger writing to w,
// whose process-record ticker never fires within a test and stops when the test ends.
func newTestCensusRecords(t *testing.T, w io.Writer) *censusRecords {
	t.Helper()
	logger := logging.NewWithWriter("census-records", w)
	c := newCensusRecords(logger, metrics.NewProcessIdentity(), "census-records-replica", time.Hour)
	t.Cleanup(func() {
		close(c.stop)
		<-c.ticked
	})
	return c
}

// The points of a registration where panicHooks panic.
const (
	panicDecoded  = "decoded"
	panicAnswered = "answered"
)

// panicHooks are a census record writer's hooks that panic in a registration at one point, as the
// observation build's do once a test arms them: at panicDecoded, once its body is decoded and
// before any status, or at panicAnswered, once its 200 is written. Every other point passes at once.
type panicHooks struct {
	noCensusRecordHooks
	at string
}

func (h panicHooks) registrationDecoded()  { h.panicAt(panicDecoded) }
func (h panicHooks) registrationAnswered() { h.panicAt(panicAnswered) }

func (h panicHooks) panicAt(point string) {
	if h.at == point {
		panic("census record test panic: " + point)
	}
}

// censusRecordsOf is every census record in the log text, in the order written.
func censusRecordsOf(t *testing.T, text string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for line := range strings.Lines(text) {
		if !strings.Contains(line, `"msg":"`+censusRecordMessage+`"`) {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("a census record is no JSON line: %v\n%s", err, line)
		}
		records = append(records, record)
	}
	return records
}

// censusRecordSeqs is each census record's record_seq, in order.
func censusRecordSeqs(records []map[string]any) []uint64 {
	seqs := make([]uint64, 0, len(records))
	for _, record := range records {
		seq, _ := record["record_seq"].(float64)
		seqs = append(seqs, uint64(seq))
	}
	return seqs
}

// heldSink is a log sink that holds the next census record's write, once holdNext arms it, until
// release, closing blocked once that write waits.
type heldSink struct {
	mu      sync.Mutex
	text    bytes.Buffer
	hold    chan struct{}
	blocked chan struct{}
}

func (s *heldSink) Write(p []byte) (int, error) {
	s.mu.Lock()
	hold, blocked := s.hold, s.blocked
	if hold != nil && bytes.Contains(p, []byte(censusRecordMessage)) {
		s.hold, s.blocked = nil, nil
	} else {
		hold = nil
	}
	s.mu.Unlock()
	if hold != nil {
		close(blocked)
		<-hold
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.Write(p)
}

// holdNext arms the hold of the next census record's write: it answers the channel closed once
// that write waits, and the release of it.
func (s *heldSink) holdNext() (blocked <-chan struct{}, release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	hold, waiting := make(chan struct{}), make(chan struct{})
	s.hold, s.blocked = hold, waiting
	return waiting, func() { close(hold) }
}

func (s *heldSink) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.text.String()
}

// The record sequence is issued before the record is written: while a record's write is held in
// the log sink, the process identity has already issued that record's number, one above the last
// record written, read with no lock the writer holds; the record then carries it. A panic that
// unwinds through the registration wrapper is not recovered there, and is recorded uncommitted
// with no status.
func TestTheRecordSequenceIsIssuedBeforeTheRecordIsWritten(t *testing.T) {
	t.Parallel()
	t.Run("a held record's number is issued before it is written", func(t *testing.T) {
		t.Parallel()
		sink := &heldSink{}
		c := newTestCensusRecords(t, sink)
		issued := func() uint64 { return c.process.Snapshot().Sequence() }
		if got := issued(); got != 0 {
			t.Fatalf("before any record the issued number is %d, want 0", got)
		}
		c.write(censusRecordProcess)
		if got := issued(); got != 1 {
			t.Fatalf("after the first record the issued number is %d, want 1", got)
		}
		blocked, release := sink.holdNext()
		written := make(chan struct{})
		go func() {
			defer close(written)
			c.write(censusRecordProcess)
		}()
		testwait.Receive(t, "the second record's write to wait in the sink", blocked)
		if got := issued(); got != 2 {
			t.Fatalf("while the second record's write is held the issued number is %d, want its number 2", got)
		}
		if kept := censusRecordSeqs(censusRecordsOf(t, sink.String())); len(kept) != 1 || kept[0] != 1 {
			t.Fatalf("while the second record's write is held the sink holds the records %v, want only 1", kept)
		}
		release()
		testwait.Receive(t, "the held record's write to end", written)
		if kept := censusRecordSeqs(censusRecordsOf(t, sink.String())); len(kept) != 2 || kept[1] != 2 {
			t.Fatalf("after the release the sink holds the records %v, want 1 and 2", kept)
		}
		if got := issued(); got != 2 {
			t.Fatalf("at the quiet cut after both records the issued number is %d, want the last record's 2", got)
		}
	})
	t.Run("a panic unwinding through the wrapper is recorded uncommitted", func(t *testing.T) {
		t.Parallel()
		logs := &cmdtest.LockedBuffer{}
		c := newTestCensusRecords(t, logs)
		handler := c.registrationRoute(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			panic("a handler's own panic")
		}))
		var recovered any
		func() {
			defer func() { recovered = recover() }()
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, subscribeRoute, nil))
		}()
		if recovered != "a handler's own panic" {
			t.Fatalf("the panic that unwound through the wrapper is %v, want the handler's own", recovered)
		}
		records := censusRecordsOf(t, logs.String())
		if len(records) != 1 || records[0]["kind"] != censusRecordRegistration || records[0]["committed"] != false || records[0]["status"] != nil {
			t.Fatalf("the panic wrote the census records %v, want one uncommitted registration record with no status", records)
		}
	})
}

// registrationChain is one of the two handler chains a row compares on a real HTTP server: the
// registration route with the census record wrapper (wrapped), or the same route with none, and a
// probe route the client asks next on the same client, so the row reads whether its connection
// was reused. answer is the route's handler: subscribeHandler, or a stand-in where the row needs a
// committed answer the handler gives only with stores.
type registrationChain struct {
	server *httptest.Server
	errors *cmdtest.LockedBuffer
}

func startRegistrationChain(t *testing.T, records *censusRecords, wrapped bool, answer http.Handler) *registrationChain {
	t.Helper()
	route := answer
	if wrapped {
		route = records.registrationRoute(answer)
	}
	mux := http.NewServeMux()
	mux.Handle(subscribeRoute, route)
	mux.HandleFunc("/probe", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
	chain := &registrationChain{errors: &cmdtest.LockedBuffer{}}
	chain.server = httptest.NewUnstartedServer(mux)
	chain.server.Config.ErrorLog = log.New(chain.errors, "", 0)
	chain.server.Start()
	t.Cleanup(chain.server.Close)
	return chain
}

// registrationOutcome is what a client and the server saw of one request: its status and body,
// or the client's error, with the server's address taken out; whether the probe after it reused
// the request's connection; and the first line the server logged of a panic, with the client's
// address taken out.
type registrationOutcome struct {
	status    int
	body      string
	clientErr string
	reused    bool
	panicLine string
}

var loopbackAddr = regexp.MustCompile(`127\.0\.0\.1:\d+`)

// send sends request to the chain from a client of its own, then the probe on the same client.
func (c *registrationChain) send(t *testing.T, request func(url string) *http.Request) registrationOutcome {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{}, Timeout: 30 * time.Second}
	defer client.CloseIdleConnections()
	var outcome registrationOutcome
	response, err := client.Do(request(c.server.URL))
	if err != nil {
		outcome.clientErr = strings.ReplaceAll(err.Error(), c.server.URL, "SERVER")
	} else {
		body, _ := io.ReadAll(response.Body)
		_ = response.Body.Close()
		outcome.status, outcome.body = response.StatusCode, string(body)
	}
	probe, err := http.NewRequest(http.MethodGet, c.server.URL+"/probe", nil)
	if err != nil {
		t.Fatal(err)
	}
	probe = probe.WithContext(httptrace.WithClientTrace(probe.Context(), &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) { outcome.reused = info.Reused }}))
	answer, err := client.Do(probe)
	if err != nil {
		t.Fatalf("the probe after the request was not answered: %v", err)
	}
	_ = answer.Body.Close()
	if first, _, _ := strings.Cut(c.errors.String(), "\n"); first != "" {
		outcome.panicLine = loopbackAddr.ReplaceAllString(first, "CLIENT")
	}
	return outcome
}

// A registration is recorded once for each answer and each panic, and the wrapper changes nothing
// a client or the server sees: on real HTTP connections, the same handler chain with and without
// the wrapper answers a body past the limit, a panic after a committed status and a panic before
// any status alike - status, body, the client's error, whether the next request reused the
// connection, and the server's panic line. The wrapped chain writes one record for each: the
// committed 413 of an undecoded body, the committed 200 of the panic after it, and an uncommitted
// record with no status, of the decoded body, for the panic before any status.
func TestARegistrationIsRecordedOnceForEachAnswerAndPanic(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_census_wrapper"
	pastTheLimit := func(url string) *http.Request {
		// A body of unknown length a little past the limit, so the route reads it through
		// http.MaxBytesReader: the limit is met in the body, not in Content-Length.
		body := io.MultiReader(strings.NewReader(`{"session_id":"`+sessionID+`","title":"`), strings.NewReader(strings.Repeat("x", apiBodyLimit)), strings.NewReader(`"}`))
		request, err := http.NewRequest(http.MethodPost, url+subscribeRoute, body)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		return request
	}
	registration := func(url string) *http.Request {
		request, err := http.NewRequest(http.MethodPost, url+subscribeRoute, strings.NewReader(`{"session_id":"`+sessionID+`","plugin":"pi-envoy","plugin_version":"1.2.3","client_instance_id":"  "}`))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		return request
	}
	rows := []struct {
		name string
		// panicAt is the point the row's registration panics at (panicHooks), "" for none.
		panicAt string
		request func(url string) *http.Request
		// standIn answers the registration with a committed 200 then reaches the point
		// answerRegistration reaches once its 200 is written, for a row whose answer
		// subscribeHandler gives only with stores.
		standIn bool
		want    map[string]any
	}{
		{name: "a body past the limit", request: pastTheLimit,
			want: map[string]any{"committed": true, "status": float64(http.StatusRequestEntityTooLarge), "body": censusBodyUndecoded}},
		{name: "a panic after a committed status", panicAt: panicAnswered, request: registration, standIn: true,
			want: map[string]any{"committed": true, "status": float64(http.StatusOK), "body": censusBodyUndecoded}},
		{name: "a panic before any status", panicAt: panicDecoded, request: registration,
			want: map[string]any{"committed": false, "body": censusBodyDecoded, "session_id": sessionID, "plugin": "pi-envoy", "plugin_version": "1.2.3", "topics": float64(0), "resume": false, "client_instance_id_empty": true}},
	}
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			outcomes := map[bool]registrationOutcome{}
			var records []map[string]any
			for _, wrapped := range []bool{false, true} {
				logs := &cmdtest.LockedBuffer{}
				c := newTestCensusRecords(t, logs)
				var answer http.Handler = subscribeHandler(&listenerDeps{records: c}, "census-wrapper", logging.NewWithWriter("census-wrapper", io.Discard))
				if row.standIn {
					answer = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						writeJSON(w, http.StatusOK, listenerwire.SubscribeResponse{})
						c.testHooks().registrationAnswered()
					})
				}
				if row.panicAt != "" {
					c.hooks = panicHooks{at: row.panicAt}
				}
				outcomes[wrapped] = startRegistrationChain(t, c, wrapped, answer).send(t, row.request)
				written := censusRecordsOf(t, logs.String())
				if wrapped {
					records = written
				} else if len(written) != 0 {
					t.Fatalf("the chain with no wrapper wrote the census records %v, want none", written)
				}
			}
			if outcomes[true] != outcomes[false] {
				t.Fatalf("with the wrapper the request came to %+v, with none to %+v, want the same", outcomes[true], outcomes[false])
			}
			if row.panicAt != "" && !strings.Contains(outcomes[true].panicLine, "http: panic serving CLIENT: census record test panic: "+row.panicAt) {
				t.Fatalf("the server logged %q, want the native panic line of the row's panic", outcomes[true].panicLine)
			}
			if len(records) != 1 {
				t.Fatalf("the wrapped chain wrote the census records %v, want one", records)
			}
			record := records[0]
			if record["kind"] != censusRecordRegistration || record["record_seq"] != float64(1) || record["replica"] != "census-records-replica" {
				t.Fatalf("the record is %v, want registration record 1 of the replica", record)
			}
			for key, want := range row.want {
				if record[key] != want {
					t.Fatalf("the record's %s is %v, want %v: %v", key, record[key], want, record)
				}
			}
			for _, key := range []string{"status", "session_id", "plugin", "plugin_version", "topics", "resume", "client_instance_id_empty"} {
				if _, wanted := row.want[key]; !wanted && record[key] != nil {
					t.Fatalf("the record holds %s, want none: %v", key, record)
				}
			}
		})
	}
}

// A registration record of a decoded body names how many topics it follows and whether it carries
// a resume point, the empty list and an absent one alike counting no topic.
func TestARegistrationRecordNamesItsTopicsAndResumePoint(t *testing.T) {
	t.Parallel()
	seq := uint64(0)
	for _, row := range []struct {
		name   string
		body   listenerwire.SubscribeRequest
		topics float64
		resume bool
	}{
		{"two topics and a resume point", listenerwire.SubscribeRequest{SessionID: "ses_topics_two", Topics: []string{"notifications.team.a", "notifications.team.b"},
			Delivery: &listenerwire.SubscribeDelivery{Consumer: true, Resume: &listenerwire.SubscribeResume{Seq: &seq}}}, 2, true},
		{"an empty list and a delivery with no resume point", listenerwire.SubscribeRequest{SessionID: "ses_topics_empty", Topics: []string{},
			Delivery: &listenerwire.SubscribeDelivery{Consumer: true}}, 0, false},
		{"no topics and no delivery", listenerwire.SubscribeRequest{SessionID: "ses_topics_none"}, 0, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := &cmdtest.LockedBuffer{}
			c := newTestCensusRecords(t, logs)
			c.registrationRoute(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				noteRegistrationBody(w, row.body)
				w.WriteHeader(http.StatusOK)
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, subscribeRoute, nil))
			records := censusRecordsOf(t, logs.String())
			if len(records) != 1 || records[0]["session_id"] != row.body.SessionID || records[0]["topics"] != row.topics || records[0]["resume"] != row.resume {
				t.Fatalf("the registration wrote the census records %v, want one naming %v topics and resume %t", records, row.topics, row.resume)
			}
		})
	}
}

// A registration record names the refusal the route's answer writes: the code and the expected
// fields of an API error, the reason and the expected fields of an edge refusal, and the reason of a
// delivery refusal, the value the route writes for a registration it can give no session consumer
// (subscribeHandler's answerRefusal).
func TestARegistrationRecordNamesTheRefusalItsAnswerWrites(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		status int
		answer any
		code   any
		fields any
	}{
		{"an API error", http.StatusConflict, listenerwire.APIError{Code: "interest_plan_conflict", Error: "the plan moved", Expected: []string{"topics"}}, "interest_plan_conflict", []any{"topics"}},
		{"an edge refusal", http.StatusForbidden, listenerwire.EdgeRefusal{Error: "not in the project", Reason: "not_in_project", Expected: []string{"project"}}, "not_in_project", []any{"project"}},
		{"a delivery refusal", http.StatusServiceUnavailable, listenerwire.DeliveryRefusal{Error: "no session consumer", Reason: string(refusedConsumerError)}, string(refusedConsumerError), nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := &cmdtest.LockedBuffer{}
			c := newTestCensusRecords(t, logs)
			c.registrationRoute(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeJSON(w, row.status, row.answer)
			})).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, subscribeRoute, nil))
			records := censusRecordsOf(t, logs.String())
			if len(records) != 1 || records[0]["status"] != float64(row.status) || records[0]["refusal_code"] != row.code || fmt.Sprint(records[0]["refusal_fields"]) != fmt.Sprint(row.fields) {
				t.Fatalf("the refused registration wrote the census records %v, want one naming status %d, the refusal code %v and the fields %v", records, row.status, row.code, row.fields)
			}
		})
	}
}

// A relay socket's closed record names who ended it: the listener, with the code it closed with,
// its 1009 for a frame past the read limit among them, which gorilla/websocket writes for it before
// the read fails; and the client or the connection for the client's own close frame.
func TestARelaySocketsClosedRecordNamesWhoEndedIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(t *testing.T, client *relaySocketClient)
		want map[string]any
	}{
		{"a frame past the read limit", func(t *testing.T, client *relaySocketClient) {
			client.send(map[string]any{"op": "pub", "subject": "notifications.envoy.relayreply.padded", "data": "", "padding": strings.Repeat("a", relaySocketReadLimit)})
			if code, _ := client.closeCode(10 * time.Second); code != websocket.CloseMessageTooBig {
				t.Fatalf("a frame over the read limit closed the socket %d, want %d", code, websocket.CloseMessageTooBig)
			}
		}, map[string]any{"ended_by": censusSocketEndedByListener, "code": float64(websocket.CloseMessageTooBig), "reason": ""}},
		{"the client's close frame", func(t *testing.T, client *relaySocketClient) {
			client.writeMu.Lock()
			err := client.conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "the client closes"), time.Now().Add(5*time.Second))
			client.writeMu.Unlock()
			if err != nil {
				t.Fatalf("close the socket: %v", err)
			}
			client.closeCode(10 * time.Second)
		}, map[string]any{"ended_by": censusSocketEndedByClient, "code": nil, "reason": nil}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelaySocketRig(t)
			logs := &cmdtest.LockedBuffer{}
			rig.sockets.records = newTestCensusRecords(t, logs)
			client, _ := rig.open(t, "ses_census_socket_end")
			row.end(t, client)
			closed := testwait.Until(t, "the socket's closed record", func() (map[string]any, bool) {
				for _, record := range censusRecordsOf(t, logs.String()) {
					if record["kind"] == censusRecordSocketClosed {
						return record, true
					}
				}
				return nil, false
			})
			for key, want := range row.want {
				if closed[key] != want {
					t.Fatalf("the closed record's %s is %v, want %v: %v", key, closed[key], want, closed)
				}
			}
		})
	}
}

// The stopping record comes after the process-record ticker and waits for no output: with the
// process's Log installed and its writer held in process record 1's write, the stop ends the
// ticker, queues the stopping record behind the records the ticker queued, on the latest number,
// and returns with nothing written. The exit's drain (eventline.StopBy, with the deadline the
// stop's budget sets, as shutdownListener takes it) then writes every record once the output takes
// them again, the stopping record last, and returns before that deadline.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheStoppingRecordFollowsAProcessRecordInProgress(t *testing.T) {
	eventlinetest.Install(t, eventline.Listener, "census-stopping", time.Hour)
	sink := &heldSink{}
	blocked, release := sink.holdNext()
	c := newCensusRecords(logging.NewWithWriter("census-records", sink), metrics.NewProcessIdentity(), "census-records-replica", 10*time.Millisecond)
	testwait.Receive(t, "a process record's write to wait in the sink", blocked)
	deadline := time.Now().Add(listenerStopBudget())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		c.stopping(nil, nil)
	}()
	testwait.Receive(t, "the stop, while the sink holds process record 1's write", stopped)
	issued := c.process.Snapshot().Sequence()
	if written := censusRecordsOf(t, sink.String()); len(written) != 0 {
		t.Fatalf("the stop returned while the sink held process record 1's write, with %v written, want none", written)
	}
	release()
	eventline.StopBy(deadline)
	returned := time.Now()
	records := censusRecordsOf(t, sink.String())
	if uint64(len(records)) != issued || len(records) < 2 {
		t.Fatalf("the drain wrote the records %v, want the %d the stop had issued, process record 1 and the stopping record among them", records, issued)
	}
	for i, record := range records {
		want := censusRecordProcess
		if i == len(records)-1 {
			want = censusRecordStopping
		}
		if record["kind"] != want || recordSeq(record) != uint64(i+1) {
			t.Fatalf("record %d written is %v, want the %s record numbered %d: the process records in their order, then the stopping record: %v", i+1, record, want, i+1, records)
		}
	}
	if !returned.Before(deadline) {
		t.Fatalf("the exit's drain returned %s past the stop's deadline", returned.Sub(deadline))
	}
}

// A registration record keeps at most censusSuppliedBytes of each string its client supplies,
// cut at a character boundary, and none of the memory the body was decoded into: with the
// process's Log installed and its output held, so the records wait in its queue, registrations
// whose session id, plugin and version run to a megabyte each, and registrations whose short
// session id is trimmed out of a megabyte of spaces, grow the heap by a few records' worth while
// they wait, where keeping what they supplied would hold megabytes. Once the output takes them
// again each record names the cut strings. The route refuses each for its reserved session id,
// after it noted the body.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log, and the test reads the heap, which tests beside it would grow.
func TestARegistrationRecordKeepsABoundOfEachSuppliedString(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "census-supplied", time.Hour)
	sink := &heldSink{}
	c := newTestCensusRecords(t, sink)
	route := c.registrationRoute(subscribeHandler(&listenerDeps{records: c}, "census-supplied", logging.NewWithWriter("census-supplied", io.Discard)))
	const megabyte = 1 << 20
	// The cut at censusSuppliedBytes falls inside the session id's two-byte é, so the record
	// keeps the bytes before it.
	longKept := contracts.TaskSubagentPrefix + strings.Repeat("s", censusSuppliedBytes-len(contracts.TaskSubagentPrefix)-1)
	long := marshalled(t, map[string]string{
		"session_id": longKept + "é" + strings.Repeat("s", megabyte), "plugin": strings.Repeat("p", megabyte), "plugin_version": strings.Repeat("v", megabyte),
	})
	paddedKept := contracts.TaskSubagentPrefix + "padded"
	padded := marshalled(t, map[string]string{"session_id": paddedKept + strings.Repeat(" ", megabyte), "plugin": "pi-envoy", "plugin_version": "1.2.3"})
	register := func(body string) {
		request := httptest.NewRequest(http.MethodPost, subscribeRoute, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		answer := httptest.NewRecorder()
		route.ServeHTTP(answer, request)
		if answer.Code != http.StatusBadRequest {
			t.Fatalf("the registration answered %d %s, want the 400 of its reserved session id", answer.Code, answer.Body)
		}
	}
	heap := func() int64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int64(stats.HeapAlloc)
	}
	blocked, release := sink.holdNext()
	register(padded)
	testwait.Receive(t, "the first registration record's write to wait in the sink", blocked)
	before := heap()
	const each = 8
	for range each {
		register(long)
		register(padded)
	}
	// Kept whole, what the registrations supplied would hold at least a megabyte for each of them:
	// the megabyte of spaces each trimmed session id was cut out of.
	if grown := heap() - before; grown > 4*megabyte {
		t.Fatalf("while %d registration records wait in the queue the heap grew %d bytes, want a few records' worth, under %d", 2*each, grown, 4*megabyte)
	}
	release()
	// Bytes returns once the Log's writer has written its queue, the records among it.
	lines.Bytes()
	records := censusRecordsOf(t, sink.String())
	if len(records) != 1+2*each {
		t.Fatalf("the registrations wrote %d census records, want %d", len(records), 1+2*each)
	}
	for i, record := range records {
		want := map[string]any{"session_id": paddedKept, "plugin": "pi-envoy", "plugin_version": "1.2.3"}
		if i%2 == 1 {
			want = map[string]any{"session_id": longKept, "plugin": strings.Repeat("p", censusSuppliedBytes), "plugin_version": strings.Repeat("v", censusSuppliedBytes)}
		}
		for key, value := range want {
			if record[key] != value {
				t.Fatalf("record %d's %s is %.80q (%d bytes), want %.80q (%d bytes)", i+1, key, record[key], len(fmt.Sprint(record[key])), value, len(fmt.Sprint(value)))
			}
		}
	}
}

// exitCopyEnv marks the copy of this test binary that TestAnExitAfterTheLogsStartWritesWhatWasQueued
// starts, which queues census records and exits through exitListener with exitCopyCode.
const (
	exitCopyEnv  = "ENVOY_LISTENER_EXIT_COPY"
	exitCopyCode = 3
)

// slowSink writes each write to w after pause, as a standard error that takes its lines slowly.
type slowSink struct {
	w     io.Writer
	pause time.Duration
}

func (s slowSink) Write(p []byte) (int, error) {
	time.Sleep(s.pause)
	return s.w.Write(p)
}

// An exit after the Log's start writes what was queued before it (exitListener): a copy of this
// test binary installs a Log, queues three process records and the stopping record for a standard
// error that takes each write 100 ms after it is given, and exits through exitListener. The copy
// ends with exitListener's code, and its standard error holds all four records, numbered from 1,
// the stopping record last, where os.Exit alone would end it with them still queued.
func TestAnExitAfterTheLogsStartWritesWhatWasQueued(t *testing.T) {
	t.Parallel()
	if os.Getenv(exitCopyEnv) != "" {
		// The copy runs this test alone, so the Log it installs is no other test's.
		eventlinetest.Install(t, eventline.Listener, "exit-copy", time.Hour)
		c := newCensusRecords(logging.NewWithWriter("exit-copy", slowSink{w: os.Stderr, pause: 100 * time.Millisecond}), metrics.NewProcessIdentity(), "exit-copy", time.Hour)
		for range 3 {
			c.write(censusRecordProcess)
		}
		c.stopping(nil, nil)
		exitListener(exitCopyCode)
		t.Fatal("exitListener returned")
	}
	// The copy runs for about half a second, its four slow writes, so a minute only guards
	// against a hang.
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], time.Minute, "^TestAnExitAfterTheLogsStartWritesWhatWasQueued$", exitCopyEnv+"=1")
	var exited *exec.ExitError
	if !errors.As(err, &exited) || exited.ExitCode() != exitCopyCode {
		t.Fatalf("the copy ended %v, want exit status %d from exitListener\nstdout:\n%s\nstderr:\n%s", err, exitCopyCode, stdout, stderr)
	}
	records := censusRecordsOf(t, stderr)
	if seqs := censusRecordSeqs(records); !slices.Equal(seqs, []uint64{1, 2, 3, 4}) || records[3]["kind"] != censusRecordStopping {
		t.Fatalf("the copy's standard error holds the records %v, want 1 to 4, the stopping record last:\n%s", seqs, stderr)
	}
}

// The stopping record names whether Shutdown returned with no error and whether the listener
// serves relay sockets, and on an edge listener how many its sockets hold open, a socket admitted
// and still in its upgrade among them.
func TestTheStoppingRecordNamesShutdownAndTheOpenRelaySockets(t *testing.T) {
	t.Parallel()
	logger := logging.NewWithWriter("census-records", io.Discard)
	edge := func(open int) *relaySockets {
		sockets := newRelaySockets(nil, nil, logger)
		for i := range open {
			if status, refusal := sockets.admit(&relaySocket{session: fmt.Sprintf("ses_stopping_%d", i), admitted: ciphertoken.Caller{Person: "stopping@example.test"}}); status != 0 {
				t.Fatalf("admit socket %d: %d %s", i, status, refusal)
			}
		}
		return sockets
	}
	for _, row := range []struct {
		name        string
		shutdownErr error
		sockets     *relaySockets
		want        map[string]any
	}{
		{"a listener that serves no relay sockets", nil, nil,
			map[string]any{"shutdown_completed": true, "serves_relay_sockets": false}},
		{"an edge listener whose Shutdown did not complete", context.DeadlineExceeded, edge(0),
			map[string]any{"shutdown_completed": false, "serves_relay_sockets": true, "relay_sockets_open": float64(0)}},
		{"an edge listener with two sockets open", nil, edge(2),
			map[string]any{"shutdown_completed": true, "serves_relay_sockets": true, "relay_sockets_open": float64(2)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := &cmdtest.LockedBuffer{}
			c := newCensusRecords(logging.NewWithWriter("census-records", logs), metrics.NewProcessIdentity(), "census-records-replica", time.Hour)
			c.stopping(row.shutdownErr, row.sockets)
			records := censusRecordsOf(t, logs.String())
			if len(records) != 1 || records[0]["kind"] != censusRecordStopping {
				t.Fatalf("the stop wrote the census records %v, want the stopping record alone", records)
			}
			got := maps.Clone(records[0])
			for _, key := range []string{"kind", "record_seq", "replica", "lifetime_id", "lifetime_start", "time", "level", "msg", "machine_id", "ts"} {
				delete(got, key)
			}
			if !maps.EqualFunc(got, row.want, func(a, b any) bool { return a == b }) {
				t.Fatalf("the stopping record names %v, want %v", got, row.want)
			}
		})
	}
}
