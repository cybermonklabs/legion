package appauth

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	// TokenCommandOwner names, in a token_command's environment, the account whose installation
	// token the daemon wants, empty for every installation the command may release.
	TokenCommandOwner = "LEGION_GITHUB_OWNER"
	// TokenCommandReadOnly is "1" in a token_command's environment when the daemon wants a
	// read-only token (ReadToken), and empty otherwise.
	TokenCommandReadOnly = "LEGION_GITHUB_READ_ONLY"
	// TokenCommandRole names, in a token_command's environment, the role whose lease the daemon
	// wants (LeaseRoleFor): a role of Legion's by its name, and a role the deployment or an
	// issue's plan defines as implementer or architect by its type. It is empty for a call that is
	// no role's: a read lease (ReadToken), the release of every installation (InstalledOwners,
	// AppLogin) and a write lease the daemon asks for itself (Token without leaseRoleOf).
	TokenCommandRole = "LEGION_GITHUB_ROLE"
)

const tokenCommandNamespace = "LEGION_GITHUB_"

type leaseRoleKey struct{}

func withLeaseRole(ctx context.Context, role string) context.Context {
	if role == "" {
		return ctx
	}
	return context.WithValue(ctx, leaseRoleKey{}, role)
}

func leaseRoleOf(ctx context.Context) string {
	role, _ := ctx.Value(leaseRoleKey{}).(string)
	return role
}

type leaseRoleNamer interface {
	namesRole(app AppRole) bool
}

func (m *Manager) namesRole(app AppRole) bool {
	configured, err := m.app(app)
	return err == nil && configured.TokenCommand != ""
}

func leaseRoleNames(source Tokens) func(AppRole) bool {
	if namer, ok := source.(leaseRoleNamer); ok {
		return namer.namesRole
	}
	return nil
}

const releaseLimit = 1 << 20

var tokenCommandLimit = 35 * time.Minute

const exitPending = 75

const brokerRequestPending = "(REQUEST_PENDING)"

const brokerPendingRequestLimit = "(PENDING_REQUEST_LIMIT)"

const exitRefused = 1

// ErrCommandPending is a token_command still running when its caller's deadline ended, wrapped in
// a TransientError: most often a grant that waits on a person's approval. The run goes on, and the
// caller's next attempt joins it.
var ErrCommandPending = errors.New("token_command is still running")

// ErrApprovalPending means a token_command is waiting for a broker approval or that the
// enrollment has no room for another pending request. Its TransientError carries the command's
// own failure, which reads as this error too (approvalPending).
var ErrApprovalPending = errors.New("the secrets broker's request waits on a person's approval")

type approvalPending struct{ err error }

func (e approvalPending) Error() string        { return e.err.Error() }
func (e approvalPending) Unwrap() error        { return e.err }
func (e approvalPending) Is(target error) bool { return target == ErrApprovalPending }

// Pending reports a token_command's grant that waits rather than an answer of GitHub's: the
// command still running past its caller's deadline (ErrCommandPending), or the broker's request
// waiting on a person (ErrApprovalPending). Each is a TransientError, since a later run may
// pass, but it is about one owner's grant at the broker, never GitHub's rate limit or its own
// trouble, so a caller that holds every owner's GitHub calls on GitHub's trouble holds none on it
// (internal/daemon's reviewAppClient).
func Pending(err error) bool {
	return errors.Is(err, ErrCommandPending) || errors.Is(err, ErrApprovalPending)
}

type releasedInstallation struct {
	owner     string
	id        string
	token     string
	expiresAt time.Time
}

type commandRun struct {
	done          chan struct{}
	installations map[string]releasedInstallation
	err           error
}

func (m *Manager) tokenCommandField(role AppRole) string {
	return "github_apps." + string(m.entryRole(role)) + ".token_command"
}

