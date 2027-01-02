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
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const refreshWindow = 20 * time.Minute

const narrowingRefusalWindow = 5 * time.Minute

const installationListKept = 5 * time.Minute

type AppRole string

const (
	Implement AppRole = "implement"
	Review    AppRole = "review"
)

var Roles = []AppRole{Implement, Review}

type GitIdentity = runtime.GitIdentity

type Lease struct {
	Token        string
	ExpiresAt    time.Time
	Minted       time.Time
	Identity     GitIdentity
	Installation string
}

type TransientError struct{ Err error }

func (e *TransientError) Error() string { return e.Err.Error() }
func (e *TransientError) Unwrap() error { return e.Err }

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

type Tokens interface {
	Token(ctx context.Context, role AppRole, owner string) (Lease, error)
	ReadToken(ctx context.Context, role AppRole, owner string) (Lease, error)
}

type Options struct {
	BaseURL    string
	HTTPClient *http.Client
	Now        func() time.Time
	Stderr     io.Writer
	Log        *slog.Logger
	Counter    *githubrate.Counter
	Released   func(context.Context, []Release)
}

type Release struct {
	AppID, Installation, Account string
	At                           time.Time
}

type Manager struct {
	apps          config.GitHubApps
	baseURL       string
	client        *http.Client
	noRedirect    *http.Client
	now           func() time.Time
	stderr        io.Writer
	log           *slog.Logger
	counter       *githubrate.Counter
	released      func(context.Context, []Release)
	appOperations map[AppRole]*cipherappops.Client

	mu                   sync.Mutex
	leases               map[scope]Lease
	pending              map[scope]*pendingLease
	installations        map[AppRole]map[string]string
	listings             map[string]ownerListing
	appAnswered          map[string]time.Time
	identities           map[string]GitIdentity
	pendingIdentities    map[string]*pendingIdentity
	pendingInstallations map[AppRole]*pendingInstallations
	joinedInstallations  func(AppRole)
	commands             map[scope]*commandRun
	loginReleases        map[AppRole]releasedInstallation
	checkedApps          map[checkedApp]bool
	keys                 map[string]*rsa.PrivateKey
	events               installationEvents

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
		listings:             map[string]ownerListing{},
		appAnswered:          map[string]time.Time{},
		identities:           map[string]GitIdentity{},
		pendingIdentities:    map[string]*pendingIdentity{},
		pendingInstallations: map[AppRole]*pendingInstallations{},
		commands:             map[scope]*commandRun{},
		loginReleases:        map[AppRole]releasedInstallation{},
		checkedApps:          map[checkedApp]bool{},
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

func (m *Manager) Token(ctx context.Context, role AppRole, owner string) (Lease, error) {
	request := mintRequest{role: role, owner: owner, permissions: writePermissions[role]}
	if m.namesRole(role) {
		request.leaseRole = leaseRoleOf(ctx)
	}
	return m.lease(ctx, request)
}

func (m *Manager) ReadToken(ctx context.Context, role AppRole, owner string) (Lease, error) {
	return m.lease(ctx, mintRequest{role: role, owner: owner, read: true, permissions: readPermissions})
}

func (m *Manager) RepositoryToken(ctx context.Context, role RepositoryLeaseRole, repo ghrepo.Repository) (Lease, error) {
	if repo.IsZero() {
		return Lease{}, errors.New("a repository token requires its repository")
	}
	request := mintRequest{role: role.App, owner: repo.Owner(), repository: repo, permissions: writePermissions[role.App]}
	if m.namesRole(role.App) {
		request.leaseRole = role.Profile
	}
	return m.lease(ctx, request)
}

type Forgetter interface {
	Forget(role AppRole, owner string)
}

func (m *Manager) Forget(role AppRole, owner string) {
	forgotten := strings.ToLower(strings.TrimSpace(owner))
	m.mu.Lock()
	defer m.mu.Unlock()
	m.staleListing(role)
	maps.DeleteFunc(m.leases, func(key scope, _ Lease) bool {
		return key.role == role && key.owner == forgotten
	})
	maps.DeleteFunc(m.refusals, func(key scope, _ refusedNarrowingAt) bool {
		return key.role == role && key.owner == forgotten
	})
}

type KnownIdentities interface {
	KnownIdentity(role AppRole) (GitIdentity, bool)
}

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
	read       bool
	role       AppRole
	owner      string
	leaseRole  string
	repository string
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
	repository  ghrepo.Repository
}

