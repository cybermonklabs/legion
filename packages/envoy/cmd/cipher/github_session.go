package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	githubSessionForm   = "github-session"
	githubSessionSocket = "github.sock"
	githubSessionAPI    = "api.github.com"
	githubSessionReason = "Read GitHub CI status and logs through the session socket"
)

type pilotGrantDecisionError string

func (e pilotGrantDecisionError) Error() string { return string(e) }

func cmdGitHubSession(args []string, stderr io.Writer) int {
	return runGitHubSession(args, stderr, nil)
}

func runGitHubSession(args []string, stderr io.Writer, ancestorOwner func(path string, uid int) int) int {
	flags := newFlagSet(githubSessionForm, stderr)
	dir := flags.String("runtime-dir", "", "absolute path to an empty 0700 directory owned by this user")
	profile := flags.String("profile", "", "the launcher's read-only GitHub profile")
	target := flags.String("target", "", "the profile's one approved GitHub OWNER/REPO")
	readyFD := flags.Int("ready-fd", -1, "inherited pipe descriptor (at least 3); receives ready and a newline, then closes")
	if err := flags.Parse(args); err != nil {
		return exitUsage(err)
	}
	report := func(err error) {
		fmt.Fprintf(stderr, "agent-secrets github-session: %s\n", redact.OneLine(err.Error()))
	}
	if flags.NArg() != 0 || *profile == "" || strings.Contains(*profile, "=") || strings.Count(*target, "/") != 1 || *readyFD < 3 {
		report(errors.New("--runtime-dir, --profile, --target OWNER/REPO and --ready-fd are required"))
		return exitUsageError
	}
	if _, err := parseNameArgs([]string{*profile}); err != nil {
		report(err)
		return exitUsageError
	}
	locations, err := record.TargetLocations([]string{*profile}, []string{*target})
	if err != nil {
		report(err)
		return exitUsageError
	}
	root, err := openGitHubSessionDir(*dir, ancestorOwner)
	if err != nil {
		report(err)
		return exitUsageError
	}
	defer root.Close()
	ready := os.NewFile(uintptr(*readyFD), "github-session readiness")
	if ready == nil {
		report(errors.New("--ready-fd does not name an open pipe"))
		return exitUsageError
	}
	defer ready.Close()
	readiness, err := ready.Stat()
	if err != nil || readiness.Mode()&os.ModeNamedPipe == 0 {
		report(errors.New("--ready-fd does not name an open pipe"))
		return exitUsageError
	}
	liveness, err := os.Stdin.Stat()
	if err != nil || liveness.Mode()&os.ModeNamedPipe == 0 || os.SameFile(liveness, readiness) {
		report(errors.New("stdin must be a separate launcher liveness pipe"))
		return exitUsageError
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		var b [1]byte
		_, _ = os.Stdin.Read(b[:])
		stop()
	}()
	startup, endStartup := context.WithTimeout(ctx, 20*time.Second)
	defer endStartup()
	base := brokerBaseURL()
	if base.Empty() {
		report(errors.New("AGENT_SECRETS_URL must name the session's broker"))
		return exitUsageError
	}
	// The launcher has already enrolled. Do not enroll the machine, start a sign-in, or
	// wait for a key file to appear while the launcher waits for readiness.
	var signer Signer
	if dir := os.Getenv("AGENT_SECRETS_KEY_DIR"); dir != "" {
		if _, signer, err = keyDirSource(dir).build(startup); err != nil {
			report(err)
			return 1
		}
	} else {
		sock, _ := helperSocket()
		signer = &helperSigner{sock: sock}
	}
	c := newClient(base)
	acquire := func(ctx context.Context, replaces string) (githubSessionGrant, error) {
		bounded := signer
		if helper, ok := signer.(*helperSigner); ok {
			bounded = &helperSigner{sock: helper.sock, ctx: ctx}
		}
		return githubSessionRelease(ctx, c, bounded, *profile, locations, replaces)
	}
	grant, err := acquire(startup, "")
	if err != nil {
		report(err)
		return 1
	}
	return serveGitHubSession(ctx, startup, endStartup, root, *dir, ready, grant, acquire, stderr, report)
}