func (m *Manager) runTokenCommand(ctx context.Context, app config.GitHubApp, request mintRequest) (map[string]releasedInstallation, error) {
	role, owner := request.role, request.owner
	key := request.scope()
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil, fmt.Errorf("%s: the token manager is closed", m.tokenCommandField(role))
	}
	run, ok := m.commands[key]
	if !ok {
		run = &commandRun{done: make(chan struct{})}
		m.commands[key] = run
		m.runs.Add(1)
		go func() {
			defer m.runs.Done()
			bounded, cancel := context.WithTimeout(m.root, tokenCommandLimit)
			defer cancel()
			run.installations, run.err = m.execTokenCommand(bounded, app, request)
			if run.err == nil && owner == "" {
				m.recordOwners(role, run.installations)
			}
			m.mu.Lock()
			close(run.done)
			m.mu.Unlock()
			time.AfterFunc(finishedRunKeep, func() { m.forgetRun(key, run) })
		}()
	}
	m.mu.Unlock()
	select {
	case <-run.done:
		m.forgetRun(key, run)
		return run.installations, run.err
	case <-ctx.Done():
		release := "every installation"
		if owner != "" {
			release = strconv.Quote(owner)
		}
		return nil, &TransientError{Err: fmt.Errorf("%s for %s is still running after %w (a grant may wait on a person's approval): %w", m.tokenCommandField(role), release, ctx.Err(), ErrCommandPending)}
	}
}

var finishedRunKeep = 2 * time.Minute

func (m *Manager) forgetRun(key scope, run *commandRun) {
	m.mu.Lock()
	if m.commands[key] == run {
		delete(m.commands, key)
	}
	m.mu.Unlock()
}

// Close ends every token_command still running and waits for each to exit; a later call needing
// one is refused. The closed mark is set under the lock that accepts a run, so every run accepted
// before it is counted before Close waits. The daemon calls it as the workflow stops.
func (m *Manager) Close() {
	m.mu.Lock()
	m.closed = true
	m.mu.Unlock()
	m.stop()
	m.runs.Wait()
}

func (m *Manager) recordOwners(role AppRole, installations map[string]releasedInstallation) {
	owners := make(map[string]string, len(installations))
	for owner, installation := range installations {
		owners[owner] = installation.id
	}
	m.holdInstallations(role, owners)
}

func (m *Manager) execTokenCommand(ctx context.Context, app config.GitHubApp, request mintRequest) (map[string]releasedInstallation, error) {
	field := m.tokenCommandField(request.role)
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	command := exec.CommandContext(runCtx, "sh", "-c", app.TokenCommand)
	procgroup.Configure(command)
	readOnlyValue := ""
	if request.read {
		readOnlyValue = "1"
	}
	command.Env = append(slices.DeleteFunc(runtime.WithoutNATSSeeds(os.Environ()), func(entry string) bool {
		return strings.HasPrefix(entry, tokenCommandNamespace)
	}), TokenCommandOwner+"="+request.owner, TokenCommandReadOnly+"="+readOnlyValue,
		TokenCommandRole+"="+request.leaseRole)
	stdout := &boundedBuffer{limit: releaseLimit, overflow: cancel}
	var stderr bytes.Buffer
	relay := &redactingLines{out: m.stderr, keep: &stderr, limit: releaseLimit, overflow: cancel}
	command.Stdout = stdout
	command.Stderr = relay
	err := command.Run()
	relay.flush()
	if stdout.overflowed {
		return nil, fmt.Errorf("%s printed more than %d bytes, which no release is", field, releaseLimit)
	}
	if relay.overflowed {
		return nil, fmt.Errorf("%s wrote more than %d bytes to stderr", field, releaseLimit)
	}
	if ctx.Err() != nil {
		return nil, &TransientError{Err: fmt.Errorf("%s did not finish within %s: %w", field, tokenCommandLimit, ctx.Err())}
	}
	if err != nil {
		end := procgroup.Ended(err)
		if !end.Ran() {
			return nil, fmt.Errorf("%s could not run: %w", field, err)
		}
		failed := fmt.Errorf("%s failed (%s)", field, end)
		message := strings.TrimSpace(stderr.String())
		if message != "" {
			failed = fmt.Errorf("%s failed (%s): %s", field, end, message)
		}
		if end.ExitedWith(exitPending) || (end.ExitedWith(exitRefused) &&
			(strings.Contains(message, brokerRequestPending) || strings.Contains(message, brokerPendingRequestLimit))) {
			return nil, &TransientError{Err: approvalPending{err: failed}}
		}
		return nil, failed
	}
	installations, err := parseRelease(stdout.buf.Bytes(), field, m.now())
	if err != nil {
		return nil, err
	}
	for _, released := range installations {
		m.register(released.token, released.id)
	}
	return installations, nil
}

type boundedBuffer struct {
	buf        bytes.Buffer
	limit      int
	overflow   func()
	overflowed bool
}

