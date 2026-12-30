package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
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

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const ghRoutedDirVar = "LEGION_GH_ROUTED_DIR"

const ghCipherUnavailableHeader = cipherwire.HeaderGitHubCipherUnreachable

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
	stderr                io.Writer
	cache                 *ghRelayCache
	call                  *ghCallRecord
	writes                *ghKeyedWrites
	configs               ghConfigs
	explicitAuthorization string

	mu       sync.Mutex
	dir      string
	helpDir  string
	children []*ghRelay
	closed   bool
	failures []string
}

type ghRelay struct {
	owner      *ghRelays
	environ    []string
	kind       ghCallKind
	configDir  string
	socket     string
	transport  *http.Transport
	cipher     *http.Transport
	cipherDir  string
	ownerDir   string
	ownerToken string
	roots      func() *x509.CertPool
	trusted    sync.Once
	quota      ghRelayQuota
	server     *http.Server
	cancel     context.CancelFunc
	done       chan struct{}
	conns      sync.WaitGroup
}

func newGhRelays(stderr io.Writer, call *ghCallRecord) *ghRelays {
	return &ghRelays{stderr: stderr, cache: newGhRelayCache(), call: call, writes: newGhKeyedWrites(call.env, stderr)}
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
	transport, roots, err := ghRelayTransport(environ)
	if err != nil {
		return nil, err
	}
	dir, err := r.directory(fmt.Sprintf("c%d", len(r.children)))
	if err != nil {
		return nil, err
	}
	socket := filepath.Join(dir, "s")
	routed := envValue(environ, "GH_CONFIG_DIR")
	if err := r.relayConfig(dir, routed, socket); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	listener, err := net.Listen("unix", socket)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	ctx, cancel := context.WithCancel(context.Background())
	r.call.logSink()
	child := &ghRelay{owner: r, environ: slices.Clone(environ), kind: kind,
		configDir: dir, socket: socket, transport: transport, roots: roots, quota: ghRoutedQuota(environ, routed, r.call.sinkRoot, transport), cancel: cancel, done: make(chan struct{})}
	if sessionDir := r.call.env[shimwire.GitHubCipherDir]; sessionDir != "" && !child.quota.viaAirlock &&
		envValue(environ, "GH_TOKEN") == "" && envValue(environ, "GITHUB_TOKEN") == "" {
		child.ownerDir = ghOwnerBundleDir(r.call.env["LEGION_GH_OWNERS_DIR"], routed)
		if child.ownerDir != "" {
			child.ownerToken, _ = ghconfig.DirToken(child.ownerDir)
		}
		if child.ownerToken == "" || !ghLegacyRoute(sessionDir) {
			child.cipherDir = sessionDir
			child.cipher = &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(sessionDir, "github.sock"))
			}, DisableCompression: true}
		}
	}
	child.server = &http.Server{
		Handler:     child,
		BaseContext: func(net.Listener) context.Context { return ctx },
		ErrorLog:    log.New(io.Discard, "", 0),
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

func ghLegacyRoute(sessionDir string) bool {
	info, err := os.Lstat(shimwire.GitHubCipherLegacyRoute(sessionDir))
	return err == nil && info.Mode().IsRegular()
}

func (r *ghRelays) helpEnviron(environ []string) ([]string, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return nil, errors.New("the gh relay is closed")
	}
	if r.helpDir == "" {
		routed := envValue(environ, "GH_CONFIG_DIR")
		config, err := r.configs.judged(routed)
		if err != nil {
			return nil, err
		}
		dir, err := r.directory("help")
		if err != nil {
			return nil, err
		}
		if err := ghCopyConfig(dir, routed, config); err != nil {
			return nil, err
		}
		r.helpDir = dir
	}
	return append(slices.Clone(environ), "GH_CONFIG_DIR="+r.helpDir), nil
}