type githubSessionGrant struct {
	id      string
	expires *time.Time
	airlock *AirlockRelease
}

func githubSessionRelease(ctx context.Context, c *client, signer Signer, name string, locations []string, replaces string) (githubSessionGrant, error) {
	var grant githubSessionGrant
	result, _, err := c.createRequest(ctx, signer, []string{name}, githubSessionReason, nil, requestSessionID(), locations, replaces)
	if err != nil {
		return grant, fmt.Errorf("request the pilot grant: %w", err)
	}
	if result.State != "granted" || result.GrantID == nil || !brokerIDShape.MatchString(*result.GrantID) {
		return grant, pilotGrantDecisionError(pilotGrantDecisionWords(c.baseURL, result))
	}
	values, err := c.GrantValues(ctx, signer, *result.GrantID, releaseCall{Command: []string{"agent-secrets", githubSessionForm}, Reason: githubSessionReason})
	if err != nil {
		return grant, fmt.Errorf("release the pilot grant: %w", err)
	}
	if !slices.Equal(values.Locations, locations) {
		return grant, errors.New("the pilot grant release does not match --target")
	}
	if values.Airlock == nil || len(values.Values) != 0 || len(values.Airlock.Names) != 1 {
		return grant, errors.New("the pilot requires one Airlock binding and no released credential")
	}
	held := values.Airlock.Names[name]
	if !placeholder.Whole(held.Value, placeholder.Prefix) || held.Value != values.Airlock.ProxyPassword ||
		len(held.Slots) != 1 || held.Slots["value"] != held.Value ||
		!slices.Equal(held.Hosts, []string{githubSessionAPI}) {
		return grant, errors.New("the Airlock release is not a single token placeholder")
	}
	if values.ExpiresAt != nil && !time.Now().Before(*values.ExpiresAt) {
		return grant, errors.New("the pilot grant has already expired")
	}
	return githubSessionGrant{id: *result.GrantID, expires: values.ExpiresAt, airlock: values.Airlock}, nil
}

func openGitHubSessionDir(dir string, ancestorOwner func(path string, uid int) int) (*os.Root, error) {
	private := errors.New("--runtime-dir is not a private directory (absolute, canonical, owned by this user, mode 0700)")
	canonical, err := filepath.EvalSymlinks(dir)
	if err != nil || !filepath.IsAbs(dir) || canonical != dir {
		return nil, private
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return nil, private
	}
	if uid, ok := fileOwner(info); !ok || uid != os.Geteuid() {
		return nil, private
	}
	// ListenUnix must use a pathname even though writes below can use an open directory.
	// Do not bind a socket where another user can replace one of its parent directories.
	for child := dir; ; {
		parent := filepath.Dir(child)
		if parent == child {
			break
		}
		info, err := os.Lstat(parent)
		if err != nil || !info.IsDir() {
			return nil, private
		}
		owner, ok := fileOwner(info)
		if ok && ancestorOwner != nil {
			owner = ancestorOwner(parent, owner)
		}
		if !ok || owner != 0 && owner != os.Geteuid() ||
			info.Mode().Perm()&0022 != 0 && info.Mode()&os.ModeSticky == 0 {
			return nil, errors.New("--runtime-dir is not a private directory: an ancestor can be replaced by another user")
		}
		child = parent
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, private
	}
	if opened, err := root.Stat("."); err != nil || !os.SameFile(opened, info) {
		root.Close()
		return nil, private
	}
	entries, err := root.Open(".")
	if err != nil {
		root.Close()
		return nil, private
	}
	_, err = entries.Readdirnames(1)
	entries.Close()
	if !errors.Is(err, io.EOF) {
		root.Close()
		return nil, errors.New("--runtime-dir is not empty or could not be read")
	}
	return root, nil
}

type githubSessionRoute struct {
	http.Handler
	expires *time.Time
	close   func()
}

