package clitest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/rogpeppe/go-internal/testscript"
	"github.com/sjawhar/envoy/internal/testport"
)

// Scripts runs testscript scenarios against a built binary, exposed as $CLI_BINARY.
// Each scenario starts with an empty environment except PATH=/usr/bin:/bin, and with HOME,
// TMPDIR and the XDG directories as new directories; the scenario fails if HOME or an XDG
// directory holds anything at its end. A scenario uses fake-start NAME ENV [unix|loopback],
// fake-route NAME METHOD PATH FILE, fake-expect NAME FILE and fake-idle NAME. fake-start
// serves on a loopback address, on a Unix socket with unix, or on 127.0.0.1 with loopback.
// Route files contain an array of FakeAnswer values; the last answer repeats. An expectation
// file contains an array of FakeRequest values. fake-refuse NAME N closes the next N connections
// before the fake reads a byte; fake-count NAME METHOD PATH N counts the requests to a route;
// fake-contacts NAME MIN [MAX] bounds the connections the fake accepted, refused ones included,
// and first waits up to 2 s for MIN, since a program can exit before the fake accepts its last
// connection;
// fake-contact-gaps NAME MINMS MAXMS [mean|FIRST] bounds each gap between two accepted
// connections, their mean, or each gap among the first FIRST of them (at least 2);
// fake-request-gaps NAME METHOD PATH MINMS MAXMS bounds each gap between two requests
// to a route; dial-gaps FILE KIND MINMS MAXMS [FIRST] bounds each gap between two dials of KIND
// that the program under test logged to FILE (lines "KIND UNIXNANO", the times at which the
// program started each dial), or each gap among the first FIRST of them (at least 2); fake-field NAME METHOD PATH POINTER INDEX REGEX matches the JSON Pointer of the
// INDEXth request body to a route (from 1) with REGEX, and fake-field NAME METHOD PATH POINTER
// same|distinct says that every request to the route holds the same value there, or each its own;
// ! fake-field NAME METHOD PATH POINTER INDEX says that the INDEXth request body holds no value
// there. fake-mark NAME marks the requests and connections the fake has recorded so far: fake-idle
// then says that no connection came after the mark. fake-fed NAME FILE [METHOD PATH]... says that
// each request since the mark (or since the last fake-fed) fed part of FILE (stdout and
// stderr name the last command's output): its answer holds a JSON string of 3 or more characters,
// or a number of 3 or more characters, that FILE holds, or its answer holds no such value at all
// (an empty body, {} or []). A request the fake answered with no route, or dropped, fed nothing.
// fake-fed fails, with UNKNOWN, when the fake recorded no request since the mark; fake-idle is the
// command for a run that should make none. METHOD PATH pairs after FILE name routes whose requests
// are not held to FILE, because the spec asks for them for another reason (a scenario says which
// reason); a run whose every request is to such a route fails, with UNKNOWN.
// Commands in params.Cmds are kept beside these.
func Scripts(t *testing.T, binary string, params testscript.Params) {
	t.Helper()
	params, err := ScriptParams(binary, params)
	if err != nil {
		t.Fatal(err)
	}
	testscript.Run(t, params)
}

