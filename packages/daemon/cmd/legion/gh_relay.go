package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/http/httpproxy"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

const ghRoutedDirVar = "LEGION_GH_ROUTED_DIR"

var ghRelayRoots = sync.OnceValue(ghRelaySystemRoots)

func ghRoutedDir(environ []string) string {
	if dir := envValue(environ, ghRoutedDirVar); dir != "" {
		return dir
	}
	return envValue(environ, "GH_CONFIG_DIR")
}

func ghRoutedEnviron(environ []string) []string {
	if dir := ghRoutedDir(environ); dir != envValue(environ, "GH_CONFIG_DIR") {
		return append(slices.Clone(environ), "GH_CONFIG_DIR="+dir)
	}
	return environ
}

type ghRelays struct {
	stderr   io.Writer
	cache    *ghRelayCache
	call     *ghCallRecord
	writes   *ghKeyedWrites
	deadline time.Time

	mu       sync.Mutex
	dir      string
	children []*ghRelay
	closed   bool
	closedAt time.Time
	spent    bool
	failures []string
}

type ghRelay struct {
	owner     *ghRelays
	environ   []string
	kind      ghCallKind
	configDir string
	socket    string
	transport *http.Transport
	quota     ghRelayQuota
	server    *http.Server
	cancel    context.CancelFunc
	done      chan struct{}
	conns     sync.WaitGroup
}

type ghRelayConnKey struct{}
type ghRelayDeliveryKey struct{}

type ghRelayListener struct {
	net.Listener
}

func (l ghRelayListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	return &ghRelayConn{Conn: conn}, nil
}

type ghRelayConn struct {
	net.Conn
	mu        sync.Mutex
	cancelled time.Time
	delivery  *ghRelayDelivery
}

type ghRelayDelivery struct {
	conn      *ghRelayConn
	owner     *ghRelays
	request   *http.Request
	returned  bool
	failed    bool
	completed time.Time
}

func (c *ghRelayConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	var failure net.Error
	if err != nil && !(errors.As(err, &failure) && failure.Timeout()) {
		c.mu.Lock()
		if c.cancelled.IsZero() {
			c.cancelled = time.Now()
		}
		c.mu.Unlock()
	}
	return n, err
}

func (c *ghRelayConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	if err != nil || n != len(p) {
		c.mu.Lock()
		delivery := c.delivery
		if delivery != nil {
			delivery.failed = true
		}
		if c.cancelled.IsZero() {
			c.cancelled = time.Now()
		}
		c.mu.Unlock()
		if delivery != nil {
			delivery.owner.noteSpent(delivery.request, false)
		}
	}
	return n, err
}

// SetWriteDeadline relies on Go 1.27.3 net/http conn.serve clearing the write deadline immediately
// after w.finishRequest() writes final HTTP/1 chunk and trailer bytes, pinned by
// TestRelayObservesServerOwnedChunkAndTrailerFinalization; observing that reset confirms
// Unix-socket write acceptance, not downstream gh process receipt.
func (c *ghRelayConn) SetWriteDeadline(deadline time.Time) error {
	err := c.Conn.SetWriteDeadline(deadline)
	if deadline.IsZero() {
		c.mu.Lock()
		delivery := c.delivery
		if delivery != nil && delivery.returned && !delivery.failed && delivery.completed.IsZero() && err == nil {
			delivery.completed = time.Now()
		}
		c.mu.Unlock()
		if delivery != nil {
			delivery.owner.noteSpent(delivery.request, false)
		}
	}
	return err
}

func (c *ghRelayConn) Close() error {
	err := c.Conn.Close()
	c.mu.Lock()
	delivery := c.delivery
	c.mu.Unlock()
	if delivery != nil {
		delivery.owner.noteSpent(delivery.request, false)
	}
	return err
}

func ghRelayFlushed(request *http.Request, complete bool) {
	delivery, _ := request.Context().Value(ghRelayDeliveryKey{}).(*ghRelayDelivery)
	if delivery == nil || !complete {
		return
	}
	delivery.conn.mu.Lock()
	if !delivery.failed && delivery.completed.IsZero() {
		delivery.completed = time.Now()
	}
	delivery.conn.mu.Unlock()
}

