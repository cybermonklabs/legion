package mcpclient

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	acp "github.com/coder/acp-go-sdk"
	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/auth/extauth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"

	"github.com/sjawhar/legion/daemon/internal/agentsession/hooks"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// MinProtocol is the oldest MCP protocol version a server may negotiate. The SDK offers 2026-07-28
// and falls back to 2025-11-25 itself; a server that answers with an older version is unavailable.
const MinProtocol = "2025-11-25"

// idleTimeout is how long a connection no list or call has used stays open, its stdio server's
// process with it.
const idleTimeout = 10 * time.Minute

// Tool is one tool of a server as List gives it: its name at the server, the name the model calls
// it by, and its description and schemas as the server wrote them.
type Tool struct {
	Server, Name, ModelName, Description   string
	InputSchema, OutputSchema, Annotations json.RawMessage
}

// ServerStatus is how a server answered a List: its placement, the protocol it negotiated, and
// StatusOK or StatusUnavailable with why. Omitted is for the caller, which names there the tools it
// leaves out of a window.
type ServerStatus struct {
	Server    string
	Placement hooks.Placement
	Protocol  string
	Status    string
	Error     string
	Omitted   []string
}

// ServerTools is a server's status and its tools, sorted by name.
type ServerTools struct {
	ServerStatus
	Tools []Tool
}

// ConnKey names one connection. Workspace separates the stdio server processes of two workspaces
// beside one executor; Session separates the connections of two sessions to a server of Auth
// session. A caller leaves each empty where it does not apply.
type ConnKey struct {
	Server, Workspace string
	Session           uuid.UUID
	Discovery         uuid.UUID // Nonzero only for a disposable, isolated tools/list connection.
}

// SessionAuth gives a session's own credential to the servers of Auth session, by wrapping the
// transport their requests go out on.
type SessionAuth interface {
	Transport(session uuid.UUID, base http.RoundTripper) http.RoundTripper
}

// Options configures a Manager. ToolCred, when set, is the user every stdio server runs as, so it
// cannot read this process's credentials.
type Options struct {
	SessionAuth SessionAuth
	Tokens      TokenStore
	ToolCred    *syscall.Credential
	Logger      *slog.Logger
}

// Manager keeps each server configuration's connection separate, even when its name is shared.
// Unused connections close after idleTimeout.
type Manager struct {
	o      Options
	log    *slog.Logger
	client *mcp.Client
	base   http.RoundTripper
	idle   time.Duration
	ctx    context.Context
	cancel context.CancelFunc

	mu      sync.Mutex
	conns   map[connKey]*conn
	oauth   map[string]*oauthServer
	stopped bool
}

// NewManager is a Manager with no connection yet.
func NewManager(o Options) *Manager {
	log := o.Logger
	if log == nil {
		log = slog.Default()
	}
	base := http.RoundTripper(&http.Transport{Proxy: http.ProxyFromEnvironment, ForceAttemptHTTP2: true})
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		base = t.Clone()
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Manager{
		o:   o,
		log: log,
		ctx: ctx, cancel: cancel,
		// No capability: the harness answers no elicitation, sampling or roots request.
		client: mcp.NewClient(&mcp.Implementation{Name: "legion-harness", Version: "1"},
			&mcp.ClientOptions{Logger: log, Capabilities: &mcp.ClientCapabilities{}}),
		base:  base,
		idle:  idleTimeout,
		conns: map[connKey]*conn{},
		oauth: map[string]*oauthServer{},
	}
}

type connKey struct {
	ConnKey
	digest [sha256.Size]byte
}

// conn is one connection, open or opening.
type conn struct {
	key   connKey
	ready chan struct{}

	// Set before ready closes.
	err      error
	protocol string
	cs       *mcp.ClientSession
	proc     *process
	oauth    *storedTokens

	// Guarded by the Manager's mu.
	users  int
	idle   *time.Timer
	closed bool

	gone atomic.Bool
}

// unavailableError is why a server cannot be used, with the protocol it negotiated, if any.
type unavailableError struct {
	protocol string
	err      error
}

func (e *unavailableError) Error() string { return e.err.Error() }
func (e *unavailableError) Unwrap() error { return e.err }