// ScriptParams returns the parameters Scripts runs, for a caller that runs them with testscript.RunT.
func ScriptParams(binary string, params testscript.Params) (testscript.Params, error) {
	path, err := filepath.Abs(binary)
	if err != nil {
		return params, err
	}
	setup := params.Setup
	params.Setup = func(env *testscript.Env) error {
		env.Vars = nil
		env.Setenv("WORK", env.WorkDir)
		env.Setenv("PATH", "/usr/bin:/bin")
		env.Setenv("CLI_BINARY", path)
		for _, name := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME", "XDG_RUNTIME_DIR", "TMPDIR"} {
			dir := filepath.Join(env.WorkDir, name)
			if err := os.Mkdir(dir, 0o700); err != nil {
				return err
			}
			env.Setenv(name, dir)
			if name != "TMPDIR" {
				env.Defer(func() {
					files, err := os.ReadDir(dir)
					if err != nil || len(files) != 0 {
						env.T().Fatal("expected empty "+name, files, err)
					}
				})
			}
		}
		env.Values[fixturesKey{}] = map[string]*FakeServer{}
		if setup != nil {
			return setup(env)
		}
		return nil
	}
	cmds := map[string]func(*testscript.TestScript, bool, []string){}
	for name, cmd := range params.Cmds {
		cmds[name] = cmd
	}
	cmds["fake-start"] = fakeStart
	cmds["fake-route"] = fakeRoute
	cmds["fake-expect"] = fakeExpect
	cmds["fake-idle"] = fakeIdle
	cmds["fake-refuse"] = fakeRefuse
	cmds["fake-count"] = fakeCount
	cmds["fake-contacts"] = fakeContacts
	cmds["fake-contact-gaps"] = fakeContactGaps
	cmds["fake-request-gaps"] = fakeRequestGaps
	cmds["dial-gaps"] = dialGaps
	cmds["fake-field"] = fakeField
	cmds["fake-mark"] = fakeMark
	cmds["fake-fed"] = fakeFed
	params.Cmds = cmds
	return params, nil
}

type fixturesKey struct{}

// FakeAnswer describes a response. BodyFile names a file relative to the scenario directory.
// Delay holds the answer for a Go duration. Drop closes the connection after the server
// records the request, without an answer.
type FakeAnswer struct {
	Status   int         `json:"status"`
	Headers  http.Header `json:"headers"`
	BodyFile string      `json:"body_file"`
	Body     []byte      `json:"-"`
	Delay    string      `json:"delay"`
	Drop     bool        `json:"drop"`
}

// FakeRequest records one request. A scripted expectation can choose header names and test
// Authorization presence without copying the value. Query and Body are compared as data.
type FakeRequest struct {
	Method        string          `json:"method"`
	Path          string          `json:"path"`
	Query         url.Values      `json:"query"`
	Headers       http.Header     `json:"headers"`
	Authorization *bool           `json:"authorization"`
	Body          json.RawMessage `json:"body"`
}

// FakeServer records every HTTP request and serves caller-defined responses over TCP or Unix.
type FakeServer struct {
	Endpoint string
	mu       sync.Mutex
	server   *http.Server
	routes   map[string][]FakeAnswer
	requests []FakeRequest
	answered [][]byte
	fed      int
	idleFrom int
	arrived  []time.Time
	contacts int
	accepted []time.Time
	refuse   int
}

type countingListener struct {
	net.Listener
	fake *FakeServer
}

func (l countingListener) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		l.fake.mu.Lock()
		l.fake.contacts++
		l.fake.accepted = append(l.fake.accepted, time.Now())
		refused := l.fake.refuse > 0
		if refused {
			l.fake.refuse--
		}
		l.fake.mu.Unlock()
		if !refused {
			return conn, nil
		}
		_ = conn.Close()
	}
}

// NewFakeServer starts a loopback HTTP server, or an HTTP server on the given Unix socket path.
func NewFakeServer(socket string) (*FakeServer, error) {
	var listener net.Listener
	var err error
	if socket == "" {
		listener, err = testport.ListenLoopback()
	} else {
		listener, err = net.Listen("unix", socket)
	}
	if err != nil {
		return nil, err
	}
	if socket == "" {
		return newFakeServer(listener, "http://"+listener.Addr().String()), nil
	}
	return newFakeServer(listener, socket), nil
}

func newFakeServer(listener net.Listener, endpoint string) *FakeServer {
	fake := &FakeServer{Endpoint: endpoint, routes: map[string][]FakeAnswer{}}
	fake.server = &http.Server{Handler: http.HandlerFunc(fake.serve)}
	go func() { _ = fake.server.Serve(countingListener{listener, fake}) }()
	return fake
}

// Close shuts down the fixture.
func (s *FakeServer) Close() error { return s.server.Close() }

