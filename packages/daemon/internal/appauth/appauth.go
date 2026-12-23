// Package appauth mints GitHub installation tokens for Legion's two GitHub Apps.
package appauth

import (
	"context"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cipherappops"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/httpoutage"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const refreshWindow = 20 * time.Minute

const narrowingRefusalWindow = 5 * time.Minute

// AppRole names the GitHub App a Legion role acts as.
type AppRole string

const (
	Implement AppRole = "implement"
	Review    AppRole = "review"
)

// Roles is every App role, the Apps a Legion deployment configures one of each of.
var Roles = []AppRole{Implement, Review}

// GitIdentity is the bot identity that jj and git must use for work a role performs.
type GitIdentity = runtime.GitIdentity

// Lease is one installation-token lease, including its expiry, when it was minted, the App bot
// identity and the installation the token is of.
type Lease struct {
	Token        string
	ExpiresAt    time.Time
	Minted       time.Time
	Identity     GitIdentity
	Installation string
}

// TransientError is a GitHub answer that says nothing about the App or its installation, so the
// same request may pass when it is made again: no answer at all (a transport failure, including a
// request or a body read cut off by its deadline), an outage (httpoutage.Is: a 5xx, a 408 for
// a request the server did not take in time, or a 429), or a rate limit (a 403 that says it is
// one). Every other failure is GitHub's definitive answer, or one about the configuration, and
// asking again changes nothing.
type TransientError struct{ Err error }

func (e *TransientError) Error() string { return e.Err.Error() }
func (e *TransientError) Unwrap() error { return e.Err }

// AnswerError is the failure of a GitHub call that GitHub answered with a status other than 2xx,
// with GitHub's answer beside it (githubrest.AnswerOf): the request's method and its path under the
// Manager's base URL, the status, the body, and the rate-limit headers as GitHub sent them. Its
// message is Err's, and it unwraps to Err alone: the answer is a field and no link of the chain, so
// errors.As finds no *githubrest.Answer in an error of this package, and every caller that reads
// one in the errors of its own GitHub reads (internal/daemon's defaultBranchLimit and
// githubrest.RetryAfter among them) reads a mint's error as it did before. Only a caller that asks
// for an *AnswerError reads the answer: the daemon's start, which waits out GitHub's rate limit on
// its App calls, the App logins read and the key proof (internal/daemon's bootLimit). Every answer
// other than 2xx this package reads carries one, inside the TransientError where one is made.
type AnswerError struct {
	Err    error
	Answer *githubrest.Answer
}

func (e *AnswerError) Error() string { return e.Err.Error() }
func (e *AnswerError) Unwrap() error { return e.Err }

func (m *Manager) answered(response *http.Response, body []byte, err error) *AnswerError {
	path := githubrest.PathUnder(m.baseURL, response.Request.URL)
	return &AnswerError{Err: err, Answer: githubrest.AnswerOf(response.Request.Method, path, response, body)}
}

func (m *Manager) transient(response *http.Response, body []byte, err error) error {
	refused := m.answered(response, body, err)
	if httpoutage.Is(response.StatusCode) || refused.Answer.RateLimited {
		return &TransientError{Err: refused}
	}
	return refused
}

func refusalBody(response *http.Response) []byte {
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	return body
}

const responseBound = 1 << 20

const exchangeAnswerBound = 16 << 20

func readBody(response *http.Response, what string, limit int64) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	response.Body.Close()
	if err != nil {
		return nil, &TransientError{Err: fmt.Errorf("%s: read the response: %w", what, err)}
	}
	if int64(len(body)) > limit {
		return nil, fmt.Errorf("%s: the response is longer than the %d bytes an answer holds", what, limit)
	}
	return body, nil
}

// Tokens mints installation-wide GitHub tokens at the App role's permissions.
type Tokens interface {
	Token(ctx context.Context, role AppRole, owner string) (Lease, error)
	ReadToken(ctx context.Context, role AppRole, owner string) (Lease, error)
}

// Options makes a token manager testable. The zero value uses api.github.com (BaseURL as
// githubrest.APIRoot reads it), http.DefaultClient, the wall clock, the daemon's own stderr for
// what a token_command writes there, and slog.Default for what the manager logs: a grant
// shortfall, at warn (sayShortfalls).
//
// Counter, when set, is told each installation token the manager is given, by an exchange or a
// token_command's release, and the installation it is of (githubrate.Counter.Register), as GitHub
// answers it, so the calls made with it count on that installation wherever they go through the
// counter's transport. The daemon's boot sets it beside an HTTPClient on that transport; nil
// registers nothing.
type Options struct {
	BaseURL    string
	HTTPClient *http.Client
	Now        func() time.Time
	Stderr     io.Writer
	Log        *slog.Logger
	Counter    *githubrate.Counter
}

