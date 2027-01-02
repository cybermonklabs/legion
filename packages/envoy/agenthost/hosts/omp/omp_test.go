package omp_test

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/sjawhar/envoy/agenthost/abi"
	"github.com/sjawhar/envoy/agenthost/hosts/omp"
)

const wait = 5 * time.Second

type wireError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type line struct {
	ID     json.RawMessage `json:"id,omitempty"`
	Method string          `json:"method,omitempty"`
	Params json.RawMessage `json:"params,omitempty"`
	Result json.RawMessage `json:"result,omitempty"`
	Error  *wireError      `json:"error,omitempty"`
}

type peer struct {
	t       *testing.T
	in      *io.PipeWriter
	mu      sync.Mutex
	next    int
	replies map[string]chan line
	notes   chan line
	ended   chan struct{}
	drained chan struct{}
	err     error
}

func start(t *testing.T, options omp.Options) *peer {
	t.Helper()
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	ctx, cancel := context.WithCancel(context.Background())
	p := &peer{t: t, in: inW, replies: map[string]chan line{}, notes: make(chan line, 64), ended: make(chan struct{}), drained: make(chan struct{})}
	go func() {
		p.err = omp.Serve(ctx, inR, outW, options)
		close(p.ended)
		_ = inR.CloseWithError(errors.New("Serve ended"))
		_ = outW.Close()
	}()
	go p.read(outR)
	t.Cleanup(func() {
		_ = inW.Close()
		cancel()
	})
	return p
}

func (p *peer) read(r io.Reader) {
	defer close(p.drained)
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 1<<16), 1<<24)
	for scanner.Scan() {
		var l line
		if err := json.Unmarshal(scanner.Bytes(), &l); err != nil {
			p.t.Errorf("the server wrote a line that is not JSON: %q", scanner.Text())
			continue
		}
		if l.Method != "" {
			p.notes <- l
			continue
		}
		p.mu.Lock()
		reply := p.replies[string(l.ID)]
		p.mu.Unlock()
		if reply == nil {
			p.t.Errorf("the server answered an id that nobody asked: %s", l.ID)
			continue
		}
		reply <- l
	}
}

func (p *peer) send(v any) {
	p.t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		p.t.Fatal(err)
	}
	written := make(chan error, 1)
	go func() {
		_, err := p.in.Write(append(data, '\n'))
		written <- err
	}()
	select {
	case err := <-written:
		if err != nil {
			<-p.ended
			p.t.Fatalf("the server did not read the line: Serve returned %v", p.err)
		}
	case <-time.After(wait):
		p.t.Fatal("the server did not read the line")
	}
}

func (p *peer) request(method string, params any) (int, chan line) {
	p.t.Helper()
	p.mu.Lock()
	p.next++
	id := p.next
	reply := make(chan line, 1)
	p.replies[strconv.Itoa(id)] = reply
	p.mu.Unlock()
	p.send(map[string]any{"jsonrpc": "2.0", "id": id, "method": method, "params": params})
	return id, reply
}

func (p *peer) answer(reply chan line) line {
	p.t.Helper()
	select {
	case l := <-reply:
		return l
	case <-p.drained:
		select {
		case l := <-reply:
			return l
		default:
		}
		<-p.ended
		p.t.Fatalf("Serve returned %v before it answered", p.err)
	case <-time.After(wait):
		p.t.Fatal("no answer from the server")
	}
	return line{}
}

func (p *peer) call(method string, params any) line {
	p.t.Helper()
	_, reply := p.request(method, params)
	return p.answer(reply)
}

