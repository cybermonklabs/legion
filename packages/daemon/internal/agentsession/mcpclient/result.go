package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The statuses. A server is StatusOK or StatusUnavailable; a call is StatusOK, StatusError (it
// never left this process, the server answered a JSON-RPC error, or the tool's result says
// isError), StatusTimeout (it passed its deadline and was cancelled at the server), or
// StatusMayHaveRun (it may have reached the server, and no answer came back).
const (
	StatusOK          = "ok"
	StatusUnavailable = "unavailable"
	StatusError       = "error"
	StatusTimeout     = "timeout"
	StatusMayHaveRun  = "may_have_run"
)

// Outcome is what one call came to. Raw is the answer as the server sent it: the bytes of the
// result member of its JSON-RPC answer, or of the error member for a JSON-RPC error; Result is the
// result as the SDK read it.
type Outcome struct {
	Status string
	Result *mcp.CallToolResult
	Raw    []byte
}

// maxFrame bounds the bytes kept of one answer while it is read: the SDK refuses a larger stdio line
// or SSE event itself.
const maxFrame = mcp.DefaultMaxLineLength

// capture is what the transport saw of one tools/call: its JSON-RPC id, whether it may have reached
// the server, and the bytes of the answer's result or error member as they arrived. Call puts one
// in the call's context, where the stdio connection (stdioConn) and the HTTP transport
// (captureTransport) find it.
type capture struct {
	mu        sync.Mutex
	id        string
	sent      bool
	result    []byte
	errorBody []byte
}

type captureKey struct{}

func withCapture(ctx context.Context, c *capture) context.Context {
	return context.WithValue(ctx, captureKey{}, c)
}

func captureOf(ctx context.Context) *capture {
	c, _ := ctx.Value(captureKey{}).(*capture)
	return c
}

// begin starts an attempt at the call under id. The SDK sends a call again under a new id only
// after the server refused it unrun (a header mismatch), so an attempt drops the earlier answer.
func (c *capture) begin(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.id, c.result, c.errorBody = id, nil, nil
}

func (c *capture) markSent() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent = true
}

// answer keeps an answer's members when it answers the current attempt.
func (c *capture) answer(id string, result, errorBody []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if id == c.id {
		c.result, c.errorBody = result, errorBody
	}
}

func (c *capture) state() (id string, sent bool, result, errorBody []byte) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.id, c.sent, c.result, c.errorBody
}

// idKey is a JSON-RPC id as its compact JSON text, the one form both a decoded jsonrpc.ID and the
// bytes of a frame give.
func idKey(raw []byte) string {
	var b bytes.Buffer
	if json.Compact(&b, raw) != nil {
		return string(raw)
	}
	return b.String()
}

func idOf(id jsonrpc.ID) string {
	raw, err := json.Marshal(id.Raw())
	if err != nil {
		return ""
	}
	return string(raw)
}

// wireMessage is the members of a JSON-RPC message the capture reads.
type wireMessage struct {
	ID     json.RawMessage  `json:"id"`
	Method *string          `json:"method"`
	Result json.RawMessage  `json:"result"`
	Error  json.RawMessage  `json:"error"`
	Params *json.RawMessage `json:"params"`
}