// Route sets the responses for a method and escaped path. A single answer serves each matching request.
func (s *FakeServer) Route(method, path string, answers ...FakeAnswer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.routes[method+" "+path] = slices.Clone(answers)
}

// Contacts returns the number of connections the fixture has accepted.
func (s *FakeServer) Contacts() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.contacts
}

// Requests returns the recorded requests in the order the fixture received their bodies.
func (s *FakeServer) Requests() []FakeRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.requests)
}

func (s *FakeServer) serve(w http.ResponseWriter, req *http.Request) {
	body, err := io.ReadAll(req.Body)
	if err != nil {
		http.Error(w, "could not read fake request", http.StatusBadRequest)
		return
	}
	auth := req.Header.Get("Authorization") != ""
	path := req.URL.EscapedPath()
	key := req.Method + " " + path
	s.mu.Lock()
	s.requests = append(s.requests, FakeRequest{req.Method, path, req.URL.Query(), req.Header.Clone(), &auth, body})
	s.answered = append(s.answered, nil)
	s.arrived = append(s.arrived, time.Now())
	answers := s.routes[key]
	if len(answers) == 0 {
		s.mu.Unlock()
		http.Error(w, "no fake answer for this route", http.StatusNotFound)
		return
	}
	answer := answers[0]
	if len(answers) > 1 {
		s.routes[key] = answers[1:]
	}
	if !answer.Drop {
		s.answered[len(s.answered)-1] = append([]byte{}, answer.Body...)
	}
	s.mu.Unlock()
	if answer.Delay != "" {
		delay, err := time.ParseDuration(answer.Delay)
		if err != nil {
			http.Error(w, "invalid fake response delay", http.StatusInternalServerError)
			return
		}
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-req.Context().Done():
			return
		case <-timer.C:
		}
	}
	if answer.Drop {
		if conn, _, err := http.NewResponseController(w).Hijack(); err == nil {
			_ = conn.Close()
		}
		return
	}
	for name, values := range answer.Headers {
		for _, value := range values {
			w.Header().Add(name, value)
		}
	}
	if answer.Status != 0 {
		w.WriteHeader(answer.Status)
	}
	_, _ = w.Write(answer.Body)
}

func fakeStart(ts *testscript.TestScript, neg bool, args []string) {
	form := ""
	if len(args) == 3 {
		form = args[2]
	}
	if neg || len(args) < 2 || len(args) > 3 || len(args) == 3 && form != "unix" && form != "loopback" {
		ts.Fatalf("use fake-start NAME ENV [unix|loopback]")
	}
	fixtures := ts.Value(fixturesKey{}).(map[string]*FakeServer)
	if fixtures[args[0]] != nil {
		ts.Fatalf("fixture %q already started", args[0])
	}
	var fake *FakeServer
	switch form {
	case "unix":
		dir, err := os.MkdirTemp("", "clitest-socket-")
		ts.Check(err)
		ts.Defer(func() { _ = os.RemoveAll(dir) })
		fake, err = NewFakeServer(filepath.Join(dir, "server.sock"))
		ts.Check(err)
	case "loopback":
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		ts.Check(err)
		fake = newFakeServer(listener, "http://"+listener.Addr().String())
	default:
		var err error
		fake, err = NewFakeServer("")
		ts.Check(err)
	}
	ts.Defer(func() { _ = fake.Close() })
	fixtures[args[0]] = fake
	ts.Setenv(args[1], fake.Endpoint)
}

func fixture(ts *testscript.TestScript, name string) *FakeServer {
	fake := ts.Value(fixturesKey{}).(map[string]*FakeServer)[name]
	if fake == nil {
		ts.Fatalf("fixture %q has not started", name)
	}
	return fake
}

