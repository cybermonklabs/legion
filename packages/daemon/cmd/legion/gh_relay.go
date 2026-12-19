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
	"math"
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

	"github.com/sjawhar/envoy/oauth2call"
	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

const ghRoutedDirVar = "LEGION_GH_ROUTED_DIR"

var ghRelayRoots = sync.OnceValue(ghRelaySystemRoots)

// ghRoutedDir is the bundle directory legion reads, not gh's relay configuration.
func ghRoutedDir(environ []string) string {
	if dir := envValue(environ, ghRoutedDirVar); dir != "" {
		return dir
	}
	return envValue(environ, "GH_CONFIG_DIR")
}

// ghRoutedEnviron recovers the bundle directory for legion readers in gh's process tree.
// Only gh reads the relay configuration; legion still validates and reads the routed files.
func ghRoutedEnviron(environ []string) []string {
	if dir := ghRoutedDir(environ); dir != envValue(environ, "GH_CONFIG_DIR") {
		return append(slices.Clone(environ), "GH_CONFIG_DIR="+dir)
	}
	return environ
}

// ghRelays belongs to one call. Each distinct filtered child environment and route kind gets
// its own socket and transport. No token is written here: hosts.yml links to the routed file.
// close must run before the call's final counts are read, so no request outlives its record.
type ghRelays struct {
	stderr io.Writer
	cache  *ghRelayCache
	call   *ghCallRecord
	// writes journals the comments the call's gh posts (ghKeyedWrites), nil where the call has
	// no agent session or state home.
	writes *ghKeyedWrites

	mu       sync.Mutex
	dir      string
	children []*ghRelay
	closed   bool
	failures []string
}

type ghRelay struct {
	owner     *ghRelays
	environ   []string
	kind      ghCallKind
	configDir string
	socket    string
	transport *http.Transport
	server    *http.Server
	cancel    context.CancelFunc
	done      chan struct{}
	conns     sync.WaitGroup
}

func newGhRelays(stderr io.Writer, call *ghCallRecord) *ghRelays {
	return &ghRelays{stderr: stderr, cache: newGhRelayCache(), call: call, writes: newGhKeyedWrites(call.env, stderr)}
}