func (r *ghRelay) observe(request *http.Request) *http.Request {
	conn, _ := request.Context().Value(ghRelayConnKey{}).(*ghRelayConn)
	if conn == nil {
		return request
	}
	delivery := &ghRelayDelivery{conn: conn, owner: r.owner}
	request = request.WithContext(context.WithValue(request.Context(), ghRelayDeliveryKey{}, delivery))
	delivery.request = request
	conn.mu.Lock()
	conn.delivery = delivery
	conn.mu.Unlock()
	return request
}

func (r *ghRelays) budgetIncomplete(request *http.Request, answered bool) bool {
	if r.deadline.IsZero() {
		return false
	}
	now := time.Now()
	r.mu.Lock()
	closedAt := r.closedAt
	r.mu.Unlock()
	if !closedAt.IsZero() && closedAt.Before(r.deadline) {
		return false
	}
	if delivery, _ := request.Context().Value(ghRelayDeliveryKey{}).(*ghRelayDelivery); delivery != nil {
		delivery.conn.mu.Lock()
		completed, cancelled := delivery.completed, delivery.conn.cancelled
		delivery.conn.mu.Unlock()
		if !completed.IsZero() && !completed.After(r.deadline) {
			return false
		}
		if !cancelled.IsZero() && cancelled.Before(r.deadline) {
			return false
		}
	} else if answered {
		return false
	}
	return !now.Before(r.deadline) || errors.Is(request.Context().Err(), context.DeadlineExceeded)
}

func newGhRelays(stderr io.Writer, call *ghCallRecord) *ghRelays {
	return &ghRelays{stderr: stderr, cache: newGhRelayCache(), call: call, writes: newGhKeyedWrites(call.env, stderr)}
}

func (r *ghRelays) setBudget(deadline time.Time) {
	r.deadline = deadline
	r.cache.finalizeContext = func(parent context.Context, _ time.Duration) (context.Context, context.CancelFunc) {
		return context.WithDeadline(parent, deadline)
	}
	if r.writes != nil {
		r.writes.deadline = deadline
	}
}

func (r *ghRelays) child(environ []string, kind ghCallKind) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errors.New("the gh relay is closed")
	}
	for _, child := range r.children {
		if child.kind == kind && slices.Equal(child.environ, environ) {
			return child.environment(), nil
		}
	}
	transport, err := ghRelayTransport(environ)
	if err != nil {
		return nil, err
	}
	if r.dir == "" {
		if r.dir, err = ghRelayDirectory(); err != nil {
			return nil, err
		}
	}
	dir := filepath.Join(r.dir, fmt.Sprintf("c%d", len(r.children)))
	if err := os.Mkdir(dir, 0o700); err != nil {
		return nil, err
	}
	socket := filepath.Join(dir, "s")
	routed := envValue(environ, "GH_CONFIG_DIR")
	if err := ghRelayConfig(dir, routed, socket); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	ctx, cancel := ghRelayBase(r.deadline)
	r.call.logSink()
	child := &ghRelay{owner: r, environ: slices.Clone(environ), kind: kind,
		configDir: dir, socket: socket, transport: transport, quota: ghRoutedQuota(environ, routed, r.call.sinkRoot, transport), cancel: cancel, done: make(chan struct{})}
	child.server = &http.Server{
		Handler: child,
		BaseContext: func(net.Listener) context.Context {
			return ctx
		},
		ErrorLog: log.New(io.Discard, "", 0),
		ConnState: func(_ net.Conn, state http.ConnState) {
			switch state {
			case http.StateNew:
				child.conns.Add(1)
			case http.StateClosed:
				child.conns.Done()
			}
		},
	}
	r.children = append(r.children, child)
	if !r.deadline.IsZero() {
		child.server.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
			if observed, ok := conn.(*ghRelayConn); ok {
				return context.WithValue(ctx, ghRelayConnKey{}, observed)
			}
			return ctx
		}
		listener = ghRelayListener{Listener: listener}
	}
	go func() {
		defer close(child.done)
		_ = child.server.Serve(listener)
	}()
	return child.environment(), nil
}