func (p *peer) notify(method string, params any) {
	p.t.Helper()
	p.send(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
}

func (p *peer) note() line {
	p.t.Helper()
	select {
	case l := <-p.notes:
		return l
	case <-p.drained:
		select {
		case l := <-p.notes:
			return l
		default:
		}
		<-p.ended
		p.t.Fatalf("Serve returned %v before it sent a notification", p.err)
	case <-time.After(wait):
		p.t.Fatal("no notification from the server")
	}
	return line{}
}

func (p *peer) quiet() {
	p.t.Helper()
	select {
	case l := <-p.notes:
		p.t.Fatalf("unexpected notification %s %s", l.Method, l.Params)
	case <-time.After(100 * time.Millisecond):
	}
}

func ok(t *testing.T, l line, what string) {
	t.Helper()
	if l.Error != nil {
		t.Fatalf("%s: error %d %s", what, l.Error.Code, l.Error.Message)
	}
}

func refused(t *testing.T, l line, what string) {
	t.Helper()
	if l.Error == nil {
		t.Fatalf("%s: the server took it: %s", what, l.Result)
	}
	if l.Error.Code != -32602 {
		t.Fatalf("%s: error code %d (%s), want -32602", what, l.Error.Code, l.Error.Message)
	}
}

func decode[T any](t *testing.T, raw json.RawMessage) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("decode %s: %v", raw, err)
	}
	return v
}

type opened struct {
	ctx    context.Context
	spec   omp.Spec
	sink   abi.Sink
	rebind []omp.Spec
	done   chan struct{}
}

type host struct {
	mu       sync.Mutex
	sessions map[string]*opened
	closed   []string
	held     chan string
	released chan string
}

func newHost() *host {
	return &host{sessions: map[string]*opened{}, held: make(chan string, 8), released: make(chan string, 8)}
}

func (h *host) open(ctx context.Context, spec omp.Spec, sink abi.Sink) (omp.Session, error) {
	if spec.SessionID == "broken" {
		return omp.Session{}, errors.New("the listener refused the session")
	}
	o := &opened{ctx: ctx, spec: spec, sink: sink, done: make(chan struct{})}
	h.mu.Lock()
	h.sessions[spec.SessionID] = o
	h.mu.Unlock()
	go func() {
		<-ctx.Done()
		h.mu.Lock()
		h.closed = append(h.closed, spec.SessionID)
		h.mu.Unlock()
		close(o.done)
	}()
	return omp.Session{
		SocketPath: "/run/envoy/" + spec.SessionID + ".sock",
		Rebind: func(_ context.Context, next omp.Spec) error {
			h.mu.Lock()
			defer h.mu.Unlock()
			o.rebind = append(o.rebind, next)
			return nil
		},
		Done: o.done,
	}, nil
}

func (h *host) session(t *testing.T, id string) *opened {
	t.Helper()
	h.mu.Lock()
	defer h.mu.Unlock()
	o := h.sessions[id]
	if o == nil {
		t.Fatalf("the host opened no session %s", id)
	}
	return o
}

type whereOut struct {
	Socket string `json:"socket"`
}

func (h *host) tools(socketPath string) (*mcp.Server, error) {
	server := mcp.NewServer(&mcp.Implementation{Name: "fake-envoy-tools", Version: "1"}, nil)
	mcp.AddTool(server, &mcp.Tool{Name: "where", Description: "Name the socket of the calling session."},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, whereOut, error) {
			return nil, whereOut{Socket: socketPath}, nil
		})
	mcp.AddTool(server, &mcp.Tool{Name: "hold", Description: "Wait until the call is cancelled."},
		func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, struct{}, error) {
			h.held <- socketPath
			<-ctx.Done()
			h.released <- socketPath
			return nil, struct{}{}, ctx.Err()
		})
	mcp.AddTool(server, &mcp.Tool{Name: "refuse", Description: "Fail as a tool."},
		func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
			return nil, struct{}{}, errors.New("the listener is not connected")
		})
	return server, nil
}

type settlements struct {
	mu  sync.Mutex
	got []string
}

func (s *settlements) settle(e abi.Evidence) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, e.Status)
}

func (s *settlements) seen() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.got)
}

type frameNote struct {
	SessionID  string      `json:"sessionId"`
	Generation int         `json:"generation"`
	FrameID    string      `json:"frameId"`
	Message    abi.Message `json:"message"`
	Why        string      `json:"why"`
}

type openAnswer struct {
	SessionID     string   `json:"sessionId"`
	Generation    int      `json:"generation"`
	ProtocolMajor int      `json:"protocolMajor"`
	Capabilities  []string `json:"capabilities"`
	SocketPath    string   `json:"socketPath"`
}