func fakeRoute(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 4 {
		ts.Fatalf("use fake-route NAME METHOD PATH FILE")
	}
	var answers []FakeAnswer
	readFixture(ts, args[3], &answers)
	if len(answers) == 0 {
		ts.Fatalf("expected at least one answer in %q", args[3])
	}
	for index, answer := range answers {
		if answer.BodyFile != "" {
			body, err := os.ReadFile(ts.MkAbs(answer.BodyFile))
			ts.Check(err)
			answers[index].Body = body
		}
	}
	fixture(ts, args[0]).Route(args[1], args[2], answers...)
}

func fakeExpect(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) != 2 {
		ts.Fatalf("use fake-expect NAME FILE")
	}
	var want []FakeRequest
	readFixture(ts, args[1], &want)
	err := compareRequests(fixture(ts, args[0]).Requests(), want)
	if (err != nil) != neg {
		ts.Fatalf("fake-expect %s: %v", args[0], err)
	}
}

func fakeIdle(ts *testscript.TestScript, neg bool, args []string) {
	if len(args) != 1 {
		ts.Fatalf("use fake-idle NAME")
	}
	fake := fixture(ts, args[0])
	fake.mu.Lock()
	defer fake.mu.Unlock()
	if (fake.contacts != fake.idleFrom) != neg {
		ts.Fatalf("fake-idle %s: %d connections, %d requests (%d connections before the mark)", args[0], fake.contacts, len(fake.requests), fake.idleFrom)
	}
}

func fakeMark(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 1 {
		ts.Fatalf("use fake-mark NAME")
	}
	fake := fixture(ts, args[0])
	fake.mu.Lock()
	defer fake.mu.Unlock()
	fake.fed = len(fake.requests)
	fake.idleFrom = fake.contacts
}

func fakeFed(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 || len(args)%2 != 0 {
		ts.Fatalf("use fake-fed NAME FILE [METHOD PATH]...")
	}
	exempt := map[string]bool{}
	for i := 2; i < len(args); i += 2 {
		exempt[args[i]+" "+args[i+1]] = true
	}
	output := ts.ReadFile(args[1])
	fake := fixture(ts, args[0])
	fake.mu.Lock()
	requests := slices.Clone(fake.requests[fake.fed:])
	answered := slices.Clone(fake.answered[fake.fed:])
	first := fake.fed
	fake.fed = len(fake.requests)
	fake.mu.Unlock()
	if len(requests) == 0 {
		ts.Fatalf("fake-fed %s: no request since the mark, so none is held to %s: UNKNOWN (use fake-idle for a run that makes none)", args[0], args[1])
	}
	held := 0
	for i, request := range requests {
		if exempt[request.Method+" "+request.Path] {
			continue
		}
		held++
		if err := fedBy(answered[i], output); err != nil {
			ts.Fatalf("fake-fed %s: request %d, %s %s, fed no part of %s: %v", args[0], first+i+1, request.Method, request.Path, args[1], err)
		}
	}
	if held == 0 {
		ts.Fatalf("fake-fed %s: each of the %d requests since the mark is to a route the command leaves out, so none is held to %s: UNKNOWN", args[0], len(requests), args[1])
	}
}

func fedBy(answer []byte, output string) error {
	if answer == nil {
		return errors.New("the fake gave it no answer (no route, or a drop)")
	}
	values := answerValues(answer)
	if len(values) == 0 {
		return nil
	}
	for _, value := range values {
		if strings.Contains(output, value) {
			return nil
		}
	}
	return fmt.Errorf("the output holds none of the %d values of its answer %q", len(values), cut(string(answer)))
}

func answerValues(answer []byte) []string {
	decoder := json.NewDecoder(bytes.NewReader(answer))
	decoder.UseNumber()
	var doc any
	if err := decoder.Decode(&doc); err != nil {
		if text := strings.TrimSpace(string(answer)); len(text) >= 3 {
			return []string{text}
		}
		return nil
	}
	var values []string
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for _, item := range v {
				walk(item)
			}
		case []any:
			for _, item := range v {
				walk(item)
			}
		case string:
			if len(v) >= 3 {
				values = append(values, v)
				if quoted, err := json.Marshal(v); err == nil && string(quoted[1:len(quoted)-1]) != v {
					values = append(values, string(quoted[1:len(quoted)-1]))
				}
			}
		case json.Number:
			if len(v) >= 3 {
				values = append(values, v.String())
			}
		}
	}
	walk(doc)
	return values
}