func specDigest(s ServerSpec) [sha256.Size]byte {
	s.Source = hooks.Source{}
	raw, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return sha256.Sum256(raw)
}

// SameServer reports whether two sources describe the same server configuration.
func SameServer(a, b ServerSpec) bool { return specDigest(a) == specDigest(b) }

// acquire is the open connection of k for s, one more use of it. Every user releases it.
func (m *Manager) acquire(ctx context.Context, k ConnKey, s ServerSpec) (*conn, error) {
	if p := serverProblems(s); len(p) > 0 {
		return nil, &unavailableError{err: errors.New(strings.Join(p, "; "))}
	}
	if err := m.preflight(ctx, k, s); err != nil {
		return nil, &unavailableError{err: err}
	}
	key := connKey{k, specDigest(s)}
	m.mu.Lock()
	if m.stopped {
		m.mu.Unlock()
		return nil, errors.New("MCP manager is stopped")
	}
	c := m.conns[key]
	if c != nil && (c.gone.Load() || c.failed()) {
		m.dropLocked(c)
		c = nil
	}
	if c == nil {
		c = &conn{key: key, ready: make(chan struct{})}
		m.conns[key] = c
		go m.connect(c, s)
	}
	c.users++
	if c.idle != nil {
		c.idle.Stop()
		c.idle = nil
	}
	m.mu.Unlock()
	select {
	case <-c.ready:
	case <-ctx.Done():
		m.release(c)
		return nil, ctx.Err()
	}
	if c.err != nil {
		m.mu.Lock()
		if m.conns[c.key] == c {
			delete(m.conns, c.key)
		}
		c.users--
		m.mu.Unlock()
		return nil, &unavailableError{protocol: c.protocol, err: c.err}
	}
	return c, nil
}

// release ends one use of c, and starts its idle time when it was the last.
func (m *Manager) release(c *conn) {
	m.mu.Lock()
	defer m.mu.Unlock()
	c.users--
	if c.users == 0 && !c.closed && m.conns[c.key] == c {
		c.idle = time.AfterFunc(m.idle, func() { m.closeIdle(c) })
	}
}

func (m *Manager) closeIdle(c *conn) {
	m.mu.Lock()
	if c.users > 0 || m.conns[c.key] != c {
		m.mu.Unlock()
		return
	}
	m.dropLocked(c)
	m.mu.Unlock()
}

// dropLocked takes c out of the Manager and shuts it, once it has finished opening.
func (m *Manager) dropLocked(c *conn) {
	if m.conns[c.key] == c {
		delete(m.conns, c.key)
	}
	if c.closed {
		return
	}
	c.closed = true
	if c.idle != nil {
		c.idle.Stop()
	}
	go func() {
		<-c.ready
		c.shut()
	}()
}

// Close closes every configuration of k's connection.
func (m *Manager) Close(k ConnKey) error {
	return m.closeConnections(&k)
}

// Shutdown closes every connection when its host stops.
func (m *Manager) Shutdown() { _ = m.closeConnections(nil) }

func (m *Manager) closeConnections(k *ConnKey) error {
	m.mu.Lock()
	if k == nil {
		m.stopped = true
		m.cancel()
	}
	var closing []*conn
	for key, c := range m.conns {
		if k != nil && key.ConnKey != *k {
			continue
		}
		delete(m.conns, key)
		c.closed = true
		if c.idle != nil {
			c.idle.Stop()
		}
		closing = append(closing, c)
	}
	m.mu.Unlock()
	var err error
	for _, c := range closing {
		<-c.ready
		err = errors.Join(err, c.shut())
	}
	return err
}

// failed reports whether c finished opening with an error: a connect whose first caller gave up
// waiting stays in the map until the next use replaces it.
func (c *conn) failed() bool {
	select {
	case <-c.ready:
		return c.err != nil
	default:
		return false
	}
}

func (c *conn) shut() error {
	var err error
	if c.cs != nil {
		err = c.cs.Close()
	}
	if c.proc != nil {
		c.proc.stop()
	}
	return err
}

