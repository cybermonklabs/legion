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
	"net/http/httptrace"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/http/httpproxy"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/tlstimeout"
	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/ghairlock"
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
//
// A request to one of GitHub's hosts (ghAirlockHosts) that carries the token of the owner's gh
// directory its child was routed to goes through the secrets broker's airlock where the call
// routes that owner there (ghAirlockOwner.route): as a copy carrying the owner's grant placeholder
// in the token's place, through a transport of the child's own whose proxy is the grant's
// (airlockTransport). gh, and every process it starts, still reads, sends and prints the
// directory's real token, and is told nothing of the airlock. Where the airlock fails a request,
// the request goes direct as gh made it (send).
type ghRelays struct {
	stderr io.Writer
	cache  *ghRelayCache
	call   *ghCallRecord
	// writes journals the comments the call's gh posts (ghKeyedWrites), nil where the call has
	// no agent session or state home.
	writes *ghKeyedWrites
	// clock is what the wait for the keeper's first attempt reads and sleeps on (ghAirlockOwner).
	clock clock.Clock
	// airlockSetup bounds the airlock's connection setup (ghAirlockSetupBound).
	airlockSetup time.Duration

	mu       sync.Mutex
	dir      string
	children []*ghRelay
	closed   bool
	failures []string
	owners   map[string]*ghAirlockOwner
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
	// airlockOwner is the owner whose directory the child was routed to, nil for a directory that
	// is no owner's of LEGION_GH_OWNERS_DIR, whose requests always go direct.
	airlockOwner *ghAirlockOwner
	airlockMu    sync.Mutex
	airlock      *http.Transport
}

func newGhRelays(stderr io.Writer, call *ghCallRecord) *ghRelays {
	return &ghRelays{stderr: stderr, cache: newGhRelayCache(), call: call, writes: newGhKeyedWrites(call.env, stderr),
		clock: clock.Real(), airlockSetup: ghAirlockSetupBound}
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
		configDir: dir, socket: socket, transport: transport, cancel: cancel, done: make(chan struct{}),
		airlockOwner: r.airlockOwner(envValue(environ, "GH_CONFIG_DIR"))}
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
	return ghRelayHTTPTransport(func(request *http.Request) (*url.URL, error) { return proxy(request.URL) }, roots), nil
}