func fakeRefuse(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 2 {
		ts.Fatalf("use fake-refuse NAME N")
	}
	n, err := strconv.Atoi(args[1])
	ts.Check(err)
	fake := fixture(ts, args[0])
	fake.mu.Lock()
	fake.refuse = n
	fake.mu.Unlock()
}

func fakeCount(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 4 {
		ts.Fatalf("use fake-count NAME METHOD PATH N")
	}
	want, err := strconv.Atoi(args[3])
	ts.Check(err)
	got := 0
	for _, request := range fixture(ts, args[0]).Requests() {
		if request.Method == args[1] && request.Path == args[2] {
			got++
		}
	}
	if got != want {
		ts.Fatalf("fake-count %s: %d requests to %s %s, want %d", args[0], got, args[1], args[2], want)
	}
}

func fakeContacts(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) < 2 || len(args) > 3 {
		ts.Fatalf("use fake-contacts NAME MIN [MAX]")
	}
	least, err := strconv.Atoi(args[1])
	ts.Check(err)
	most := least
	if len(args) == 3 {
		most, err = strconv.Atoi(args[2])
		ts.Check(err)
	}
	fake := fixture(ts, args[0])
	got := fake.Contacts()
	for deadline := time.Now().Add(2 * time.Second); got < least && time.Now().Before(deadline); got = fake.Contacts() {
		time.Sleep(10 * time.Millisecond)
	}
	if got < least || got > most {
		ts.Fatalf("fake-contacts %s: %d connections, want %d to %d", args[0], got, least, most)
	}
}

func fakeContactGaps(ts *testscript.TestScript, neg bool, args []string) {
	const usage = "use fake-contact-gaps NAME MINMS MAXMS [mean|FIRST]"
	if neg || len(args) < 3 || len(args) > 4 {
		ts.Fatalf(usage)
	}
	mean, first := false, 0
	if len(args) == 4 {
		n, err := strconv.Atoi(args[3])
		switch {
		case args[3] == "mean":
			mean = true
		case err == nil && n >= 2:
			first = n
		default:
			ts.Fatalf(usage)
		}
	}
	fake := fixture(ts, args[0])
	fake.mu.Lock()
	times := slices.Clone(fake.accepted)
	fake.mu.Unlock()
	if first > 0 {
		if len(times) < first {
			ts.Fatalf("fake-contact-gaps %s: %d connections, fewer than the first %d to measure: UNKNOWN", args[0], len(times), first)
		}
		times = times[:first]
	}
	checkGaps(ts, "fake-contact-gaps "+args[0], times, args[1], args[2], mean)
}

func fakeRequestGaps(ts *testscript.TestScript, neg bool, args []string) {
	if neg || len(args) != 5 {
		ts.Fatalf("use fake-request-gaps NAME METHOD PATH MINMS MAXMS")
	}
	fake := fixture(ts, args[0])
	fake.mu.Lock()
	var times []time.Time
	for i, request := range fake.requests {
		if request.Method == args[1] && request.Path == args[2] {
			times = append(times, fake.arrived[i])
		}
	}
	fake.mu.Unlock()
	checkGaps(ts, "fake-request-gaps "+args[0]+" "+args[1]+" "+args[2], times, args[3], args[4], false)
}