// Manager caches installation tokens by App, owner and the repositories they name, and bot
// identities by App id. An App configured with a token_command is in token mode (tokencommand.go):
// the Manager holds no key and signs no JWT for it, and every lease comes from the command's
// release.
type Manager struct {
	apps          config.GitHubApps
	baseURL       string
	client        *http.Client
	noRedirect    *http.Client
	now           func() time.Time
	stderr        io.Writer
	log           *slog.Logger
	counter       *githubrate.Counter
	appOperations map[AppRole]*cipherappops.Client

	mu                   sync.Mutex
	leases               map[scope]Lease
	pending              map[scope]*pendingLease
	installations        map[AppRole]map[string]string
	identities           map[string]GitIdentity
	pendingIdentities    map[string]*pendingIdentity
	pendingInstallations map[AppRole]*pendingInstallations
	commands             map[scope]*commandRun
	loginReleases        map[AppRole]releasedInstallation
	keys                 map[string]*rsa.PrivateKey

	refusals map[scope]refusedNarrowingAt

	saidShortfalls map[saidShortfall]bool

	root   context.Context
	stop   context.CancelFunc
	runs   sync.WaitGroup
	closed bool
}

type pendingLease struct {
	done  chan struct{}
	lease Lease
	err   error
	stale bool
}

type refusedNarrowingAt struct {
	err error
	at  time.Time
}

type pendingIdentity struct {
	done     chan struct{}
	identity GitIdentity
	err      error
}

type pendingInstallations struct {
	done   chan struct{}
	owners []string
	err    error
}

var (
	_ Source          = (*Manager)(nil)
	_ Forgetter       = (*Manager)(nil)
	_ KnownIdentities = (*Manager)(nil)
)

// New makes an App token manager. Config.Load resolves command and secret key sources before
// constructing this manager; callers using LoadForValidation must resolve them themselves.
func New(apps config.GitHubApps, options Options) *Manager {
	baseURL := githubrest.APIRoot(options.BaseURL)
	client := options.HTTPClient
	if client == nil {
		client = http.DefaultClient
	}
	noRedirect := *client
	noRedirect.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	now := options.Now
	if now == nil {
		now = time.Now
	}
	stderr := options.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}
	log := options.Log
	if log == nil {
		log = slog.Default()
	}
	var appOperations map[AppRole]*cipherappops.Client
	for i, app := range [2]config.GitHubApp{apps.Implement, apps.Review} {
		if i == 1 && apps.OneAppForBothRoles {
			break
		}
		if app.TokenCommand != "" && app.AppOperationsURL != "" {
			if appOperations == nil {
				appOperations = make(map[AppRole]*cipherappops.Client, 2)
			}
			appOperations[Roles[i]] = newAppOperationsClient(app)
		}
	}
	root, stop := context.WithCancel(context.Background())
	return &Manager{
		root:                 root,
		stop:                 stop,
		apps:                 apps,
		baseURL:              baseURL,
		client:               client,
		noRedirect:           &noRedirect,
		now:                  now,
		stderr:               stderr,
		log:                  log,
		counter:              options.Counter,
		appOperations:        appOperations,
		leases:               map[scope]Lease{},
		pending:              map[scope]*pendingLease{},
		installations:        map[AppRole]map[string]string{},
		identities:           map[string]GitIdentity{},
		pendingIdentities:    map[string]*pendingIdentity{},
		pendingInstallations: map[AppRole]*pendingInstallations{},
		commands:             map[scope]*commandRun{},
		loginReleases:        map[AppRole]releasedInstallation{},
		keys:                 map[string]*rsa.PrivateKey{},
		refusals:             map[scope]refusedNarrowingAt{},
		saidShortfalls:       map[saidShortfall]bool{},
	}
}

func (m *Manager) register(token, installation string) {
	if m.counter != nil {
		m.counter.Register(token, installation)
	}
}

// Token returns the owner's cached write lease or mints one at the App role's permissions.
// The token reaches every repository the installation holds.
//
// In token mode a role's lease is the role's own: a role's bundle names the role in ctx
// (withLeaseRole), the command is told it (TokenCommandRole) and the lease is cached and shared
// under it, so no role is served another role's release. With a key the role changes nothing a
// mint asks for, so it is not read, and every role of the App shares the App's lease.
func (m *Manager) Token(ctx context.Context, role AppRole, owner string) (Lease, error) {
	request := mintRequest{role: role, owner: owner, permissions: writePermissions[role]}
	if m.namesRole(role) {
		request.leaseRole = leaseRoleOf(ctx)
	}
	return m.lease(ctx, request)
}