// messages is the JSON-RPC messages of one frame: one message, or a batch.
func messages(frame []byte) []wireMessage {
	frame = bytes.TrimSpace(frame)
	var batch []json.RawMessage
	if len(frame) > 0 && frame[0] == '[' {
		if json.Unmarshal(frame, &batch) != nil {
			return nil
		}
	} else {
		batch = []json.RawMessage{frame}
	}
	var out []wireMessage
	for _, raw := range batch {
		var m wireMessage
		if json.Unmarshal(raw, &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

// pendingCalls is the captures of a stdio connection's calls that wait for their answer, by id.
type pendingCalls struct {
	mu    sync.Mutex
	calls map[string]*capture
}

func (p *pendingCalls) add(id string, c *capture) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.calls == nil {
		p.calls = map[string]*capture{}
	}
	p.calls[id] = c
}

func (p *pendingCalls) take(id string) *capture {
	p.mu.Lock()
	defer p.mu.Unlock()
	c := p.calls[id]
	delete(p.calls, id)
	return c
}

// frame hands each JSON-RPC message the server wrote to the capture waiting for it.
func (p *pendingCalls) frame(frame []byte) {
	for _, m := range messages(frame) {
		if m.Method != nil || m.ID == nil {
			continue
		}
		id := idKey(m.ID)
		if c := p.take(id); c != nil {
			c.answer(id, m.Result, m.Error)
		}
	}
}

// stdioConn is the SDK's stdio connection, which marks a captured call sent as it writes it and
// registers it for its answer. The SDK's own client connection on stdio takes no session update,
// so this wrapper hides nothing of it from the SDK but the response dropper, which it forwards.
type stdioConn struct {
	mcp.Connection
	pending *pendingCalls
}

func (c *stdioConn) Write(ctx context.Context, msg jsonrpc.Message) error {
	if cp := captureOf(ctx); cp != nil && ctx.Err() == nil {
		if req, ok := msg.(*jsonrpc.Request); ok && req.IsCall() && req.Method == "tools/call" {
			id := idOf(req.ID)
			cp.begin(id)
			c.pending.add(id, cp)
			// A write that fails part way can still deliver the whole call, so the call counts as
			// sent from the moment its write starts.
			cp.markSent()
		}
	}
	return c.Connection.Write(ctx, msg)
}

func (c *stdioConn) DropResponse(id jsonrpc.ID) {
	if d, ok := c.Connection.(interface{ DropResponse(jsonrpc.ID) }); ok {
		d.DropResponse(id)
	}
}

// frameReader is a stdio server's output as the SDK reads it. It finds where each top-level JSON
// value ends, as the SDK's decoder does, and hands each one to frame before the SDK can act on
// it: the decoder returns a value only once its last byte has passed through Read.
type frameReader struct {
	r     io.Reader
	frame func([]byte)

	buf      []byte
	depth    int
	inString bool
	escaped  bool
	dropped  bool
}

func (f *frameReader) Read(p []byte) (int, error) {
	n, err := f.r.Read(p)
	for _, b := range p[:n] {
		f.scan(b)
	}
	return n, err
}

func (f *frameReader) scan(b byte) {
	if f.depth == 0 {
		if b != '{' && b != '[' {
			return
		}
		f.buf, f.dropped = f.buf[:0], false
	}
	if !f.dropped {
		if len(f.buf) >= maxFrame {
			f.buf, f.dropped = f.buf[:0], true
		} else {
			f.buf = append(f.buf, b)
		}
	}
	switch {
	case f.inString && f.escaped:
		f.escaped = false
	case f.inString && b == '\\':
		f.escaped = true
	case f.inString:
		f.inString = b != '"'
	case b == '"':
		f.inString = true
	case b == '{' || b == '[':
		f.depth++
	case b == '}' || b == ']':
		f.depth--
		if f.depth == 0 && !f.dropped {
			f.frame(f.buf)
		}
	}
}

// captureTransport is an MCP server's HTTP transport, which marks a captured call sent once its
// request was written, unless the server refused it with a 4xx, and reads the server's answer to it
// out of the response body (one JSON message, or server-sent events) as the SDK reads that body.
type captureTransport struct {
	base http.RoundTripper
}

func (t captureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	cp := captureOf(r.Context())
	if cp == nil || r.Method != http.MethodPost || r.GetBody == nil || r.Context().Err() != nil {
		return t.base.RoundTrip(r)
	}
	body, err := r.GetBody()
	if err != nil {
		return t.base.RoundTrip(r)
	}
	raw, err := io.ReadAll(io.LimitReader(body, maxFrame))
	_ = body.Close()
	var call wireMessage
	if err != nil || json.Unmarshal(raw, &call) != nil || call.Method == nil || *call.Method != "tools/call" || call.ID == nil {
		return t.base.RoundTrip(r)
	}
	id := idKey(call.ID)
	cp.begin(id)
	var wrote bool
	var wroteMu sync.Mutex
	r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			wroteMu.Lock()
			wrote = wrote || info.Err == nil
			wroteMu.Unlock()
		},
	}))
	resp, err := t.base.RoundTrip(r)
	wroteMu.Lock()
	sent := wrote
	wroteMu.Unlock()
	if err != nil {
		if sent {
			cp.markSent()
		}
		return nil, err
	}
	if sent && (resp.StatusCode < 400 || resp.StatusCode >= 500) {
		cp.markSent()
	}
	sse := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	resp.Body = &answerReader{ReadCloser: resp.Body, sse: sse, id: id, capture: cp}
	return resp, nil
}

// answerReader is a response body that hands the message answering its call to the call's capture
// while the SDK reads it: at the end of a JSON body, or at the end of each server-sent event.
type answerReader struct {
	io.ReadCloser
	sse     bool
	id      string
	capture *capture

	buf  []byte
	line []byte
	data [][]byte
	done bool
}

func (a *answerReader) Read(p []byte) (int, error) {
	n, err := a.ReadCloser.Read(p)
	if a.sse {
		for _, b := range p[:n] {
			a.sseByte(b)
		}
	} else if len(a.buf)+n <= maxFrame {
		a.buf = append(a.buf, p[:n]...)
	}
	if err == io.EOF {
		a.finish()
	}
	return n, err
}

func (a *answerReader) Close() error {
	a.finish()
	return a.ReadCloser.Close()
}

func (a *answerReader) finish() {
	if a.done {
		return
	}
	a.done = true
	if a.sse {
		a.sseByte('\n')
		a.sseByte('\n')
		return
	}
	a.message(a.buf)
}

func (a *answerReader) sseByte(b byte) {
	if b != '\n' {
		if len(a.line) < maxFrame {
			a.line = append(a.line, b)
		}
		return
	}
	line := bytes.TrimSuffix(a.line, []byte("\r"))
	a.line = a.line[:0]
	switch {
	case len(line) == 0:
		if len(a.data) > 0 {
			a.message(bytes.Join(a.data, []byte("\n")))
		}
		a.data = nil
	case bytes.HasPrefix(line, []byte("data:")):
		data := bytes.TrimPrefix(bytes.TrimPrefix(line, []byte("data:")), []byte(" "))
		a.data = append(a.data, bytes.Clone(data))
	}
}

func (a *answerReader) message(frame []byte) {
	for _, m := range messages(frame) {
		if m.Method == nil && m.ID != nil && idKey(m.ID) == a.id {
			a.capture.answer(a.id, m.Result, m.Error)
		}
	}
}