func (r mintRequest) scope() scope {
	key := leaseScope(r.read, r.role, r.owner)
	key.leaseRole = r.leaseRole
	key.repository = strings.ToLower(r.repository.StringOrEmpty())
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
		installation := m.installations[m.entryRole(request.role)][cacheKey.owner]
		stale := err == nil && installation != heldID && installation != "" && lease.Installation != installation
		switch {
		case err == nil && !stale:
			m.leases[cacheKey] = lease
			delete(m.refusals, cacheKey)
			maps.DeleteFunc(m.leases, func(_ scope, held Lease) bool { return !held.ExpiresAt.After(minted) })
			m.answeredLocked(request.role, minted)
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

func waitEnded(ctx context.Context, what string) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return &TransientError{Err: fmt.Errorf("%s did not end within the caller's deadline: %w", what, ctx.Err())}
	}
	return ctx.Err()
}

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
	if errors.Is(err, errInstallationSuspended) {
		m.forgetInstallation(request.role, request.owner)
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

	if _, err := m.discoverInstallations(ctx, held, app); err != nil {
		return "", err
	}
	m.mu.Lock()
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
	owner = strings.ToLower(owner)
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.installations[m.entryRole(role)], owner)
	if app, err := m.app(m.entryRole(role)); err == nil {
		delete(m.listings[app.AppID].owners, owner)
	}
}

func (m *Manager) staleListing(role AppRole) {
	app, err := m.app(m.entryRole(role))
	if err != nil {
		return
	}
	delete(m.listings, app.AppID)
	for key, run := range m.commands {
		listed, err := m.app(m.entryRole(key.role))
		if err != nil || listed.AppID != app.AppID || key != leaseScope(false, key.role, "") {
			continue
		}
		select {
		case <-run.done:
			delete(m.commands, key)
		default:
		}
	}
}

func (m *Manager) keptOwners(role AppRole) ([]string, bool) {
	role = m.entryRole(role)
	app, err := m.app(role)
	if err != nil {
		return nil, false
	}
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.keptOwnersLocked(app, now)
}

// ownerListing is the last listing of an App's owners that InstalledOwners keeps: GitHub's
// installation list in key mode, the token command's release of every installation in token mode.
// A Cipher listing names every account of the App, also those the token command does not release,
// so it moves the installation ids alone and never this list.
type ownerListing struct {
	at     time.Time
	owners map[string]bool
}

func (m *Manager) keptOwnersLocked(app config.GitHubApp, now time.Time) ([]string, bool) {
	listing, listed := m.listings[app.AppID]
	if !listed || now.Sub(listing.at) >= installationListKept && !m.events.keep(listing.at) {
		return nil, false
	}
	return slices.Sorted(maps.Keys(listing.owners)), true
}

type installationEvents struct {
	heard          bool
	since, changed time.Time
}

func (e installationEvents) keep(listedAt time.Time) bool {
	return e.heard && !listedAt.Before(e.since) && e.changed.Before(listedAt)
}

// HearInstallationEvents tells the Manager that its daemon hears each GitHub installation and
// installation_repositories event from now on, so a listing of an App's owners that starts now or
// later lasts past its five minutes until InstallationChanged. The daemon calls it once its
// subscription stands and again on each NATS reconnect: a listing from before the reconnect may
// have missed an event, so it lasts its five minutes alone.
func (m *Manager) HearInstallationEvents() {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events.heard, m.events.since = true, now
}

// InstallationEventsStopped tells the Manager that its daemon no longer hears installation
// events, as when NATS refuses the subscription, so each listing lasts its five minutes again.
func (m *Manager) InstallationEventsStopped() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events.heard = false
}

// InstallationChanged tells the Manager of an installation or installation_repositories event.
// The event names no App, so it ends the listing of every App once that listing's five minutes end.
func (m *Manager) InstallationChanged() {
	now := m.now()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.events.changed = now
}

func (m *Manager) installedOwnersHolding(ctx context.Context, role AppRole, holds func([]string) bool) ([]string, error) {
	if owners, kept := m.keptOwners(role); kept {
		if holds(owners) {
			return owners, nil
		}
		m.mu.Lock()
		m.staleListing(role)
		m.mu.Unlock()
	}
	return m.InstalledOwners(ctx, role)
}

