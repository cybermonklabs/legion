package acpclient

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/cybermonklabs/legion/packages/envoy/legionacp"
)

// wait is how long a test waits for a message that should already be on its way.
const wait = 10 * time.Second

// message is one JSON-RPC message, read as the agent reads it.
type message struct {
	ID     *json.RawMessage `json:"id,omitempty"`
	Method string           `json:"method,omitempty"`
	Params json.RawMessage  `json:"params,omitempty"`
}

// newLineScanner reads whole JSON-RPC lines, as every ACP reader here does.
func newLineScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 1<<16), 10<<20)
	return scanner
}

// agent is a scripted ACP agent on the other end of the connection. A test takes each request it
// gets and answers it by hand, so every answer in these tests is one the agent is seen to send.
type agent struct {
	t    *testing.T
	conn net.Conn
	got  chan message

	mu    sync.Mutex
	lines []string
}

// startAgent answers initialize with capabilities and meta, and gives the test the connection's
// client end.
func startAgent(t *testing.T, capabilities acp.AgentCapabilities, meta acp.Meta) (*agent, net.Conn) {
	t.Helper()
	clientEnd, agentEnd := net.Pipe()
	a := &agent{t: t, conn: agentEnd, got: make(chan message, 256)}

	go func() {
		scanner := bufio.NewScanner(agentEnd)
		scanner.Buffer(make([]byte, 0, 1<<16), 10<<20)
		for scanner.Scan() {
			line := append([]byte(nil), scanner.Bytes()...)
			a.mu.Lock()
			a.lines = append(a.lines, string(line))
			a.mu.Unlock()

			var m message
			if err := json.Unmarshal(line, &m); err != nil {
				continue
			}
			if m.Method == acp.AgentMethodInitialize {
				a.reply(m.ID, acp.InitializeResponse{
					ProtocolVersion:   acp.ProtocolVersionNumber,
					AgentCapabilities: capabilities,
					AgentInfo:         &acp.Implementation{Name: "scripted", Version: "1"},
					Meta:              meta,
				})
				continue
			}
			select {
			case a.got <- m:
			default:
				a.t.Errorf("the agent's queue of requests is full; it got %s", m.Method)
			}
		}
	}()

	t.Cleanup(func() { _ = agentEnd.Close() })
	return a, clientEnd
}

// send writes one raw line to the client, and fails the test where the client does not read it.
func (a *agent) send(line string) {
	a.t.Helper()
	_ = a.conn.SetWriteDeadline(time.Now().Add(wait))
	if _, err := fmt.Fprintf(a.conn, "%s\n", line); err != nil {
		a.t.Errorf("the agent could not write %s: %v", line, err)
	}
}

// reply answers a request with a result.
func (a *agent) reply(id *json.RawMessage, result any) {
	body, err := json.Marshal(result)
	if err != nil {
		a.t.Errorf("the agent could not encode its result: %v", err)
		return
	}
	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":%s}`, string(*id), body))
}