// ReadToken is Token for a token narrowed to readPermissions, cached under a scope of its own,
// so an owner's write and read tokens never stand in for each other. Each permission of the set
// is asked for at read where the installation is granted it, and one it is granted none of is
// left out (exchangeGranted). In token mode it is the command's release of the role's read
// profile (TokenCommandReadOnly) instead, which the deployment's profiles file decides; the read
// profile docs/deployment.md gives names this same set. A write request of the same owner is a
// run of its own either way: it asks for no read-only release, so the two never stand in for
// each other. It refuses what Token refuses, and nothing is minted.
func (m *Manager) ReadToken(ctx context.Context, role AppRole, owner string) (Lease, error) {
	return m.lease(ctx, mintRequest{role: role, owner: owner, read: true, permissions: readPermissions})
}

// Forgetter drops the leases a token source holds for an App role and owner, so the next one is
// minted: a token GitHub refused (401) is not served again from the cache.
type Forgetter interface {
	Forget(role AppRole, owner string)
}

// Forget drops every lease cached for role and owner, the write tokens' and the read tokens' of
// every set of repositories, and every narrowing refusal remembered for them (refusals): the
// owner is what a refused token is known by, and a caller that met one holds no account of which
// scope it was, so the next ask of any of them reaches GitHub.
func (m *Manager) Forget(role AppRole, owner string) {
	forgotten := strings.ToLower(strings.TrimSpace(owner))
	m.mu.Lock()
	defer m.mu.Unlock()
	maps.DeleteFunc(m.leases, func(key scope, _ Lease) bool {
		return key.role == role && key.owner == forgotten
	})
	maps.DeleteFunc(m.refusals, func(key scope, _ refusedNarrowingAt) bool {
		return key.role == role && key.owner == forgotten
	})
}

// KnownIdentities answers the bot identity of an App that a token source already holds, with no
// mint and no call to GitHub.
type KnownIdentities interface {
	KnownIdentity(role AppRole) (GitIdentity, bool)
}

// KnownIdentity is the bot identity of the App role's App that a lease of that App already
// fetched (identity, which caches it by App id for the Manager's life), and false when none has:
// before the App's first mint, or for an App role that no App is configured for. It reads that
// cache alone, under mu, and asks GitHub nothing, so a caller that needs the identity and no
// token — a launch's table of every role's identity, for the other App's roles — costs no mint.
func (m *Manager) KnownIdentity(role AppRole) (GitIdentity, bool) {
	app, err := m.app(role)
	if err != nil {
		return GitIdentity{}, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	identity, known := m.identities[app.AppID]
	return identity, known
}

func (m *Manager) forgetNarrowingRefusal(role AppRole, owner string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.refusals, leaseScope(true, role, owner))
}

type scope struct {
	read      bool
	role      AppRole
	owner     string
	leaseRole string
}

func leaseScope(read bool, role AppRole, owner string) scope {
	return scope{read: read, role: role, owner: strings.ToLower(strings.TrimSpace(owner))}
}

type mintRequest struct {
	role        AppRole
	owner       string
	read        bool
	permissions map[string]string
	leaseRole   string
}

func (r mintRequest) scope() scope {
	key := leaseScope(r.read, r.role, r.owner)
	key.leaseRole = r.leaseRole
	return key
}

func (m *Manager) lease(ctx context.Context, request mintRequest) (Lease, error) {
	request.owner = strings.TrimSpace(request.owner)
	if request.owner == "" {
		return Lease{}, fmt.Errorf("the %s App's token names no owner account to mint on", request.role)
	}
	cacheKey := request.scope()
	retried := false
	for {
		now := m.now()
		m.mu.Lock()
		if lease, ok := m.leases[cacheKey]; ok && lease.ExpiresAt.Sub(now) > refreshWindow {
			m.mu.Unlock()
			return lease, nil
		}
		if refused, ok := m.refusals[cacheKey]; ok {
			if now.Sub(refused.at) < narrowingRefusalWindow {
				m.mu.Unlock()
				return Lease{}, refused.err
			}
			delete(m.refusals, cacheKey)
		}
		if waiting, ok := m.pending[cacheKey]; ok {
			m.mu.Unlock()
			select {
			case <-waiting.done:
				if (waiting.stale || callerEnded(waiting.err)) && ctx.Err() == nil {
					continue
				}
				return waiting.lease, waiting.err
			case <-ctx.Done():
				return Lease{}, ctx.Err()
			}
		}
		waiting := &pendingLease{done: make(chan struct{})}
		m.pending[cacheKey] = waiting
		heldID := m.installations[m.entryRole(request.role)][cacheKey.owner]
		m.mu.Unlock()

		lease, err := m.mint(ctx, request)
		minted := m.now()
		m.mu.Lock()
		installation := m.installations[m.entryRole(request.role)][cacheKey.owner]
		stale := err == nil && installation != heldID && installation != "" && lease.Installation != installation
		switch {
		case err == nil && !stale:
			m.leases[cacheKey] = lease
			delete(m.refusals, cacheKey)
			maps.DeleteFunc(m.leases, func(_ scope, held Lease) bool { return !held.ExpiresAt.After(minted) })
		case NarrowingRefused(err):
			m.refusals[cacheKey] = refusedNarrowingAt{err: err, at: minted}
		}
		again := stale && !retried
		waiting.lease, waiting.err, waiting.stale = lease, err, again
		delete(m.pending, cacheKey)
		close(waiting.done)
		m.mu.Unlock()
		if again {
			retried = true
			continue
		}
		return lease, err
	}
}

