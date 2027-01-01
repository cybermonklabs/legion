package clitest

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// Endpoint is a setting that names a network address which the program under test may contact.
// The harness starts a connection recorder on Network, tcp or unix, and sets the environment
// variable Variable to ValueFormat with its one %s replaced by the recorder's address: host:port
// for tcp and the socket's path for unix. So a plain address ("%s"), a URL prefix
// ("http://%s/api") and a Unix socket path ("%s") are each one ValueFormat.
type Endpoint struct {
	Variable    string
	Network     string
	ValueFormat string
}

var variableName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func validateEndpoints(endpoints []Endpoint, env []string, field string) error {
	named := map[string]bool{}
	for _, e := range endpoints {
		switch {
		case !variableName.MatchString(e.Variable):
			return fmt.Errorf("Endpoint.Variable %q is not the name of an environment variable", e.Variable)
		case named[e.Variable]:
			return fmt.Errorf("two Endpoints set %s", e.Variable)
		case e.Network != "tcp" && e.Network != "unix":
			return fmt.Errorf("Endpoint %s has the network %q, and a recorder listens on tcp or unix alone", e.Variable, e.Network)
		case strings.Count(e.ValueFormat, "%s") != 1 || strings.Count(e.ValueFormat, "%") != 1:
			return fmt.Errorf("Endpoint %s has the value format %q, which does not hold exactly one %%s and nothing else with %%", e.Variable, e.ValueFormat)
		}
		named[e.Variable] = true
	}
	for _, entry := range env {
		name, _, _ := strings.Cut(entry, "=")
		if named[name] {
			return fmt.Errorf("%s sets %s, which an Endpoint sets to its recorder's address; the harness does not choose between the two values", field, name)
		}
	}
	return nil
}

type endpointRecorder struct {
	Endpoint
	address  string
	recorder contactRecorder
}

func (e endpointRecorder) value() string {
	return e.Variable + "=" + strings.Replace(e.ValueFormat, "%s", e.address, 1)
}

func startEndpoints(t *testing.T, endpoints []Endpoint) ([]endpointRecorder, error) {
	t.Helper()
	var started []endpointRecorder
	for _, e := range endpoints {
		switch e.Network {
		case "tcp":
			r := NewRecorder(t)
			started = append(started, endpointRecorder{Endpoint: e, address: r.address(), recorder: r})
		case "unix":
			r, err := newSocketRecorder(t, len(started))
			if err != nil {
				return nil, fmt.Errorf("no recorder could listen for Endpoint %s: %v", e.Variable, err)
			}
			started = append(started, endpointRecorder{Endpoint: e, address: r.path, recorder: r})
		}
	}
	return started, nil
}

func endpointEnv(started []endpointRecorder) []string {
	var env []string
	for _, e := range started {
		env = append(env, e.value())
	}
	return env
}

func endpointCounters(started []endpointRecorder) []contactRecorder {
	var counters []contactRecorder
	for _, e := range started {
		counters = append(counters, e.recorder)
	}
	return counters
}

const maxSocketPath = 100

type socketRecorder struct {
	path        string
	server      *http.Server
	mu          sync.Mutex
	requests    []string
	connections int
	flushes     map[string]chan struct{}
}

func newSocketRecorder(t *testing.T, n int) (*socketRecorder, error) {
	t.Helper()
	dir, err := os.MkdirTemp("", "clitest-")
	if err == nil && len(dir) > maxSocketPath-16 {
		_ = os.Remove(dir)
		dir, err = os.MkdirTemp("/tmp", "clitest-")
	}
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	r := &socketRecorder{path: filepath.Join(dir, "endpoint-"+strconv.Itoa(n)+".sock"), flushes: map[string]chan struct{}{}}
	listener, err := net.Listen("unix", r.path)
	if err != nil {
		return nil, err
	}
	r.server = &http.Server{Handler: http.HandlerFunc(r.record), ConnState: r.connState}
	go func() { _ = r.server.Serve(listener) }()
	t.Cleanup(func() { _ = r.server.Close() })
	return r, nil
}

const flushPath = "/clitest-flush/"

func (r *socketRecorder) record(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	if nonce, ok := strings.CutPrefix(req.URL.Path, flushPath); ok && r.flushes[nonce] != nil {
		close(r.flushes[nonce])
		delete(r.flushes, nonce)
		r.mu.Unlock()
		return
	}
	r.requests = append(r.requests, req.Method+" "+req.URL.RequestURI())
	r.mu.Unlock()
	http.Error(w, "clitest: the recorder serves nothing", http.StatusNotFound)
}

func (r *socketRecorder) connState(_ net.Conn, state http.ConnState) {
	if state != http.StateNew {
		return
	}
	r.mu.Lock()
	r.connections++
	r.mu.Unlock()
}

func (r *socketRecorder) marks() (requests, connections int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.requests), r.connections
}

func (r *socketRecorder) contactsSince(ctx context.Context, requests, connections int) ([]string, int, error) {
	nonce := strconv.FormatUint(rand.Uint64(), 36)
	served := make(chan struct{})
	r.mu.Lock()
	r.flushes[nonce] = served
	r.mu.Unlock()
	client := &http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var dialer net.Dialer
			return dialer.DialContext(ctx, "unix", r.path)
		},
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://clitest"+flushPath+nonce, nil)
	if err != nil {
		return nil, 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	_ = resp.Body.Close()
	select {
	case <-served:
	case <-ctx.Done():
		return nil, 0, ctx.Err()
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.connections-connections < 1 {
		return nil, 0, errors.New("the recorder counted no connection for its own request")
	}
	return slices.Clone(r.requests[requests:]), r.connections - connections - 1, nil
}
