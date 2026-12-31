// Package agentsockettest serves scripted Envoy responses on a Unix socket.
package agentsockettest

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"testing"
)

// Answer is one scripted response. Drop closes the connection after reading the request.
type Answer struct {
	Status int
	Header http.Header
	Body   string
	Drop   bool
}

// Request is a recorded socket request.
type Request struct {
	Method string
	Path   string
	Target string
	Body   []byte
	Header http.Header
}

// Server keeps its script and recorded requests across restarts.
type Server struct {
	Path     string
	t        testing.TB
	server   *http.Server
	listener net.Listener
	mu       sync.Mutex
	scripts  map[string][]Answer
	requests []Request
}

// New starts a server and registers its cleanup with t.
func New(t testing.TB) *Server {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "envoy-socket-")
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{Path: filepath.Join(dir, "agent.sock"), t: t, scripts: make(map[string][]Answer)}
	t.Cleanup(func() { s.Stop(); _ = os.Remove(dir) })
	s.Start()
	return s
}

// Start opens the socket at its original path.
func (s *Server) Start() {
	s.t.Helper()
	ln, err := net.Listen("unix", s.Path)
	if err != nil {
		s.t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(s.handle)}
	s.server = server
	s.listener = ln
	go func() { _ = server.Serve(ln) }()
}

// Stop closes the socket and its connections. Start may reopen it.
func (s *Server) Stop() {
	if s.server != nil {
		_ = s.listener.Close()
		_ = s.server.Close()
		s.server = nil
	}
}

// Script installs a response sequence. Its last answer repeats.
func (s *Server) Script(method, path string, answers ...Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.scripts[method+" "+path] = slices.Clone(answers)
}

// Requests returns the requests received so far.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := slices.Clone(s.requests)
	for i, r := range out {
		out[i].Body = slices.Clone(r.Body)
		out[i].Header = r.Header.Clone()
	}
	return out
}

func (s *Server) handle(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, "read request", 400)
		return
	}
	key := r.Method + " " + r.URL.Path
	s.mu.Lock()
	s.requests = append(s.requests, Request{Method: r.Method, Path: r.URL.Path, Target: r.URL.RequestURI(), Body: body, Header: r.Header.Clone()})
	sequence := s.scripts[key]
	if len(sequence) > 1 {
		s.scripts[key] = sequence[1:]
	}
	s.mu.Unlock()
	if len(sequence) == 0 {
		http.NotFound(w, r)
		return
	}
	answer := sequence[0]
	if answer.Drop {
		conn, _, err := http.NewResponseController(w).Hijack()
		if err == nil {
			_ = conn.Close()
		}
		return
	}
	for k, v := range answer.Header {
		w.Header()[k] = slices.Clone(v)
	}
	w.Header().Set("Content-Type", "application/json")
	if answer.Status != 0 {
		w.WriteHeader(answer.Status)
	}
	_, _ = io.WriteString(w, answer.Body)
}
