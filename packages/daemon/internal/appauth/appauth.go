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

// refreshWindow is how long before a lease's expiry Token stops serving it from the cache and
// mints a fresh one. The daemon rewrites each role's gh token file from the cached lease, so a
// container sees a new token only after that rewrite reaches it, and a Kubernetes Secret volume
// reaches a running pod within about the kubelet's one-minute sync period. Twenty minutes leaves
// a container the new token at least some fifteen minutes before the old one expires, while GitHub
// keeps the old token valid until its own expiry, so a `gh` or `git` that started on the old one
// finishes on it.
const refreshWindow = 20 * time.Minute

// narrowingRefusalWindow is how long a Manager serves a narrowing GitHub already refused
// (ErrNarrowingRefused) from its own memory, asking GitHub nothing (lease). The refusal is
// GitHub's definitive answer about what the account grants the App's installation, and nothing
// the daemon does changes it: only an account approving the grant does, which the next ask past
// this window finds. Without the memory every refresh of every role of every live pod asks the
// refused scope again, each exchange preceded by an uncached grant read — for one refused scope
// of an issue pod, a role bundle for each role of the pod times two exchanges a minute — and a
// rate limit then fails every bundle of the project, the write leases included. Five minutes
// keeps that at one exchange per scope per five minutes, while leaving an account's fix to reach
// the daemon well inside the hour an installation token lasts.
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
	Token     string
	ExpiresAt time.Time
	// Minted is when GitHub issued the token: one moments old may not be accepted yet.
	Minted   time.Time
	Identity GitIdentity
	// Installation is the id of the installation GitHub minted the token on, whose budget every
	// call made with the token spends (internal/daemon's rate reading).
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

// answered is err, the failure of a call GitHub answered with response, whose body is body,
// carrying that answer (AnswerError), its path the request's under the Manager's base URL
// (githubrest.PathUnder).
func (m *Manager) answered(response *http.Response, body []byte, err error) *AnswerError {
	path := githubrest.PathUnder(m.baseURL, response.Request.URL)
	return &AnswerError{Err: err, Answer: githubrest.AnswerOf(response.Request.Method, path, response, body)}
}

// transient marks a response, whose body is body, as GitHub's trouble rather than an answer: an
// outage (httpoutage.Is: a 5xx, a 408 or a 429), or a rate limit (the answer's RateLimited,
// githubrest.RateLimited, which reads the body for a secondary limit GitHub names there alone).
// Either way err carries GitHub's answer (answered).
func (m *Manager) transient(response *http.Response, body []byte, err error) error {
	refused := m.answered(response, body, err)
	if httpoutage.Is(response.StatusCode) || refused.Answer.RateLimited {
		return &TransientError{Err: refused}
	}
	return refused
}

// refusalBody is the body GitHub sent with a refusal, read whole, and the response closed. One
// that cannot be read is empty: the status and the headers still say what the answer is.
func refusalBody(response *http.Response) []byte {
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	return body
}

// responseBound caps a non-exchange GitHub response, including one page of repositories.
const responseBound = 1 << 20

// exchangeAnswerBound caps a token exchange response, which may describe an installation's
// repositories as well as its permissions.
const exchangeAnswerBound = 16 << 20

// readBody reads a successful response's body whole, up to limit: a read that fails is a
// transport failure, and transient, where what the body then fails to parse as is GitHub's
// answer. A body past limit is no answer GitHub makes, and is refused naming the bound rather
// than parsed, so a body that never ends cannot take the daemon's memory with it; the refusal
// names the bound and never what the body held, which for a token exchange is the token.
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
//
// Released, when set, is told each token_command release the manager reads, every installation
// the release names with its App's id, its account and when the manager read it (Release), before
// any caller is handed a token of it: the daemon writes them where its github_rate messages read
// a token_command App's installations from (internal/daemon's recordRateReleases). It runs on the
// command's own run, under the run's context; nil is told nothing.
type Options struct {
	BaseURL    string
	HTTPClient *http.Client
	Now        func() time.Time
	Stderr     io.Writer
	Log        *slog.Logger
	Counter    *githubrate.Counter
	Released   func(context.Context, []Release)
}

// Release is one installation a token_command's release named (Options.Released): the configured
// id of the App whose command released it, the installation's id and the account it is installed
// on as the release names them, and when the manager read the release.
type Release struct {
	AppID, Installation, Account string
	At                           time.Time
}

