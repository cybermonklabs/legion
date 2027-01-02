// Package testserver is MCP servers on the official Go SDK, and a local OAuth authorization server,
// for the harness's MCP tests. A server speaks the protocol versions its test names, serves over
// stdio (the mcptestserver binary) or Streamable HTTP, and appends to its record file one JSON line
// for its start, for every call it gets (the call's _meta and JSON-RPC id), for every cancellation,
// and for every answer it sends with the answer's bytes as they went out, so a test reads what
// reached the server and compares the bytes a client kept with the ones the server wrote.
package testserver

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
)

// Tool is one of the tools a test server can serve.
type Tool string

// The tools. Echo answers its text argument. Big answers N characters of "x" and one NUL. Block
// waits until the server is released (Release, or SIGUSR1 to mcptestserver), the call is
// cancelled, or the server is killed. AddTool adds the tool extra, which makes the SDK send
// list_changed. A and B answer their own names.
const (
	Echo    Tool = "echo"
	Big     Tool = "big"
	Block   Tool = "block"
	AddTool Tool = "add_tool"
	A       Tool = "a"
	B       Tool = "b"
	Cat     Tool = "cat"
)

// Tools is every tool a server serves when its test names none.
var Tools = []Tool{Echo, Big, Block, AddTool, A, B}

// SessionHeader is the request header a call's record line keeps, so a test can tell whose
// credential a call carried.
const SessionHeader = "X-Test-Session"

// The kinds of a record line.
const (
	KindStarted   = "started"
	KindCall      = "call"
	KindCancelled = "cancelled"
	KindResponse  = "response"
)

// Line is one line of a record file. A started line holds the serving process's ids, its working
// directory and the names of its environment variables; a call line its tool, JSON-RPC id, _meta
// and the SessionHeader it came with; a cancelled line the id of the cancelled call and its cause,
// a notifications/cancelled or why a block call's context ended; a response line the id it answers
// and the exact bytes of its result or error member.
type Line struct {
	Kind    string          `json:"kind"`
	PID     int             `json:"pid,omitempty"`
	PPID    int             `json:"ppid,omitempty"`
	PGID    int             `json:"pgid,omitempty"`
	UID     int             `json:"uid"`
	Cwd     string          `json:"cwd,omitempty"`
	Env     []string        `json:"env,omitempty"`
	Tool    string          `json:"tool,omitempty"`
	ID      json.RawMessage `json:"id,omitempty"`
	Meta    map[string]any  `json:"meta,omitempty"`
	Session string          `json:"session,omitempty"`
	Result  []byte          `json:"result,omitempty"`
	Error   []byte          `json:"error,omitempty"`
	Cause   string          `json:"cause,omitempty"`
}

// Server is one MCP server and the record it appends to.
type Server struct {
	mcp       *mcp.Server
	protocols []string
	json      bool

	mu      sync.Mutex
	record  *os.File
	release chan struct{}
}

// New is a server that speaks only protocols (the SDK's ServerOptions.SupportedProtocolVersions),
// serving tools, or every tool of Tools when none is named.
func New(protocols []string, tools ...Tool) *Server {
	if len(tools) == 0 {
		tools = Tools
	}
	s := &Server{protocols: protocols, release: make(chan struct{})}
	s.mcp = mcp.NewServer(&mcp.Implementation{Name: "legion-mcptestserver", Version: "1"},
		&mcp.ServerOptions{SupportedProtocolVersions: protocols})
	s.mcp.AddReceivingMiddleware(s.recordCancellations)
	for _, t := range tools {
		s.add(t)
	}
	return s
}

// Record makes s append its lines to path, created when missing, and returns s.
func (s *Server) Record(path string) (*Server, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o666)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	s.record = f
	s.mu.Unlock()
	return s, nil
}

// Release ends every block call, the ones waiting now and later ones at once.
func (s *Server) Release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	select {
	case <-s.release:
	default:
		close(s.release)
	}
}

