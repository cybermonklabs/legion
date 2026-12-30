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
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/eventline/eventlinetest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const censusLifetime = "00000000000000000000000000000001"

func newTestCensusRecords(t *testing.T, w io.Writer) *censusRecords {
	t.Helper()
	logger := logging.NewWithWriter("census-records", w)
	c := newCensusRecords(logger, censusLifetime, time.Now(), "census-records-replica", time.Hour)
	t.Cleanup(func() {
		close(c.stop)
		<-c.ticked
	})
	return c
}

const (
	panicDecoded  = "decoded"
	panicAnswered = "answered"
)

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

func censusRecordSeqs(records []map[string]any) []uint64 {
	seqs := make([]uint64, 0, len(records))
	for _, record := range records {
		seq, _ := record["record_seq"].(float64)
		seqs = append(seqs, uint64(seq))
	}
	return seqs
}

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
// the log sink, censusRecords.issued already counts that record's number, one above the last
// record written, read with no lock the writer holds; the record then carries it.
func TestTheRecordSequenceIsIssuedBeforeTheRecordIsWritten(t *testing.T) {
	t.Parallel()
	sink := &heldSink{}
	c := newTestCensusRecords(t, sink)
	issued := func() uint64 { return c.issued.Load() }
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
}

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

type registrationOutcome struct {
	status    int
	body      string
	clientErr string
	reused    bool
	panicLine string
}

var loopbackAddr = regexp.MustCompile(`127\.0\.0\.1:\d+`)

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
		name    string
		panicAt string
		request func(url string) *http.Request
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
					answer = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						writeToldAnswer(w, r, listenerwire.SubscribeResponse{}, nil)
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

// An answer that tells a session of lost messages reaches the client, and has its one record, before
// the listener notes the telling, a write that can wait for the message server.
func TestAnAnswerThatTellsOfALossArrivesBeforeItIsNoted(t *testing.T) {
	t.Parallel()
	logs := &cmdtest.LockedBuffer{}
	c := newTestCensusRecords(t, logs)
	arrived, noted := make(chan struct{}), make(chan struct{})
	var recorded string
	chain := startRegistrationChain(t, c, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		writeToldAnswer(w, r, listenerwire.SubscribeResponse{}, func() {
			select {
			case <-arrived:
				recorded = logs.String()
				close(noted)
			case <-r.Context().Done():
			}
		})
	}))
	client := &http.Client{Transport: &http.Transport{}, Timeout: 30 * time.Second}
	defer client.CloseIdleConnections()
	response, err := client.Post(chain.server.URL+subscribeRoute, "application/json", strings.NewReader("{}"))
	if err != nil {
		t.Fatalf("the answer did not arrive while the listener waits to note it: %v", err)
	}
	_, err = io.ReadAll(response.Body)
	_ = response.Body.Close()
	if err != nil {
		t.Fatalf("read the answer: %v", err)
	}
	close(arrived)
	testwait.Receive(t, "the listener to note that it told the session", noted)
	chain.server.Close()
	for when, written := range map[string]string{"while the listener notes the telling": recorded, "after its handler returned": logs.String()} {
		records := censusRecordsOf(t, written)
		if len(records) != 1 || records[0]["committed"] != true || records[0]["status"] != float64(http.StatusOK) {
			t.Errorf("%s the told answer has the census records %v, want one of a committed 200", when, records)
		}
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
		{"an API error", http.StatusConflict, listenerwire.APIError{Code: "interest_plan_conflict", Error: "the plan moved", Expected: []string{"topics"}}, "interest_plan_conflict", "topics"},
		{"an edge refusal", http.StatusForbidden, listenerwire.EdgeRefusal{Error: "not in the project", Reason: "not_in_project", Expected: []string{"project", "session_id"}}, "not_in_project", "project,session_id"},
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
			if len(records) != 1 || records[0]["status"] != float64(row.status) || records[0]["refusal_code"] != row.code || records[0]["refusal_fields"] != row.fields {
				t.Fatalf("the refused registration wrote the census records %v, want one naming status %d, the refusal code %v and the fields %v", records, row.status, row.code, row.fields)
			}
		})
	}
}