// Manager caches installation tokens by App, owner and the repositories they name, and bot
// identities by App id. An App configured with a token_command is in token mode (tokencommand.go):
// the Manager holds no key and signs no JWT for it, and every lease comes from the command's
// release.
type Manager struct {
	apps    config.GitHubApps
	baseURL string
	client  *http.Client
	// noRedirect is client following no redirect, so a 3xx is the answer the caller reads
	// (InstalledUnder).
	noRedirect    *http.Client
	now           func() time.Time
	stderr        io.Writer
	log           *slog.Logger
	counter       *githubrate.Counter
	released      func(context.Context, []Release)
	appOperations map[AppRole]*cipherappops.Client

	mu                sync.Mutex
	leases            map[scope]Lease
	pending           map[scope]*pendingLease
	installations     map[AppRole]map[string]string
	identities        map[string]GitIdentity
	pendingIdentities map[string]*pendingIdentity
	// pendingInstallations holds, per App role under its JWT (entryRole, as installations is
	// keyed), the installation read running for that App now, so overlapping reads share one
	// (InstalledOwners). The entry is dropped the moment the read ends: nothing of the answer is
	// kept, since the answer is a bundle's whole reach and must be GitHub's own at the build
	// (credential.go's GitHubCredential). An App in token mode has no entry: its read is the
	// token_command's run, which runTokenCommand shares.
	pendingInstallations map[AppRole]*pendingInstallations
	// joinedInstallations, when set (a test sets it before any call), is called each time a
	// caller of InstalledOwners joins the installation read already in flight for its role.
	joinedInstallations func(AppRole)
	commands            map[scope]*commandRun
	// loginReleases holds, per App role in token mode, the installation AppLogin took from the
	// command's release of every installation and has not yet read the App's login under
	// (loginRelease): a later AppLogin of the role reads under it while it is fresh, so a login
	// read that failed after its release runs the command no second time for it.
	loginReleases map[AppRole]releasedInstallation
	// keys holds each App private key parsed, by its PEM text (generateJWT).
	keys map[string]*rsa.PrivateKey

	// refusals holds, per scope, the narrowing GitHub refused and when it did (lease,
	// narrowingRefusalWindow): while the window holds, that scope is answered from here and
	// GitHub is asked nothing. A mint of the scope that succeeds drops its entry, as does a
	// Forget of its owner.
	refusals map[scope]refusedNarrowingAt

	// saidShortfalls holds every shortfall already logged, each by the App role, the owner whose
	// installation is granted less than the role's set asks for, and the shortfall itself
	// (sayShortfalls).
	saidShortfalls map[saidShortfall]bool

	// root ends every token_command run on Close (stop), runs counts the runs still going, and
	// closed, set under mu, refuses a run after Close.
	root   context.Context
	stop   context.CancelFunc
	runs   sync.WaitGroup
	closed bool
}

type pendingLease struct {
	done  chan struct{}
	lease Lease
	err   error
	// stale says a fresh list replaced the installation while this mint ran, and the mint's own
	// caller asks again, so every waiter asks again too (lease).
	stale bool
}

// refusedNarrowingAt is one remembered narrowing refusal: GitHub's own refusal, served again to
// every caller of the scope while the window holds, and the Manager's clock reading when it was
// met.
type refusedNarrowingAt struct {
	err error
	at  time.Time
}

type pendingIdentity struct {
	done     chan struct{}
	identity GitIdentity
	err      error
}

// pendingInstallations is one App's installation read in flight under its JWT, and what it
// answered, for every caller that joined it rather than reading GitHub beside it
// (InstalledOwners).
type pendingInstallations struct {
	done   chan struct{}
	owners []string
	err    error
}

// A Manager answers every interface a caller reaches it through. The daemon's wiring takes it
// as a Source, which the build holds it to wherever it is handed over. Forgetter is taken by
// type assertion instead (internal/daemon's openWorkflow and leakCheckSource), so a Forget
// renamed without its interface would fail the daemon's boot, or leave the leak check serving
// a token GitHub refused, rather than fail the build. KnownIdentities is taken by type
// assertion too (internal/daemon's workflowRuntime.knownIdentity), and a source that answers
// none, such as a test's fake, is one whose every identity is read through a mint.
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
		released:             options.Released,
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

// register tells the manager's Counter, when it has one, that token is an installation token of
// installation (Options.Counter), the moment GitHub hands it over: so the calls the mint itself
// goes on to make with it, such as the App's bot user read, are counted too.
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