func (s *Server) write(l Line) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.record == nil {
		return
	}
	line, err := json.Marshal(l)
	if err != nil {
		panic(err)
	}
	_, _ = s.record.Write(append(line, '\n'))
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func (s *Server) add(t Tool) {
	schema := json.RawMessage(`{"type":"object"}`)
	desc := map[Tool]string{
		Echo:    "answers its text argument",
		Big:     "answers n characters and one NUL",
		Block:   "waits until the server is released",
		AddTool: "adds the tool extra",
		A:       "answers a",
		B:       "answers b",
		Cat:     "reads the file named by path",
	}[t]
	switch t {
	case Echo:
		schema = json.RawMessage(`{"type":"object","properties":{"text":{"type":"string"}},"required":["text"]}`)
	case Big:
		schema = json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer"}},"required":["n"]}`)
	case Cat:
		schema = json.RawMessage(`{"type":"object","properties":{"path":{"type":"string"}},"required":["path"]}`)
	}
	s.mcp.AddTool(&mcp.Tool{Name: string(t), Description: desc, InputSchema: schema}, s.recorded(func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		switch t {
		case Echo:
			var args struct{ Text string }
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return nil, err
			}
			return text(args.Text), nil
		case Big:
			var args struct{ N int }
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return nil, err
			}
			r := text(strings.Repeat("x", args.N) + "\x00")
			// Keys out of order, as a server may write them: a client that keeps the bytes it got
			// keeps this order, and one that marshals what it decoded sorts them.
			r.StructuredContent = json.RawMessage(fmt.Sprintf(`{"n":%d,"length":%d}`, args.N, args.N+1))
			return r, nil
		case Block:
			select {
			case <-s.release:
				return text("released"), nil
			case <-ctx.Done():
				// A 2026-07-28 call over HTTP is cancelled by the end of its request, which no
				// notification reaches; the handler's context ends either way.
				id, _ := json.Marshal(req.ID.Raw())
				s.write(Line{Kind: KindCancelled, ID: id, UID: os.Getuid(), Cause: context.Cause(ctx).Error()})
				return nil, ctx.Err()
			}
		case AddTool:
			s.mcp.AddTool(&mcp.Tool{Name: "extra", Description: "answers extra", InputSchema: json.RawMessage(`{"type":"object"}`)},
				s.recorded(func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) { return text("extra"), nil }))
			return text("added extra"), nil
		case Cat:
			var args struct{ Path string }
			if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
				return nil, err
			}
			data, err := os.ReadFile(args.Path)
			if err != nil {
				r := text(err.Error())
				r.IsError = true
				return r, nil
			}
			return text(string(data)), nil
		}
		return text(string(t)), nil
	}))
}

// recorded writes a call line before h runs.
func (s *Server) recorded(h mcp.ToolHandler) mcp.ToolHandler {
	return func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		id, _ := json.Marshal(req.ID.Raw())
		l := Line{Kind: KindCall, Tool: req.Params.Name, ID: id, Meta: req.Params.Meta, UID: os.Getuid()}
		if req.Extra != nil && req.Extra.Header != nil {
			l.Session = req.Extra.Header.Get(SessionHeader)
		}
		s.write(l)
		return h(ctx, req)
	}
}

func (s *Server) recordCancellations(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if p, ok := req.GetParams().(*mcp.CancelledParams); ok && method == "notifications/cancelled" {
			id, _ := json.Marshal(p.RequestID)
			s.write(Line{Kind: KindCancelled, ID: id, UID: os.Getuid(), Cause: method})
		}
		return next(ctx, method, req)
	}
}

// recordResponse writes a response line for one JSON-RPC message the server sent, when it is an
// answer.
func (s *Server) recordResponse(msg []byte) {
	var m struct {
		ID     json.RawMessage `json:"id"`
		Result json.RawMessage `json:"result"`
		Error  json.RawMessage `json:"error"`
	}
	if json.Unmarshal(msg, &m) != nil || m.ID == nil || (m.Result == nil && m.Error == nil) {
		return
	}
	s.write(Line{Kind: KindResponse, ID: m.ID, Result: m.Result, Error: m.Error, UID: os.Getuid()})
}

// ServeStdio serves one client on standard input and output until it leaves or ctx ends, after a
// started line.
func (s *Server) ServeStdio(ctx context.Context) error {
	var env []string
	for _, kv := range os.Environ() {
		name, _, _ := strings.Cut(kv, "=")
		env = append(env, name)
	}
	slices.Sort(env)
	pgid, _ := syscall.Getpgid(0)
	cwd, _ := os.Getwd()
	s.write(Line{Kind: KindStarted, PID: os.Getpid(), PPID: os.Getppid(), PGID: pgid, UID: os.Getuid(), Cwd: cwd, Env: env})
	return s.mcp.Run(ctx, &mcp.IOTransport{Reader: os.Stdin, Writer: &frameWriter{w: os.Stdout, s: s}})
}

// frameWriter is standard output as the SDK writes it: one whole newline-ended frame a Write.
type frameWriter struct {
	w io.Writer
	s *Server
}

