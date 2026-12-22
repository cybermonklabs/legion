package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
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

// censusRecordRead is one read of a process's census record series: the highest record sequence
// number it issued, and the lifetime id and start (Unix seconds) served in the same cut.
type censusRecordRead struct {
	sequence uint64
	lifetime string
	start    float64
}

// censusRecordSeriesNames are the census records' sequence (registerCensusRecordSequence) and the
// process lifetime it is read with (metrics.RegisterProcessLifetime).
var censusRecordSeriesNames = []string{censusRecordSequenceMetric, metrics.LifetimeIDMetric, metrics.LifetimeStartMetric}

// censusRecordReadOf reads the census record series of one /metrics text, which must serve them.
func censusRecordReadOf(t *testing.T, text string) censusRecordRead {
	t.Helper()
	read, ok := parseCensusRecordRead(text)
	if !ok {
		t.Fatalf("the metrics do not serve the census record series whole:\n%s", text)
	}
	return read
}

// parseCensusRecordRead reads the census record series of one /metrics text, and reports whether
// it serves the sequence, the lifetime's start and each part of its id.
func parseCensusRecordRead(text string) (censusRecordRead, bool) {
	samples := map[string]string{}
	for line := range strings.Lines(text) {
		if series, value, ok := strings.Cut(strings.TrimSpace(line), " "); ok && !strings.HasPrefix(series, "#") {
			samples[series] = value
		}
	}
	var read censusRecordRead
	sequence, err := strconv.ParseUint(samples[censusRecordSequenceMetric], 10, 64)
	if err != nil {
		return read, false
	}
	start, err := strconv.ParseFloat(samples[metrics.LifetimeStartMetric], 64)
	if err != nil {
		return read, false
	}
	var lifetime strings.Builder
	for _, part := range metrics.LifetimeParts {
		value, err := strconv.ParseUint(samples[metrics.LifetimeIDMetric+`{part="`+part+`"}`], 10, 32)
		if err != nil {
			return read, false
		}
		fmt.Fprintf(&lifetime, "%08x", value)
	}
	return censusRecordRead{sequence: sequence, lifetime: lifetime.String(), start: start}, true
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
// the log sink, the process's served number already equals that record's number, one above the
// last record written, read with no lock the writer holds; the record then carries it. A panic
// that unwinds through the registration wrapper is not recovered there, is recorded uncommitted
// with no status, and leaves the pending count it joined first.
func TestTheRecordSequenceIsIssuedBeforeTheRecordIsWritten(t *testing.T) {
	t.Parallel()
	t.Run("a held record's number is served before it is written", func(t *testing.T) {
		t.Parallel()
		sink := &heldSink{}
		c := newTestCensusRecords(t, sink)
		met := metrics.New()
		metrics.RegisterProcessLifetime(met, c.process)
		registerCensusRecordSequence(met, c.process)
		served := func() float64 {
			read := censusRecordReadOf(t, string(met.Text(censusRecordSeriesNames...)))
			if stamp := c.process.Snapshot(); read.lifetime != stamp.Lifetime() || math.Abs(read.start-float64(stamp.Start().UnixNano())/1e9) > 1e-6 {
				t.Fatalf("the registry serves the lifetime %s started at %v, want the process's %s started %s", read.lifetime, read.start, stamp.Lifetime(), stamp.Start())
			}
			return float64(read.sequence)
		}
		if got := served(); got != 0 {
			t.Fatalf("before any record the served number is %v, want 0", got)
		}
		c.write(censusRecordProcess, false)
		if got := served(); got != 1 {
			t.Fatalf("after the first record the served number is %v, want 1", got)
		}
		blocked, release := sink.holdNext()
		written := make(chan struct{})
		go func() {
			defer close(written)
			c.write(censusRecordProcess, false)
		}()
		testwait.Receive(t, "the second record's write to wait in the sink", blocked)
		if got := served(); got != 2 {
			t.Fatalf("while the second record's write is held the served number is %v, want its number 2", got)
		}
		if kept := censusRecordSeqs(censusRecordsOf(t, sink.String())); len(kept) != 1 || kept[0] != 1 {
			t.Fatalf("while the second record's write is held the sink holds the records %v, want only 1", kept)
		}
		release()
		testwait.Receive(t, "the held record's write to end", written)
		if kept := censusRecordSeqs(censusRecordsOf(t, sink.String())); len(kept) != 2 || kept[1] != 2 {
			t.Fatalf("after the release the sink holds the records %v, want 1 and 2", kept)
		}
		if got := served(); got != 2 {
			t.Fatalf("at the quiet cut after both records the served number is %v, want the last record's 2", got)
		}
	})
	t.Run("a panic unwinding through the wrapper leaves the pending count", func(t *testing.T) {
		t.Parallel()
		logs := &cmdtest.LockedBuffer{}
		c := newTestCensusRecords(t, logs)
		var during int64
		handler := c.registrationRoute(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			during = c.pending.Load()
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
		if during != 1 {
			t.Fatalf("while the handler ran the pending count was %d, want 1: the wrapper joins before the handler", during)
		}
		if got := c.pending.Load(); got != 0 {
			t.Fatalf("after the panic unwound the pending count is %d, want 0", got)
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
			want: map[string]any{"committed": false, "body": censusBodyDecoded, "session_id": sessionID, "plugin": "pi-envoy", "plugin_version": "1.2.3", "client_instance_id_empty": true}},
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
				if got := c.pending.Load(); got != 0 {
					t.Fatalf("wrapped %t: after the request the pending count is %d, want 0", wrapped, got)
				}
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
			for _, key := range []string{"status", "session_id", "plugin", "plugin_version", "client_instance_id_empty"} {
				if _, wanted := row.want[key]; !wanted && record[key] != nil {
					t.Fatalf("the record holds %s, want none: %v", key, record)
				}
			}
		})
	}
}
