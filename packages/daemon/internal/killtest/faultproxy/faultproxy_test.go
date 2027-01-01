package faultproxy_test

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/killtest/faultproxy"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type server struct {
	mu   sync.Mutex
	seen []string
}

func (s *server) saw(what string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.seen = append(s.seen, what)
}

func (s *server) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen)
}

func lineServer(t *testing.T) (*server, string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	s := &server{}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func() {
				defer func() { _ = conn.Close() }()
				lines := bufio.NewScanner(conn)
				for lines.Scan() {
					s.saw(lines.Text())
					_, _ = fmt.Fprintf(conn, `{"type":"ask_answer","to":%d}`+"\n", len(s.all()))
				}
			}()
		}
	}()
	return s, listener.Addr().String()
}

func lineProxy(t *testing.T, upstream string) (*faultproxy.Gate, func() (net.Conn, *bufio.Reader)) {
	t.Helper()
	gate := &faultproxy.Gate{}
	proxy, err := faultproxy.Lines(upstream, gate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proxy.Close)
	return gate, func() (net.Conn, *bufio.Reader) {
		conn, err := net.Dial("tcp", proxy.Address())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
		return conn, bufio.NewReader(conn)
	}
}

func reached(t *testing.T, held *faultproxy.Held) {
	t.Helper()
	select {
	case <-held.Reached():
	case <-testwait.Context(t).Done():
		t.Fatal("no message reached the gate")
	}
}

func TestLinesPassBothWaysInOrder(t *testing.T) {
	t.Parallel()
	upstream, address := lineServer(t)
	_, dial := lineProxy(t, address)
	conn, answers := dial()
	for i := range 3 {
		if _, err := fmt.Fprintf(conn, `{"type":"ask","n":%d}`+"\n", i); err != nil {
			t.Fatal(err)
		}
		if answer, err := answers.ReadString('\n'); err != nil || answer != fmt.Sprintf(`{"type":"ask_answer","to":%d}`+"\n", i+1) {
			t.Fatalf("the answer %d is %q, %v", i, answer, err)
		}
	}
	if seen := upstream.all(); !slices.Equal(seen, []string{`{"type":"ask","n":0}`, `{"type":"ask","n":1}`, `{"type":"ask","n":2}`}) {
		t.Errorf("the server got %q", seen)
	}
}