// NarrowingRefused reports GitHub refusing the narrowing a request named, and not GitHub's own
// trouble, which the same request may pass through a moment later (TransientError). An error
// that carries both is the second. No mint builds one today: the exchange returns a rate-limited
// 422 as a TransientError alone (exchange.go), and token mode returns its trouble before it
// builds the refusal (mintFromCommand), so excluding it here is a guard for a later producer. It
// is the one predicate every caller that acts on a refusal reads — a Manager deciding what to
// remember (refusals), a bundle deciding which directories it leaves out (credential.go's
// leaveOutReason), the leak check's token (internal/daemon's leakCheckToken) and the controller
// route's answer (internal/api) — so that none of them reads a rate limit as an answer about what
// an installation grants.
// The daemon's provisioning adapter reads it no longer: it returns every error of its mint as it
// came (internal/daemon's implementTokens).
func NarrowingRefused(err error) bool {
	var trouble *TransientError
	return errors.Is(err, ErrNarrowingRefused) && !errors.As(err, &trouble)
}

func callerEnded(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrCommandPending)
}

func (m *Manager) mint(ctx context.Context, request mintRequest) (Lease, error) {
	app, err := m.app(request.role)
	if err != nil {
		return Lease{}, err
	}
	if app.TokenCommand != "" {
		return m.mintFromCommand(ctx, app, request)
	}
	installation, err := m.installation(ctx, request.role, app, request.owner)
	if err != nil {
		return Lease{}, err
	}
	jwt, err := m.generateJWT(app.AppID, app.PrivateKey, m.now())
	if err != nil {
		return Lease{}, err
	}
	lease, err := m.exchangeGranted(ctx, jwt, installation, request)
	if errors.Is(err, errInstallationGone) && configuredInstallation(app, request.owner) == "" {
		m.forgetInstallation(request.role, request.owner)
		if installation, err = m.installation(ctx, request.role, app, request.owner); err != nil {
			return Lease{}, err
		}
		lease, err = m.exchangeGranted(ctx, jwt, installation, request)
	}
	if errors.Is(err, errInstallationGone) {
		m.forgetInstallation(request.role, request.owner)
		return Lease{}, fmt.Errorf("%w: %s's installation %s on %s answers %w", ErrNotInstalled, request.role, installation, request.owner, err)
	}
	if err != nil {
		return Lease{}, err
	}
	identity, err := m.identity(ctx, app.AppID, func(ctx context.Context) (GitIdentity, error) {
		return m.fetchIdentity(ctx, jwt, lease.Token)
	})
	if err != nil {
		return Lease{}, err
	}
	lease.Identity = identity
	return lease, nil
}

func (m *Manager) app(role AppRole) (config.GitHubApp, error) {
	switch role {
	case Implement:
		return m.apps.Implement, nil
	case Review:
		return m.apps.Review, nil
	default:
		return config.GitHubApp{}, fmt.Errorf("role_not_configured: %s", role)
	}
}

func (m *Manager) entryRole(role AppRole) AppRole {
	if role == Review && m.apps.OneAppForBothRoles {
		return Implement
	}
	return role
}

func (m *Manager) installation(ctx context.Context, role AppRole, app config.GitHubApp, owner string) (string, error) {
	ownerKey := strings.ToLower(owner)
	if installation := configuredInstallation(app, owner); installation != "" {
		return installation, nil
	}
	held := m.entryRole(role)
	m.mu.Lock()
	if installations := m.installations[held]; installations != nil {
		if installation := installations[ownerKey]; installation != "" {
			m.mu.Unlock()
			return installation, nil
		}
	}
	m.mu.Unlock()

	found, err := m.discoverInstallations(ctx, app)
	if err != nil {
		return "", err
	}
	m.mu.Lock()
	if m.installations[held] == nil {
		m.installations[held] = map[string]string{}
	}
	for discoveredOwner, installation := range found {
		m.installations[held][strings.ToLower(discoveredOwner)] = installation
	}
	installation := m.installations[held][ownerKey]
	m.mu.Unlock()
	if installation == "" {
		return "", fmt.Errorf("%w: %s not installed on %s", ErrNotInstalled, role, owner)
	}
	return installation, nil
}

