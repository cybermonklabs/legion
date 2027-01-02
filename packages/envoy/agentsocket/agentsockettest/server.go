// Package agentsockettest serves scripted Envoy responses on a Unix socket.
package agentsockettest

import (
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
)

// Answer is one scripted response. Drop closes the connection after reading the request. Hold
// reads the request and never answers: the handler returns when the client closes the connection.
// Cut sends Status, the headers and Body under a Content-Length one byte longer than Body, and
// then closes the connection, so the answer's body is cut short.
type Answer struct {
	Status int
	Header http.Header
	Body   string
	Drop   bool
	Hold   bool
	Cut    bool
}

// Request is a recorded socket request.
type Request struct {
	Method string
	Path   string
	Target string
	Body   []byte
	Header http.Header
}

// Server keeps its script, its recorded requests, the number of connections it accepted and the
// writes it applied across restarts.
type Server struct {
	Path     string
	t        testing.TB
	server   *http.Server
	listener net.Listener
	mu       sync.Mutex
	scripts  map[string][]Answer
	requests []Request
	effects  []Request
	dials    int
	refuse   func(dial int) bool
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

// RefusedPath is the path of a socket file on which nothing listens: every dial to it is refused
// (ECONNREFUSED), so no connection reaches a server that could count it.
func RefusedPath(t testing.TB) string {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "envoy-refused-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	path := filepath.Join(dir, "agent.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	if err := ln.Close(); err != nil {
		t.Fatal(err)
	}
	return path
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
	go func() { _ = server.Serve(dialCounter{Listener: ln, s: s}) }()
}

type dialCounter struct {
	net.Listener
	s *Server
}

func (l dialCounter) Accept() (net.Conn, error) {
	for {
		conn, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		l.s.mu.Lock()
		l.s.dials++
		refused := l.s.refuse != nil && l.s.refuse(l.s.dials)
		l.s.mu.Unlock()
		if !refused {
			return conn, nil
		}
		_ = conn.Close()
	}
}

// RefuseDials makes the socket close, before it reads a byte, each connection whose number
// refuse returns true for. Connections are numbered from 1 over the server's life, refused ones
// included.
func (s *Server) RefuseDials(refuse func(dial int) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.refuse = refuse
}

// Dials is the number of connections the socket accepted, refused ones included.
func (s *Server) Dials() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.dials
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
	return cloneRequests(s.requests)
}

// Effects returns the writes the socket applied: each POST it read and answered with a status
// below 400, or dropped after reading (applied, its answer lost).
func (s *Server) Effects() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return cloneRequests(s.effects)
}

func cloneRequests(requests []Request) []Request {
	out := slices.Clone(requests)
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
	request := Request{Method: r.Method, Path: r.URL.Path, Target: r.URL.RequestURI(), Body: body, Header: r.Header.Clone()}
	s.mu.Lock()
	s.requests = append(s.requests, request)
	sequence := s.scripts[key]
	if len(sequence) > 1 {
		s.scripts[key] = sequence[1:]
	}
	if len(sequence) > 0 && r.Method == http.MethodPost && (sequence[0].Drop || sequence[0].Status < 400) {
		s.effects = append(s.effects, request)
	}
	s.mu.Unlock()
	if len(sequence) == 0 {
		http.NotFound(w, r)
		return
	}
	answer := sequence[0]
	if answer.Hold {
		<-r.Context().Done()
		return
	}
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
	if answer.Cut {
		w.Header().Set("Content-Length", strconv.Itoa(len(answer.Body)+1))
	}
	if answer.Status != 0 {
		w.WriteHeader(answer.Status)
	}
	_, _ = io.WriteString(w, answer.Body)
}