// forgetNarrowingRefusal drops an owner's cached read-permission refusal before an installation check.
func (m *Manager) forgetNarrowingRefusal(role AppRole, owner string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.refusals, leaseScope(true, role, owner))
}

// scope identifies a lease by App, owner, read/write permissions and, in token mode, role.
type scope struct {
	read      bool
	role      AppRole
	owner     string
	leaseRole string
}

// leaseScope normalizes the account name as GitHub compares it.
func leaseScope(read bool, role AppRole, owner string) scope {
	return scope{read: read, role: role, owner: strings.ToLower(strings.TrimSpace(owner))}
}

// mintRequest carries the App, owner, permission set and token-command role of a lease.
type mintRequest struct {
	role        AppRole
	owner       string
	read        bool
	permissions map[string]string
	leaseRole   string
}

// scope is the key the request's lease is cached and awaited under (leaseScope), with its role.
func (r mintRequest) scope() scope {
	key := leaseScope(r.read, r.role, r.owner)
	key.leaseRole = r.leaseRole
	return key
}

// lease serves the cached lease of the request's scope while more than refreshWindow remains,
// and otherwise mints one with the permissions the request names, sharing one exchange among
// concurrent callers. A caller that waited on another's mint, which ended only because that
// caller's own deadline did (a context error, or ErrCommandPending), asks again under its own
// context rather than take that caller's failure as its own.
// A mint whose installation a concurrent whole list replaced is also asked again, once for each
// caller that mints, so neither its first caller nor a waiter can publish an old installation's
// token after the replacement. The lease is stale only when the id the Manager holds for the
// owner changed while its mint ran and the mint's installation is not the one held now. A mint
// whose installation differs from a held id that did not change gives the same id at every mint,
// so asking again would only mint again until the caller's deadline: an owner the configuration
// pins to another owner's installation, or a token_command's release for one owner after a
// reinstall, which moves no held id. A second mint that is stale too is served to its callers and
// not cached. A waiter that goes round takes its own count, so a Token call can mint a third time
// where it becomes the minter and a further list moves the held id under it; each extra mint
// needs a real change of that id, so no call mints on and on.
//
// A narrowing GitHub refused is remembered per scope for narrowingRefusalWindow and served from
// that memory while it holds, GitHub asked nothing: it is GitHub's definitive answer about what
// the account grants the App's installation and which repositories it holds, where every refresh
// of every role of every live pod would otherwise ask it again. Only ErrNarrowingRefused is
// remembered — GitHub's trouble (TransientError) and every other failure keep asking as they
// always did — and a mint of the scope that succeeds drops what was remembered of it.
//
// The memory answers the ask that would repeat a refusal, never one that already knows better.
// A caller holding what the window cannot know — the token-mode installation check of a
// repository's preparation, which asks whether an installation holds a repository after an
// operator may have changed the grant (listInstallation) — drops that one scope's memory before it
// asks (forgetNarrowingRefusal), so what it is served is GitHub's answer now.
//
// What a cached answer is worth is worth saying, since a caller may read such an ask as what
// its installation does: a lease served from here says a token of that scope was minted within
// the hour, not that GitHub mints one now. An App an account uninstalls leaves every lease of
// that owner cached and good-looking until its expiry nears (refreshWindow), so a bundle built
// in that hour may hold a directory whose token GitHub would no longer mint; what the bundle
// does not do is guess, since the owners it holds a directory for at all are read at every build
// (InstalledOwners, credential.go): from GitHub each time under the App's JWT, and in token mode
// from the command's release of every installation, which may be that of a run that finished,
// with no caller waiting for it, up to finishedRunKeep before the build (runTokenCommand).
//
// A mint that succeeds also drops every lease the cache holds that has expired. The cache is
// keyed by the owner and the repositories a lease names, so the scopes a long-lived daemon works
// under change over its life and leave entries no caller asks for again, and an expired one can
// never be served: a lease is served only while more than refreshWindow remains.
//
// An empty owner is refused before anything is minted.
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
				return Lease{}, waitEnded(ctx, "the mint another caller of the scope started")
			}
		}
		waiting := &pendingLease{done: make(chan struct{})}
		m.pending[cacheKey] = waiting
		heldID := m.installations[m.entryRole(request.role)][cacheKey.owner]
		m.mu.Unlock()

		lease, err := m.mint(ctx, request)
		minted := m.now()
		m.mu.Lock()
		// A list may replace this installation while its exchange is in flight. Do not put the
		// old lease back after holdInstallations dropped it; every waiter asks the current scope.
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