func configuredInstallation(app config.GitHubApp, owner string) string {
	for configuredOwner, installation := range app.Installations {
		if strings.EqualFold(configuredOwner, owner) && installation != "" {
			return installation
		}
	}
	return ""
}

func (m *Manager) forgetInstallation(role AppRole, owner string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.installations[m.entryRole(role)], strings.ToLower(owner))
}

var errInstallationGone = errors.New("the installation is gone")

// ErrNarrowingRefused means GitHub or the broker refused the requested permissions, rather than
// reporting a rate limit. The installation's grant may have changed since it was read.
//
// It is exported because its callers read it rather than fail on it: a controller's gh bundle
// that cannot mint its own default owner's lease fails wrapping it, which the API's controller
// route answers as a refusal of its own (internal/api's controllerGitHubCredential), while a
// bundle leaves out every other owner GitHub answers this way, as it does for the few other
// answers that are about the installation (mintBundle, leaveOutReason).
// The Manager remembers it per scope and serves it without asking GitHub again while the window
// holds (lease, narrowingRefusalWindow), which it does for no other refusal. No other refusal
// is read any of these ways. The daemon's provisioning adapter once fell back on it, serving
// the owner's own write token where the reading lease was refused; it does so no longer, and
// returns every error of its mint as it came (implementTokens in internal/daemon).
var ErrNarrowingRefused = errors.New("the installation does not hold the permissions asked for")

// ErrNotInstalled is a mint refused because the App has no installation on the owner: an answer
// about the owner, not GitHub's trouble, which a retry would only repeat.
var ErrNotInstalled = errors.New("github_app_not_installed")

// OwnerInstallations reads the owner accounts an App is installed on.
type OwnerInstallations interface {
	InstalledOwners(ctx context.Context, role AppRole) ([]string, error)
}

// Source supplies installation-wide leases and their installed owners to the daemon.
type Source interface {
	Tokens
	OwnerInstallations
}