func session(id string, generation int) map[string]any {
	return map[string]any{"sessionId": id, "generation": generation}
}

func toolCall(name string, ref map[string]any) map[string]any {
	params := map[string]any{"name": name, "arguments": map[string]any{}}
	if ref != nil {
		params["_meta"] = map[string]any{"legion/session": ref}
	}
	return params
}

func initialize(t *testing.T, p *peer) {
	t.Helper()
	answer := p.call("initialize", map[string]any{
		"protocolVersion": "2025-06-18", "capabilities": map[string]any{},
		"clientInfo": map[string]any{"name": "pi-envoy", "version": "test"},
	})
	ok(t, answer, "initialize")
	if got := decode[struct {
		ProtocolVersion string `json:"protocolVersion"`
	}](t, answer.Result).ProtocolVersion; got != "2025-06-18" {
		t.Fatalf("initialize negotiated %q, want the version the client asked for", got)
	}
	p.notify("notifications/initialized", map[string]any{})
}

func TestOneOhMyPiPipeServesItsSessions(t *testing.T) {
	h := newHost()
	p := start(t, omp.Options{Open: h.open, Tools: h.tools})
	initialize(t, p)

	open := p.call("session/open", map[string]any{
		"sessionId": "s1", "generation": 3, "protocolMajor": 1, "dir": "/work/a", "title": "first",
		"seenEventIds": []string{"m0"},
		"sources":      []map[string]any{{"kind": "sessions", "sessions": []string{"root"}}},
		"capabilities": []string{"modes"},
	})
	ok(t, open, "open")
	answer := decode[openAnswer](t, open.Result)
	if answer.SessionID != "s1" || answer.Generation != 3 || answer.ProtocolMajor != 1 || answer.SocketPath != "/run/envoy/s1.sock" {
		t.Fatalf("open answered %+v", answer)
	}
	if !slices.Contains(answer.Capabilities, "session-generation") || !slices.Contains(answer.Capabilities, "frame-commit") {
		t.Fatalf("open answered capabilities %v, want session-generation and frame-commit", answer.Capabilities)
	}
	s1 := h.session(t, "s1")
	if s1.spec.Dir != "/work/a" || s1.spec.Title != "first" || !slices.Equal(s1.spec.SeenEventIDs, []string{"m0"}) || !slices.Equal(s1.spec.Capabilities, []string{"modes"}) {
		t.Fatalf("the host got spec %+v", s1.spec)
	}
	sources, err := s1.sink.Sources(context.Background())
	if err != nil || len(sources) != 1 || sources[0].Kind != "sessions" || !slices.Equal(sources[0].Sessions, []string{"root"}) {
		t.Fatalf("the sink states sources %+v, %v", sources, err)
	}

	refused(t, p.call("session/open", map[string]any{"sessionId": "s1", "generation": 3, "protocolMajor": 1, "dir": "/work/a"}), "an open that does not raise the generation")
	refused(t, p.call("session/open", map[string]any{"sessionId": "s2", "generation": 1, "protocolMajor": 2, "dir": "/work/b"}), "an open of another protocol major")
	if failed := p.call("session/open", map[string]any{"sessionId": "broken", "generation": 1, "protocolMajor": 1, "dir": "/work/c"}); failed.Error == nil {
		t.Fatal("an open that the host could not start was answered as opened")
	}

	var first settlements
	m1 := abi.Message{ID: "m1", At: "2027-01-02T15:00:00Z", From: "peer", Topic: "agent.s1", Text: "hello", State: "new"}
	if err := s1.sink.Deliver(context.Background(), m1, first.settle); err != nil {
		t.Fatal(err)
	}
	delivered := decode[frameNote](t, p.note().Params)
	if delivered.SessionID != "s1" || delivered.Generation != 3 || delivered.FrameID == "" || delivered.Message != m1 {
		t.Fatalf("frame/deliver carried %+v", delivered)
	}
	if got := first.seen(); len(got) != 0 {
		t.Fatalf("the frame settled before any commit: %v", got)
	}

	ok(t, p.call("frame/commit", map[string]any{"sessionId": "s1", "generation": 3, "frameId": delivered.FrameID, "evidence": map[string]any{"status": "waiting"}}), "a waiting commit")
	if got := first.seen(); !slices.Equal(got, []string{abi.Waiting}) {
		t.Fatalf("after a waiting commit the sink reported %v", got)
	}

	rebind := p.call("session/rebind", map[string]any{
		"sessionId": "s1", "generation": 4, "dir": "/work/a2", "title": "renamed",
		"sources": []map[string]any{{"kind": "none"}},
	})
	ok(t, rebind, "rebind")
	if got := decode[openAnswer](t, rebind.Result); got.Generation != 4 || got.SocketPath != "/run/envoy/s1.sock" {
		t.Fatalf("rebind answered %+v", got)
	}
	again := decode[frameNote](t, p.note().Params)
	if again.FrameID != delivered.FrameID || again.Generation != 4 || again.Message != m1 {
		t.Fatalf("after the rebind the unsettled frame came again as %+v, want frame %s under generation 4", again, delivered.FrameID)
	}
	h.mu.Lock()
	rebound := slices.Clone(s1.rebind)
	h.mu.Unlock()
	if len(rebound) != 1 || rebound[0].Dir != "/work/a2" || rebound[0].Title != "renamed" {
		t.Fatalf("the host saw rebinds %+v", rebound)
	}
	if sources, _ := s1.sink.Sources(context.Background()); len(sources) != 1 || sources[0].Kind != "none" {
		t.Fatalf("after the rebind the sink states sources %+v", sources)
	}
	refused(t, p.call("session/rebind", map[string]any{"sessionId": "s1", "generation": 4, "dir": "/work/a2"}), "a rebind that does not raise the generation")

	refused(t, p.call("frame/commit", map[string]any{"sessionId": "s1", "generation": 3, "frameId": delivered.FrameID, "evidence": map[string]any{"status": "applied"}}), "a commit under the generation before the rebind")
	if got := first.seen(); !slices.Equal(got, []string{abi.Waiting}) {
		t.Fatalf("a stale commit reached the sink: %v", got)
	}
	ok(t, p.call("frame/commit", map[string]any{"sessionId": "s1", "generation": 4, "frameId": delivered.FrameID, "evidence": map[string]any{"status": "applied"}}), "an applied commit")
	if got := first.seen(); !slices.Equal(got, []string{abi.Waiting, abi.Applied}) {
		t.Fatalf("after the applied commit the sink reported %v", got)
	}
	refused(t, p.call("frame/commit", map[string]any{"sessionId": "s1", "generation": 4, "frameId": delivered.FrameID, "evidence": map[string]any{"status": "applied"}}), "a second commit of a settled frame")
	if got := first.seen(); len(got) != 2 {
		t.Fatalf("a settled frame settled again: %v", got)
	}

	var repeat settlements
	if err := s1.sink.Deliver(context.Background(), abi.Message{ID: "m0", Text: "shown before"}, repeat.settle); err != nil {
		t.Fatal(err)
	}
	shown := decode[frameNote](t, p.note().Params)
	ok(t, p.call("frame/commit", map[string]any{"sessionId": "s1", "generation": 4, "frameId": shown.FrameID, "evidence": map[string]any{"status": "already-applied"}}), "an already-applied commit")
	if got := repeat.seen(); !slices.Equal(got, []string{abi.AlreadyApplied}) {
		t.Fatalf("an already-applied commit reported %v", got)
	}

	var withdrawn settlements
	if err := s1.sink.Deliver(context.Background(), abi.Message{ID: "m2", Text: "late"}, withdrawn.settle); err != nil {
		t.Fatal(err)
	}
	late := decode[frameNote](t, p.note().Params)
	s1.sink.Withdraw("m2", "the listener took it back")
	gone := p.note()
	if gone.Method != "frame/withdraw" {
		t.Fatalf("after a withdraw the server sent %s", gone.Method)
	}
	if w := decode[frameNote](t, gone.Params); w.FrameID != late.FrameID || w.Generation != 4 || w.Why != "the listener took it back" {
		t.Fatalf("frame/withdraw carried %+v", w)
	}
	refused(t, p.call("frame/commit", map[string]any{"sessionId": "s1", "generation": 4, "frameId": late.FrameID, "evidence": map[string]any{"status": "applied"}}), "a commit of a withdrawn frame")
	if got := withdrawn.seen(); len(got) != 0 {
		t.Fatalf("a withdrawn frame settled: %v", got)
	}

	list := p.call("tools/list", map[string]any{})
	ok(t, list, "tools/list")
	var names []string
	for _, tool := range decode[struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}](t, list.Result).Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{"hold", "refuse", "where"}) {
		t.Fatalf("tools/list named %v", names)
	}

	refused(t, p.call("tools/call", toolCall("where", nil)), "a tool call that names no session")
	refused(t, p.call("tools/call", toolCall("where", session("s1", 3))), "a tool call under the generation before the rebind")
	refused(t, p.call("tools/call", toolCall("where", session("s9", 1))), "a tool call of a session that is not open")
	where := p.call("tools/call", toolCall("where", session("s1", 4)))
	ok(t, where, "a tool call")
	if got := decode[struct {
		StructuredContent whereOut `json:"structuredContent"`
		IsError           bool     `json:"isError"`
	}](t, where.Result); got.IsError || got.StructuredContent.Socket != "/run/envoy/s1.sock" {
		t.Fatalf("the tool answered %s", where.Result)
	}
	failing := p.call("tools/call", toolCall("refuse", session("s1", 4)))
	ok(t, failing, "a tool that fails")
	if got := decode[struct {
		IsError bool `json:"isError"`
		Content []struct {
			Text string `json:"text"`
		} `json:"content"`
	}](t, failing.Result); !got.IsError || len(got.Content) == 0 || got.Content[0].Text != "the listener is not connected" {
		t.Fatalf("a failing tool answered %s", failing.Result)
	}

	held, reply := p.request("tools/call", toolCall("hold", session("s1", 4)))
	select {
	case <-h.held:
	case <-time.After(wait):
		t.Fatal("the held tool never started")
	}
	p.notify("notifications/cancelled", map[string]any{"requestId": held, "reason": "the person pressed escape"})
	select {
	case socket := <-h.released:
		if socket != "/run/envoy/s1.sock" {
			t.Fatalf("the cancellation reached the tool of %s", socket)
		}
	case <-time.After(wait):
		t.Fatal("the cancellation never reached the tool")
	}
	select {
	case <-reply:
	case <-time.After(100 * time.Millisecond):
	}

	refused(t, p.call("session/close", session("s1", 3)), "a close under an old generation")
	ok(t, p.call("session/close", session("s1", 4)), "close")
	select {
	case <-s1.done:
	case <-time.After(wait):
		t.Fatal("closing the session did not end its context")
	}
	refused(t, p.call("tools/call", toolCall("where", session("s1", 4))), "a tool call after the close")
	if err := s1.sink.Deliver(context.Background(), abi.Message{ID: "m3"}, func(abi.Evidence) {}); err == nil {
		t.Fatal("a closed session's sink took a message")
	}
	p.quiet()

	ok(t, p.call("session/open", map[string]any{"sessionId": "s2", "generation": 1, "protocolMajor": 1, "dir": "/work/b"}), "a second session")
	s2 := h.session(t, "s2")
	_ = p.in.Close()
	select {
	case <-p.ended:
		if p.err != nil {
			t.Fatalf("Serve returned %v after its input ended", p.err)
		}
	case <-time.After(wait):
		t.Fatal("Serve did not end after its input ended")
	}
	select {
	case <-s2.done:
	default:
		t.Fatal("the end of the pipe left a session open")
	}
}

func TestTheServerAnswersAMethodItDoesNotKnow(t *testing.T) {
	h := newHost()
	p := start(t, omp.Options{Open: h.open, Tools: h.tools})
	answer := p.call("session/fork", map[string]any{})
	if answer.Error == nil || answer.Error.Code != -32601 || answer.Error.Message == "" {
		t.Fatalf("an unknown method answered %+v", answer)
	}
}