// preflight is why s cannot be reached at all from this Manager: a credential it lacks.
func (m *Manager) preflight(ctx context.Context, k ConnKey, s ServerSpec) error {
	switch s.Auth {
	case AuthSession:
		if m.o.SessionAuth == nil {
			return errors.New("no session credential source")
		}
		if k.Session == uuid.Nil {
			return errors.New("auth session needs the session in the connection key")
		}
	case AuthOAuth:
		if m.o.Tokens == nil {
			return errors.New("no token store for OAuth tokens")
		}
		o, err := m.oauthServer(ctx, s)
		if err != nil {
			return err
		}
		tok, err := m.o.Tokens.Get(ctx, o.key)
		if err != nil {
			return err
		}
		if tok == nil {
			return loginNeeded(s.Name)
		}
	}
	return nil
}

// oauthServer is what discovery found of s's authorization, kept for the Manager's life.
func (m *Manager) oauthServer(ctx context.Context, s ServerSpec) (*oauthServer, error) {
	id := s.URL + "\x00" + s.OAuth.ClientID + "\x00" + s.OAuth.Resource
	m.mu.Lock()
	o := m.oauth[id]
	m.mu.Unlock()
	if o != nil {
		return o, nil
	}
	o, err := discover(ctx, oauthClient(m.base), s)
	if err != nil {
		return nil, err
	}
	m.mu.Lock()
	m.oauth[id] = o
	m.mu.Unlock()
	return o, nil
}

// connect opens c for s within s's startup timeout, and closes ready.
func (m *Manager) connect(c *conn, s ServerSpec) {
	defer close(c.ready)
	ctx, cancel := context.WithTimeout(m.ctx, startupTimeout(s))
	defer cancel()
	var transport mcp.Transport
	switch s.Type {
	case TypeStdio:
		p, err := m.start(c.key.ConnKey, s)
		if err != nil {
			c.err = err
			return
		}
		c.proc = p
		transport = p
	case TypeHTTP:
		t, st, err := m.httpTransport(ctx, c.key.ConnKey, s)
		if err != nil {
			c.err = err
			return
		}
		transport, c.oauth = t, st
	}
	// The initialize request's own record of a 401, which names a refused token's error.
	cp := &capture{}
	cs, err := m.client.Connect(withCapture(ctx, cp), transport, nil)
	if err != nil {
		if c.proc != nil {
			c.proc.stop()
			if tail := c.proc.stderrTail(); tail != "" {
				err = fmt.Errorf("%w; its stderr ends: %s", err, tail)
			}
		}
		c.err = c.oauth.named(cp, err)
		return
	}
	c.protocol = cs.InitializeResult().ProtocolVersion
	if c.protocol < MinProtocol {
		_ = cs.Close()
		if c.proc != nil {
			c.proc.stop()
		}
		c.err = fmt.Errorf("protocol %s below %s", c.protocol, MinProtocol)
		return
	}
	c.cs = cs
	go func() {
		_ = cs.Wait()
		c.gone.Store(true)
	}()
}

// List is s's tools, sorted by name, from the connection of k, or why s is unavailable.
func (m *Manager) List(ctx context.Context, k ConnKey, s ServerSpec) ServerTools {
	st := ServerTools{ServerStatus: ServerStatus{Server: s.Name, Placement: placement(s)}}
	unavailable := func(err error) ServerTools {
		st.Status, st.Error, st.Tools = StatusUnavailable, err.Error(), nil
		var u *unavailableError
		if errors.As(err, &u) && st.Protocol == "" {
			st.Protocol = u.protocol
		}
		return st
	}
	c, err := m.acquire(ctx, k, s)
	if err != nil {
		return unavailable(err)
	}
	defer m.release(c)
	st.Protocol = c.protocol
	listCtx, cancel := context.WithTimeout(ctx, startupTimeout(s))
	defer cancel()
	for t, err := range c.cs.Tools(listCtx, nil) {
		if err != nil {
			return unavailable(fmt.Errorf("list tools: %w", err))
		}
		tool, err := toolOf(s.Name, t)
		if err != nil {
			return unavailable(err)
		}
		st.Tools = append(st.Tools, tool)
	}
	slices.SortFunc(st.Tools, func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })
	st.Status = StatusOK
	return st
}