func (b *boundedBuffer) Write(p []byte) (int, error) {
	if b.overflowed || b.buf.Len()+len(p) > b.limit {
		if !b.overflowed {
			b.overflowed = true
			b.overflow()
		}
		return 0, errors.New("token_command output exceeds its limit")
	}
	return b.buf.Write(p)
}

var tokenPattern = regexp.MustCompile(`(gh[opsur]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})`)

type redactingLines struct {
	out        io.Writer
	keep       *bytes.Buffer
	limit      int
	overflow   func()
	overflowed bool
	seen       int
	pending    []byte
}

func (r *redactingLines) Write(p []byte) (int, error) {
	if r.overflowed {
		return 0, errors.New("token_command stderr exceeds its limit")
	}
	r.seen += len(p)
	if r.seen > r.limit {
		r.overflowed, r.pending = true, nil
		r.overflow()
		return 0, errors.New("token_command stderr exceeds its limit")
	}
	r.pending = append(r.pending, p...)
	for {
		end := bytes.IndexByte(r.pending, '\n')
		if end < 0 {
			break
		}
		r.emit(r.pending[:end+1])
		r.pending = r.pending[end+1:]
	}
	return len(p), nil
}

func (r *redactingLines) emit(line []byte) {
	clean := tokenPattern.ReplaceAll(line, []byte("[redacted]"))
	_, _ = r.out.Write(clean)
	r.keep.Write(clean)
}

func (r *redactingLines) flush() {
	if len(r.pending) > 0 && !r.overflowed {
		r.emit(r.pending)
	}
	r.pending = nil
}

var loginPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}$`)

func parseRelease(output []byte, field string, now time.Time) (map[string]releasedInstallation, error) {
	var release struct {
		Installations map[string]struct {
			InstallationID json.RawMessage `json:"installation_id"`
			Token          string          `json:"token"`
			ExpiresAt      string          `json:"expires_at"`
		} `json:"installations"`
	}
	if json.Unmarshal(bytes.TrimSpace(output), &release) != nil || release.Installations == nil {
		return nil, fmt.Errorf(`%s printed no release (want {"installations":{"<account>":{"installation_id":…,"token":…,"expires_at":…}}})`, field)
	}
	installations := make(map[string]releasedInstallation, len(release.Installations))
	for owner, entry := range release.Installations {
		if !loginPattern.MatchString(owner) || tokenPattern.MatchString(owner) {
			return nil, fmt.Errorf("%s released an installation whose account is not a GitHub login", field)
		}
		id, err := installationID(entry.InstallationID)
		if err != nil {
			return nil, fmt.Errorf("%s released %s's installation with no installation id", field, owner)
		}
		expiresAt, err := time.Parse(time.RFC3339, entry.ExpiresAt)
		if err != nil || entry.Token == "" {
			return nil, fmt.Errorf("%s released %s's installation without a token and an RFC 3339 expires_at", field, owner)
		}
		if !expiresAt.After(now) {
			return nil, fmt.Errorf("%s released %s's installation with a token that expired at %s", field, owner, expiresAt.Format(time.RFC3339))
		}
		installations[strings.ToLower(owner)] = releasedInstallation{owner: owner, id: id, token: entry.Token, expiresAt: expiresAt}
	}
	return installations, nil
}

const brokerNoInstallation = "has no installation on"

const brokerNarrowingRefused = "the narrowing cannot be served"

const brokerTargetRefused = "(TARGET_REFUSED)"

func (m *Manager) mintFromCommand(ctx context.Context, app config.GitHubApp, request mintRequest) (Lease, error) {
	role, owner := request.role, request.owner
	notInstalled := fmt.Errorf("%w: the %s App's %s released no installation on %s", ErrNotInstalled, role, m.tokenCommandField(role), owner)
	installations, err := m.runTokenCommand(ctx, app, request)
	if err != nil {
		var transient *TransientError
		switch {
		case errors.As(err, &transient):
			return Lease{}, err
		case strings.Contains(err.Error(), brokerNoInstallation):
			return Lease{}, fmt.Errorf("%w: %w", notInstalled, err)
		case strings.Contains(err.Error(), brokerNarrowingRefused):
			return Lease{}, fmt.Errorf("%w: the %s App's %s released no token for %s: %w",
				ErrNarrowingRefused, role, m.tokenCommandField(role), owner, err)
		}
		m.mu.Lock()
		known, recorded := m.installations[m.entryRole(role)]
		_, listed := known[strings.ToLower(owner)]
		m.mu.Unlock()
		if recorded && !listed {
			return Lease{}, fmt.Errorf("%w: %w", notInstalled, err)
		}
		if strings.Contains(err.Error(), brokerTargetRefused) {
			return Lease{}, fmt.Errorf("%w: the %s App's %s released no token for %s: %w",
				ErrNarrowingRefused, role, m.tokenCommandField(role), owner, err)
		}
		return Lease{}, err
	}
	installation, ok := installations[strings.ToLower(owner)]
	if !ok {
		return Lease{}, notInstalled
	}
	identity, err := m.tokenIdentity(ctx, role, app.AppID, installation.token)
	if err != nil {
		return Lease{}, err
	}
	return Lease{Token: installation.token, ExpiresAt: installation.expiresAt, Minted: m.now(), Identity: identity, Installation: installation.id}, nil
}

func (m *Manager) anyInstallation(ctx context.Context, role AppRole, app config.GitHubApp) (releasedInstallation, error) {
	installations, err := m.runTokenCommand(ctx, app, mintRequest{role: role})
	if err != nil {
		return releasedInstallation{}, err
	}
	if len(installations) == 0 {
		return releasedInstallation{}, fmt.Errorf("%s released no installation of the %s App", m.tokenCommandField(role), role)
	}
	owners := make([]string, 0, len(installations))
	for owner := range installations {
		owners = append(owners, owner)
	}
	slices.Sort(owners)
	return installations[owners[0]], nil
}

func (m *Manager) loginRelease(ctx context.Context, role AppRole, app config.GitHubApp) (releasedInstallation, error) {
	m.mu.Lock()
	kept, ok := m.loginReleases[role]
	m.mu.Unlock()
	if ok && kept.expiresAt.Sub(m.now()) > refreshWindow {
		return kept, nil
	}
	installation, err := m.anyInstallation(ctx, role, app)
	if err != nil {
		return releasedInstallation{}, err
	}
	m.mu.Lock()
	m.loginReleases[role] = installation
	m.mu.Unlock()
	return installation, nil
}

func (m *Manager) forgetLoginRelease(role AppRole) {
	m.mu.Lock()
	delete(m.loginReleases, role)
	m.mu.Unlock()
}

const tokenIdentityCaller = "token_identity"

func (m *Manager) tokenIdentity(ctx context.Context, role AppRole, appID, token string) (GitIdentity, error) {
	ctx = githubrate.WithCaller(ctx, tokenIdentityCaller)
	login, err := m.verifyTokenApp(ctx, role, appID, token)
	if err != nil {
		return GitIdentity{}, err
	}
	identity, err := m.identity(ctx, appID, func(ctx context.Context) (GitIdentity, error) {
		return m.botIdentity(ctx, login, token)
	})
	if err != nil {
		return GitIdentity{}, err
	}
	if identity.Name != login {
		return GitIdentity{}, fmt.Errorf("the %s App's %s released a token that acts as %s, where the App acted as %s", role, m.tokenCommandField(role), login, identity.Name)
	}
	return identity, nil
}

func (m *Manager) verifyTokenApp(ctx context.Context, role AppRole, appID, token string) (string, error) {
	login, err := m.viewerLogin(ctx, role, token)
	if err != nil {
		return "", err
	}
	slug, ok := strings.CutSuffix(login, "[bot]")
	if !ok || slug == "" {
		return "", fmt.Errorf("the %s App's %s released a token that acts as %s, not an App's bot", role, m.tokenCommandField(role), login)
	}
	if err := m.checkAppID(ctx, role, slug, appID, token); err != nil {
		return "", err
	}
	return login, nil
}

func (m *Manager) viewerLogin(ctx context.Context, role AppRole, token string) (string, error) {
	what := fmt.Sprintf("the %s App's bot login (GraphQL viewer)", role)
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, m.baseURL+"/graphql", strings.NewReader(`{"query":"{viewer{login}}"}`))
	if err != nil {
		return "", err
	}
	tokenHeaders(request, token)
	request.Header.Set("Content-Type", "application/json")
	response, err := m.client.Do(request)
	if err != nil {
		return "", &TransientError{Err: fmt.Errorf("read %s: %w", what, err)}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return "", m.transient(response, refusalBody(response), fmt.Errorf("read %s failed (%d)", what, response.StatusCode))
	}
	body, err := readBody(response, "read "+what, responseBound)
	if err != nil {
		return "", err
	}
	var answer struct {
		Data struct {
			Viewer struct {
				Login string `json:"login"`
			} `json:"viewer"`
		} `json:"data"`
	}
	if json.Unmarshal(body, &answer) != nil || answer.Data.Viewer.Login == "" {
		return "", fmt.Errorf("read %s: GitHub answered no login", what)
	}
	return answer.Data.Viewer.Login, nil
}

func (m *Manager) checkAppID(ctx context.Context, role AppRole, slug, appID, token string) error {
	what := fmt.Sprintf("the %s App %s (GET /apps/%s)", role, slug, slug)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, m.baseURL+"/apps/"+url.PathEscape(slug), nil)
	if err != nil {
		return err
	}
	tokenHeaders(request, token)
	response, err := m.client.Do(request)
	if err != nil {
		return &TransientError{Err: fmt.Errorf("read %s: %w", what, err)}
	}
	if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
		return m.transient(response, refusalBody(response), fmt.Errorf("read %s failed (%d)", what, response.StatusCode))
	}
	body, err := readBody(response, "read "+what, responseBound)
	if err != nil {
		return err
	}
	var app struct {
		ID json.RawMessage `json:"id"`
	}
	if json.Unmarshal(body, &app) != nil {
		return fmt.Errorf("read %s: GitHub answered no App id", what)
	}
	id, err := installationID(app.ID)
	if err != nil {
		return fmt.Errorf("read %s: GitHub answered no App id", what)
	}
	if id != appID {
		return fmt.Errorf("the %s App's %s released a token of App %s (%s), not of the configured app_id %s", role, m.tokenCommandField(role), id, slug, appID)
	}
	return nil
}

func (m *Manager) installedFromCommand(ctx context.Context, role AppRole, repo ghrepo.Repository) (bool, error) {
	for attempt := 0; ; attempt++ {
		installed, refused, err := m.listInstallation(ctx, role, repo)
		if !refused || attempt > 0 {
			return installed, err
		}
		m.Forget(role, repo.Owner())
	}
}

func (m *Manager) listInstallation(ctx context.Context, role AppRole, repo ghrepo.Repository) (installed, refused bool, err error) {
	m.forgetNarrowingRefusal(role, repo.Owner())
	lease, err := m.ReadToken(ctx, role, repo.Owner())
	if errors.Is(err, ErrNotInstalled) {
		return false, false, nil
	}
	what := fmt.Sprintf("read whether the %s App is installed on %s", role, repo)
	if err != nil {
		return false, false, fmt.Errorf("%s: %w", what, err)
	}
	for page := 1; ; page++ {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet,
			m.baseURL+"/installation/repositories?per_page=100&page="+strconv.Itoa(page), nil)
		if err != nil {
			return false, false, err
		}
		tokenHeaders(request, lease.Token)
		response, err := m.client.Do(request)
		if err != nil {
			return false, false, &TransientError{Err: fmt.Errorf("%s: %w", what, err)}
		}
		if response.StatusCode == http.StatusUnauthorized {
			return false, true, m.answered(response, refusalBody(response), fmt.Errorf("%s failed (401)", what))
		}
		if response.StatusCode < http.StatusOK || response.StatusCode >= http.StatusMultipleChoices {
			return false, false, m.transient(response, refusalBody(response), fmt.Errorf("%s failed (%d)", what, response.StatusCode))
		}
		body, err := readBody(response, what, responseBound)
		if err != nil {
			return false, false, err
		}
		var listing struct {
			Repositories []struct {
				FullName string `json:"full_name"`
			} `json:"repositories"`
		}
		if json.Unmarshal(body, &listing) != nil {
			return false, false, fmt.Errorf("%s: GitHub answered an invalid repository list", what)
		}
		for _, listed := range listing.Repositories {
			if strings.EqualFold(listed.FullName, repo.String()) {
				return true, false, nil
			}
		}
		if len(listing.Repositories) < 100 {
			return false, false, nil
		}
	}
}

func tokenHeaders(request *http.Request, token string) {
	request.Header.Set("Authorization", "token "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "legion-daemon")
}