func (f *frameWriter) Write(p []byte) (int, error) {
	f.s.recordResponse(bytes.TrimRight(p, "\r\n"))
	return f.w.Write(p)
}

func (f *frameWriter) Close() error { return nil }

// AnswerJSON makes Handler answer each request with one JSON body instead of an event stream, and
// returns s.
func (s *Server) AnswerJSON() *Server {
	s.json = true
	return s
}

// Handler serves the server over Streamable HTTP at every path. A server that speaks 2026-07-28
// serves each request on its own, as the SDK serves that protocol only statelessly; one that speaks
// only older versions keeps a session per client.
func (s *Server) Handler() http.Handler {
	stateless := len(s.protocols) == 0 || slices.ContainsFunc(s.protocols, func(v string) bool { return v >= "2026-07-28" })
	// A 2026-07-28 client cancels a call by ending its request: the call's context ends with it.
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s.mcp },
		&mcp.StreamableHTTPOptions{Stateless: stateless, PropagateRequestCancellation: true, JSONResponse: s.json})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rw := &responseRecorder{ResponseWriter: w}
		h.ServeHTTP(rw, r)
		for _, msg := range rw.messages() {
			s.recordResponse(msg)
		}
	})
}

// RequireBearer is Handler that answers 401 to a request without "Authorization: Bearer token".
func (s *Server) RequireBearer(token string) http.Handler {
	h := s.Handler()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "no valid bearer token", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}

// ProtectedResourcePath is where Protected serves its protected resource metadata (RFC 9728), at
// the path of its MCP endpoint /mcp.
const ProtectedResourcePath = "/.well-known/oauth-protected-resource/mcp"

// Protected serves the server at /mcp to requests that carry an access token as issued
// for the resource http://<host>/mcp, and the protected resource metadata that names as's
// issuer. A request without such a token is answered 401 with the metadata's URL in its
// WWW-Authenticate challenge.
func (s *Server) Protected(as *OAuthServer) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc(ProtectedResourcePath, func(w http.ResponseWriter, r *http.Request) {
		auth.ProtectedResourceMetadataHandler(&oauthex.ProtectedResourceMetadata{
			Resource:             "http://" + r.Host + "/mcp",
			AuthorizationServers: []string{as.Issuer()},
		}).ServeHTTP(w, r)
	})
	h := s.Handler()
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		auth.RequireBearerToken(as.Verify, &auth.RequireBearerTokenOptions{
			ResourceMetadataURL: "http://" + r.Host + ProtectedResourcePath,
		})(h).ServeHTTP(w, r)
	})
	return mux
}

// responseRecorder keeps a copy of everything a handler writes, which the SDK writes as one JSON
// body or as server-sent events.
type responseRecorder struct {
	http.ResponseWriter
	body bytes.Buffer
}

func (r *responseRecorder) Write(p []byte) (int, error) {
	r.body.Write(p)
	return r.ResponseWriter.Write(p)
}

func (r *responseRecorder) Flush() {
	if f, ok := r.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (r *responseRecorder) Unwrap() http.ResponseWriter { return r.ResponseWriter }

// messages is each JSON-RPC message the handler wrote: its body, or the data of each event.
func (r *responseRecorder) messages() [][]byte {
	body := r.body.Bytes()
	if !strings.HasPrefix(r.Header().Get("Content-Type"), "text/event-stream") {
		if len(bytes.TrimSpace(body)) == 0 {
			return nil
		}
		return [][]byte{body}
	}
	var msgs [][]byte
	var data []string
	sc := bufio.NewScanner(bytes.NewReader(body))
	sc.Buffer(nil, 256<<20) // Past the largest event a client reads.
	for sc.Scan() {
		line := sc.Text()
		switch {
		case line == "":
			if len(data) > 0 {
				msgs = append(msgs, []byte(strings.Join(data, "\n")))
			}
			data = nil
		case strings.HasPrefix(line, "data:"):
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if len(data) > 0 {
		msgs = append(msgs, []byte(strings.Join(data, "\n")))
	}
	return msgs
}

// ReadRecord is every line of the record file at path.
func ReadRecord(path string) ([]Line, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	var lines []Line
	for i, text := range strings.Split(strings.TrimRight(string(raw), "\n"), "\n") {
		if text == "" {
			continue
		}
		var l Line
		if err := json.Unmarshal([]byte(text), &l); err != nil {
			return nil, fmt.Errorf("%s line %d: %w", path, i+1, err)
		}
		lines = append(lines, l)
	}
	return lines, nil
}