func dialGaps(ts *testscript.TestScript, neg bool, args []string) {
	const usage = "use dial-gaps FILE KIND MINMS MAXMS [FIRST]"
	if neg || len(args) < 4 || len(args) > 5 {
		ts.Fatalf(usage)
	}
	first := 0
	if len(args) == 5 {
		n, err := strconv.Atoi(args[4])
		if err != nil || n < 2 {
			ts.Fatalf(usage)
		}
		first = n
	}
	data, err := os.ReadFile(ts.MkAbs(args[0]))
	ts.Check(err)
	var times []time.Time
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		kind, value, ok := strings.Cut(line, " ")
		if !ok {
			ts.Fatalf("dial-gaps %s: line %q is not KIND UNIXNANO", args[0], line)
		}
		if kind != args[1] {
			continue
		}
		nanos, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			ts.Fatalf("dial-gaps %s: line %q is not KIND UNIXNANO", args[0], line)
		}
		times = append(times, time.Unix(0, nanos))
	}
	if first > 0 {
		if len(times) < first {
			ts.Fatalf("dial-gaps %s %s: %d dials, fewer than the first %d to measure: UNKNOWN", args[0], args[1], len(times), first)
		}
		times = times[:first]
	}
	checkGaps(ts, "dial-gaps "+args[0]+" "+args[1], times, args[2], args[3], false)
}

func checkGaps(ts *testscript.TestScript, name string, times []time.Time, least, most string, mean bool) {
	lo, err := strconv.Atoi(least)
	ts.Check(err)
	hi, err := strconv.Atoi(most)
	ts.Check(err)
	if len(times) < 2 {
		ts.Fatalf("%s: %d instants, so no gap to measure: UNKNOWN", name, len(times))
	}
	var gaps []time.Duration
	for i := 1; i < len(times); i++ {
		gaps = append(gaps, times[i].Sub(times[i-1]))
	}
	check := gaps
	if mean {
		check = []time.Duration{times[len(times)-1].Sub(times[0]) / time.Duration(len(gaps))}
	}
	for _, gap := range check {
		if gap < time.Duration(lo)*time.Millisecond || gap > time.Duration(hi)*time.Millisecond {
			ts.Fatalf("%s: gaps %v (mean %t), want each from %d to %d ms", name, gaps, mean, lo, hi)
		}
	}
	ts.Logf("%s: %d gaps, %v", name, len(gaps), check)
}

func fakeField(ts *testscript.TestScript, neg bool, args []string) {
	if neg {
		fakeFieldAbsent(ts, args)
		return
	}
	if len(args) < 5 || len(args) > 6 || len(args) == 5 && args[4] != "same" && args[4] != "distinct" {
		ts.Fatalf("use fake-field NAME METHOD PATH POINTER INDEX REGEX or fake-field NAME METHOD PATH POINTER same|distinct")
	}
	var values []string
	for _, request := range fixture(ts, args[0]).Requests() {
		if request.Method != args[1] || request.Path != args[2] {
			continue
		}
		var body any
		if err := json.Unmarshal(request.Body, &body); err != nil {
			ts.Fatalf("fake-field: a request to %s %s has no JSON body: %q", args[1], args[2], request.Body)
		}
		value, ok := pointer(body, args[3])
		if !ok {
			ts.Fatalf("fake-field: the body %s holds no %s", request.Body, args[3])
		}
		values = append(values, value)
	}
	if len(args) == 5 {
		if len(values) < 2 {
			ts.Fatalf("fake-field %s: %d requests to %s %s, so nothing to compare: UNKNOWN", args[0], len(values), args[1], args[2])
		}
		seen := map[string]bool{}
		for _, value := range values {
			seen[value] = true
		}
		if args[4] == "same" && len(seen) != 1 || args[4] == "distinct" && len(seen) != len(values) {
			ts.Fatalf("fake-field %s: %s of %s %s is %q, want %s", args[0], args[3], args[1], args[2], values, args[4])
		}
		return
	}
	index, err := strconv.Atoi(args[4])
	ts.Check(err)
	if index < 1 || index > len(values) {
		ts.Fatalf("fake-field %s: %d requests to %s %s, no request %d", args[0], len(values), args[1], args[2], index)
	}
	pattern, err := regexp.Compile(args[5])
	ts.Check(err)
	if !pattern.MatchString(values[index-1]) {
		ts.Fatalf("fake-field %s: %s of request %d to %s %s is %q, want %s", args[0], args[3], index, args[1], args[2], values[index-1], args[5])
	}
}

