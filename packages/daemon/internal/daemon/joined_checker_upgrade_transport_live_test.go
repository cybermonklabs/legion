//go:build e2e && linux

package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type installedJoinedRequest struct {
	method, path string
	status       int
	retired      bool
}

type installedJoinedGate struct {
	method, path string
	retired      bool
	before       bool
	drop         bool
	arrived      chan struct{}
	release      chan struct{}
	unblock      func()
}

type installedJoinedTrace struct {
	mu                              sync.Mutex
	target                          *url.URL
	issue, attempt, originalSession string
	originalLaunch                  uint64
	requests                        []installedJoinedRequest
	gate                            *installedJoinedGate
}

func (s *installedJoinedTrace) targetAt(t *testing.T, base string) {
	t.Helper()
	target, err := url.Parse(base)
	if err != nil || target.Scheme == "" || target.Host == "" {
		t.Fatalf("invalid installed Dispatch address %q: %v", base, err)
	}
	s.mu.Lock()
	s.target = target
	s.mu.Unlock()
}

func (s *installedJoinedTrace) original(issue, attempt, session string, launch uint64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.issue, s.attempt, s.originalSession, s.originalLaunch = issue, attempt, session, launch
}

func (s *installedJoinedTrace) intercept(t *testing.T, gate installedJoinedGate) *installedJoinedGate {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.gate != nil {
		t.Fatal("the previous Dispatch transport gate is still armed")
	}
	gate.arrived, gate.release = make(chan struct{}), make(chan struct{})
	gate.unblock = sync.OnceFunc(func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		if gate.retired && s.gate == &gate {
			s.gate = nil
		}
		close(gate.release)
	})
	s.gate = &gate
	t.Cleanup(gate.unblock)
	return &gate
}

func (s *installedJoinedTrace) takeGate(method, path string, before, retired bool) *installedJoinedGate {
	s.mu.Lock()
	defer s.mu.Unlock()
	gate := s.gate
	if gate == nil || gate.before != before || gate.method != method || gate.path != path || gate.retired && !retired {
		return nil
	}
	if !gate.retired {
		s.gate = nil
	}
	select {
	case <-gate.arrived:
	default:
		close(gate.arrived)
	}
	return gate
}

func (s *installedJoinedTrace) observer() http.Handler {
	proxy := &httputil.ReverseProxy{
		Rewrite: func(request *httputil.ProxyRequest) {
			s.mu.Lock()
			target := s.target
			s.mu.Unlock()
			request.SetURL(target)
		},
		ModifyResponse: s.response,
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if gate := s.takeGate(r.Method, r.URL.Path, true, false); gate != nil {
			select {
			case <-r.Context().Done():
				return
			case <-gate.release:
			}
		}
		proxy.ServeHTTP(w, r)
	})
}

func (s *installedJoinedTrace) response(response *http.Response) error {
	method, path := response.Request.Method, response.Request.URL.Path
	s.mu.Lock()
	issue, attempt, session, launch := s.issue, s.attempt, s.originalSession, s.originalLaunch
	s.mu.Unlock()
	if issue == "" {
		return nil
	}
	workflow := "/api/v2/issues/" + issue + "/workflow"
	run := "/api/v2/issues/" + issue + "/runs/" + attempt
	if path != workflow && path != workflow+"/import" && !strings.HasPrefix(path, run+"/") {
		return nil
	}
	retired := false
	if method == http.MethodGet && path == workflow && response.StatusCode == http.StatusOK {
		body, err := io.ReadAll(response.Body)
		_ = response.Body.Close()
		if err != nil {
			return err
		}
		response.Body = io.NopCloser(bytes.NewReader(body))
		var view dispatch.WorkflowSnapshot
		if err := json.Unmarshal(body, &view); err != nil {
			return err
		}
		if original, found := taskAttemptOf(view, attempt); found {
			for _, candidate := range original.Launches {
				if candidate.Retired && candidate.Number == launch && candidate.Session == session {
					retired = true
				}
			}
		}
	}
	if gate := s.takeGate(method, path, false, retired); gate != nil {
		select {
		case <-response.Request.Context().Done():
			return response.Request.Context().Err()
		case <-gate.release:
		}
		if gate.drop {
			_ = response.Body.Close()
			return io.ErrUnexpectedEOF
		}
	}
	s.mu.Lock()
	s.requests = append(s.requests, installedJoinedRequest{method: method, path: path, status: response.StatusCode, retired: retired})
	s.mu.Unlock()
	return nil
}

func (s *installedJoinedTrace) assertSuccessorOrder(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	original := "/api/v2/issues/" + s.issue + "/runs/" + s.attempt + "/launches/" + strconv.FormatUint(s.originalLaunch, 10)
	next := strings.TrimSuffix(original, "/"+strconv.FormatUint(s.originalLaunch, 10)) + "/" + strconv.FormatUint(s.originalLaunch+1, 10)
	retired, readBack, confirmed := false, false, false
	for _, request := range s.requests {
		switch {
		case request.method == http.MethodDelete && request.path == original && request.status/100 == 2:
			retired = true
		case request.retired && retired:
			readBack = true
		case request.method == http.MethodPut && request.path == next:
			if !retired || !readBack {
				t.Fatalf("successor started before exact retired readback: retired=%t readback=%t path=%s", retired, readBack, request.path)
			}
			confirmed = confirmed || request.status/100 == 2
		}
	}
	if !retired || !readBack || !confirmed {
		t.Fatalf("joined successor missing retirement or exact readback: retired=%t readback=%t confirmed=%t", retired, readBack, confirmed)
	}
}