func (g githubSessionGrant) route(sentinel string, redirects *githubSessionRedirects, stderr io.Writer) (*githubSessionRoute, error) {
	proxy, err := airlockProxyURL(g.airlock)
	if err != nil {
		return nil, err
	}
	proxyURL, err := url.Parse(proxy)
	if err != nil || proxyURL.Scheme != "http" && proxyURL.Scheme != "https" ||
		proxyURL.Path != "" || proxyURL.RawQuery != "" || proxyURL.Fragment != "" {
		return nil, errors.New("the pilot requires an HTTP or HTTPS CONNECT Airlock proxy URL")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(g.airlock.CACertificate)) {
		return nil, errors.New("the Airlock release supplied no usable CA certificate")
	}
	api := githubSessionTransport(proxyURL, roots)
	// Only the broker's API tunnel uses its signing root. Storage uses normal TLS trust.
	download := githubSessionTransport(proxyURL, nil)
	return &githubSessionRoute{
		Handler: newGitHubSessionRelay(sentinel, g.airlock.ProxyPassword, api, download, redirects, stderr),
		expires: g.expires,
		close: func() {
			api.CloseIdleConnections()
			download.CloseIdleConnections()
		},
	}, nil
}

func serveGitHubSession(ctx, startup context.Context, endStartup context.CancelFunc, root *os.Root, dir string, ready *os.File, grant githubSessionGrant, acquire func(context.Context, string) (githubSessionGrant, error), stderr io.Writer, report func(error)) int {
	if ctx.Err() != nil {
		return 0
	}
	sentinel := "github-session-" + rand.Text()
	redirects := &githubSessionRedirects{urls: make(map[string]time.Time)}
	route, err := grant.route(sentinel, redirects, stderr)
	if err != nil {
		report(err)
		return 1
	}
	var active atomic.Pointer[githubSessionRoute]
	active.Store(route)
	defer func() { active.Load().close() }()
	socket := filepath.Join(dir, githubSessionSocket)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		report(fmt.Errorf("listen on the pilot socket: %w", redact.File(err)))
		return 1
	}
	defer listener.Close()
	listener.SetUnlinkOnClose(false)
	defer root.Remove(githubSessionSocket)
	if err := root.Chmod(githubSessionSocket, 0600); err != nil {
		report(fmt.Errorf("set the pilot socket permissions: %w", redact.File(err)))
		return 1
	}
	files := []struct{ name, data string }{
		{"config.yml", fmt.Sprintf("version: '1'\nhttp_unix_socket: %q\ntelemetry: disabled\nprompt: disabled\n", socket)},
		{"hosts.yml", "github.com:\n    user: x-access-token\n    oauth_token: " + sentinel + "\n"},
	}
	for _, file := range files {
		opened, err := root.OpenFile(file.name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			report(fmt.Errorf("create %s: %w", file.name, redact.File(err)))
			return 1
		}
		defer root.Remove(file.name)
		_, writeErr := io.WriteString(opened, file.data)
		if err := errors.Join(writeErr, opened.Close()); err != nil {
			report(fmt.Errorf("write %s: %w", file.name, redact.File(err)))
			return 1
		}
	}
	server := &http.Server{
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			current := active.Load()
			if current.expires != nil && !time.Now().Before(*current.expires) {
				http.Error(w, "the pilot grant expired", http.StatusServiceUnavailable)
				return
			}
			current.ServeHTTP(w, r)
		}),
		ReadHeaderTimeout: 5 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    32 << 10,
		ErrorLog:          log.New(io.Discard, "", 0),
	}
	done := make(chan error, 1)
	go func() { done <- server.Serve(listener) }()
	defer func() {
		drain, end := context.WithTimeout(context.Background(), 2*time.Second)
		defer end()
		if server.Shutdown(drain) != nil {
			_ = server.Close()
		}
	}()
	if ctx.Err() != nil {
		return 0
	}
	if startup.Err() != nil {
		report(errors.New("pilot startup deadline elapsed before readiness"))
		return 1
	}
	if _, err := io.WriteString(ready, "ready\n"); err != nil {
		report(errors.New("the launcher did not receive readiness"))
		return 1
	}
	if err := ready.Close(); err != nil {
		report(errors.New("close the launcher readiness pipe"))
		return 1
	}
	endStartup()
	if err := renewGitHubSession(ctx, grant, acquire, done, func(next githubSessionGrant) error {
		route, err := next.route(sentinel, redirects, stderr)
		if err == nil {
			active.Swap(route).close()
		}
		return err
	}, stderr); err != nil {
		report(err)
		return 1
	}
	return 0
}