// waitEnded is ctx's end for a caller that waited on a read of GitHub another caller started: a
// deadline that ended first is GitHub not answering within the caller's bound, which a later try
// may pass, so it is GitHub's trouble (TransientError) with the deadline inside it, as
// runTokenCommand answers a caller past its deadline (ErrCommandPending). A cancellation is the
// caller's own going, answered as it is. what names the read waited on.
func waitEnded(ctx context.Context, what string) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &TransientError{Err: fmt.Errorf("%s did not end within the caller's deadline: %w", what, ctx.Err())}
	}
	return ctx.Err()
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

// callerEnded reports a failure that says only that the calling context ended: the context's own
// errors, or a token_command still running past it (ErrCommandPending).
func callerEnded(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, ErrCommandPending)
}

// mint mints the request's installation token. An installation the daemon found that answers the
// permissions read or the exchange 404 was removed since (errInstallationGone): it is forgotten
// and looked for once more, so a removed App answers ErrNotInstalled and an App installed there
// again mints on its new installation. A configured installation answering 404 is not installed
// either.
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
	lease, err := m.exchangeGranted(ctx, app.AppID, jwt, installation, request)
	if errors.Is(err, errInstallationGone) && configuredInstallation(app, request.owner) == "" {
		m.forgetInstallation(request.role, request.owner)
		if installation, err = m.installation(ctx, request.role, app, request.owner); err != nil {
			return Lease{}, err
		}
		lease, err = m.exchangeGranted(ctx, app.AppID, jwt, installation, request)
	}
	if errors.Is(err, errInstallationGone) {
		m.forgetInstallation(request.role, request.owner)
		return Lease{}, fmt.Errorf("%w: %s's installation %s on %s answers %w", ErrNotInstalled, request.role, installation, request.owner, err)
	}
	if err != nil {
		return Lease{}, err
	}
	identity, err := m.identity(ctx, app.AppID, func(ctx context.Context) (GitIdentity, error) {
		return m.fetchIdentity(ctx, app.AppID, jwt, lease.Token)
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

// entryRole is the role whose github_apps entry role works as: the implement role for the review
// role under github_apps.one_app_for_both_roles, where a switched file may leave review out and
// both roles are one App with one installation on an owner whichever role mints there; role itself
// otherwise. Installation state is keyed by it, so the two roles look for it, read it and drop it
// as one, and an error names its key (tokenCommandField).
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

// configuredInstallation is the installation app's configuration names for owner, if any.
func configuredInstallation(app config.GitHubApp, owner string) string {
	for configuredOwner, installation := range app.Installations {
		if strings.EqualFold(configuredOwner, owner) && installation != "" {
			return installation
		}
	}
	return ""
}

// forgetInstallation drops the installation found for role on owner, for the next mint to look
// for it again.
func (m *Manager) forgetInstallation(role AppRole, owner string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.installations[m.entryRole(role)], strings.ToLower(owner))
}

// errInstallationGone is a permissions read or a token exchange GitHub answers 404: the
// installation is no longer there.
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
	if joined && m.joinedInstallations != nil {
		m.joinedInstallations(role)
	}
	select {
	case <-read.done:
		return slices.Clone(read.owners), read.err
	case <-ctx.Done():
		return nil, waitEnded(ctx, fmt.Sprintf("the read of the %s App's installations", role))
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

// installationReadLimit bounds the one installation read every overlapping caller of an App
// shares under its JWT (InstalledOwners), which no caller's own deadline bounds: longer than the
// thirty seconds a runtime gives a call (sandbox's apiTimeout), so a caller that joins late is
// still answered, and short enough that a read GitHub never answers is dropped and the next
// caller asks afresh rather than joining it for ever. In token mode it bounds each caller's wait
// for the command's run, which goes on past it (runTokenCommand).
const installationReadLimit = time.Minute

// readSharedInstallations makes the read the callers of InstalledOwners share under app's JWT and
// hands its answer to every one of them through read. detached carries the values of the context
// that started it and none of its cancellation.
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

// readInstalledOwners is the read itself of app, role's App: under its JWT made once for every
// caller whose call overlaps it (readSharedInstallations), and in token mode made by each caller
// under its own context, runTokenCommand sharing the command's run among them (InstalledOwners).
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

// holdInstallations replaces the installation ids the Manager holds for every role of the same
// App with found, keyed by the owner lowercased as a mint looks one up (installation), and returns
// those keys sorted. Leases and narrowing refusals of a replaced installation are dropped, since
// its token cannot stand in for the installation GitHub lists now. An unchanged or unlisted
// owner's cached lease is left alone, and so is the lease of an owner the configuration pins to an
// installation (configuredInstallation): every mint of that owner asks for the pinned id,
// whichever id GitHub lists, so its lease is of the installation the next mint would use and no
// list can replace it. It is the one way a whole installation read lands.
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

// discoverInstallations is the owner accounts app is installed on, as GitHub spells each, and
// the installation each is installed by: every installation GET /app/installations lists under
// the App's JWT (listInstallations) that can mint a token (standing).
func (m *Manager) discoverInstallations(ctx context.Context, app config.GitHubApp) (map[string]string, error) {
	jwt, err := m.generateJWT(app.AppID, app.PrivateKey, m.now())
	if err != nil {
		return nil, err
	}
	listed, _, err := m.listInstallations(ctx, app.AppID, jwt)
	if err != nil {
		return nil, err
	}
	return standing(listed), nil
}

// standing is listed less every suspended installation, by owner as GitHub spells it: the
// installations a token can be minted on. A suspended installation is GitHub's own statement that
// it serves nothing: every token asked of it is refused 403. Listed, its owner would be a
// directory of every role's bundle whose mint can only fail, and an owner nothing can be minted
// on is what not being installed means.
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
	listed, slug, err := m.listInstallations(ctx, app.AppID, jwt)
	if err != nil {
		return AppInstallations{}, err
	}
	if slug == "" {
		if slug, err = m.appSlug(ctx, app.AppID, jwt); err != nil {
			return AppInstallations{}, err
		}
	}
	m.holdInstallations(role, standing(listed))
	return AppInstallations{Slug: slug, Installations: listed}, nil
}

// listInstallations is every installation GET /app/installations lists under jwt, the JWT of App
// appID, every page of it, in GitHub's order, and the App's slug as the first installation that
// names one lists it (app_slug): every installation of one App names that App's slug, "" where none
// names one.
func (m *Manager) listInstallations(ctx context.Context, appID, jwt string) ([]ListedInstallation, string, error) {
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
		request, err := m.appRequest(ctx, appID, jwt, http.MethodGet, endpoint.String(), nil)
		if err != nil {
			return nil, "", err
		}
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
		// A suspended installation that has no id cannot be named in a rate reading.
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

// accessNamed is each permission of listed whose value is an access GitHub names as text ("read",
// "write", "admin"), the one kind it documents: a value of any other kind, which a later GitHub may
// list, is left out rather than fail the listing of every installation of the App.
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

// identity is the bot identity of the App appID, read once by fetch and cached; concurrent callers
// share the one read.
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
			return GitIdentity{}, waitEnded(ctx, "the read of the App's bot identity another caller started")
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

func (m *Manager) fetchIdentity(ctx context.Context, appID, jwt, installationToken string) (GitIdentity, error) {
	slug, err := m.appSlug(ctx, appID, jwt)
	if err != nil {
		return GitIdentity{}, err
	}
	return m.botIdentity(ctx, slug+"[bot]", installationToken)
}

// botIdentity is the git identity of the App bot login, its noreply email naming the bot user's
// id, read from GET /users/<login> under installationToken.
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

// appSlug is the slug of App appID, whose JWT jwt is, read from GET /app: its bot login is the
// slug's, "<slug>[bot]".
func (m *Manager) appSlug(ctx context.Context, appID, jwt string) (string, error) {
	request, err := m.appRequest(ctx, appID, jwt, http.MethodGet, m.baseURL+"/app", nil)
	if err != nil {
		return "", err
	}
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

// appRequest is a request of method for target, with body, under jwt, the JWT of App appID: its
// context marks its call as the App's (githubrate.WithApp), so the daemon's counter counts GitHub's
// answer among that App's calls, which the App's github_rate message carries, under the caller kind
// ctx names; and its headers present the JWT, which the counter knows for an App's JWT rather than
// an installation token (githubrate.Counter.RegisterApp).
func (m *Manager) appRequest(ctx context.Context, appID, jwt, method, target string, body io.Reader) (*http.Request, error) {
	request, err := http.NewRequestWithContext(githubrate.WithApp(ctx, strings.TrimSpace(appID)), method, target, body)
	if err != nil {
		return nil, err
	}
	m.counter.RegisterApp(jwt)
	request.Header.Set("Authorization", "Bearer "+jwt)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "legion-daemon")
	return request, nil
}