// InstalledOwners is the owner accounts role's App is installed on, lowercased and sorted, read
// for the call: GET /app/installations under the App's own JWT, every page of it
// (discoverInstallations), or, in token mode, the accounts the command's release of every
// installation names (runTokenCommand with no owner, which records them as this role's
// installations itself). An installation GitHub lists as suspended is none of them: GitHub
// refuses every token of a suspended installation, so it is its own statement that the
// installation serves nothing (discoverInstallations), and the secrets broker leaves one out of
// every release for the same reason (its GitHubApp.Mint), which is why a release names none.
//
// It answers from no installations the Manager has found before, because its caller builds a
// bundle from the answer: an owner the account removed the App from must stop minting at the
// next bundle, and one that installed it must mint at that same bundle, with no cached set
// between the account's change and the role's reach. Under the App's JWT it asks GitHub every
// time. In token mode the one answer that outlives a call is a finished run of the command no
// caller took, which runTokenCommand keeps for finishedRunKeep for a caller that comes back, so a
// call within that time may be answered with that run's release. What it read replaces the
// installation ids the Manager holds for the role, so a mint that follows reaches the
// installation the read names and an owner no longer listed is looked for again rather than
// minted on a stale id.
//
// Reads of one App that overlap in time share one read, as concurrent reads of an App's
// identity do (identity): the answer is a fact about the App and the moment, so the second
// caller is given what the first is reading rather than asking GitHub the same question beside
// it. Under the App's JWT that is the shared read (pendingInstallations), and nothing of it is
// held once it ends, so the next caller reads GitHub afresh. In token mode it is the command's
// run, which runTokenCommand shares among every caller of the scope, and it is what keeps the
// token-mode cost of a bundle bearable: the read is the release of every installation the App
// has, which is a subprocess, a request to the secrets broker and a whole set of tokens thrown
// away but for the owner names.
//
// Under the App's JWT the shared read belongs to no caller (readSharedInstallations): it runs on
// a context detached from the one that started it, bounded by installationReadLimit, and every
// caller, the first among them, waits for it under its own context. Run under the first caller's
// context, an API request that a client cancelled would end the read and hand `context canceled`
// to a launch that joined it, failing a bundle over nothing that happened to the launch or to
// GitHub. A caller whose own context ends before the read does gets the context's error alone:
// GitHub has not answered yet, and no person is waited on.
//
// In token mode each call waits for the command's run under its own context for at most
// installationReadLimit, and runTokenCommand's doc holds every rule of that run.
//
// Without an App operations endpoint, AppLogin in token mode reads the same scope, so a login
// read and a call here can join the same command run.
func (m *Manager) InstalledOwners(ctx context.Context, role AppRole) ([]string, error) {
	role = m.entryRole(role)
	app, err := m.app(role)
	if err != nil {
		return nil, err
	}
	if app.TokenCommand != "" {
		bounded, cancel := context.WithTimeout(ctx, installationReadLimit)
		defer cancel()
		return m.readInstalledOwners(bounded, role, app)
	}
	m.mu.Lock()
	read, joined := m.pendingInstallations[role]
	if !joined {
		read = &pendingInstallations{done: make(chan struct{})}
		m.pendingInstallations[role] = read
		go m.readSharedInstallations(context.WithoutCancel(ctx), role, app, read)
	}
	m.mu.Unlock()
	select {
	case <-read.done:
		return slices.Clone(read.owners), read.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// BootInstalledOwners proves App-level discovery without asking for a grant of every
// installation token. Runtime bundles still use InstalledOwners, where the release's scope
// rather than the list of all installations decides which owners the role can serve.
func (m *Manager) BootInstalledOwners(ctx context.Context, role AppRole) ([]string, error) {
	role = m.entryRole(role)
	client := m.appOperations[role]
	if client == nil {
		return m.InstalledOwners(ctx, role)
	}
	app, err := m.app(role)
	if err != nil {
		return nil, err
	}
	listed, err := listCipherInstallations(ctx, client, app.AppID)
	if err != nil {
		return nil, err
	}
	return m.holdInstallations(role, standing(listed.Installations)), nil
}

const installationReadLimit = time.Minute

func (m *Manager) readSharedInstallations(detached context.Context, role AppRole, app config.GitHubApp, read *pendingInstallations) {
	bounded, cancel := context.WithTimeout(detached, installationReadLimit)
	defer cancel()
	owners, err := m.readInstalledOwners(bounded, role, app)
	m.mu.Lock()
	read.owners, read.err = owners, err
	delete(m.pendingInstallations, role)
	close(read.done)
	m.mu.Unlock()
}

func (m *Manager) readInstalledOwners(ctx context.Context, role AppRole, app config.GitHubApp) ([]string, error) {
	var found map[string]string
	var err error
	if app.TokenCommand != "" {
		released, err := m.runTokenCommand(ctx, app, mintRequest{role: role})
		if err != nil {
			return nil, err
		}
		found = make(map[string]string, len(released))
		for owner, installation := range released {
			found[owner] = installation.id
		}
	} else if found, err = m.discoverInstallations(ctx, app); err != nil {
		return nil, err
	}
	return m.holdInstallations(role, found), nil
}

func (m *Manager) holdInstallations(role AppRole, found map[string]string) []string {
	installations := make(map[string]string, len(found))
	owners := make([]string, 0, len(found))
	for owner, installation := range found {
		key := strings.ToLower(owner)
		installations[key] = installation
		owners = append(owners, key)
	}
	m.mu.Lock()
	app, _ := m.app(role)
	held := maps.Clone(m.installations)
	for _, heldRole := range Roles {
		heldApp, _ := m.app(heldRole)
		if heldApp.AppID != app.AppID {
			continue
		}
		previous := held[m.entryRole(heldRole)]
		maps.DeleteFunc(m.leases, func(key scope, lease Lease) bool {
			installation := installations[key.owner]
			return key.role == heldRole && installation != "" && lease.Installation != installation &&
				configuredInstallation(heldApp, key.owner) == ""
		})
		maps.DeleteFunc(m.refusals, func(key scope, _ refusedNarrowingAt) bool {
			installation := installations[key.owner]
			return key.role == heldRole && installation != "" && previous[key.owner] != installation
		})
		m.installations[m.entryRole(heldRole)] = installations
	}
	m.mu.Unlock()
	slices.Sort(owners)
	return owners
}

func (m *Manager) discoverInstallations(ctx context.Context, app config.GitHubApp) (map[string]string, error) {
	jwt, err := m.generateJWT(app.AppID, app.PrivateKey, m.now())
	if err != nil {
		return nil, err
	}
	listed, _, err := m.listInstallations(ctx, jwt)
	if err != nil {
		return nil, err
	}
	return standing(listed), nil
}

func standing(listed []ListedInstallation) map[string]string {
	installations := map[string]string{}
	for _, installation := range listed {
		if !installation.Suspended {
			installations[installation.Owner] = installation.ID
		}
	}
	return installations
}

// ListedInstallation is one installation GET /app/installations lists for an App: its id, the
// account it is installed on, as GitHub spells it, whether that account suspended it, and the
// permissions the list names it granted, each permission's access ("read", "write", "admin") as
// GitHub answers it to the App's JWT, which the daemon's rate reading logs on its line.
type ListedInstallation struct {
	ID, Owner   string
	Suspended   bool
	Permissions map[string]string
}

// AppInstallations is an App as its own JWT reads it: the slug it goes by now and every
// installation GET /app/installations lists for it, in GitHub's order, a suspended one among them.
type AppInstallations struct {
	Slug          string
	Installations []ListedInstallation
}

// ListInstallations reads the full App-level list for the rate reader, including suspended
// installations. The list's slug follows an App rename; if absent, GET /app supplies it.
func (m *Manager) ListInstallations(ctx context.Context, role AppRole) (AppInstallations, error) {
	app, err := m.app(role)
	if err != nil {
		return AppInstallations{}, err
	}
	if client := m.appOperations[m.entryRole(role)]; client != nil {
		listed, err := listCipherInstallations(ctx, client, app.AppID)
		if err != nil {
			return AppInstallations{}, err
		}
		if listed.Slug == "" {
			if listed.Slug, err = cipherAppSlug(ctx, client, app.AppID); err != nil {
				return AppInstallations{}, err
			}
		}
		m.holdInstallations(role, standing(listed.Installations))
		return listed, nil
	}
	if app.TokenCommand != "" {
		return AppInstallations{}, fmt.Errorf("the %s App is on %s and holds no key to list its installations under", role, m.tokenCommandField(role))
	}
	jwt, err := m.generateJWT(app.AppID, app.PrivateKey, m.now())
	if err != nil {
		return AppInstallations{}, err
	}
	listed, slug, err := m.listInstallations(ctx, jwt)
	if err != nil {
		return AppInstallations{}, err
	}
	if slug == "" {
		if slug, err = m.appSlug(ctx, jwt); err != nil {
			return AppInstallations{}, err
		}
	}
	m.holdInstallations(role, standing(listed))
	return AppInstallations{Slug: slug, Installations: listed}, nil
}

func (m *Manager) listInstallations(ctx context.Context, jwt string) ([]ListedInstallation, string, error) {
	var list AppInstallations
	for page := 1; ; page++ {
		endpoint, err := url.Parse(m.baseURL + "/app/installations")
		if err != nil {
			return nil, "", fmt.Errorf("GitHub App installation URL: %w", err)
		}
		query := endpoint.Query()
		query.Set("per_page", "100")
		query.Set("page", strconv.Itoa(page))
		endpoint.RawQuery = query.Encode()
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return nil, "", err
		}
		m.appHeaders(request, jwt)
		response, err := m.client.Do(request)
		if err != nil {
			return nil, "", &TransientError{Err: fmt.Errorf("GitHub App installation discovery: %w", err)}
		}
		if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
			return nil, "", m.transient(response, refusalBody(response), fmt.Errorf("GitHub App installation discovery failed (%d)", response.StatusCode))
		}
		body, err := readBody(response, "GitHub App installation discovery", responseBound)
		if err != nil {
			return nil, "", err
		}
		count, err := appendInstallations(&list, body, "")
		if err != nil {
			return nil, "", err
		}
		if count < 100 {
			return list.Installations, list.Slug, nil
		}
	}
}