func renewGitHubSession(ctx context.Context, grant githubSessionGrant, acquire func(context.Context, string) (githubSessionGrant, error), stopped <-chan error, install func(githubSessionGrant) error, stderr io.Writer) error {
	var delay time.Duration
	for {
		var due <-chan time.Time
		var timer *time.Timer
		if grant.expires != nil {
			remaining := time.Until(*grant.expires)
			if remaining <= 0 {
				return errors.New("the pilot grant expired before a live successor was available")
			}
			if delay == 0 {
				delay = max(remaining/2, 250*time.Millisecond)
			}
			timer = time.NewTimer(min(remaining, delay))
			due = timer.C
		}
		select {
		case <-ctx.Done():
			if timer != nil {
				timer.Stop()
			}
			return nil
		case err := <-stopped:
			if timer != nil {
				timer.Stop()
			}
			return fmt.Errorf("serve the pilot socket: %w", err)
		case <-due:
		}
		if !time.Now().Before(*grant.expires) {
			return errors.New("the pilot grant expired before a live successor was available")
		}
		renewal, end := context.WithDeadline(ctx, minTime(*grant.expires, time.Now().Add(20*time.Second)))
		next, err := acquire(renewal, grant.id)
		end()
		if ctx.Err() != nil {
			return nil
		}
		if pilotSuccessorRefusedForGood(err) {
			return fmt.Errorf("the broker refused the pilot grant successor: %w", err)
		}
		if err == nil && (next.id == grant.id || next.expires != nil && !next.expires.After(*grant.expires)) {
			err = errors.New("the broker did not return a later successor")
		}
		if err == nil {
			err = install(next)
		}
		if err != nil {
			fmt.Fprintln(stderr, "agent-secrets github-session: could not renew the pilot grant; keeping the current grant until its deadline")
			delay = 30 * time.Second
			continue
		}
		grant, delay = next, 0
	}
}

func pilotSuccessorRefusedForGood(err error) bool {
	var decision pilotGrantDecisionError
	if enrollmentNotLive(err) || errors.As(err, &decision) {
		return true
	}
	var refusal *apiError
	if !errors.As(err, &refusal) {
		return false
	}
	switch refusal.Code {
	case "NOT_FOUND", "GRANT_NOT_LIVE", "GRANT_NEVER_ENDS", "NOT_YOURS":
		return true
	default:
		return false
	}
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

func githubSessionTransport(proxyURL *url.URL, roots *x509.CertPool) *http.Transport {
	dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	proxyAddress := *proxyURL
	password, _ := proxyAddress.User.Password()
	proxyAddress.User = nil
	host, _ := os.Hostname()
	caller := cipheraddr.AirlockProxyUser + "+" + githubSessionCallerPart(requestSessionID()) + "+" + githubSessionCallerPart(host) + "+"
	transport := &http.Transport{
		Proxy: http.ProxyURL(&proxyAddress), DialContext: dialer.DialContext,
		TLSClientConfig: &tls.Config{RootCAs: roots}, TLSHandshakeTimeout: 10 * time.Second,
		MaxResponseHeaderBytes: 64 << 10, ResponseHeaderTimeout: 30 * time.Second,
		DisableCompression: true,
		// Cipher attributes a CONNECT to one caller. A fresh CONNECT gives each read its
		// own correlation ID and rechecks liveness even for a signed storage URL.
		DisableKeepAlives: true,
		GetProxyConnectHeader: func(context.Context, *url.URL, string) (http.Header, error) {
			basic := base64.StdEncoding.EncodeToString([]byte(caller + rand.Text() + ":" + password))
			return http.Header{"Proxy-Authorization": {"Basic " + basic}}, nil
		},
	}
	if proxyURL.Scheme == "https" {
		// DialTLSContext reaches the outer HTTPS proxy. TLSClientConfig verifies the
		// different TLS peer inside CONNECT, without trusting system roots for Cipher's API leaf.
		transport.DialTLSContext = (&tls.Dialer{NetDialer: dialer}).DialContext
	}
	return transport
}

func githubSessionCallerPart(s string) string {
	if len(s) > 128 || strings.IndexFunc(s, func(r rune) bool {
		return r > 127 || !placeholder.ASCIILetterOrDigit(byte(r)) && r != '.' && r != '_' && r != '-'
	}) >= 0 {
		return ""
	}
	return s
}

// Stock gh follows redirects itself and sends the next HTTP request over the same Unix socket.
// Remember only approved redirect URLs briefly so callers cannot use it to open arbitrary tunnels.
type githubSessionRedirects struct {
	mu   sync.Mutex
	urls map[string]time.Time
}

func (r *githubSessionRedirects) record(u *url.URL) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	var oldest string
	var earliest time.Time
	for key, deadline := range r.urls {
		if !now.Before(deadline) {
			delete(r.urls, key)
		} else if oldest == "" || deadline.Before(earliest) {
			oldest, earliest = key, deadline
		}
	}
	key := u.Host + u.RequestURI()
	if _, known := r.urls[key]; !known && len(r.urls) >= 128 {
		delete(r.urls, oldest)
	}
	r.urls[key] = now.Add(2 * time.Minute)
}