// A registration record names the refusals of an interest_order: the field of the 400 for one past
// the largest the listener takes, and the reason of the 409 for one below the order the session's
// row stores, each as the subscribe route writes it.
func TestARegistrationRecordNamesEachInterestOrderRefusal(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		stored, order uint64
		status        int
		code, fields  any
	}{
		{"an interest_order above 2^53-1", 0, 1 << 53, http.StatusBadRequest, nil, "interest_order"},
		{"an interest_order below the one the row stores", 2, 1, http.StatusConflict, listenerwire.InterestOrderSuperseded, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newInterestRig(t)
			logs := &cmdtest.LockedBuffer{}
			rig.deps.records = newTestCensusRecords(t, logs)
			route := rig.deps.records.registrationRoute(subscribeHandler(rig.deps, "test-machine", logging.NewWithWriter("census-order", io.Discard)))
			register := func(order uint64) *httptest.ResponseRecorder {
				request := httptest.NewRequest(http.MethodPost, subscribeRoute, strings.NewReader(marshalled(t, map[string]any{
					"session_id": interestSession, "self_subscribed": true, "topics": []string{},
					"delivery": map[string]any{"consumer": true, "epoch": "e"}, "interest_order": order,
				})))
				request.Header.Set("Content-Type", "application/json")
				recorder := httptest.NewRecorder()
				route.ServeHTTP(recorder, request)
				return recorder
			}
			if row.stored > 0 {
				if recorder := register(row.stored); recorder.Code != http.StatusOK {
					t.Fatalf("the registration at order %d answered %d %s, want 200", row.stored, recorder.Code, recorder.Body.String())
				}
			}
			if recorder := register(row.order); recorder.Code != row.status {
				t.Fatalf("the registration at order %d answered %d %s, want %d", row.order, recorder.Code, recorder.Body.String(), row.status)
			}
			records := censusRecordsOf(t, logs.String())
			if len(records) == 0 {
				t.Fatal("the registrations wrote no census record")
			}
			if last := records[len(records)-1]; last["status"] != float64(row.status) || last["refusal_code"] != row.code || last["refusal_fields"] != row.fields {
				t.Fatalf("the refused registration's census record is %v, want one naming status %d, the refusal code %v and the fields %v", last, row.status, row.code, row.fields)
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

// gorilla/websocket sends the 1009 of a frame past the read limit before the reader's call returns,
// so a write between the two fails; the reader still names the end in the closed record.
func TestAWriteAfterTheReadLimitsCloseLeavesTheClosedRecordToTheReader(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		write func(socket *relaySocket)
	}{
		{"a ping", func(socket *relaySocket) { socket.ping() }},
		{"a queued frame", func(socket *relaySocket) {
			socket.queue = []queuedFrame{{msg: &natsgo.Msg{Subject: "notifications.agent.ses_census_limit_write"}}}
			socket.wake <- struct{}{}
			socket.pump()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			upgraded := make(chan *websocket.Conn, 1)
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
				if err != nil {
					t.Errorf("upgrade the socket: %v", err)
					return
				}
				upgraded <- conn
			}))
			t.Cleanup(server.Close)
			client, _, err := websocket.DefaultDialer.DialContext(testwait.Context(t), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			if err != nil {
				t.Fatalf("dial the socket: %v", err)
			}
			t.Cleanup(func() { _ = client.Close() })
			conn := testwait.Receive(t, "the upgraded socket", upgraded)
			t.Cleanup(func() { _ = conn.Close() })
			conn.SetReadLimit(1)
			if err := client.WriteMessage(websocket.TextMessage, []byte("past the limit")); err != nil {
				t.Fatalf("send a frame past the read limit: %v", err)
			}
			if _, _, err := conn.ReadMessage(); !errors.Is(err, websocket.ErrReadLimit) {
				t.Fatalf("the read of a frame past the limit answered %v, want %v", err, websocket.ErrReadLimit)
			}

			logs := &cmdtest.LockedBuffer{}
			socket := &relaySocket{
				sockets: &relaySockets{records: newTestCensusRecords(t, logs), logger: logging.NewWithWriter("test", io.Discard), writeWait: relaySocketWriteWait, now: time.Now},
				conn:    conn, session: "ses_census_limit_write", caller: &relayCaller{},
				replies: map[string]time.Time{}, done: make(chan struct{}), pumped: make(chan struct{}), wake: make(chan struct{}, 1),
			}
			row.write(socket)
			testwait.Eventually(t, "the write to return", func() bool { return !socket.pinging.Load() })
			socket.endRecorded(0, "", websocket.CloseMessageTooBig)
			closed := slices.DeleteFunc(censusRecordsOf(t, logs.String()), func(record map[string]any) bool { return record["kind"] != censusRecordSocketClosed })
			if len(closed) != 1 || closed[0]["ended_by"] != censusSocketEndedByListener || closed[0]["code"] != float64(websocket.CloseMessageTooBig) {
				t.Fatalf("the closed records are %v, want one of the listener's end with code %d", closed, websocket.CloseMessageTooBig)
			}
		})
	}
}