// child takes ghChildEnviron's result BEFORE GH_CONFIG_DIR is replaced. In particular, the
// routed token has already decided whether this child may use the airlock's proxy and roots.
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
	if err := ghRelayConfig(dir, envValue(environ, "GH_CONFIG_DIR"), socket); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	// gh owns its connection until it exits, including after a forwarded signal.
	// Main's context can cancel before that signal arrives; it must not send gh EOF first.
	ctx, cancel := context.WithCancel(context.Background())
	child := &ghRelay{owner: r, environ: slices.Clone(environ), kind: kind,
		configDir: dir, socket: socket, transport: transport, cancel: cancel, done: make(chan struct{})}
	child.server = &http.Server{
		Handler:     child,
		BaseContext: func(net.Listener) context.Context { return ctx },
		// ErrAbortHandler deliberately closes unanswered requests without an HTTP response.
		// The upstream cause is reported after the user's gh exits, never through this log.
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

func ghRelayDirectory() (string, error) {
	// Role-init mounts /tmp separately for each role. TMPDIR is shared by all pod roles.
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
	env := environmentOf(environ)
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
	upstream := request.Clone(request.Context())
	upstream.RequestURI = ""
	upstream.URL.Scheme, upstream.URL.Host = "https", request.Host
	upstream.URL.User, upstream.URL.Fragment, upstream.URL.RawFragment = nil, "", ""
	upstream.Close = false
	ghRelayStripHopHeaders(upstream.Header)
	if err := ghRelayReplayable(upstream); err != nil {
		r.failed(upstream, err)
		panic(http.ErrAbortHandler)
	}
	write := r.owner.writes.prepare(r, upstream)
	defer write.done()
	if write.recover(r, w, upstream) {
		return
	}
	cache := r.owner.cache.request(upstream, r.owner.call.cacheError)
	if upstream.Context().Err() != nil {
		panic(http.ErrAbortHandler)
	}
	response, err := r.transport.RoundTrip(upstream)
	r.owner.call.observe(r.kind, upstream, response, err)
	if err != nil {
		r.failed(upstream, err)
		// Returning normally would make net/http send an empty 200. gh must see EOF so the
		// guard can try curl, just as it did after a failure of gh's own transport.
		panic(http.ErrAbortHandler)
	}
	// A 422 to a keyed dispatch may be the key's fault. The relay reads the workflow again: where
	// it still takes the key, the 422 is the agent's own and goes to gh as it is. Otherwise that
	// send started no run, so the agent's own body goes once more, unkeyed, and gh reads GitHub's
	// answer to it, or, where that answer is lost or a 5xx, the relay's own that its outcome is
	// unknown, which carries the 422's message: its body is read for that, then closed.
	if write.refusedForKey(response.StatusCode) {
		if stale, shown := write.staleKey(r, upstream); stale {
			// The 422's body goes back to gh as data inside the relay's own answer, so it is read
			// through the reader, up to ghRefusalBound, and relayed as it came (Answer.StreamTo).
			answer, _ := oauth2call.ReadAnswer(response, ghRefusalBound)
			response.Body.Close()
			var refusal bytes.Buffer
			_, _ = answer.StreamTo(&refusal)
			response = write.refused(r, upstream, refusal.Bytes(), shown)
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
	// Unknown-length responses and event streams must reach gh before the upstream body ends.
	streaming := response.ContentLength < 0 || strings.HasPrefix(response.Header.Get("Content-Type"), "text/event-stream")
	controller := http.NewResponseController(w)
	if streaming {
		if err := controller.Flush(); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	buffer := make([]byte, 32<<10)
	body := oauth2call.StreamAnswer(response, math.MaxInt64)
	for {
		n, readErr := body.Read(buffer)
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
	if write != nil {
		// A keyed write is answered only once GitHub's whole answer has left for gh.
		if err := controller.Flush(); err != nil {
			panic(http.ErrAbortHandler)
		}
		write.answered(upstream.Context(), response.StatusCode)
	}
	// net/http can hold a known-length tail until this handler returns.
	// Deliver it before a contended cache store waits for its finalization deadline.
	if capture != nil && !streaming {
		if err := controller.Flush(); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	// Stay in this handler: close waits for finalization before final counts and cleanup.
	capture.store()
	for name, values := range response.Trailer {
		w.Header()[name] = values
	}
}

// 1 MiB holds a 65,536-character text body even after JSON escaping. Larger bodies, including
// uploads and caller-supplied GraphQL requests, stream without replay.
const ghRelayReplayBound = 1 << 20

// The read's own error is not wrapped: it can quote a trailer line gh sent.
var errGhRelayBodyUnread = errors.New("read gh's request body: it could not be read: its chunked framing or trailer is malformed, or the connection failed")

// ghRelayReplayable reads a body of up to ghRelayReplayBound bytes whole and sets GetBody, so that
// Go's HTTP/2 transport can send the request again after the server refused its stream
// (REFUSED_STREAM) or closed the connection before processing it (GOAWAY). A longer body streams:
// the bytes already read go first, then the rest. A request with no body is left as it is.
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

// ghRelayStreamedBody is the rest of gh's body past ghRelayReplayBound, which the transport reads
// as it sends it and whose read error it returns from RoundTrip. That error can quote a trailer
// line gh sent, so any read error but io.EOF is errGhRelayBodyUnread.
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
		ghTLSTimeouts(r.owner.stderr).RecordContext(request.Context(), request.URL.Host, tlstimeout.HandshakeTimeout)
	}
	if r.kind == ghKindGuardRead {
		return
	}
	// RoundTrip (not Client.Do) supplies only the cause, not a URL with the request's query.
	// Still apply the common URL rule: a proxy error may itself name its proxy URL.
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
	children, dir := r.children, r.dir
	r.mu.Unlock()
	for _, child := range children {
		child.cancel()
		_ = child.server.Close()
	}
	for _, child := range children {
		<-child.done // Serve can no longer add a connection to conns.
		child.conns.Wait()
		child.transport.CloseIdleConnections()
	}
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

// reportFailures is called only after the user's gh has ended with a non-zero status.
func (r *ghRelays) reportFailures() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, failure := range r.failures {
		fmt.Fprintln(r.stderr, failure)
	}
}
