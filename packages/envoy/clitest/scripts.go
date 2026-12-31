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
	"slices"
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
// file contains an array of FakeRequest values. Commands in params.Cmds are kept beside these.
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
	contacts int
}

// NewFakeServer starts a loopback HTTP server, or an HTTP server on the given Unix socket path.
func NewFakeServer(socket string) (*FakeServer, error) {
	if socket == "" {
		listener, err := testport.ListenLoopback()
		if err != nil {
			return nil, err
		}
		return newFakeServer(listener, "http://"+listener.Addr().String()), nil
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		return nil, err
	}
	return newFakeServer(listener, socket), nil
}

func newFakeServer(listener net.Listener, endpoint string) *FakeServer {
	fake := &FakeServer{Endpoint: endpoint, routes: map[string][]FakeAnswer{}}
	fake.server = &http.Server{Handler: http.HandlerFunc(fake.serve), ConnState: func(_ net.Conn, state http.ConnState) {
		if state == http.StateNew {
			fake.mu.Lock()
			fake.contacts++
			fake.mu.Unlock()
		}
	}}
	go func() { _ = fake.server.Serve(listener) }()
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
	fake := startFake(ts, form)
	ts.Defer(func() { _ = fake.Close() })
	fixtures[args[0]] = fake
	ts.Setenv(args[1], fake.Endpoint)
}

func startFake(ts *testscript.TestScript, form string) *FakeServer {
	switch form {
	case "unix":
		dir, err := os.MkdirTemp("", "clitest-socket-")
		ts.Check(err)
		ts.Defer(func() { _ = os.RemoveAll(dir) })
		fake, err := NewFakeServer(filepath.Join(dir, "server.sock"))
		ts.Check(err)
		return fake
	case "loopback":
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		ts.Check(err)
		return newFakeServer(listener, "http://"+listener.Addr().String())
	}
	fake, err := NewFakeServer("")
	ts.Check(err)
	return fake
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
	if (fake.contacts != 0) != neg {
		ts.Fatalf("fake-idle %s: %d connections, %d requests", args[0], fake.contacts, len(fake.requests))
	}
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