// The stopping record comes after the process-record ticker and waits for no output: with the
// process's Log installed and its writer held in process record 1's write, the stop ends the
// ticker, queues the stopping record behind the records the ticker queued, on the latest number,
// and returns with nothing written. The exit's drain (eventline.StopBy, with the deadline the
// stop's budget sets, as shutdownListener takes it) then writes every record once the output takes
// them again, the stopping record last.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log.
func TestTheStoppingRecordFollowsAProcessRecordInProgress(t *testing.T) {
	eventlinetest.Install(t, eventline.Listener, "census-stopping", time.Hour)
	sink := &heldSink{}
	blocked, release := sink.holdNext()
	c := newCensusRecords(logging.NewWithWriter("census-records", sink), censusLifetime, time.Now(), "census-records-replica", 10*time.Millisecond)
	testwait.Receive(t, "a process record's write to wait in the sink", blocked)
	deadline := time.Now().Add(listenerStopBudget())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		c.stopping(nil, nil)
	}()
	testwait.Receive(t, "the stop, while the sink holds process record 1's write", stopped)
	issued := c.issued.Load()
	if written := censusRecordsOf(t, sink.String()); len(written) != 0 {
		t.Fatalf("the stop returned while the sink held process record 1's write, with %v written, want none", written)
	}
	release()
	eventline.StopBy(deadline)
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
}

// What a registration queues for the process's Log, and its trimmed session id wherever the
// listener keeps it, hold none of the memory its body was decoded into: its census record keeps at
// most censusSuppliedBytes of each string its client supplies, cut at a character boundary, and its
// trimmed session id is a string of its own in its session start line and in every registry that
// holds the session. With the process's Log installed and its output held, so the records and
// lines wait in its queue, registrations whose session id, plugin and version run to a megabyte
// each, which the route refuses for their reserved session id after it noted the body, and
// registrations it accepts whose session id is trimmed out of spaces that bring the body near its
// limit grow the heap by less than the queue's byte bound while they wait, where keeping what they
// supplied would hold megabytes for each. Once the output takes them again each record names the
// cut strings and each start line the trimmed session id.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log, and the test reads the heap, which tests beside it would grow.
func TestARegistrationKeepsNoneOfTheMemoryItsBodyWasDecodedInto(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "census-supplied", time.Hour)
	sink := &heldSink{}
	c := newTestCensusRecords(t, sink)
	registry, sessions := setupSessionsTest(t, nil, nil)
	deps := onStillClock(&listenerDeps{records: c, registry: registry, sessions: sessions, consumers: setupSessionConsumers(t, nil)}, clocktest.New(time.Now()))
	route := c.registrationRoute(subscribeHandler(deps, "census-supplied", logging.NewWithWriter("census-supplied", io.Discard)))
	const megabyte, queueBytes = 1 << 20, 4 << 20
	longKept := contracts.TaskSubagentPrefix + strings.Repeat("s", censusSuppliedBytes-len(contracts.TaskSubagentPrefix)-1)
	long := marshalled(t, map[string]string{
		"session_id": longKept + "é" + strings.Repeat("s", megabyte), "plugin": strings.Repeat("p", megabyte), "plugin_version": strings.Repeat("v", megabyte),
	})
	paddedID := func(i int) string { return fmt.Sprintf("ses_census_padded_%02d", i) }
	padded := func(i int) string {
		return marshalled(t, map[string]any{
			"session_id": paddedID(i) + strings.Repeat(" ", apiBodyLimit-4<<10), "topics": []string{}, "self_subscribed": true,
			"delivery": map[string]any{"consumer": true, "epoch": "e"}, "plugin": "pi-envoy", "plugin_version": "1.2.3",
		})
	}
	register := func(body string, want int) {
		request := httptest.NewRequest(http.MethodPost, subscribeRoute, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		answer := httptest.NewRecorder()
		route.ServeHTTP(answer, request)
		if answer.Code != want {
			t.Fatalf("the registration answered %d %.400s, want %d", answer.Code, answer.Body, want)
		}
	}
	heap := func() int64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int64(stats.HeapAlloc)
	}
	blocked, release := sink.holdNext()
	register(long, http.StatusBadRequest)
	testwait.Receive(t, "the first registration record's write to wait in the sink", blocked)
	before := heap()
	const each = 8
	for i := range each {
		register(padded(i), http.StatusOK)
		register(long, http.StatusBadRequest)
	}
	if grown := heap() - before; grown > queueBytes {
		t.Fatalf("while %d registration records and %d session start lines wait in the queue the heap grew %d bytes, want under the queue's bound, %d", 2*each, each, grown, queueBytes)
	}
	release()
	var started []string
	for _, entry := range lines.Entries(t) {
		if entry["event"] == "envoy.session_start" {
			started = append(started, fmt.Sprint(entry["session"]))
		}
	}
	var wantStarted []string
	for i := range each {
		wantStarted = append(wantStarted, paddedID(i))
	}
	if !slices.Equal(started, wantStarted) {
		t.Fatalf("the accepted registrations wrote session start lines for %.200q, want %q", started, wantStarted)
	}
	records := censusRecordsOf(t, sink.String())
	if len(records) != 1+2*each {
		t.Fatalf("the registrations wrote %d census records, want %d", len(records), 1+2*each)
	}
	for i, record := range records {
		want := map[string]any{"session_id": longKept, "plugin": strings.Repeat("p", censusSuppliedBytes), "plugin_version": strings.Repeat("v", censusSuppliedBytes)}
		if i%2 == 1 {
			want = map[string]any{"session_id": paddedID(i / 2), "plugin": "pi-envoy", "plugin_version": "1.2.3"}
		}
		for key, value := range want {
			if record[key] != value {
				t.Fatalf("record %d's %s is %.80q (%d bytes), want %.80q (%d bytes)", i+1, key, record[key], len(fmt.Sprint(record[key])), value, len(fmt.Sprint(value)))
			}
		}
	}
}