func appendInstallations(list *AppInstallations, body []byte, appID string) (int, error) {
	var payload []struct {
		ID      json.RawMessage `json:"id"`
		AppID   json.RawMessage `json:"app_id"`
		AppSlug string          `json:"app_slug"`
		Account struct {
			Login string `json:"login"`
		} `json:"account"`
		Permissions map[string]any `json:"permissions"`
		SuspendedAt *string        `json:"suspended_at"`
	}
	if err := json.Unmarshal(body, &payload); err != nil || (appID != "" && payload == nil) {
		return 0, errors.New("GitHub App installation discovery returned an invalid response")
	}
	for _, installation := range payload {
		if appID != "" {
			listedApp, err := installationID(installation.AppID)
			if err != nil || listedApp != appID {
				return 0, fmt.Errorf("GitHub App installation discovery returned an installation not of configured app_id %s", appID)
			}
		}
		id, err := installationID(installation.ID)
		suspended := installation.SuspendedAt != nil
		if suspended && err != nil {
			continue
		}
		if !suspended && (err != nil || installation.Account.Login == "") {
			return 0, errors.New("GitHub App installation discovery returned an invalid installation account")
		}
		if !suspended && list.Slug == "" {
			list.Slug = installation.AppSlug
		}
		list.Installations = append(list.Installations, ListedInstallation{
			ID: id, Owner: installation.Account.Login, Suspended: suspended, Permissions: accessNamed(installation.Permissions),
		})
	}
	return len(payload), nil
}