func toolOf(server string, t *mcp.Tool) (Tool, error) {
	tool := Tool{Server: server, Name: t.Name, ModelName: ModelName(server, t.Name), Description: t.Description}
	for _, f := range []struct {
		v    any
		into *json.RawMessage
	}{{t.InputSchema, &tool.InputSchema}, {t.OutputSchema, &tool.OutputSchema}, {t.Annotations, &tool.Annotations}} {
		if f.v == nil {
			continue
		}
		if a, ok := f.v.(*mcp.ToolAnnotations); ok && a == nil {
			continue
		}
		raw, err := json.Marshal(f.v)
		if err != nil {
			return Tool{}, fmt.Errorf("tool %s: %w", t.Name, err)
		}
		*f.into = raw
	}
	return tool, nil
}

// Call calls tool with args on s, over the connection of k, carrying meta in _meta. It never sends
// the call twice: the transport refuses the SDK's second attempt (errSentOnce). The error is nil
// exactly when the Outcome is StatusOK.
func (m *Manager) Call(ctx context.Context, k ConnKey, s ServerSpec, tool string, args json.RawMessage, meta Meta) (Outcome, error) {
	c, err := m.acquire(ctx, k, s)
	if err != nil {
		return Outcome{Status: StatusError}, fmt.Errorf("server unavailable: %w", err)
	}
	defer m.release(c)
	callCtx, cancel := context.WithTimeout(ctx, callTimeout(s))
	defer cancel()
	cp := &capture{}
	params := &mcp.CallToolParams{Name: tool, Meta: meta.Map()}
	if len(args) > 0 && string(args) != "null" {
		params.Arguments = args
	}
	res, err := c.cs.CallTool(withCapture(callCtx, cp), params)
	id, sent, result, errorBody := cp.state()
	if c.proc != nil {
		c.proc.pending.take(id)
	}
	switch {
	case err == nil && result == nil:
		// The SDK read an answer the capture did not see: keep the call's result, as the SDK read it.
		m.log.Error("mcpclient: the answer's bytes were not captured", "server", s.Name, "tool", tool)
		result, _ = json.Marshal(res)
		fallthrough
	case err == nil:
		if res.IsError {
			return Outcome{Status: StatusError, Result: res, Raw: result}, fmt.Errorf("%s answered %s with isError", s.Name, tool)
		}
		return Outcome{Status: StatusOK, Result: res, Raw: result}, nil
	case errorBody != nil:
		return Outcome{Status: StatusError, Raw: errorBody}, err
	case !sent && cp.wasRefreshed():
		return Outcome{Status: StatusError}, fmt.Errorf("not sent: %s refused the call's token, and a call is sent once: %w", s.Name, err)
	case !sent && cp.wasRetried():
		// The server refused the first attempt unrun (a 401 a client credentials handler answered),
		// and the SDK's second attempt was not sent.
		return Outcome{Status: StatusError}, fmt.Errorf("not sent: %s refused the call unrun, and a call is sent once: %w", s.Name, err)
	case !sent:
		return Outcome{Status: StatusError}, c.oauth.named(cp, fmt.Errorf("not sent: %w", err))
	case errors.Is(callCtx.Err(), context.DeadlineExceeded):
		return Outcome{Status: StatusTimeout}, fmt.Errorf("%s gave no answer to %s within its deadline; the call was cancelled: %w", s.Name, tool, err)
	default:
		return Outcome{Status: StatusMayHaveRun}, fmt.Errorf("%s may have run %s, and no answer came: %w", s.Name, tool, err)
	}
}