func (m *Manager) heldOwners(role AppRole) ([]string, bool) {
	role = m.entryRole(role)
	app, err := m.app(role)
	if err != nil {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var owners []string
	if app.TokenCommand == "" {
		owners = slices.Sorted(maps.Keys(m.installations[role]))
	} else if listing, listed := m.listings[app.AppID]; listed {
		owners = slices.Sorted(maps.Keys(listing.owners))
	}
	if len(owners) == 0 {
		return nil, false
	}
	return owners, true
}

func (m *Manager) answeredLocked(role AppRole, at time.Time) {
	app, err := m.app(m.entryRole(role))
	if err != nil {
		return
	}
	if at.After(m.appAnswered[app.AppID]) {
		m.appAnswered[app.AppID] = at
	}
}

func (m *Manager) answeredSince(role AppRole, since time.Time) bool {
	app, err := m.app(m.entryRole(role))
	if err != nil {
		return false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.appAnswered[app.AppID].After(since)
}

var errInstallationGone = errors.New("the installation is gone")

var ErrNarrowingRefused = errors.New("the installation does not hold the permissions asked for")

var ErrNotInstalled = errors.New("github_app_not_installed")

type OwnerInstallations interface {
	InstalledOwners(ctx context.Context, role AppRole) ([]string, error)
}

type Source interface {
	Tokens
	OwnerInstallations
}

func (m *Manager) InstalledOwners(ctx context.Context, role AppRole) ([]string, error) {
	role = m.entryRole(role)
	app, err := m.app(role)
	if err != nil {
		return nil, err
	}
	now := m.now()
	m.mu.Lock()
	if owners, kept := m.keptOwnersLocked(app, now); kept {
		m.mu.Unlock()
		return owners, nil
	}
	if app.TokenCommand != "" {
		m.mu.Unlock()
		bounded, cancel := context.WithTimeout(ctx, installationReadLimit)
		defer cancel()
		return m.readInstalledOwners(bounded, role, app)
	}
	read, joined := m.pendingInstallations[role]
	if !joined {
		read = &pendingInstallations{done: make(chan struct{})}
		m.pendingInstallations[role] = read
		source := githubrate.WithCallerSource(ctx)
		go m.readSharedInstallations(context.WithoutCancel(source), role, app, read)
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
	if app.TokenCommand == "" {
		return m.discoverInstallations(ctx, role, app)
	}
	released, err := m.runTokenCommand(ctx, app, mintRequest{role: role})
	if err != nil {
		return nil, err
	}
	return slices.Sorted(maps.Keys(released)), nil
}

func (m *Manager) holdInstallations(role AppRole, found map[string]string) []string {
	return m.hold(role, found, time.Time{})
}

func (m *Manager) holdListed(role AppRole, listed []ListedInstallation, at time.Time) []string {
	return m.hold(role, standing(listed), at)
}

func (m *Manager) hold(role AppRole, found map[string]string, listedAt time.Time) []string {
	installations := make(map[string]string, len(found))
	owners := make([]string, 0, len(found))
	for owner, installation := range found {
		key := strings.ToLower(owner)
		installations[key] = installation
		owners = append(owners, key)
	}
	m.mu.Lock()
	app, _ := m.app(role)
	if !listedAt.IsZero() {
		listing := ownerListing{at: listedAt, owners: make(map[string]bool, len(owners))}
		for _, owner := range owners {
			listing.owners[owner] = true
		}
		m.listings[app.AppID] = listing
	}
	m.answeredLocked(role, m.now())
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

func (m *Manager) discoverInstallations(ctx context.Context, role AppRole, app config.GitHubApp) ([]string, error) {
	at := m.now()
	jwt, err := m.generateJWT(app.AppID, app.PrivateKey, at)
	if err != nil {
		return nil, err
	}
	listed, _, err := m.listInstallations(ctx, app.AppID, jwt)
	if err != nil {
		return nil, err
	}
	return m.holdListed(role, listed, at), nil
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

type ListedInstallation struct {
	ID, Owner   string
	Suspended   bool
	Permissions map[string]string
}

type AppInstallations struct {
	Slug          string
	Installations []ListedInstallation
}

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
	at := m.now()
	jwt, err := m.generateJWT(app.AppID, app.PrivateKey, at)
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
	m.holdListed(role, listed, at)
	return AppInstallations{Slug: slug, Installations: listed}, nil
}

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