func (r *githubSessionRedirects) permits(req *http.Request) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return time.Now().Before(r.urls[req.Host+req.URL.RequestURI()])
}

func githubSessionDownload(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && u.Fragment == "" && u.RawQuery != "" && u.Port() == "" &&
		(strings.HasSuffix(u.Host, ".actions.githubusercontent.com") || strings.HasSuffix(u.Host, ".blob.core.windows.net"))
}

func newGitHubSessionRelay(sentinel, token string, api, download http.RoundTripper, redirects *githubSessionRedirects, stderr io.Writer) http.Handler {
	proxy := func(transport http.RoundTripper, auth string) *httputil.ReverseProxy {
		return &httputil.ReverseProxy{
			Transport: transport,
			ErrorLog:  log.New(io.Discard, "", 0),
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, _ error) {
				fmt.Fprintln(stderr, "agent-secrets github-session: upstream unavailable or pilot grant no longer live")
				http.Error(w, "upstream unavailable or pilot grant no longer live", http.StatusBadGateway)
			},
			Rewrite: func(p *httputil.ProxyRequest) {
				p.Out.URL.Scheme, p.Out.URL.Host = "https", p.In.Host
				p.Out.URL.RawQuery = p.In.URL.RawQuery
				for header := range p.Out.Header {
					switch header {
					case "Accept", "Accept-Encoding", "User-Agent", "X-Github-Api-Version", "Range", "If-Range", "If-None-Match", "If-Modified-Since", "Cache-Control":
					default:
						delete(p.Out.Header, header)
					}
				}
				if auth != "" {
					p.Out.Header.Set("Authorization", "Bearer "+auth)
				}
			},
			ModifyResponse: func(res *http.Response) error {
				if res.StatusCode == http.StatusProxyAuthRequired {
					fmt.Fprintln(stderr, "agent-secrets github-session: the broker refused the pilot grant")
				}
				if auth == "" || res.StatusCode < 300 || res.StatusCode >= 400 {
					return nil
				}
				if location, err := res.Location(); err == nil && githubSessionDownload(location) {
					redirects.record(location)
				}
				return nil
			},
		}
	}
	apiProxy, downloadProxy := proxy(api, token), proxy(download, "")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "only GET and HEAD are permitted in the pilot", http.StatusMethodNotAllowed)
			return
		}
		if r.ContentLength != 0 || len(r.TransferEncoding) != 0 || r.URL.IsAbs() || r.URL.Host != "" || r.Header.Get("Upgrade") != "" {
			http.Error(w, "an origin-form read without a body or upgrade is required", http.StatusBadRequest)
			return
		}
		auth := r.Header.Values("Authorization")
		matches := len(auth) == 1 && (auth[0] == "token "+sentinel || auth[0] == "Bearer "+sentinel)
		switch {
		case r.Host == githubSessionAPI && matches:
			apiProxy.ServeHTTP(w, r)
		case r.Host == githubSessionAPI || len(auth) > 0 && !matches:
			http.Error(w, "the pilot accepts only its session sentinel", http.StatusForbidden)
		case redirects.permits(r):
			downloadProxy.ServeHTTP(w, r)
		default:
			http.Error(w, "the pilot does not relay this destination", http.StatusForbidden)
		}
	})
}