func (r *ghRelay) environment() []string {
	return append(slices.Clone(r.environ),
		ghRoutedDirVar+"="+envValue(r.environ, "GH_CONFIG_DIR"), "GH_CONFIG_DIR="+r.configDir)
}

func ghRelayBase(deadline time.Time) (context.Context, context.CancelFunc) {
	if deadline.IsZero() {
		return context.WithCancel(context.Background())
	}
	return context.WithDeadline(context.Background(), deadline)
}

func ghRelayDirectory() (string, error) {
	return os.MkdirTemp("/tmp", "legion-gh-")
}

func ghRelayConfig(dir, routed, socket string) error {
	if err := ghConfigShape(routed); err != nil {
		return err
	}
	data, err := ghconfig.ReadRegular(filepath.Join(routed, ghconfig.ConfigFile))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	var config yaml.Node
	if err := yaml.Unmarshal(data, &config); err != nil {
		return errors.New("gh's routed config.yml does not parse as YAML")
	}
	if len(config.Content) == 0 || config.Content[0].Tag == "!!null" {
		config = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	config.Content[0].Content = append(config.Content[0].Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "http_unix_socket"},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: socket})
	encoded, err := yaml.Marshal(&config)
	if err != nil {
		return errors.New("gh's routed config.yml cannot be written for the relay")
	}
	if err := os.WriteFile(filepath.Join(dir, ghconfig.ConfigFile), encoded, 0o600); err != nil {
		return err
	}
	absolute, err := filepath.Abs(routed)
	if err != nil {
		return err
	}
	return os.Symlink(filepath.Join(absolute, ghconfig.HostsFile), filepath.Join(dir, ghconfig.HostsFile))
}

func ghRelayTransport(environ []string) (*http.Transport, error) {
	env := clicmd.EnvironmentOf(environ)
	first := func(upper, lower string) string {
		if env[upper] != "" {
			return env[upper]
		}
		return env[lower]
	}
	proxy := (&httpproxy.Config{
		HTTPProxy: first("HTTP_PROXY", "http_proxy"), HTTPSProxy: first("HTTPS_PROXY", "https_proxy"),
		NoProxy: first("NO_PROXY", "no_proxy"), CGI: env["REQUEST_METHOD"] != "",
	}).ProxyFunc()
	roots := ghRelayRoots()
	if path := env["SSL_CERT_FILE"]; path != "" {
		pem, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read gh's SSL_CERT_FILE: %w", err)
		}
		if roots == nil {
			roots = x509.NewCertPool()
		} else {
			roots = roots.Clone()
		}
		if !roots.AppendCertsFromPEM(pem) {
			return nil, errors.New("gh's SSL_CERT_FILE holds no certificates")
		}
	}
	return &http.Transport{
		Proxy:           func(request *http.Request) (*url.URL, error) { return proxy(request.URL) },
		DialContext:     (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true,
		MaxIdleConns: 100, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
		ExpectContinueTimeout: time.Second, DisableCompression: true,
	}, nil
}

