package main

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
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
	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/redact"
)

const (
	githubSessionForm              = "github-session"
	githubSessionSocket            = "github.sock"
	githubSessionAPI               = "api.github.com"
	githubSessionUploads           = "uploads.github.com"
	githubSessionAlias             = cipherwire.GitHubSessionCapability
	githubSessionReason            = "Use GitHub through the session socket"
	githubPilotReason              = "Read GitHub CI status and logs through the session socket"
	githubSessionUnavailableHeader = cipherwire.HeaderGitHubCipherUnreachable
	githubSessionProfileAbsentCode = "GITHUB_SESSION_PROFILE_ABSENT"
	githubSessionArchiveHost       = "codeload.github.com"
)

var errGitHubSessionGrantRefused = errors.New("the broker refused the GitHub session grant")

var githubSessionAssetHosts = []string{"objects.githubusercontent.com", "release-assets.githubusercontent.com"}

type pilotGrantDecisionError string

func (e pilotGrantDecisionError) Error() string { return string(e) }

func cmdGitHubSession(args []string, stderr io.Writer, ancestorOwner func(path string, uid int) int) int {
	flags := newFlagSet(githubSessionForm, stderr)
	dir := flags.String("runtime-dir", "", "absolute path to an empty 0700 directory owned by this user")
	profile := flags.String("profile", "", "a read-only GitHub profile, or GITHUB_SESSION for a daemon-authorized role")
	var target string
	flags.Func("target", "OWNER/REPO, required for a read-only GitHub profile", func(value string) error {
		if strings.Count(value, "/") != 1 {
			return errors.New("the pilot target must be OWNER/REPO")
		}
		target = value
		return nil
	})
	readyFD := flags.Int("ready-fd", -1, "inherited pipe descriptor (at least 3); receives ready and a newline, then closes")
	if err := flags.Parse(args); err != nil {
		return exitUsage(err)
	}
	report := func(err error) {
		fmt.Fprintf(stderr, "agent-secrets github-session: %s\n", redact.OneLine(err.Error()))
	}
	if flags.NArg() != 0 || *dir == "" || *profile == "" || strings.Contains(*profile, "=") || *readyFD < 3 {
		report(errors.New("--runtime-dir, --profile and --ready-fd are required"))
		return exitUsageError
	}
	if _, err := parseNameArgs([]string{*profile}); err != nil {
		report(err)
		return exitUsageError
	}
	roleMode := *profile == githubSessionAlias
	if roleMode && target != "" || !roleMode && target == "" {
		report(errors.New("--target OWNER/REPO is required for the read-only pilot and unavailable for GITHUB_SESSION"))
		return exitUsageError
	}
	var locations []string
	if target != "" {
		var err error
		locations, err = record.TargetLocations([]string{*profile}, []string{target})
		if err != nil {
			report(err)
			return exitUsageError
		}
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
	var signer Signer
	keyDir := os.Getenv("AGENT_SECRETS_KEY_DIR")
	if roleMode && !filepath.IsAbs(keyDir) {
		report(errors.New("the role socket needs an absolute AGENT_SECRETS_KEY_DIR from its launch"))
		return 1
	}
	if keyDir != "" {
		if _, signer, err = keyDirSource(keyDir).build(startup); err != nil {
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
	if roleMode && githubSessionProfileAbsent(err) {
		if _, err := io.WriteString(ready, "legacy\n"); err != nil {
			report(errors.New("the launcher did not receive the legacy disposition"))
			return 1
		}
		return 0
	}
	if err != nil {
		if roleMode && githubSessionDialFailed(err) {
			_, _ = io.WriteString(ready, "unreachable\n")
		}
		report(err)
		return 1
	}
	return serveGitHubSession(ctx, startup, endStartup, root, *dir, ready, grant, acquire, stderr, report)
}

func githubSessionProfileAbsent(err error) bool {
	var refusal *apiError
	return errors.As(err, &refusal) && refusal.Status == http.StatusForbidden && refusal.Code == githubSessionProfileAbsentCode
}

type githubSessionGrant struct {
	id      string
	expires *time.Time
	airlock *AirlockRelease
	uploads bool
	pilot   bool
}

func githubSessionRelease(ctx context.Context, c *client, signer Signer, name string, locations []string, replaces string) (githubSessionGrant, error) {
	var grant githubSessionGrant
	pilot := len(locations) != 0
	reason := githubSessionReason
	if pilot {
		reason = githubPilotReason
	}
	result, _, err := c.createRequest(ctx, signer, []string{name}, reason, nil, requestSessionID(), locations, createRequestBody{Replaces: replaces})
	if err != nil {
		return grant, fmt.Errorf("request the GitHub session grant: %w", err)
	}
	if result.State != "granted" || result.GrantID == nil || !brokerIDShape.MatchString(*result.GrantID) {
		return grant, pilotGrantDecisionError(pilotGrantDecisionWords(c.baseURL, result))
	}
	values, err := c.GrantValues(ctx, signer, *result.GrantID, releaseCall{Command: []string{"agent-secrets", githubSessionForm}, Reason: reason})
	if err != nil {
		return grant, fmt.Errorf("release the GitHub session grant: %w", err)
	}
	if !slices.Equal(values.Locations, locations) {
		return grant, errors.New("the GitHub session grant release does not match the requested scope")
	}
	if values.Airlock == nil || len(values.Values) != 0 || len(values.Airlock.Names) != 1 {
		return grant, errors.New("the GitHub session requires one Airlock binding and no released credential")
	}
	var held AirlockName
	for released, binding := range values.Airlock.Names {
		if !githubSessionReleaseNameOK(name, released, pilot, result.Secrets) {
			return grant, errors.New("the Airlock release does not bind the requested GitHub profile")
		}
		held = binding
	}
	password := values.Airlock.ProxyPassword
	uploads := !pilot && slices.Equal(held.Hosts, []string{githubSessionAPI, githubSessionUploads})
	if !(uploads || slices.Equal(held.Hosts, []string{githubSessionAPI})) || !placeholder.Whole(password, placeholder.Prefix) {
		return grant, errors.New("the Airlock release does not bind the requested GitHub profile")
	}
	if pilot {
		if held.Value != password || len(held.Slots) != 1 || held.Slots["value"] != password {
			return grant, errors.New("the pilot requires a single token placeholder")
		}
	} else if !githubSessionInstallationBinding(held, password) {
		return grant, errors.New("the GitHub session requires Airlock installation placeholders")
	}
	if values.ExpiresAt != nil && !time.Now().Before(*values.ExpiresAt) {
		return grant, errors.New("the GitHub session grant has already expired")
	}
	return githubSessionGrant{id: *result.GrantID, expires: values.ExpiresAt, airlock: values.Airlock, pilot: pilot, uploads: uploads}, nil
}

func githubSessionReleaseNameOK(requested, released string, pilot bool, decisions []SecretDecision) bool {
	if requested != githubSessionAlias {
		return released == requested
	}
	return !pilot && released != "" && released != requested && len(decisions) == 1 &&
		decisions[0].Decision == "automatic" && decisions[0].Name == released
}

func githubSessionInstallationBinding(held AirlockName, password string) bool {
	var value struct {
		Installations map[string]struct {
			Token string `json:"token"`
		} `json:"installations"`
	}
	if json.Unmarshal([]byte(held.Value), &value) != nil || len(value.Installations) != len(held.Slots) {
		return false
	}
	foundPassword := false
	seen := make(map[string]struct{}, len(value.Installations))
	for owner, installation := range value.Installations {
		token := installation.Token
		slot := "github:" + fold.ASCII(owner)
		_, duplicate := seen[slot]
		if owner == "" || duplicate || !placeholder.Whole(token, placeholder.Prefix) || held.Slots[slot] != token {
			return false
		}
		seen[slot] = struct{}{}
		foundPassword = foundPassword || token == password
	}
	return foundPassword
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
		if !ok || !githubSessionAncestorSafe(parent, info.Mode(), owner, os.Geteuid()) {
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

func githubSessionAncestorSafe(path string, mode os.FileMode, owner, euid int) bool {
	writable := mode.Perm()&0022 != 0
	if path == "/" {
		return !writable
	}
	return (owner == 0 || owner == euid) && (!writable || mode&os.ModeSticky != 0)
}

type githubSessionRoute struct {
	http.Handler
	expires *time.Time
	close   func()
}

func (g githubSessionGrant) route(sentinel string, redirects *githubSessionRedirects, stderr io.Writer, refused func()) (*githubSessionRoute, error) {
	proxy, err := airlockProxyURL(g.airlock)
	if err != nil {
		return nil, err
	}
	proxyURL, err := url.Parse(proxy)
	if err != nil || proxyURL.Scheme != "http" && proxyURL.Scheme != "https" ||
		proxyURL.Path != "" || proxyURL.RawQuery != "" || proxyURL.Fragment != "" {
		return nil, errors.New("the GitHub session requires an HTTP or HTTPS CONNECT Airlock proxy URL")
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM([]byte(g.airlock.CACertificate)) {
		return nil, errors.New("the Airlock release supplied no usable CA certificate")
	}
	api := githubSessionTransport(proxyURL, roots)
	download := githubSessionTransport(proxyURL, nil)
	return &githubSessionRoute{
		Handler: newGitHubSessionRelay(sentinel, g.airlock.ProxyPassword, g.pilot, g.uploads, api, download, redirects, stderr, refused),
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
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	var active atomic.Pointer[githubSessionRoute]
	var routes sync.Mutex
	buildRoute := func(grant githubSessionGrant) (*githubSessionRoute, error) {
		var route *githubSessionRoute
		var err error
		route, err = grant.route(sentinel, redirects, stderr, func() {
			routes.Lock()
			defer routes.Unlock()
			if active.Load() == route {
				stop(errGitHubSessionGrantRefused)
			}
		})
		return route, err
	}
	route, err := buildRoute(grant)
	if err != nil {
		report(err)
		return 1
	}
	active.Store(route)
	defer func() { active.Load().close() }()
	socket := filepath.Join(dir, githubSessionSocket)
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		report(fmt.Errorf("listen on the GitHub session socket: %w", redact.File(err)))
		return 1
	}
	defer listener.Close()
	listener.SetUnlinkOnClose(false)
	defer root.Remove(githubSessionSocket)
	if err := root.Chmod(githubSessionSocket, 0600); err != nil {
		report(fmt.Errorf("set the GitHub session socket permissions: %w", redact.File(err)))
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
				http.Error(w, "the GitHub session grant expired", http.StatusServiceUnavailable)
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
		report(errors.New("GitHub session startup deadline elapsed before readiness"))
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
	err = renewGitHubSession(ctx, grant, acquire, done, func(next githubSessionGrant) error {
		route, err := buildRoute(next)
		if err != nil {
			return err
		}
		routes.Lock()
		defer routes.Unlock()
		if ctx.Err() != nil {
			route.close()
			return ctx.Err()
		}
		active.Swap(route).close()
		return nil
	}, stderr)
	if errors.Is(context.Cause(ctx), errGitHubSessionGrantRefused) {
		err = errGitHubSessionGrantRefused
	}
	if err != nil {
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
				return errors.New("the GitHub session grant expired before a live successor was available")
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
			return fmt.Errorf("serve the GitHub session socket: %w", err)
		case <-due:
		}
		if !time.Now().Before(*grant.expires) {
			return errors.New("the GitHub session grant expired before a live successor was available")
		}
		renewal, end := context.WithDeadline(ctx, minTime(*grant.expires, time.Now().Add(20*time.Second)))
		next, err := acquire(renewal, grant.id)
		end()
		if ctx.Err() != nil {
			return nil
		}
		if pilotSuccessorRefusedForGood(err) {
			return fmt.Errorf("the broker refused the GitHub session grant successor: %w", err)
		}
		if err == nil && (next.id == grant.id || next.expires != nil && !next.expires.After(*grant.expires)) {
			err = errors.New("the broker did not return a later successor")
		}
		if err == nil {
			err = install(next)
		}
		if err != nil {
			fmt.Fprintln(stderr, "agent-secrets github-session: could not renew the GitHub session grant; keeping the current grant until its deadline")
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
		DisableKeepAlives:  true,
		OnProxyConnectResponse: func(_ context.Context, _ *url.URL, _ *http.Request, res *http.Response) error {
			if res.StatusCode == http.StatusProxyAuthRequired {
				return errGitHubSessionGrantRefused
			}
			return nil
		},
		GetProxyConnectHeader: func(context.Context, *url.URL, string) (http.Header, error) {
			basic := base64.StdEncoding.EncodeToString([]byte(caller + rand.Text() + ":" + password))
			return http.Header{"Proxy-Authorization": {"Basic " + basic}}, nil
		},
	}
	if proxyURL.Scheme == "https" {
		transport.DialTLSContext = (&tls.Dialer{NetDialer: dialer}).DialContext
	}
	return transport
}

func githubSessionDialFailed(err error) bool {
	if errors.Is(err, context.Canceled) {
		return false
	}
	for err != nil {
		if op, ok := err.(*net.OpError); ok && op.Op == "dial" {
			return true
		}
		err = errors.Unwrap(err)
	}
	return false
}

func githubSessionCallerPart(s string) string {
	if len(s) > 128 || strings.IndexFunc(s, func(r rune) bool {
		return r > 127 || !placeholder.ASCIILetterOrDigit(byte(r)) && r != '.' && r != '_' && r != '-'
	}) >= 0 {
		return ""
	}
	return s
}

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
		(slices.Contains(githubSessionAssetHosts, u.Host) ||
			strings.HasSuffix(u.Host, ".actions.githubusercontent.com") || strings.HasSuffix(u.Host, ".blob.core.windows.net"))
}

func githubSessionArchives(req *http.Request, u *url.URL) []*url.URL {
	source := strings.Split(req.URL.Path, "/")
	target := strings.SplitN(u.Path, "/", 5)
	if req.Method != http.MethodGet && req.Method != http.MethodHead || u.Scheme != "https" || u.User != nil ||
		u.Host != githubSessionArchiveHost || u.Fragment != "" || len(source) < 4 || len(target) != 5 ||
		target[1] == "" || target[2] == "" || target[4] == "" {
		return nil
	}
	var kind string
	switch {
	case len(source) >= 5 && source[1] == "repos" && fold.ASCII(source[2]+"/"+source[3]) == fold.ASCII(target[1]+"/"+target[2]):
		kind = source[4]
	case source[1] == "repositories" && source[2] != "" && strings.Trim(source[2], "0123456789") == "":
		kind = source[3]
	}
	archive, ok := map[string]string{"tarball": "legacy.tar.gz", "zipball": "legacy.zip"}[kind]
	if !ok || target[3] != archive {
		return nil
	}
	release := *u
	release.Path = strings.Join([]string{"", target[1], target[2], strings.TrimPrefix(archive, "legacy."), target[4]}, "/")
	return []*url.URL{u, &release}
}

func newGitHubSessionRelay(sentinel, token string, pilot, uploads bool, api, download http.RoundTripper, redirects *githubSessionRedirects, stderr io.Writer, refused func()) http.Handler {
	repositoryHeader := http.CanonicalHeaderKey(proxyrules.CipherRepositoryHeader)
	proxy := func(transport http.RoundTripper, auth string) *httputil.ReverseProxy {
		return &httputil.ReverseProxy{
			Transport: transport,
			ErrorLog:  log.New(io.Discard, "", 0),
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
				if errors.Is(err, errGitHubSessionGrantRefused) {
					refused()
				}
				if !pilot && auth != "" && githubSessionDialFailed(err) {
					w.Header().Set(githubSessionUnavailableHeader, "1")
				}
				fmt.Fprintln(stderr, "agent-secrets github-session: upstream unavailable or GitHub session grant no longer live")
				http.Error(w, "upstream unavailable or GitHub session grant no longer live", http.StatusBadGateway)
			},
			Rewrite: func(p *httputil.ProxyRequest) {
				p.Out.URL.Scheme, p.Out.URL.Host = "https", p.In.Host
				p.Out.URL.RawQuery = p.In.URL.RawQuery
				p.Out.Trailer = nil
				for header := range p.Out.Header {
					switch header {
					case "Accept", "Accept-Encoding", "User-Agent", "X-Github-Api-Version", "Range", "If-Range", "If-None-Match", "If-Modified-Since", "Cache-Control":
					case "Content-Type", "Content-Encoding", "If-Match", "If-Unmodified-Since", repositoryHeader:
						if auth == "" || pilot {
							delete(p.Out.Header, header)
						}
					default:
						delete(p.Out.Header, header)
					}
				}
				if auth != "" {
					p.Out.Header.Set("Authorization", "Bearer "+auth)
					if !pilot {
						p.Out.Header.Set(cipherwire.HeaderGitHubNoLookup, "1")
					}
				}
			},
			ModifyResponse: func(res *http.Response) error {
				res.Header.Del(githubSessionUnavailableHeader)
				res.Trailer.Del(githubSessionUnavailableHeader)
				res.Header.Del(cipherwire.HeaderGitHubOwnerRoute)
				res.Trailer.Del(cipherwire.HeaderGitHubOwnerRoute)
				if !pilot && auth != "" && res.StatusCode == http.StatusBadRequest &&
					res.Header.Get(cipherwire.HeaderProxyForwarded) == "false" {
					switch res.Header.Get(cipherwire.HeaderProxyCode) {
					case cipherwire.CodeGitHubNeedsLookup, cipherwire.CodeGitHubAccountUnnamed:
						res.Header.Set(cipherwire.HeaderGitHubOwnerRoute, "1")
					}
				}
				if res.StatusCode == http.StatusProxyAuthRequired {
					refused()
				}
				if res.StatusCode == http.StatusSwitchingProtocols {
					return errors.New("the GitHub session does not permit upgrades")
				}
				locations := res.Header.Values("Location")
				if res.StatusCode < 300 || res.StatusCode >= 400 || len(locations) == 0 {
					return nil
				}
				if auth != "" && len(locations) == 1 {
					if location, err := res.Location(); err == nil {
						archives := githubSessionArchives(res.Request, location)
						switch {
						case location.Scheme == "https" && location.User == nil &&
							(location.Host == githubSessionAPI || uploads && location.Host == githubSessionUploads):
							return nil
						case githubSessionDownload(location):
							redirects.record(location)
							return nil
						case archives != nil:
							for _, archive := range archives {
								redirects.record(archive)
							}
							return nil
						}
					}
				}
				return errors.New("the GitHub session does not relay this redirect destination")
			},
		}
	}
	apiProxy, downloadProxy := proxy(api, token), proxy(download, "")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		bound := r.Host == githubSessionAPI || uploads && r.Host == githubSessionUploads
		readOnly := pilot || !bound
		if readOnly && r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "only GET and HEAD are permitted", http.StatusMethodNotAllowed)
			return
		}
		if r.Method == http.MethodConnect || r.Method == http.MethodTrace || !strings.HasPrefix(r.RequestURI, "/") ||
			r.URL.IsAbs() || r.URL.Host != "" || len(r.Header.Values("Upgrade")) != 0 {
			http.Error(w, "an origin-form request without a tunnel or upgrade is required", http.StatusBadRequest)
			return
		}
		if readOnly && (r.ContentLength != 0 || len(r.TransferEncoding) != 0) {
			http.Error(w, "a read without a body is required", http.StatusBadRequest)
			return
		}
		auth := r.Header.Values("Authorization")
		matches := len(auth) == 1 && (auth[0] == "token "+sentinel || auth[0] == "Bearer "+sentinel)
		switch {
		case bound && matches:
			apiProxy.ServeHTTP(w, r)
		case bound || len(auth) > 0 && !matches:
			http.Error(w, "the GitHub session accepts only its sentinel", http.StatusForbidden)
		case len(auth) > 0 && (r.Host == githubSessionArchiveHost || slices.Contains(githubSessionAssetHosts, r.Host)):
			http.Error(w, "the GitHub session sends this download without a credential", http.StatusForbidden)
		case redirects.permits(r):
			downloadProxy.ServeHTTP(w, r)
		default:
			http.Error(w, "the GitHub session does not relay this destination", http.StatusForbidden)
		}
	})
}