func fakeFieldAbsent(ts *testscript.TestScript, args []string) {
	if len(args) != 5 {
		ts.Fatalf("use ! fake-field NAME METHOD PATH POINTER INDEX")
	}
	index, err := strconv.Atoi(args[4])
	ts.Check(err)
	var bodies []json.RawMessage
	for _, request := range fixture(ts, args[0]).Requests() {
		if request.Method == args[1] && request.Path == args[2] {
			bodies = append(bodies, request.Body)
		}
	}
	if index < 1 || index > len(bodies) {
		ts.Fatalf("! fake-field %s: %d requests to %s %s, no request %d: UNKNOWN", args[0], len(bodies), args[1], args[2], index)
	}
	var body any
	if err := json.Unmarshal(bodies[index-1], &body); err != nil {
		ts.Fatalf("! fake-field: request %d to %s %s has no JSON body: %q", index, args[1], args[2], bodies[index-1])
	}
	if value, ok := pointer(body, args[3]); ok {
		ts.Fatalf("! fake-field %s: request %d to %s %s holds %s = %q, want none", args[0], index, args[1], args[2], args[3], value)
	}
}

func pointer(value any, path string) (string, bool) {
	if path != "" {
		for _, token := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
			token = strings.ReplaceAll(strings.ReplaceAll(token, "~1", "/"), "~0", "~")
			switch v := value.(type) {
			case map[string]any:
				member, ok := v[token]
				if !ok {
					return "", false
				}
				value = member
			case []any:
				i, err := strconv.Atoi(token)
				if err != nil || i < 0 || i >= len(v) {
					return "", false
				}
				value = v[i]
			default:
				return "", false
			}
		}
	}
	if text, ok := value.(string); ok {
		return text, true
	}
	data, err := json.Marshal(value)
	return string(data), err == nil
}

func readFixture(ts *testscript.TestScript, path string, value any) {
	body, err := os.ReadFile(ts.MkAbs(path))
	ts.Check(err)
	ts.Check(json.Unmarshal(body, value))
}

func compareRequests(got, want []FakeRequest) error {
	if len(got) != len(want) {
		return fmt.Errorf("recorded %d requests, want %d", len(got), len(want))
	}
	for i, expected := range want {
		actual := got[i]
		if actual.Method != expected.Method || actual.Path != expected.Path {
			return fmt.Errorf("request %d was %s %s, want %s %s", i+1, actual.Method, actual.Path, expected.Method, expected.Path)
		}
		if !reflect.DeepEqual(actual.Query, expected.Query) && !(len(actual.Query) == 0 && len(expected.Query) == 0) {
			return fmt.Errorf("request %d query differs", i+1)
		}
		if expected.Authorization != nil && *actual.Authorization != *expected.Authorization {
			return fmt.Errorf("request %d authorization presence differs", i+1)
		}
		for name, want := range expected.Headers {
			if !slices.Equal(actual.Headers.Values(name), want) {
				return fmt.Errorf("request %d header %s differs", i+1, name)
			}
		}
		if err := matchBody(actual.Body, expected.Body); err != nil {
			return fmt.Errorf("request %d: %w", i+1, err)
		}
	}
	return nil
}

func matchBody(got, want []byte) error {
	if len(got) == 0 && len(want) == 0 {
		return nil
	}
	decode := func(body []byte) (any, error) {
		if !json.Valid(body) {
			return nil, errors.New("invalid JSON body")
		}
		reader := json.NewDecoder(bytes.NewReader(body))
		reader.UseNumber()
		var value any
		err := reader.Decode(&value)
		return value, err
	}
	a, aerr := decode(got)
	b, berr := decode(want)
	if aerr != nil || berr != nil || !reflect.DeepEqual(a, b) {
		return errors.New("JSON body differs")
	}
	return nil
}