func (r *ghRelay) ServeHTTP(w http.ResponseWriter, request *http.Request) {
	request = r.observe(request)
	responseWritten := false
	defer func() {
		if delivery, _ := request.Context().Value(ghRelayDeliveryKey{}).(*ghRelayDelivery); delivery != nil {
			delivery.conn.mu.Lock()
			delivery.returned = responseWritten
			delivery.conn.mu.Unlock()
		}
		r.owner.noteSpent(request, responseWritten)
	}()
	upstream := request.Clone(request.Context())
	upstream.RequestURI = ""
	upstream.URL.Scheme, upstream.URL.Host = "https", request.Host
	upstream.URL.User, upstream.URL.Fragment, upstream.URL.RawFragment = nil, "", ""
	upstream.Close = false
	ghRelayStripHopHeaders(upstream.Header)
	controller := http.NewResponseController(w)
	if !r.owner.deadline.IsZero() {
		if err := controller.SetReadDeadline(r.owner.deadline); err != nil {
			r.failed(upstream, fmt.Errorf("bound gh's incoming request body: %w", err))
			panic(http.ErrAbortHandler)
		}
		if err := controller.SetWriteDeadline(r.owner.deadline); err != nil {
			r.failed(upstream, fmt.Errorf("bound gh's response writes: %w", err))
			panic(http.ErrAbortHandler)
		}
	}
	if err := ghRelayReplayable(upstream); err != nil {
		r.failed(upstream, err)
		panic(http.ErrAbortHandler)
	}
	write := r.owner.writes.prepare(r, upstream)
	defer write.done()
	if write.recover(r, w, upstream, &responseWritten) {
		return
	}
	cache := r.owner.cache.request(upstream, r.owner.call.cacheError)
	if upstream.Context().Err() != nil {
		panic(http.ErrAbortHandler)
	}
	response, err := r.roundTrip(upstream)
	if err != nil {
		r.failed(upstream, err)
		panic(http.ErrAbortHandler)
	}
	if write.refusedForKey(response.StatusCode) {
		if stale, shown := write.staleKey(r, upstream); stale {
			refusal, _ := io.ReadAll(io.LimitReader(response.Body, ghRefusalBound))
			response.Body.Close()
			response = write.refused(r, upstream, refusal, shown)
		}
	}
	defer response.Body.Close()
	ghRelayStripHopHeaders(response.Header)
	response, capture := cache.response(response)
	defer capture.release()
	for name, values := range response.Header {
		w.Header()[name] = values
	}
	for name := range response.Trailer {
		w.Header().Add("Trailer", name)
	}
	w.WriteHeader(response.StatusCode)
	streaming := response.ContentLength < 0 || strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream")
	if streaming {
		if err := controller.Flush(); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	buffer := make([]byte, 32<<10)
	for {
		n, readErr := response.Body.Read(buffer)
		if n > 0 {
			written, writeErr := w.Write(buffer[:n])
			if writeErr != nil || written != n {
				panic(http.ErrAbortHandler)
			}
			if streaming {
				if err := controller.Flush(); err != nil {
					panic(http.ErrAbortHandler)
				}
			}
			if capture != nil {
				_, _ = capture.Write(buffer[:n])
			}
			write.observe(buffer[:n])
		}
		if readErr != nil {
			if readErr != io.EOF {
				panic(http.ErrAbortHandler)
			}
			break
		}
	}
	if write != nil || capture != nil && !streaming || !r.owner.deadline.IsZero() {
		if err := controller.Flush(); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	delivered := len(response.Trailer) == 0 && (w.Header().Get("Content-Length") != "" || request.Method == http.MethodHead || response.StatusCode == http.StatusNoContent || response.StatusCode == http.StatusNotModified)
	ghRelayFlushed(upstream, delivered)
	if r.owner.deadline.IsZero() || delivered {
		write.answered(upstream.Context(), response.StatusCode)
	}
	responseWritten = true
	capture.store()
	for name, values := range response.Trailer {
		w.Header()[name] = values
	}
}

const ghRelayReplayBound = 1 << 20

var errGhRelayBodyUnread = errors.New("read gh's request body: it could not be read: its chunked framing or trailer is malformed, or the connection failed")

func ghRelayReplayable(request *http.Request) error {
	if request.Body == nil || request.Body == http.NoBody || request.ContentLength > ghRelayReplayBound {
		return nil
	}
	var read []byte
	var err error
	if request.ContentLength > 0 {
		read = make([]byte, request.ContentLength)
		_, err = io.ReadFull(request.Body, read)
	} else {
		read, err = io.ReadAll(io.LimitReader(request.Body, ghRelayReplayBound+1))
	}
	if err != nil {
		return errGhRelayBodyUnread
	}
	if len(read) > ghRelayReplayBound {
		request.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(bytes.NewReader(read), ghRelayStreamedBody{request.Body}), request.Body}
		return nil
	}
	request.ContentLength = int64(len(read))
	request.Body = io.NopCloser(bytes.NewReader(read))
	request.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(read)), nil }
	return nil
}

type ghRelayStreamedBody struct{ body io.Reader }