// httpTransport is the Streamable HTTP transport of an http server, with its auth, and its stored
// tokens' handler when its auth is oauth.
func (m *Manager) httpTransport(ctx context.Context, k ConnKey, s ServerSpec) (mcp.Transport, *storedTokens, error) {
	rt := m.base
	switch s.Auth {
	case AuthSession:
		rt = m.o.SessionAuth.Transport(k.Session, rt)
	case AuthBearerFile:
		rt = bearerFile{path: s.BearerTokenFile, base: rt}
	}
	if len(s.Headers) > 0 {
		rt = staticHeaders{headers: s.Headers, base: rt}
	}
	t := &mcp.StreamableClientTransport{
		Endpoint: s.URL,
		// The harness lists tools only when a window opens, so it needs no message the server sends
		// unasked.
		DisableStandaloneSSE: true,
		MaxEventSize:         maxFrame,
	}
	var st *storedTokens
	switch s.Auth {
	case AuthOAuth:
		o, err := m.oauthServer(ctx, s)
		if err != nil {
			return nil, nil, err
		}
		secret, err := clientSecret(s.OAuth)
		if err != nil {
			return nil, nil, err
		}
		st = &storedTokens{server: s.Name, o: o, secret: secret, tokens: m.o.Tokens, client: oauthClient(m.base)}
		t.OAuthHandler = st
		rt = st.watch(rt)
	case AuthClientCredentials:
		secret, err := clientSecret(s.OAuth)
		if err != nil {
			return nil, nil, err
		}
		h, err := extauth.NewClientCredentialsHandler(&extauth.ClientCredentialsHandlerConfig{
			Credentials: &oauthex.ClientCredentials{ClientID: s.OAuth.ClientID, ClientSecretAuth: &oauthex.ClientSecretAuth{ClientSecret: secret}},
			HTTPClient:  oauthClient(m.base),
		})
		if err != nil {
			return nil, nil, err
		}
		t.OAuthHandler = h
	}
	t.HTTPClient = &http.Client{Transport: captureTransport{base: rt}, CheckRedirect: refuseRedirect}
	return t, st, nil
}

// refuseRedirect is an MCP server's CheckRedirect: each request stays at the server's URL. A
// redirect could take a request and its credentials elsewhere, and a 307 or 308 sends a call's body
// again.
func refuseRedirect(r *http.Request, _ []*http.Request) error {
	return fmt.Errorf("the server redirected the request to %s://%s; an MCP request follows no redirect", r.URL.Scheme, r.URL.Host)
}

// oauthClient is a client for authorization metadata and token requests. It follows a redirect only
// within the origin of the request it redirects and with its method kept, as the SDK does on its own
// transports, since a token request's body holds the client's secret.
func oauthClient(base http.RoundTripper) *http.Client {
	return &http.Client{Transport: base, CheckRedirect: sameOriginRedirect}
}

func sameOriginRedirect(r *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return errors.New("stopped after 10 redirects")
	}
	from := via[len(via)-1].URL
	if r.URL.Scheme != from.Scheme || !strings.EqualFold(r.URL.Host, from.Host) || r.Method != via[0].Method {
		return fmt.Errorf("refused a redirect from %s://%s to another origin or method", from.Scheme, from.Host)
	}
	return nil
}

var _ auth.OAuthHandler = (*storedTokens)(nil)

// bearerFile sends the token in path, read again for each request so a rotated file takes effect.
type bearerFile struct {
	path string
	base http.RoundTripper
}

func (b bearerFile) RoundTrip(r *http.Request) (*http.Response, error) {
	raw, err := os.ReadFile(b.path)
	if err != nil {
		return nil, fmt.Errorf("read the bearer token file: %w", err)
	}
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(raw)))
	return b.base.RoundTrip(r)
}

type staticHeaders struct {
	headers map[string]string
	base    http.RoundTripper
}

func (h staticHeaders) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	for name, value := range h.headers {
		r.Header.Set(name, value)
	}
	return h.base.RoundTrip(r)
}

// process is a stdio server: its process, in a group of its own, and the pipes to it.
type process struct {
	cmd     *exec.Cmd
	stop    func()
	stdin   *os.File
	stdout  *os.File
	stderr  *tailWriter
	exited  chan struct{}
	pending *pendingCalls
}