// A relay socket's census records keep none of the memory of the request that opened it: with the
// process's Log installed and its writer held, so the records wait in its queue, sockets that a
// client opens on a path whose query brings the request line near the server's limit, and closes,
// grow the heap by less than the queue's byte bound while their records wait, where records
// holding the session the path names, a slice of that request line, would hold the line for each.
// Once the writer is released each socket's opened and closed records name the session.
//
//nolint:paralleltest // eventlinetest.Install replaces the process's Log, and the test reads the heap, which tests beside it would grow.
func TestARelaySocketsRecordsKeepNoneOfTheMemoryOfItsRequest(t *testing.T) {
	lines := eventlinetest.Install(t, eventline.Listener, "census-socket-request", time.Hour)
	rig := newRelaySocketRig(t)
	logs := &cmdtest.LockedBuffer{}
	rig.sockets.records = newTestCensusRecords(t, logs)
	const session, sockets, queueBytes = "ses_census_socket_request", 16, 4 << 20
	padding := "pad=" + strings.Repeat("p", http.DefaultMaxHeaderBytes-16<<10)
	token := "access-token-of-" + session
	rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, relaySocketProject))
	openAndClose := func() {
		t.Helper()
		dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 5 * time.Second}
		conn, response, err := dialer.Dial("ws"+strings.TrimPrefix(rig.server.URL, "http")+relaySocketPath(session)+"?"+padding, rig.upgradeHeader(t, session, token))
		if err != nil {
			t.Fatalf("open the relay socket of %s with a padded query: %v (%s)", session, err, describeUpgrade(response))
		}
		client := startRelaySocketClient(t, conn)
		client.writeMu.Lock()
		err = conn.WriteControl(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, "the client closes"), time.Now().Add(5*time.Second))
		client.writeMu.Unlock()
		if err != nil {
			t.Fatalf("close the socket: %v", err)
		}
		client.closeCode(10 * time.Second)
		testwait.Until(t, "the closed socket's place to be given back, after its closed record", func() (int, bool) {
			open := rig.sockets.openCount()
			return open, open == 0
		})
	}
	heap := func() int64 {
		runtime.GC()
		var stats runtime.MemStats
		runtime.ReadMemStats(&stats)
		return int64(stats.HeapAlloc)
	}
	release, held := make(chan struct{}), make(chan struct{})
	releaseHold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseHold)
	eventline.HoldWriter(release, func() { close(held) })
	testwait.Receive(t, "the Log's writer to reach the hold", held)
	before := heap()
	for range sockets {
		openAndClose()
	}
	if grown := heap() - before; grown > queueBytes {
		t.Fatalf("while the records of %d sockets opened with a padded query wait in the queue the heap grew %d bytes, want under the queue's bound, %d", sockets, grown, queueBytes)
	}
	releaseHold()
	lines.Bytes()
	records := censusRecordsOf(t, logs.String())
	if len(records) != 2*sockets {
		t.Fatalf("the sockets wrote %d census records, want an opened and a closed record for each of %d: %v", len(records), sockets, records)
	}
	for i, record := range records {
		kind := censusRecordSocketOpened
		if i%2 == 1 {
			kind = censusRecordSocketClosed
		}
		if record["kind"] != kind || record["session_id"] != session || record["pairing"] != records[i-i%2]["pairing"] {
			t.Fatalf("record %d is %.300v, want the %s record of %s, of the pairing its socket was opened under", i+1, record, kind, session)
		}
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
			c := newCensusRecords(logging.NewWithWriter("census-records", logs), censusLifetime, time.Now(), "census-records-replica", time.Hour)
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