func accessNamed(listed map[string]any) map[string]string {
	if listed == nil {
		return nil
	}
	permissions := make(map[string]string, len(listed))
	for permission, access := range listed {
		if text, ok := access.(string); ok {
			permissions[permission] = text
		}
	}
	return permissions
}

func installationID(raw json.RawMessage) (string, error) {
	var stringID string
	if err := json.Unmarshal(raw, &stringID); err == nil && stringID != "" {
		return stringID, nil
	}
	var numberID int64
	if err := json.Unmarshal(raw, &numberID); err == nil && numberID > 0 {
		return strconv.FormatInt(numberID, 10), nil
	}
	return "", fmt.Errorf("invalid installation id")
}

func (m *Manager) identity(ctx context.Context, appID string, fetch func(context.Context) (GitIdentity, error)) (GitIdentity, error) {
	m.mu.Lock()
	if identity, ok := m.identities[appID]; ok {
		m.mu.Unlock()
		return identity, nil
	}
	if waiting, ok := m.pendingIdentities[appID]; ok {
		m.mu.Unlock()
		select {
		case <-waiting.done:
			return waiting.identity, waiting.err
		case <-ctx.Done():
			return GitIdentity{}, ctx.Err()
		}
	}
	waiting := &pendingIdentity{done: make(chan struct{})}
	m.pendingIdentities[appID] = waiting
	m.mu.Unlock()

	identity, err := fetch(ctx)
	m.mu.Lock()
	if err == nil {
		m.identities[appID] = identity
	}
	waiting.identity, waiting.err = identity, err
	delete(m.pendingIdentities, appID)
	close(waiting.done)
	m.mu.Unlock()
	return identity, err
}

func (m *Manager) fetchIdentity(ctx context.Context, jwt, installationToken string) (GitIdentity, error) {
	slug, err := m.appSlug(ctx, jwt)
	if err != nil {
		return GitIdentity{}, err
	}
	return m.botIdentity(ctx, slug+"[bot]", installationToken)
}

func (m *Manager) botIdentity(ctx context.Context, login, installationToken string) (GitIdentity, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, m.baseURL+"/users/"+url.PathEscape(login), nil)
	if err != nil {
		return GitIdentity{}, err
	}
	request.Header.Set("Authorization", "token "+installationToken)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "legion-daemon")
	response, err := m.client.Do(request)
	if err != nil {
		return GitIdentity{}, &TransientError{Err: fmt.Errorf("GitHub App bot identity lookup: %w", err)}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return GitIdentity{}, m.transient(response, refusalBody(response), fmt.Errorf("GitHub App bot identity lookup failed (%d)", response.StatusCode))
	}
	body, err := readBody(response, "GitHub App bot identity lookup", responseBound)
	if err != nil {
		return GitIdentity{}, err
	}
	var bot struct {
		ID json.RawMessage `json:"id"`
	}
	if err := json.Unmarshal(body, &bot); err != nil {
		return GitIdentity{}, fmt.Errorf("GitHub App bot identity lookup returned an invalid bot user id")
	}
	id, err := installationID(bot.ID)
	if err != nil {
		return GitIdentity{}, fmt.Errorf("GitHub App bot identity lookup returned an invalid bot user id")
	}
	return GitIdentity{
		Name:  login,
		Email: id + "+" + login + "@users.noreply.github.com",
	}, nil
}

func (m *Manager) appSlug(ctx context.Context, jwt string) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, m.baseURL+"/app", nil)
	if err != nil {
		return "", err
	}
	m.appHeaders(request, jwt)
	response, err := m.client.Do(request)
	if err != nil {
		return "", &TransientError{Err: fmt.Errorf("GitHub App identity lookup: %w", err)}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return "", m.transient(response, refusalBody(response), fmt.Errorf("GitHub App identity lookup failed (%d)", response.StatusCode))
	}
	body, err := readBody(response, "GitHub App identity lookup", responseBound)
	if err != nil {
		return "", err
	}
	var app struct {
		Slug string `json:"slug"`
	}
	if err := json.Unmarshal(body, &app); err != nil || app.Slug == "" {
		return "", fmt.Errorf("GitHub App identity lookup returned an invalid app slug")
	}
	return app.Slug, nil
}

func (m *Manager) appHeaders(request *http.Request, jwt string) {
	m.counter.RegisterApp(jwt)
	request.Header.Set("Authorization", "Bearer "+jwt)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "legion-daemon")
}