// start starts s's process for k: in its own process group, as the tool user when there is one, in
// k's workspace, with exactly s's environment, and killed when this process dies.
func (m *Manager) start(k ConnKey, s ServerSpec) (*process, error) {
	path, err := lookPath(s.Command, s.Env["PATH"])
	if err != nil {
		return nil, err
	}
	procCtx, cancel := context.WithCancel(context.Background())
	cmd := exec.CommandContext(procCtx, path, s.Args...)
	procgroup.Configure(cmd)
	killWithParent(cmd.SysProcAttr)
	cmd.SysProcAttr.Credential = m.o.ToolCred
	cmd.Dir = k.Workspace
	cmd.Env = []string{}
	for _, name := range slices.Sorted(maps.Keys(s.Env)) {
		cmd.Env = append(cmd.Env, name+"="+s.Env[name])
	}
	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		cancel()
		return nil, err
	}
	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		cancel()
		_ = stdinR.Close()
		_ = stdinW.Close()
		return nil, err
	}
	p := &process{cmd: cmd, stdin: stdinW, stdout: stdoutR, stderr: &tailWriter{max: 4096}, exited: make(chan struct{}), pending: &pendingCalls{}}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = stdinR, stdoutW, p.stderr
	err = toolwrap.StartWithoutAmbient(cmd)
	_ = stdinR.Close()
	_ = stdoutW.Close()
	if err != nil {
		cancel()
		_ = stdinW.Close()
		_ = stdoutR.Close()
		return nil, err
	}
	go func() {
		_ = cmd.Wait()
		close(p.exited)
	}()
	p.stop = func() {
		_ = p.stdin.Close()
		cancel()
		<-p.exited
		_ = p.stdout.Close()
	}
	return p, nil
}

// Connect is the SDK's connection over the process's pipes, which marks a captured call sent and
// reads its answer's bytes.
func (p *process) Connect(ctx context.Context) (mcp.Connection, error) {
	conn, err := (&mcp.IOTransport{Reader: io.NopCloser(&frameReader{r: p.stdout, frame: p.pending.frame}), Writer: p.stdin, MaxLineLength: maxFrame}).Connect(ctx)
	if err != nil {
		return nil, err
	}
	return &stdioConn{Connection: conn, pending: p.pending}, nil
}

func (p *process) stderrTail() string {
	return strings.TrimSpace(p.stderr.String())
}

// lookPath finds command as a stdio server's spec names it: as a path when it holds a slash, else
// in the spec's own PATH, or this process's PATH when the spec sets none.
func lookPath(command, specPath string) (string, error) {
	if strings.Contains(command, "/") {
		return command, nil
	}
	if specPath == "" {
		return exec.LookPath(command)
	}
	for _, dir := range filepath.SplitList(specPath) {
		candidate := filepath.Join(dir, command)
		if info, err := os.Stat(candidate); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("%s not found in the spec's PATH %s", command, specPath)
}

// tailWriter keeps the last max bytes written to it.
type tailWriter struct {
	mu  sync.Mutex
	max int
	buf []byte
}

func (w *tailWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.buf = append(w.buf, p...)
	if over := len(w.buf) - w.max; over > 0 {
		w.buf = w.buf[over:]
	}
	return len(p), nil
}

func (w *tailWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return string(w.buf)
}

// FromACP is the specs of the MCP servers an ACP client named in session/new. A client may name
// only http servers, which run with the driver; any other server is refused by name.
func FromACP(servers []acp.McpServer) ([]ServerSpec, error) {
	var specs []ServerSpec
	var refused []string
	for _, srv := range servers {
		switch {
		case srv.Http != nil:
			s := ServerSpec{Name: srv.Http.Name, Type: TypeHTTP, URL: srv.Http.Url, Placement: hooks.PlacementDriver,
				Source: hooks.Source{Kind: SourceClient, Name: "acp"}}
			for _, h := range srv.Http.Headers {
				if _, twice := s.Headers[h.Name]; twice {
					refused = append(refused, fmt.Sprintf("%s: header %s named twice", s.Name, h.Name))
				}
				if s.Headers == nil {
					s.Headers = map[string]string{}
				}
				s.Headers[h.Name] = h.Value
			}
			for _, p := range serverProblems(s) {
				refused = append(refused, s.Name+": "+p)
			}
			specs = append(specs, s)
		case srv.Stdio != nil:
			refused = append(refused, srv.Stdio.Name+": a client may not start a stdio server")
		case srv.Sse != nil:
			refused = append(refused, srv.Sse.Name+": the harness speaks no SSE transport")
		case srv.Acp != nil:
			refused = append(refused, srv.Acp.Name+": the harness reaches no MCP server over ACP")
		default:
			refused = append(refused, "a server of no known transport")
		}
	}
	if len(refused) > 0 {
		return nil, &RefusedError{Parts: refused}
	}
	return specs, nil
}
