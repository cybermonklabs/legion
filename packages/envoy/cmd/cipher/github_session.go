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
)

var errGitHubSessionGrantRefused = errors.New("the broker refused the GitHub session grant")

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

// githubSessionGrant is one released pilot grant: its id, issued (the clock reading taken just
// before the request for it was sent), its end (nil for a grant that ends with its session) and its
// Airlock binding.
type githubSessionGrant struct {
	id      string
	issued  time.Time
	expires *time.Time
	airlock *AirlockRelease
	uploads bool
	pilot   bool
}

// halfLife is the middle of the grant's life, from issued to its end. It needs a grant that ends.
func (g githubSessionGrant) halfLife() time.Time {
	return g.issued.Add(g.expires.Sub(g.issued) / 2)
}

// githubSessionRelease requests a grant of the profile name for locations, a successor of the
// grant replaces where replaces is not "", and releases it. It answers the grant once the release
// is the Airlock binding the session serves with: the pilot's single token placeholder, or a
// role's installation placeholders.
func githubSessionRelease(ctx context.Context, c *client, signer Signer, name string, locations []string, replaces string) (githubSessionGrant, error) {
	var grant githubSessionGrant
	pilot := len(locations) != 0
	reason := githubSessionReason
	if pilot {
		reason = githubPilotReason
	}
	issued := time.Now()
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
	return githubSessionGrant{id: *result.GrantID, issued: issued, expires: values.ExpiresAt, airlock: values.Airlock, pilot: pilot, uploads: uploads}, nil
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

// githubSessionRoute serves the pilot's requests under one grant; close closes its idle upstream
// connections.
type githubSessionRoute struct {
	http.Handler
	close func()
}

// route builds the relay that serves the session's requests under g through g's Airlock proxy.
// refused runs when the broker refuses g while the relay serves a request of a role session.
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
		close: func() {
			api.CloseIdleConnections()
			download.CloseIdleConnections()
		},
	}, nil
}