// replyError answers a request with an error, data included as the agent writes it.
func (a *agent) replyError(id *json.RawMessage, code int, msg, data string) {
	if data == "" {
		a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":%q}}`, string(*id), code, msg))
		return
	}
	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"error":{"code":%d,"message":%q,"data":%s}}`, string(*id), code, msg, data))
}

// update sends one session/update notification with params exactly as given.
func (a *agent) update(params string) {
	a.send(fmt.Sprintf(`{"jsonrpc":"2.0","method":%q,"params":%s}`, acp.ClientMethodSessionUpdate, params))
}

// tryUpdate sends one session/update and gives back the write's own error, for a test in which
// the client is expected to end the connection part way.
func (a *agent) tryUpdate(params string) error {
	line := fmt.Sprintf(`{"jsonrpc":"2.0","method":%q,"params":%s}`, acp.ClientMethodSessionUpdate, params)
	_, err := fmt.Fprintf(a.conn, "%s\n", line)
	return err
}

// next takes the next request the client sent, and fails the test where none comes.
func (a *agent) next(method string) message {
	a.t.Helper()
	select {
	case m := <-a.got:
		if m.Method != method {
			a.t.Fatalf("the client sent %s, want %s", m.Method, method)
		}
		return m
	case <-time.After(wait):
		a.t.Fatalf("the client sent no %s within %s", method, wait)
		return message{}
	}
}

// quiet fails the test where the client sent anything in the next d.
func (a *agent) quiet(d time.Duration) {
	a.t.Helper()
	select {
	case m := <-a.got:
		a.t.Fatalf("the client sent %s, and should have sent nothing", m.Method)
	case <-time.After(d):
	}
}

// sent reports whether the client ever sent a line holding want.
func (a *agent) sent(want string) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for _, line := range a.lines {
		if containsString(line, want) {
			return true
		}
	}
	return false
}

func containsString(haystack, needle string) bool {
	return len(needle) <= len(haystack) && func() bool {
		for i := 0; i+len(needle) <= len(haystack); i++ {
			if haystack[i:i+len(needle)] == needle {
				return true
			}
		}
		return false
	}()
}

// recorder is a Handler that keeps every update and can be held on one of them.
type recorder struct {
	mu      sync.Mutex
	updates []Update
	came    chan struct{}

	hold     chan struct{}
	holdFrom int
	entered  chan struct{}

	permission func(acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error)
	extension  func(string, json.RawMessage) (any, *acp.RequestError)
}

func newRecorder() *recorder {
	return &recorder{came: make(chan struct{}, 1024), entered: make(chan struct{}, 1)}
}

// holdAt makes the handler block on update number n, counting from 1, until release is called.
func (r *recorder) holdAt(n int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.hold = make(chan struct{})
	r.holdFrom = n
}

func (r *recorder) release() {
	r.mu.Lock()
	hold := r.hold
	r.hold = nil
	r.mu.Unlock()
	if hold != nil {
		close(hold)
	}
}

func (r *recorder) Update(u Update) {
	r.mu.Lock()
	r.updates = append(r.updates, u)
	count := len(r.updates)
	hold := r.hold
	from := r.holdFrom
	r.mu.Unlock()

	select {
	case r.came <- struct{}{}:
	default:
	}

	if hold != nil && count == from {
		select {
		case r.entered <- struct{}{}:
		default:
		}
		<-hold
	}
}

func (r *recorder) Permission(_ context.Context, p acp.RequestPermissionRequest) (acp.RequestPermissionResponse, error) {
	if r.permission != nil {
		return r.permission(p)
	}
	return acp.RequestPermissionResponse{}, acp.NewMethodNotFound("session/request_permission")
}

func (r *recorder) Extension(_ context.Context, method string, params json.RawMessage) (any, *acp.RequestError) {
	if r.extension != nil {
		return r.extension(method, params)
	}
	return nil, acp.NewMethodNotFound(method)
}

func (r *recorder) all() []Update {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Update(nil), r.updates...)
}

func (r *recorder) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.updates)
}

// awaitUpdates waits until the handler has had n updates.
func (r *recorder) awaitUpdates(t *testing.T, n int) {
	t.Helper()
	deadline := time.After(wait)
	for r.count() < n {
		select {
		case <-r.came:
		case <-deadline:
			t.Fatalf("the handler had %d updates within %s, want %d", r.count(), wait, n)
		}
	}
}

// connect opens a client on a scripted agent.
func connect(t *testing.T, capabilities acp.AgentCapabilities, meta acp.Meta, h Handler) (*Conn, *agent) {
	t.Helper()
	a, clientEnd := startAgent(t, capabilities, meta)
	ctx, cancel := context.WithTimeout(context.Background(), wait)
	defer cancel()
	c, err := Connect(ctx, clientEnd, Options{
		Client:  acp.Implementation{Name: "acpclient-test", Version: "1"},
		Handler: h,
	})
	if err != nil {
		t.Fatalf("Connect = %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })
	return c, a
}

// steeringMeta is an initialize _meta that offers the steering convention.
func steeringMeta(t *testing.T) acp.Meta {
	t.Helper()
	meta, err := acp.NewMeta(map[string]any{legionacp.SteeringKey: legionacp.SteeringSupported{Supported: true}})
	if err != nil {
		t.Fatal(err)
	}
	return meta
}

// newSession opens a session on the scripted agent, with meta in the answer.
func newSession(t *testing.T, c *Conn, a *agent, id string, meta string) *Session {
	t.Helper()
	type opened struct {
		session *Session
		err     error
	}
	done := make(chan opened, 1)
	go func() {
		s, err := c.New(context.Background(), acp.NewSessionRequest{Cwd: "/w", McpServers: []acp.McpServer{}})
		done <- opened{session: s, err: err}
	}()
	m := a.next(acp.AgentMethodSessionNew)
	if meta == "" {
		a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"sessionId":%q}}`, string(*m.ID), id))
	} else {
		a.send(fmt.Sprintf(`{"jsonrpc":"2.0","id":%s,"result":{"sessionId":%q,"_meta":%s}}`, string(*m.ID), id, meta))
	}
	got := <-done
	if got.err != nil {
		t.Fatalf("New = %v", got.err)
	}
	return got.session
}

// awaitDrained waits until the handler has had every update the reader took. After the
// connection has ended the reader takes no more, so the two counts meeting is the end of the
// queue, and no clock is needed to see it.
func awaitDrained(t *testing.T, c *Conn, h *recorder) {
	t.Helper()
	deadline := time.After(wait)
	for {
		taken := c.arrivedCount()
		if uint64(h.count()) >= taken {
			return
		}
		select {
		case <-h.came:
		case <-deadline:
			t.Fatalf("the handler had %d of the %d updates the reader took, after %s", h.count(), taken, wait)
		}
	}
}