func (r *ghRelays) directory(name string) (string, error) {
	if r.dir == "" {
		dir, err := ghRelayDirectory()
		if err != nil {
			return "", err
		}
		r.dir = dir
	}
	dir := filepath.Join(r.dir, name)
	return dir, os.Mkdir(dir, 0o700)
}

func ghRelayDirectory() (string, error) {
	return os.MkdirTemp("/tmp", "legion-gh-")
}

func (r *ghRelays) relayConfig(dir, routed, socket string) error {
	data, err := r.configs.judged(routed)
	if err != nil {
		return err
	}
	var config yaml.Node
	if err := yaml.Unmarshal(data, &config); err != nil {
		return errors.New("gh's routed config.yml does not parse as YAML")
	}
	if len(config.Content) == 0 {
		config = yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{{Kind: yaml.MappingNode, Tag: "!!map"}}}
	}
	config.Content[0].Content = append(config.Content[0].Content,
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "http_unix_socket"},
		&yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: socket})
	encoded, err := yaml.Marshal(&config)
	if err != nil {
		return errors.New("gh's routed config.yml cannot be written for the relay")
	}
	return ghCopyConfig(dir, routed, encoded)
}

func ghCopyConfig(dir, routed string, config []byte) error {
	if config != nil {
		if err := os.WriteFile(filepath.Join(dir, ghconfig.ConfigFile), config, 0o600); err != nil {
			return err
		}
	}
	absolute, err := filepath.Abs(routed)
	if err != nil {
		return err
	}
	return os.Symlink(filepath.Join(absolute, ghconfig.HostsFile), filepath.Join(dir, ghconfig.HostsFile))
}

func ghRelayTransport(environ []string) (*http.Transport, func() *x509.CertPool, error) {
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
	roots := ghRelayRoots
	if path := env["SSL_CERT_FILE"]; path != "" {
		pem, err := os.ReadFile(path)
		if err != nil {
			return nil, nil, fmt.Errorf("read gh's SSL_CERT_FILE: %w", err)
		}
		if !x509.NewCertPool().AppendCertsFromPEM(pem) {
			return nil, nil, errors.New("gh's SSL_CERT_FILE holds no certificates")
		}
		roots = func() *x509.CertPool {
			pool := x509.NewCertPool()
			if system := ghRelayRoots(); system != nil {
				pool = system.Clone()
			}
			pool.AppendCertsFromPEM(pem)
			return pool
		}
	}
	return &http.Transport{
		Proxy:           func(request *http.Request) (*url.URL, error) { return proxy(request.URL) },
		DialContext:     (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig: &tls.Config{}, ForceAttemptHTTP2: true,
		MaxIdleConns: 100, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
		ExpectContinueTimeout: time.Second, DisableCompression: true,
	}, roots, nil
}

func (r *ghRelay) upstream() *http.Transport {
	r.trusted.Do(func() {
		if r.roots != nil {
			r.transport.TLSClientConfig.RootCAs = r.roots()
		}
	})
	return r.transport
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
	response.Header.Del(cipherwire.HeaderGitHubOwnerRoute)
	response.Trailer.Del(cipherwire.HeaderGitHubOwnerRoute)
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
	controller := http.NewResponseController(w)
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
	if write != nil {
		if err := controller.Flush(); err != nil {
			panic(http.ErrAbortHandler)
		}
		write.answered(upstream.Context(), response.StatusCode)
	}
	if capture != nil && !streaming {
		if err := controller.Flush(); err != nil {
			panic(http.ErrAbortHandler)
		}
	}
	capture.store()
	response.Trailer.Del(cipherwire.HeaderGitHubOwnerRoute)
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
		ghTLSTimeouts(r.owner.stderr).RecordContext(request.Context(), request.URL.Host, tlstimeout.HandshakeTimeout)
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
		if child.cipher != nil {
			child.cipher.CloseIdleConnections()
		}
	}
	if dir != "" {
		_ = os.RemoveAll(dir)
	}
}

func (r *ghRelays) reportFailures() {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, failure := range r.failures {
		fmt.Fprintln(r.stderr, failure)
	}
}