func TestAHeldLineReachesNobodyUntilItMayGo(t *testing.T) {
	t.Parallel()
	upstream, address := lineServer(t)
	gate, dial := lineProxy(t, address)
	conn, answers := dial()
	held := gate.Hold("ask")
	if _, err := io.WriteString(conn, `{"type":"other"}`+"\n"+`{"type":"ask"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	reached(t, held)
	if _, err := answers.ReadString('\n'); err != nil {
		t.Fatal(err)
	}
	if seen := upstream.all(); !slices.Equal(seen, []string{`{"type":"other"}`}) {
		t.Fatalf("the server got %q while the line was held", seen)
	}
	held.Let()
	if answer, err := answers.ReadString('\n'); err != nil || !strings.Contains(answer, `"to":2`) {
		t.Fatalf("the answer after the hold is %q, %v", answer, err)
	}
	if _, err := io.WriteString(conn, `{"type":"ask"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if answer, err := answers.ReadString('\n'); err != nil || !strings.Contains(answer, `"to":3`) {
		t.Fatalf("one hold held two lines: %q, %v", answer, err)
	}
}

func TestADroppedAnswerWasDoneAndEndsTheConnection(t *testing.T) {
	t.Parallel()
	upstream, address := lineServer(t)
	gate, dial := lineProxy(t, address)
	conn, answers := dial()
	held := gate.Hold("ask_answer")
	if _, err := io.WriteString(conn, `{"type":"ask"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	reached(t, held)
	held.Drop()
	if answer, err := answers.ReadString('\n'); err == nil || answer != "" {
		t.Errorf("the client got %q, %v after its answer was dropped", answer, err)
	}
	if seen := upstream.all(); len(seen) != 1 {
		t.Errorf("the server got %q, want the one line", seen)
	}
	again, answers := dial()
	if _, err := io.WriteString(again, `{"type":"ask"}`+"\n"); err != nil {
		t.Fatal(err)
	}
	if answer, err := answers.ReadString('\n'); err != nil || !strings.Contains(answer, `"to":2`) {
		t.Errorf("a new connection after the drop gave %q, %v", answer, err)
	}
}

func httpServer(t *testing.T) (*server, *faultproxy.Gate, *faultproxy.HTTP) {
	t.Helper()
	s := &server{}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		s.saw(r.Method + " " + r.Host + r.URL.RequestURI() + " " + r.Header.Get("Proof") + " " + string(body))
		w.Header().Set("Receipt", "r1")
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, "saved")
	}))
	t.Cleanup(upstream.Close)
	gate := &faultproxy.Gate{}
	proxy, err := faultproxy.Requests(upstream.Listener.Addr().String(), gate)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(proxy.Close)
	return s, gate, proxy
}

func put(ctx context.Context, proxy *faultproxy.HTTP) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodPut, "http://"+proxy.Address()+"/api/a1/reports?x=1", strings.NewReader("body"))
	if err != nil {
		return "", err
	}
	request.Header.Set("Proof", "p1")
	response, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Do(request)
	if err != nil {
		return "", err
	}
	defer func() { _ = response.Body.Close() }()
	body, err := io.ReadAll(response.Body)
	return fmt.Sprint(response.StatusCode, " ", response.Header.Get("Receipt"), " ", string(body)), err
}

func TestARequestPassesWithItsHostItsHeadersAndItsBody(t *testing.T) {
	t.Parallel()
	upstream, _, proxy := httpServer(t)
	answer, err := put(testwait.Context(t), proxy)
	if err != nil || answer != "201 r1 saved" {
		t.Fatalf("the answer is %q, %v", answer, err)
	}
	if seen := upstream.all(); !slices.Equal(seen, []string{"PUT " + proxy.Address() + "/api/a1/reports?x=1 p1 body"}) {
		t.Errorf("the server got %q", seen)
	}
	if calls := proxy.Calls(); len(calls) != 1 || calls[0].Name != "PUT reports" || calls[0].Status != http.StatusCreated {
		t.Errorf("the proxy recorded %+v", calls)
	}
}

func TestADroppedRequestNeverHappenedAndADroppedAnswerDid(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]int{"PUT reports": 0, "PUT reports answer": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			upstream, gate, proxy := httpServer(t)
			held := gate.Hold(name)
			failed := make(chan error, 1)
			go func() {
				_, err := put(testwait.Context(t), proxy)
				failed <- err
			}()
			reached(t, held)
			if seen := upstream.all(); len(seen) != want {
				t.Errorf("the server got %q while the message was held, want %d", seen, want)
			}
			held.Drop()
			if err := <-failed; err == nil {
				t.Error("the client got an answer")
			}
			if seen := upstream.all(); len(seen) != want {
				t.Errorf("the server got %q, want %d", seen, want)
			}
			if _, err := put(testwait.Context(t), proxy); err != nil {
				t.Errorf("the next request failed: %v", err)
			}
		})
	}
}

func TestARequestWhoseClientDiedNeverGoesOn(t *testing.T) {
	t.Parallel()
	upstream, gate, proxy := httpServer(t)
	held := gate.Hold("PUT reports")
	ctx, die := context.WithCancel(testwait.Context(t))
	failed := make(chan error, 1)
	go func() {
		_, err := put(ctx, proxy)
		failed <- err
	}()
	reached(t, held)
	die()
	if err := <-failed; err == nil {
		t.Error("the dead client got an answer")
	}
	testwait.Eventually(t, "the proxy gives the dead client's request up", func() bool { return held.Gone() })
	held.Let()
	time.Sleep(20 * time.Millisecond)
	if seen := upstream.all(); len(seen) != 0 {
		t.Errorf("the server got %q from a dead client", seen)
	}
}