// serveGitHubSession serves the pilot's socket and GitHub CLI configuration in root under grant
// and writes readiness to ready. It then serves until ctx ends (0), the server stops (1), the
// broker refuses a renewal of the grant for good (1) or, for a role session, the broker refuses the
// current grant while it serves a request (1), renewing the grant with acquire as requests need it
// (githubSessionRenewal).
func serveGitHubSession(ctx, startup context.Context, endStartup context.CancelFunc, root *os.Root, dir string, ready *os.File, grant githubSessionGrant, acquire func(context.Context, string) (githubSessionGrant, error), stderr io.Writer, report func(error)) int {
	if ctx.Err() != nil {
		return 0
	}
	sentinel := "github-session-" + rand.Text()
	redirects := &githubSessionRedirects{urls: make(map[string]time.Time)}
	var renewal *githubSessionRenewal
	open := func(next githubSessionGrant) (*githubSessionRoute, error) {
		var route *githubSessionRoute
		var err error
		route, err = next.route(sentinel, redirects, stderr, func() { renewal.refuseServing(route) })
		return route, err
	}
	route, err := open(grant)
	if err != nil {
		report(err)
		return 1
	}
	renewals, endRenewals := context.WithCancel(ctx)
	renewal = newGitHubSessionRenewal(renewals, time.Now, grant, route, acquire, open, stderr)
	defer renewal.close()
	defer endRenewals()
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
			current := renewal.current(r.Context())
			if current == nil {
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
		endRenewals()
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
	select {
	case <-ctx.Done():
		return 0
	case err := <-done:
		report(fmt.Errorf("serve the GitHub session socket: %w", err))
		return 1
	case err := <-renewal.refused:
		report(err)
		return 1
	}
}

const (
	// githubSessionTry bounds each try for a grant after the start, and a request's wait for a
	// fresh grant.
	githubSessionTry = 20 * time.Second
	// githubSessionRetry is the least time from a failed try for a grant to the next try of the
	// same kind.
	githubSessionRetry = 30 * time.Second
)

// githubSessionRenewal holds the pilot's grant and the route that serves under it, and takes the
// next grant when a request needs one. A request after the grant's half-life is served with the
// grant at once and starts one successor try in the background. A request after the grant ended
// waits for the one fresh try that runs, as the start does, and is served under its grant. A try
// that fails leaves the grant as it is, and no try of its kind starts until githubSessionRetry
// later; a request after the end gets no route meanwhile. A try the broker refuses for good sends
// the refusal to refused. A successor try that began within githubSessionTry of the grant's end,
// and that the broker refuses as for a grant it does not hold, fails as the grant's end: the grant
// serves until its end, and a request after the end takes a fresh grant. The answer to a
// successor try of a grant another grant has replaced is dropped, except a refusal of the
// enrollment. A grant with no end is never renewed, a session that no request reaches makes no
// try, and no try starts once close has begun or the renewal's context has ended.
type githubSessionRenewal struct {
	ctx     context.Context
	now     func() time.Time
	acquire func(context.Context, string) (githubSessionGrant, error)
	open    func(githubSessionGrant) (*githubSessionRoute, error)
	stderr  io.Writer
	refused chan error
	tries   sync.WaitGroup

	mu    sync.Mutex
	grant githubSessionGrant
	route *githubSessionRoute
	// renewing is true while a successor try runs.
	renewing bool
	// renewFailed is when the last successor try of grant failed.
	renewFailed time.Time
	// fresh is closed when the fresh try that runs ends; it is nil while none runs.
	fresh chan struct{}
	// freshFailed is when the last fresh try failed.
	freshFailed time.Time
	// closed is true once close has begun.
	closed bool
}

// newGitHubSessionRenewal holds grant, served by route. Its tries run under ctx, read the time from
// now, take grants with acquire, build their routes with open and report a failure on stderr.
func newGitHubSessionRenewal(ctx context.Context, now func() time.Time, grant githubSessionGrant, route *githubSessionRoute, acquire func(context.Context, string) (githubSessionGrant, error), open func(githubSessionGrant) (*githubSessionRoute, error), stderr io.Writer) *githubSessionRenewal {
	return &githubSessionRenewal{ctx: ctx, now: now, acquire: acquire, open: open, stderr: stderr, refused: make(chan error, 1), grant: grant, route: route}
}

// current answers the route a request is served with, or nil when no live grant can be had, and
// starts the try the request calls for unless close has begun or the renewal's context has ended.
// For a grant that has ended it waits for the fresh try, no longer than ctx and githubSessionTry.
func (s *githubSessionRenewal) current(ctx context.Context) *githubSessionRoute {
	s.mu.Lock()
	now, grant := s.now(), s.grant
	stopped := s.closed || s.ctx.Err() != nil
	if grant.expires == nil || now.Before(*grant.expires) {
		if !stopped && grant.expires != nil && !now.Before(grant.halfLife()) && !s.renewing && !now.Before(s.renewFailed.Add(githubSessionRetry)) {
			s.renewing = true
			s.tries.Add(1)
			go s.successor(grant)
		}
		route := s.route
		s.mu.Unlock()
		return route
	}
	wait := s.fresh
	if wait == nil {
		if stopped || now.Before(s.freshFailed.Add(githubSessionRetry)) {
			s.mu.Unlock()
			return nil
		}
		wait = make(chan struct{})
		s.fresh = wait
		s.tries.Add(1)
		go s.replace(grant, wait)
	}
	s.mu.Unlock()
	bound, end := context.WithTimeout(ctx, githubSessionTry)
	defer end()
	select {
	case <-wait:
	case <-bound.Done():
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.grant.id == grant.id {
		return nil
	}
	return s.route
}

// successor asks for a successor of grant, bounded by grant's end and githubSessionTry, and
// installs it when the broker answers another grant that ends later and grant is still the
// current one. When another grant has replaced grant, it drops the answer unless the broker
// refused the enrollment. A refusal of a grant the broker does not hold fails as the grant's end
// when the try began within githubSessionTry of that end, so that its deadline was the end.
func (s *githubSessionRenewal) successor(grant githubSessionGrant) {
	defer s.tries.Done()
	began := s.now()
	try, end := context.WithDeadline(s.ctx, minTime(*grant.expires, began.Add(githubSessionTry)))
	next, err := s.acquire(try, grant.id)
	end()
	if err == nil && (next.id == grant.id || next.expires != nil && !next.expires.After(*grant.expires)) {
		err = errors.New("the broker did not return a later successor")
	}
	var route *githubSessionRoute
	if err == nil {
		route, err = s.open(next)
	}
	ending := !began.Add(githubSessionTry).Before(*grant.expires) && replacedGrantEnded(err)
	s.mu.Lock()
	defer s.mu.Unlock()
	s.renewing = false
	switch {
	case s.ctx.Err() != nil:
	case enrollmentNotLive(err):
		s.refuse(fmt.Errorf("the broker refused the pilot grant successor: %w", err))
	case s.grant.id != grant.id:
	case pilotRenewalRefusedForGood(err) && !ending:
		s.refuse(fmt.Errorf("the broker refused the pilot grant successor: %w", err))
	case err != nil:
		fmt.Fprintln(s.stderr, "agent-secrets github-session: could not renew the pilot grant; keeping the current grant until its deadline")
		s.renewFailed = s.now()
	default:
		s.install(next, route)
		return
	}
	if route != nil {
		route.close()
	}
}

// replace asks for a fresh grant in place of ended, as the start does, bounded by
// githubSessionTry, and installs it unless another grant has replaced ended meanwhile. It closes
// done when it ends.
func (s *githubSessionRenewal) replace(ended githubSessionGrant, done chan struct{}) {
	defer s.tries.Done()
	defer close(done)
	try, end := context.WithDeadline(s.ctx, s.now().Add(githubSessionTry))
	next, err := s.acquire(try, "")
	end()
	var route *githubSessionRoute
	if err == nil {
		route, err = s.open(next)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fresh = nil
	switch {
	case s.ctx.Err() != nil:
	case pilotRenewalRefusedForGood(err):
		s.refuse(fmt.Errorf("the broker refused a new pilot grant: %w", err))
	case err != nil:
		fmt.Fprintln(s.stderr, "agent-secrets github-session: could not take a new pilot grant; requests get 503 until the next try, 30 s later")
		s.freshFailed = s.now()
	case s.grant.id == ended.id:
		s.install(next, route)
		return
	}
	if route != nil {
		route.close()
	}
}

// install makes next, served by route, the current grant, and closes the route it replaces. It
// runs with mu held.
func (s *githubSessionRenewal) install(next githubSessionGrant, route *githubSessionRoute) {
	replaced := s.route
	s.grant, s.route, s.renewFailed = next, route, time.Time{}
	replaced.close()
}

// refuse sends err to refused unless a refusal is already there.
func (s *githubSessionRenewal) refuse(err error) {
	select {
	case s.refused <- err:
	default:
	}
}

// refuseServing sends the broker's refusal of the grant that route serves to refused while route
// is the current route. A refusal that a replaced route meets is dropped.
func (s *githubSessionRenewal) refuseServing(route *githubSessionRoute) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.route == route {
		s.refuse(errGitHubSessionGrantRefused)
	}
}

// close stops new tries, waits for the tries that run, which end with the renewal's context, and
// closes the current route.
func (s *githubSessionRenewal) close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.tries.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.route.close()
}

// pilotRenewalRefusedForGood reports whether err, from a try for a successor or a fresh grant, is
// a refusal a later try would meet again: an enrollment the broker no longer holds, a request the
// broker did not grant, or a replaced grant the broker does not know, that is no longer live, that
// never ends or that is not the caller's.
func pilotRenewalRefusedForGood(err error) bool {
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

// replacedGrantEnded reports whether err is the broker's refusal of a successor whose replaced
// grant it does not hold as a live grant of the caller's, the answer it gives for a grant that has
// ended.
func replacedGrantEnded(err error) bool {
	var refusal *apiError
	return errors.As(err, &refusal) && refusal.Code == "NOT_FOUND"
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
		(strings.HasSuffix(u.Host, ".actions.githubusercontent.com") || strings.HasSuffix(u.Host, ".blob.core.windows.net"))
}

func newGitHubSessionRelay(sentinel, token string, pilot, uploads bool, api, download http.RoundTripper, redirects *githubSessionRedirects, stderr io.Writer, refused func()) http.Handler {
	repositoryHeader := http.CanonicalHeaderKey(proxyrules.CipherRepositoryHeader)
	proxy := func(transport http.RoundTripper, auth string) *httputil.ReverseProxy {
		return &httputil.ReverseProxy{
			Transport: transport,
			ErrorLog:  log.New(io.Discard, "", 0),
			ErrorHandler: func(w http.ResponseWriter, _ *http.Request, err error) {
				// A role session stops at the broker's first refusal of its grant. A pilot session
				// serves on: its renewal decides whether a refused grant stops it.
				if !pilot && errors.Is(err, errGitHubSessionGrantRefused) {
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
				if !pilot && auth != "" && res.StatusCode == http.StatusBadRequest &&
					res.Header.Get(cipherwire.HeaderProxyForwarded) == "false" {
					switch res.Header.Get(cipherwire.HeaderProxyCode) {
					case cipherwire.CodeGitHubNeedsLookup, cipherwire.CodeGitHubAccountUnnamed:
						res.Header.Set(cipherwire.HeaderGitHubOwnerRoute, "1")
					}
				}
				if res.StatusCode == http.StatusProxyAuthRequired {
					if pilot {
						fmt.Fprintln(stderr, "agent-secrets github-session: the broker refused the pilot grant")
					} else {
						refused()
					}
				}
				if res.StatusCode == http.StatusSwitchingProtocols {
					return errors.New("the GitHub session does not permit upgrades")
				}
				locations := res.Header.Values("Location")
				if res.StatusCode < 300 || res.StatusCode >= 400 || len(locations) == 0 || !pilot && auth != "" {
					return nil
				}
				if auth != "" && len(locations) == 1 {
					if location, err := res.Location(); err == nil {
						switch {
						case location.Scheme == "https" && location.User == nil &&
							(location.Host == githubSessionAPI || uploads && location.Host == githubSessionUploads):
							return nil
						case githubSessionDownload(location):
							redirects.record(location)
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
		case redirects.permits(r):
			downloadProxy.ServeHTTP(w, r)
		default:
			http.Error(w, "the GitHub session does not relay this destination", http.StatusForbidden)
		}
	})
}