func (b ghRelayStreamedBody) Read(p []byte) (int, error) {
	n, err := b.body.Read(p)
	if err != nil && err != io.EOF {
		err = errGhRelayBodyUnread
	}
	return n, err
}

func ghRelayStripHopHeaders(header http.Header) {
	for _, connection := range header.Values("Connection") {
		for _, name := range strings.Split(connection, ",") {
			header.Del(strings.TrimSpace(name))
		}
	}
	for _, name := range []string{"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade"} {
		header.Del(name)
	}
}

func (r *ghRelay) failed(request *http.Request, err error) {
	if request.Context().Err() != nil {
		return
	}
	if tlstimeout.IsTimeout(err) {
		if r.owner.deadline.IsZero() {
			ghTLSTimeouts(r.owner.stderr).RecordContext(request.Context(), request.URL.Host, tlstimeout.HandshakeTimeout)
		} else {
			fmt.Fprintln(r.owner.stderr, "legion gh: TLS handshake timeout; neither optional diagnostic probe was run under the caller's cooperative budget")
		}
	}
	if r.kind == ghKindGuardRead {
		return
	}
	cause := redact.URLCredentials(err.Error())
	var withheld []redact.Word
	for _, name := range []string{"Authorization", "Cookie", "Proxy-Authorization"} {
		for _, value := range request.Header.Values(name) {
			withheld = append(withheld, redact.Word{Text: value, Shown: "[credential]"})
			if _, token, ok := strings.Cut(value, " "); ok {
				withheld = append(withheld, redact.Word{Text: token, Shown: "[credential]"})
			}
		}
	}
	for _, name := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		if value := envValue(r.environ, name); value != "" {
			proxy, parseErr := url.Parse(value)
			if parseErr != nil {
				cause = "the configured proxy address does not parse as a URL"
				continue
			}
			if proxy.User != nil {
				password, _ := proxy.User.Password()
				withheld = append(withheld,
					redact.Word{Text: proxy.User.Username(), Shown: "[credential]"},
					redact.Word{Text: password, Shown: "[credential]"})
				cause = redact.HostShown(proxy.Hostname(), proxy.Port(), errors.New(cause))
			}
		}
	}
	if query := request.URL.RawQuery; query != "" {
		withheld = append(withheld, redact.Word{Text: query, Shown: "[query]"})
		for _, values := range request.URL.Query() {
			for _, value := range values {
				withheld = append(withheld, redact.Word{Text: value, Shown: "[query]"})
			}
		}
	}
	if shown, ok := redact.Withheld(cause, withheld); ok {
		cause = shown
	} else {
		cause = "the upstream request failed (its error contains a credential)"
	}
	r.owner.mu.Lock()
	r.owner.failures = append(r.owner.failures, fmt.Sprintf("legion gh: upstream %s: %s", request.URL.Host, strings.Join(strings.Fields(cause), " ")))
	r.owner.mu.Unlock()
}

func (r *ghRelays) close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	r.closedAt = time.Now()
	children, dir := r.children, r.dir
	r.mu.Unlock()
	for _, child := range children {
		child.cancel()
		_ = child.server.Close()
	}
	for _, child := range children {
		<-child.done
		child.conns.Wait()
		child.transport.CloseIdleConnections()
	}
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func (r *ghRelays) noteSpent(request *http.Request, answered bool) {
	if !r.budgetIncomplete(request, answered) {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.spent {
		return
	}
	r.spent = true
	outcome := "a read, so gh's answer is incomplete"
	switch {
	case request.Method == http.MethodPost && request.URL.Path == "/graphql":
		outcome = "a GraphQL request; if it was a mutation it may or may not have taken effect"
	case request.Method != http.MethodGet && request.Method != http.MethodHead:
		outcome = "a write, so gh's answer is incomplete, and it may or may not have taken effect"
	}
	r.failures = append(r.failures, fmt.Sprintf("legion gh: %s passed before a complete answer was observed for a request to %s: %s", ghDeadlineVar, request.Host, outcome))
}

func (r *ghRelays) reportFailures() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, failure := range r.failures {
		fmt.Fprintln(r.stderr, failure)
	}
}