// ghRelayHTTPTransport is a relay's transport to GitHub through proxy, verifying with roots.
func ghRelayHTTPTransport(proxy func(*http.Request) (*url.URL, error), roots *x509.CertPool) *http.Transport {
	return &http.Transport{
		Proxy:           proxy,
		DialContext:     (&net.Dialer{Timeout: 30 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig: &tls.Config{RootCAs: roots}, ForceAttemptHTTP2: true,
		MaxIdleConns: 100, IdleConnTimeout: 90 * time.Second, TLSHandshakeTimeout: 10 * time.Second,
		ExpectContinueTimeout: time.Second, DisableCompression: true,
	}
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
	through := r.airlockRelease(upstream)
	// A request through the airlock takes nothing of the relay's cache, and goes as gh sent it:
	// the proxy sends a request that carries a validator of its caller's straight to GitHub, past
	// the conditional cache that every call sharing the broker's scope token fills, and an ETag kept
	// here was minted under whichever token answered before, which GitHub answers under another
	// with a charged 200.
	var cache *ghCacheRead
	if through == nil {
		cache = r.owner.cache.request(upstream, r.owner.call.cacheError)
	}
	if upstream.Context().Err() != nil {
		panic(http.ErrAbortHandler)
	}
	response, err := r.send(upstream, through)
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
	// Unknown-length responses and event streams must reach gh before the upstream body ends.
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

// The ways a call's requests reach GitHub, as its line names them (ghCallLine's route).
const (
	ghRouteDirect         = "direct"
	ghRouteAirlock        = "airlock"
	ghRouteDirectFallback = "direct-fallback"
)

// ghAirlockFirstWait bounds the wait of an armed call for the keeper's first attempt at an owner's
// grant, which reads the mirror every ghAirlockFirstPoll: the shim starts the keeper as the role
// enrolls, so a call in the role's first seconds finds that attempt in flight, and a keeper that
// hangs costs a call no more than this.
const (
	ghAirlockFirstWait = 10 * time.Second
	ghAirlockFirstPoll = 250 * time.Millisecond
)

// ghAirlockSetupBound bounds the airlock's connection setup, from the dial to a connection that can
// carry the request: net/http waits for a proxy's answer to CONNECT for as long as the request
// lives, and a broker that takes the connection and never answers is one the relay cannot reach.
const ghAirlockSetupBound = 10 * time.Second

// The two headers that make an answer the airlock proxy's own rather than GitHub's, and say whether
// the request may have left the proxy: false where none of it did, unknown where it may have
// (packages/envoy's proxy, record.go).
const (
	ghAirlockCodeHeader      = "Cipher-Proxy-Code"
	ghAirlockForwardedHeader = "Cipher-Proxy-Forwarded"
)

// ghAirlockCode is a code of the proxy's own form, the one shape of it the relay prints.
var ghAirlockCode = regexp.MustCompile(`^[A-Z][A-Z0-9_]{0,63}$`)

// ghAirlockHosts are the hosts the airlock carries an owner's grant to: hosts.yml's one host key,
// github.com, and its api. and uploads. names, the hosts the grant's profile binds. Any other host,
// the target of a redirect GitHub answers with among them, goes as it went before the airlock.
var ghAirlockHosts = []string{"github.com", "api.github.com", "uploads.github.com"}

var (
	errGhAirlockSetup     = errors.New("the airlock proxy gave no connection within its setup bound")
	errGhAirlockHost      = errors.New("the airlock carries no request to this host")
	errGhAirlockBodySpent = errors.New("the airlock failed the request after it read part of gh's body, which cannot be sent again")
)

// ghAirlockBound says whether target is one of ghAirlockHosts, on HTTPS's port.
func ghAirlockBound(target *url.URL) bool {
	port := target.Port()
	return (port == "" || port == "443") && slices.Contains(ghAirlockHosts, strings.ToLower(target.Hostname()))
}

// ghAuthorizationOf is the scheme and the credential of header's one Authorization, and false where
// it has none, more than one, or one with no credential.
func ghAuthorizationOf(header http.Header) (scheme, credential string, ok bool) {
	values := header.Values("Authorization")
	if len(values) != 1 {
		return "", "", false
	}
	scheme, credential, ok = strings.Cut(values[0], " ")
	credential = strings.TrimSpace(credential)
	return scheme, credential, ok && credential != ""
}

// ghAirlockOwner is one owner a call's children are routed to: the token and the airlock marker of
// its gh directory, read once (directory), and the route the call decides for the owner's requests
// that carry that token, once (route).
type ghAirlockOwner struct {
	name, dir string

	read   sync.Once
	token  string
	marked bool

	// decide is held while a request decides the route, which can wait for the keeper.
	decide  sync.Mutex
	decided bool
	release *ghairlock.Release
	// waitEnds is when the wait for the keeper's first attempt ends, set by the request that starts
	// it, so a request whose gh went away mid-wait leaves the next one only what is left of it.
	waitEnds time.Time
}

// airlockOwner is the owner whose gh directory dir is, one of LEGION_GH_OWNERS_DIR's as
// ghCallOwner reads it, shared by every child routed to it, and nil for any other directory, for
// which the keeper keeps no grant. r.mu is held.
func (r *ghRelays) airlockOwner(dir string) *ghAirlockOwner {
	owners := r.call.env["LEGION_GH_OWNERS_DIR"]
	name := filepath.Base(filepath.Clean(dir))
	if owners == "" || dir == "" || filepath.Dir(filepath.Clean(dir)) != filepath.Clean(owners) || !ghconfig.IsOwner(name) {
		return nil
	}
	if r.owners == nil {
		r.owners = make(map[string]*ghAirlockOwner)
	}
	owner := r.owners[name]
	if owner == nil {
		owner = &ghAirlockOwner{name: name, dir: dir}
		r.owners[name] = owner
	}
	return owner
}

// directory is the token of the owner's gh directory and whether its hosts.yml carries the
// airlock's marker (ghconfig.AirlockOf), read once for the call, as gh reads them once. A
// directory that cannot be read gives no token, so none of its requests goes through the airlock.
func (o *ghAirlockOwner) directory() (token string, marked bool) {
	o.read.Do(func() {
		hosts, err := ghconfig.ReadRegular(filepath.Join(o.dir, ghconfig.HostsFile))
		if err != nil {
			return
		}
		o.token, _ = ghconfig.TokenFromHosts(hosts)
		_, o.marked, _ = ghconfig.AirlockOf(hosts)
	})
	return o.token, o.marked
}

// route is the release the owner's requests go through the airlock with, nil for direct, decided
// once for the call and recorded on the call's line with its two inputs: marked, whether the
// directory's hosts.yml carries the airlock's marker, and armed, whether the role's launch named
// the keeper's mirror (ghairlock.DirVar).
//
//   - Not armed, or not marked: direct, at once and with no read of the mirror, as a role launched
//     before the switch mapped its App, or after it was taken back, sends.
//   - Armed, marked and a live release in the mirror: the airlock.
//   - Armed, marked, no live release and an attempt of the keeper's recorded: direct-fallback, at
//     once, until a later attempt succeeds. A release the relay marked stale is no live one.
//   - Armed, marked and no attempt recorded yet, the keeper's first in flight: the mirror is read
//     again every ghAirlockFirstPoll until it records one, for at most ghAirlockFirstWait, and the
//     route is decided as above, or direct-fallback where the wait ran out.
//
// A request whose gh went away while it waited decides nothing.
func (o *ghAirlockOwner) route(ctx context.Context, relays *ghRelays, marked bool) *ghairlock.Release {
	o.decide.Lock()
	defer o.decide.Unlock()
	if o.decided {
		return o.release
	}
	mirror := relays.call.env[ghairlock.DirVar]
	route, release := ghRouteDirect, (*ghairlock.Release)(nil)
	if mirror != "" && marked {
		var ok bool
		if route, release, ok = o.awaitKeeper(ctx, relays.clock, mirror); !ok {
			return nil
		}
	}
	o.decided, o.release = true, release
	relays.call.routed(route, marked, mirror != "")
	return release
}

// awaitKeeper is route's reading of the mirror, and false where ctx ended first. The attempt is
// read before the release, since the keeper writes a release before the attempt that made it: an
// attempt read without a release is one that made none.
func (o *ghAirlockOwner) awaitKeeper(ctx context.Context, clk clock.Clock, mirror string) (string, *ghairlock.Release, bool) {
	if o.waitEnds.IsZero() {
		o.waitEnds = clk.Now().Add(ghAirlockFirstWait)
	}
	for {
		_, attempted, attemptErr := ghairlock.LastAttempt(mirror, o.name)
		release, held, err := ghairlock.Current(mirror, o.name)
		now := clk.Now()
		if err == nil && held && ghAirlockUsable(release, now) && !ghairlock.Stale(mirror, o.name) {
			return ghRouteAirlock, &release, true
		}
		if attempted || attemptErr != nil || err != nil || !now.Before(o.waitEnds) {
			return ghRouteDirectFallback, nil, true
		}
		if clk.Sleep(ctx, min(ghAirlockFirstPoll, o.waitEnds.Sub(now))) != nil {
			return "", nil, false
		}
	}
}

// fellBack ends the airlock for the owner's later requests in the call, once it failed one: what
// failed it, a broker that is down or a grant it refused, would most likely fail each, and a broker
// that hangs would cost each its setup bound.
func (o *ghAirlockOwner) fellBack() {
	o.decide.Lock()
	defer o.decide.Unlock()
	o.release = nil
}

// ghAirlockUsable says whether release can carry a request at now: its grant has not ended, and it
// names a placeholder, a proxy the relay can dial, and certificates where it names any.
func ghAirlockUsable(release ghairlock.Release, now time.Time) bool {
	proxy, err := url.Parse(release.ProxyURL)
	return err == nil && (proxy.Scheme == "http" || proxy.Scheme == "https") && proxy.Host != "" &&
		release.Placeholder != "" && release.Live(now) &&
		(len(release.CA) == 0 || x509.NewCertPool().AppendCertsFromPEM(release.CA))
}

// airlockRelease is the release request goes through the airlock with, and nil for a request that
// goes direct: one to a host the airlock does not carry the grant to (ghAirlockHosts), one whose
// credential is not the token of the directory its child was routed to (a caller's GH_TOKEN, an
// agent-secrets placeholder, another owner's token, none), and each request of an owner the call
// routes direct (ghAirlockOwner.route). Only a request that carries the directory's own token
// waits for the keeper.
func (r *ghRelay) airlockRelease(request *http.Request) *ghairlock.Release {
	owner := r.airlockOwner
	if owner == nil || !ghAirlockBound(request.URL) {
		return nil
	}
	_, credential, ok := ghAuthorizationOf(request.Header)
	token, marked := owner.directory()
	if !ok || token == "" || credential != token {
		return nil
	}
	return owner.route(request.Context(), r.owner, marked)
}

// roundTrip sends request upstream as the relay sends each of gh's (send), for a request the relay
// makes itself: a keyed write's reads, and the send again of a dispatch GitHub refused.
func (r *ghRelay) roundTrip(request *http.Request) (*http.Response, error) {
	return r.send(request, r.airlockRelease(request))
}

// send sends request upstream: direct where release is nil, and else through the airlock
// (sendAirlock), and then direct again, as gh made it, where the airlock failed it before any of it
// can have reached GitHub, or failed a read. A broker that fails a request so costs the agent
// nothing: the request goes as it went before the airlock, with the directory's own token.
func (r *ghRelay) send(request *http.Request, release *ghairlock.Release) (*http.Response, error) {
	if release == nil {
		return r.transport.RoundTrip(request)
	}
	response, direct, err := r.sendAirlock(request, release)
	if !direct {
		return response, err
	}
	r.airlockOwner.fellBack()
	r.owner.call.fellBack()
	return r.transport.RoundTrip(request)
}

// sendAirlock sends a copy of request through the airlock, with release's placeholder in place of
// the directory's token, and answers GitHub's answer to it, or direct where the request is to go
// direct instead: the airlock could not be reached within the setup bound, or refused the tunnel;
// the proxy answered on its own (Cipher-Proxy-Code) that none of the request left it
// (Cipher-Proxy-Forwarded: false), whatever the status, a refusal of the grant, a hold or a value it
// withheld among them; or the request is a read (GET, HEAD) and the proxy said it may have left, or
// the connection failed after it was sent. A write that may have reached GitHub is not sent again:
// it answers an error, which the relay takes as a lost answer, so a keyed write is looked for by its
// marker on its next run. A 407 the proxy answered on its own marks the owner's grant stale, so the
// keeper releases it again.
func (r *ghRelay) sendAirlock(request *http.Request, release *ghairlock.Release) (response *http.Response, direct bool, err error) {
	transport, err := r.airlockTransport(release)
	if err != nil {
		return nil, true, nil
	}
	ctx, cancel := context.WithCancelCause(request.Context())
	setup := time.AfterFunc(r.owner.airlockSetup, func() { cancel(errGhAirlockSetup) })
	var wrote atomic.Bool
	ctx = httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{
		GotConn:      func(httptrace.GotConnInfo) { setup.Stop() },
		WroteHeaders: func() { wrote.Store(true) },
	})
	swapped := request.Clone(ctx)
	scheme, _, _ := ghAuthorizationOf(request.Header)
	swapped.Header.Set("Authorization", scheme+" "+release.Placeholder)
	var lent *ghAirlockBody
	switch {
	case request.GetBody != nil:
		if swapped.Body, err = request.GetBody(); err != nil {
			setup.Stop()
			cancel(nil)
			return nil, true, nil
		}
	case request.Body != nil && request.Body != http.NoBody:
		lent = &ghAirlockBody{body: request.Body}
		swapped.Body = lent
	}
	goDirect := func() (*http.Response, bool, error) {
		if lent != nil && lent.withdraw() {
			return nil, false, errGhAirlockBodySpent
		}
		return nil, true, nil
	}
	reads := request.Method == http.MethodGet || request.Method == http.MethodHead
	answer, err := transport.RoundTrip(swapped)
	setup.Stop()
	if err != nil {
		cancel(nil)
		var refused *ghAirlockRefusal
		if errors.As(err, &refused) && refused.status == http.StatusProxyAuthRequired {
			r.markStale()
		}
		switch {
		case request.Context().Err() != nil:
			return nil, false, err
		case !wrote.Load() || reads:
			return goDirect()
		}
		return nil, false, ghAirlockFailure(err, release)
	}
	code, forwarded := answer.Header.Get(ghAirlockCodeHeader), answer.Header.Get(ghAirlockForwardedHeader)
	if code == "" || (forwarded != "false" && forwarded != "unknown") {
		return answer, false, nil
	}
	_ = answer.Body.Close()
	cancel(nil)
	if answer.StatusCode == http.StatusProxyAuthRequired {
		r.markStale()
	}
	if forwarded == "false" || reads {
		return goDirect()
	}
	if !ghAirlockCode.MatchString(code) {
		code = "(a code of no form the proxy writes)"
	}
	return nil, false, fmt.Errorf("the airlock proxy answered %d %s after the write may have reached GitHub", answer.StatusCode, code)
}

// airlockTransport is the child's transport to the airlock, made at its first request through it:
// the direct transport's settings and roots, with the certificates of release's bundle added, which
// the airlock signs GitHub's certificates with, and release's proxy for the airlock's hosts alone,
// so it carries no other host's request anywhere. A CONNECT the proxy answers with no 200 is the
// error ghAirlockRefusal.
func (r *ghRelay) airlockTransport(release *ghairlock.Release) (*http.Transport, error) {
	r.airlockMu.Lock()
	defer r.airlockMu.Unlock()
	if r.airlock != nil {
		return r.airlock, nil
	}
	proxy, err := url.Parse(release.ProxyURL)
	if err != nil {
		return nil, err
	}
	roots := r.transport.TLSClientConfig.RootCAs
	if len(release.CA) > 0 {
		if roots == nil {
			// No roots are the platform's own verifier (ghRelaySystemRoots), which the system pool
			// keeps beside the certificates added to it.
			if roots, err = x509.SystemCertPool(); err != nil {
				return nil, err
			}
		} else {
			roots = roots.Clone()
		}
		roots.AppendCertsFromPEM(release.CA)
	}
	transport := ghRelayHTTPTransport(func(request *http.Request) (*url.URL, error) {
		if !ghAirlockBound(request.URL) {
			return nil, errGhAirlockHost
		}
		return proxy, nil
	}, roots)
	transport.OnProxyConnectResponse = func(_ context.Context, _ *url.URL, _ *http.Request, answer *http.Response) error {
		if answer.StatusCode != http.StatusOK {
			return &ghAirlockRefusal{status: answer.StatusCode}
		}
		return nil
	}
	r.airlock = transport
	return transport, nil
}

// markStale records that the airlock refused the owner's grant (407), so the keeper releases it
// again at its next tick, and later calls fall back at once until it has (ghAirlockOwner.route). A
// mark that cannot be written is dropped: each later call then falls back after a 407 of its own.
func (r *ghRelay) markStale() {
	_ = ghairlock.MarkStale(r.owner.call.env[ghairlock.DirVar], r.airlockOwner.name)
}

// ghAirlockRefusal is the airlock proxy's answer, with no 200, to the CONNECT that opens a tunnel to
// GitHub: nothing of the request left the relay.
type ghAirlockRefusal struct{ status int }

func (e *ghAirlockRefusal) Error() string {
	return fmt.Sprintf("the airlock proxy refused the tunnel with %d", e.status)
}

// ghAirlockBody lends the airlock's copy of a request a body that can be read only once: net/http
// closes the copy's body, which here closes nothing, and withdraw takes the body back, saying
// whether the copy read any of it, since only a body none of which left can go direct after the
// airlock failed it.
type ghAirlockBody struct {
	mu        sync.Mutex
	body      io.Reader
	read      bool
	withdrawn bool
}

func (b *ghAirlockBody) Read(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.withdrawn {
		return 0, errGhAirlockBodySpent
	}
	n, err := b.body.Read(p)
	b.read = b.read || n > 0
	return n, err
}

func (b *ghAirlockBody) Close() error { return nil }

// withdraw ends the copy's reads of the body, and says whether it read any of it.
func (b *ghAirlockBody) withdraw() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.withdrawn = true
	return b.read
}

// ghAirlockFailure is err, the airlock's failure of a write that may have reached GitHub, as a
// cause the relay may print: with no proxy credential and no placeholder in it.
func ghAirlockFailure(err error, release *ghairlock.Release) error {
	cause, ok := redact.Withheld(redact.URLCredentials(err.Error()), []redact.Word{{Text: release.Placeholder, Shown: "[credential]"}})
	if !ok {
		cause = "its error holds a credential"
	}
	return fmt.Errorf("the airlock failed a write that may have reached GitHub: %s", cause)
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
		if child.airlock != nil {
			child.airlock.CloseIdleConnections()
		}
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
