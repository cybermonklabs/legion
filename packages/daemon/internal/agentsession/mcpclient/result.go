package mcpclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptrace"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The statuses. A server is StatusOK or StatusUnavailable. A call is StatusOK; StatusError, which
// covers a call that never left this process, an HTTP 4xx answer, a JSON-RPC error answer, and a
// result that says isError, after which the tool did run; StatusTimeout (it passed its deadline and
// was cancelled at the server); or StatusMayHaveRun (it may have reached the server, and no answer
// came back). No status permits sending the call again: only the call's own idempotency key, the
// value under legionacp.KeyToolCallID, can make a second send safe.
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

// maxFrame bounds one JSON-RPC message a server sends on stdio or in a server-sent event, both as
// the SDK reads it (the transports' MaxLineLength and MaxEventSize) and as the capture keeps it. It
// holds a 64 MiB result with room for its JSON escapes and the message around it; the SDK's own
// bound, 16 MiB, refuses such a result. A JSON response body has no bound, as the SDK reads it
// whole.
const maxFrame = 96 << 20

// capture is what the transport saw of one tools/call: its JSON-RPC id, whether it may have reached
// the server, the bytes of the answer's result or error member as they arrived, and whether the
// server's last answer to a request made under it was 401. Call puts one in the call's context,
// and connect one in the connect's, where the stdio connection (stdioConn), the HTTP transport
// (captureTransport) and the OAuth handler's transport (storedTokens.watch) find it.
type capture struct {
	mu        sync.Mutex
	attempted bool
	retried   bool
	id        string
	sent      bool
	result    []byte
	errorBody []byte
	refused   bool
	refreshed bool
}

// errSentOnce is the transport's refusal of a second attempt at one tools/call. The SDK sends a call
// again after a redirect, after its OAuth handler answered a 401 or 403, and after a header mismatch;
// the first attempt can have reached the server, so a call goes out at most once.
var errSentOnce = errors.New("refused to send the tools/call again: a call goes to its server at most once")

type captureKey struct{}

func withCapture(ctx context.Context, c *capture) context.Context {
	return context.WithValue(ctx, captureKey{}, c)
}

func captureOf(ctx context.Context) *capture {
	c, _ := ctx.Value(captureKey{}).(*capture)
	return c
}

// claim starts the one attempt at the call, under id. It is false when an attempt began already, and
// the transport then sends nothing.
func (c *capture) claim(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.attempted {
		c.retried = true
		return false
	}
	c.attempted, c.id = true, id
	return true
}

// wasRetried reports whether the SDK tried to send the call a second time.
func (c *capture) wasRetried() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.retried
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

// setRefused records whether the server's answer to a request made under c was 401.
func (c *capture) setRefused(refused bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refused = refused
}

func (c *capture) wasRefused() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refused
}

// setRefreshed records that a refusal of the call's token was answered with a refresh, and the call
// was not sent again.
func (c *capture) setRefreshed() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.refreshed = true
}

func (c *capture) wasRefreshed() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.refreshed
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
			if !cp.claim(id) {
				return errSentOnce
			}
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
// request was written, unless the server refused it with a 4xx or sent it elsewhere with a 307 or
// 308, and reads the server's answer to it out of the response body (one JSON message, or
// server-sent events) as the SDK reads that body. It sends a captured call at most once.
type captureTransport struct {
	base http.RoundTripper
}

func (t captureTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	cp := captureOf(r.Context())
	if cp == nil || r.Method != http.MethodPost || r.Context().Err() != nil {
		return t.base.RoundTrip(r)
	}
	id, call := toolsCall(r)
	if !call {
		return t.base.RoundTrip(r)
	}
	if !cp.claim(id) {
		return nil, errSentOnce
	}
	var wrote bool
	var wroteMu sync.Mutex
	r = r.WithContext(httptrace.WithClientTrace(r.Context(), &httptrace.ClientTrace{
		WroteRequest: func(info httptrace.WroteRequestInfo) {
			wroteMu.Lock()
			wrote = wrote || info.Err == nil
			wroteMu.Unlock()
		},
	}))
	// Without GetBody the transport cannot rewind the body, so it never resends the call on a
	// reused connection that closes before answering, even with an Idempotency-Key header.
	r.GetBody = nil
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
	if sent && !refusedUnrun(resp.StatusCode) {
		cp.markSent()
	}
	sse := strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream")
	resp.Body = &answerReader{ReadCloser: resp.Body, sse: sse, id: id, capture: cp}
	return resp, nil
}

// refusedUnrun reports whether a status says the server did not act on the request: a 4xx refusal,
// or a 307 or 308 that names another place to send it (RFC 9110, 15.4.8 and 15.4.9).
func refusedUnrun(status int) bool {
	return status >= 400 && status < 500 || status == http.StatusTemporaryRedirect || status == http.StatusPermanentRedirect
}

// toolsCall reads r's body: the id of the tools/call it holds, and false only for a body read as
// some other message. A body it cannot read counts as a call with no id it knows, so its send is
// still marked and only its answer's bytes go uncaptured.
func toolsCall(r *http.Request) (id string, call bool) {
	if r.GetBody == nil {
		return "", true
	}
	body, err := r.GetBody()
	if err != nil {
		return "", true
	}
	// The whole body: the SDK holds it in memory already, and a truncated one does not parse.
	raw, err := io.ReadAll(body)
	_ = body.Close()
	var m wireMessage
	if err != nil || json.Unmarshal(raw, &m) != nil {
		return "", true
	}
	if m.Method == nil || *m.Method != "tools/call" || m.ID == nil {
		return "", false
	}
	return idKey(m.ID), true
}

// answerReader is a response body that hands the message answering its call to the call's capture
// while the SDK reads it: at the end of a JSON body, or at the end of each server-sent event.
type answerReader struct {
	io.ReadCloser
	sse     bool
	id      string
	capture *capture

	buf         []byte
	line        []byte
	lineDropped bool
	data        [][]byte
	dataDropped bool
	done        bool
}

func (a *answerReader) Read(p []byte) (int, error) {
	n, err := a.ReadCloser.Read(p)
	if a.sse {
		for _, b := range p[:n] {
			a.sseByte(b)
		}
	} else {
		// As the SDK reads a JSON body: whole, with no bound.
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

// sseByte reads one byte of an event stream. A line longer than maxFrame drops its whole event, as
// the SDK refuses such an event.
func (a *answerReader) sseByte(b byte) {
	if b != '\n' {
		if len(a.line) < maxFrame {
			a.line = append(a.line, b)
		} else {
			a.lineDropped = true
		}
		return
	}
	line := bytes.TrimSuffix(a.line, []byte("\r"))
	dropped := a.lineDropped
	a.line, a.lineDropped = a.line[:0], false
	switch {
	case dropped:
		a.dataDropped = true
	case len(line) == 0:
		if len(a.data) > 0 && !a.dataDropped {
			a.message(bytes.Join(a.data, []byte("\n")))
		}
		a.data, a.dataDropped = nil, false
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
