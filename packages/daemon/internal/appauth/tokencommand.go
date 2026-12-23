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
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	TokenCommandOwner    = "LEGION_GITHUB_OWNER"
	TokenCommandReadOnly = "LEGION_GITHUB_READ_ONLY"
	TokenCommandRole     = "LEGION_GITHUB_ROLE"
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

// exitDenied is `agent-secrets`' exit status for a request that a person or the broker's policy
// denied: a final answer, which a later run would only ask for again.
const exitDenied = 77

// exitUsage is `agent-secrets`' exit status for a usage error: a flag, an argument, its token file
// or an environment value it needs is not valid (packages/envoy/cmd/cipher, exitUsageError). The
// same run meets it again, as it meets exitDenied.
const exitUsage = 2

// brokerFinalRefusals are the codes the secrets broker refuses a request with that it calls final
// (packages/envoy/internal/cipher/api, handlers_requests.go): a profile its policy refuses, a
// secret it does not know, and a source it serves only as profiles. `agent-secrets` prints the code
// after its message, as it prints brokerRequestPending, and exits exitRefused. Each is fixed in the
// broker's profiles file or the deployment's configuration, never by a later run.
var brokerFinalRefusals = []string{"(PROFILE_REFUSED)", "(UNKNOWN_SECRET)", "(SERVED_ONLY_AS_PROFILES)"}

// brokerRateLimit is the end of the secrets broker's refusal of a token request GitHub answered
// with its rate limit (packages/envoy/internal/cipher/secrets, mintStatusError), with the seconds
// it counts before the next request. A broker built before it named the wait says `a rate limit`
// alone (brokerRateLimitWait).
var brokerRateLimit = regexp.MustCompile(`a rate limit; retry after (\d+)s`)

// brokerRateLimitLongest is the longest wait brokerRateLimitWait takes from the broker's words:
// the hour of GitHub's primary rate limit, the longest GitHub asks for.
const brokerRateLimitLongest = time.Hour

// brokerRateLimitWait is the wait message, a failed run's stderr, names for GitHub's rate limit
// (brokerRateLimit), at most brokerRateLimitLongest; a minute, the wait GitHub asks for where it
// names none, where message says `a rate limit` with no wait; and zero where it names no rate
// limit.
func brokerRateLimitWait(message string) time.Duration {
	if match := brokerRateLimit.FindStringSubmatch(message); match != nil {
		if seconds, err := strconv.ParseInt(match[1], 10, 64); err == nil {
			return time.Duration(min(seconds, int64(brokerRateLimitLongest/time.Second))) * time.Second
		}
	}
	if strings.Contains(message, "a rate limit") {
		return time.Minute
	}
	return 0
}

var ErrCommandPending = errors.New("token_command is still running")

var ErrApprovalPending = errors.New("the secrets broker's request waits on a person's approval")

type approvalPending struct{ err error }

func (e approvalPending) Error() string        { return e.err.Error() }
func (e approvalPending) Unwrap() error        { return e.err }
func (e approvalPending) Is(target error) bool { return target == ErrApprovalPending }

// commandFailed is a failed token command other than a pending approval, a denial, a usage error
// or one of the broker's final refusals. Only exitRefused can name an owner refusal or carry a
// Retry-After from the broker. Other failures can be the broker being out of reach; a launch
// waits rather than spending its budget (LaunchFailure).
type commandFailed struct {
	err          error
	retryAfter   time.Duration
	ownerRefusal string
}

func (e *commandFailed) Error() string { return e.err.Error() }
func (e *commandFailed) Unwrap() error { return e.err }

// brokerRefused is a token_command run the secrets broker refused with a code it calls final
// (brokerFinalRefusals). A launch holds on it, as on GitHub's refusal of an installation
// (LaunchFailure), with the broker's refusal on the claim for the person who fixes it.
type brokerRefused struct{ err error }

func (e *brokerRefused) Error() string { return e.err.Error() }
func (e *brokerRefused) Unwrap() error { return e.err }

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
		if end.ExitedWith(exitDenied) || end.ExitedWith(exitUsage) {
			return nil, failed
		}
		if !end.ExitedWith(exitRefused) {
			return nil, &commandFailed{err: failed}
		}
		if slices.ContainsFunc(brokerFinalRefusals, func(code string) bool { return strings.Contains(message, code) }) {
			return nil, &brokerRefused{err: failed}
		}
		outcome := &commandFailed{err: failed, retryAfter: brokerRateLimitWait(message)}
		for _, marker := range [...]string{brokerNoInstallation, brokerNarrowingRefused, brokerTargetRefused} {
			if strings.Contains(message, marker) {
				outcome.ownerRefusal = marker
				break
			}
		}
		return nil, outcome
	}
	read := m.now()
	installations, err := parseRelease(stdout.buf.Bytes(), field, read)
	if err != nil {
		return nil, err
	}
	for _, released := range installations {
		m.register(released.token, released.id)
	}
	if m.released != nil && len(installations) > 0 {
		releases := make([]Release, 0, len(installations))
		for _, released := range installations {
			releases = append(releases, Release{AppID: strings.TrimSpace(app.AppID), Installation: released.id, Account: released.owner, At: read})
		}
		m.released(ctx, releases)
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
		var failed *commandFailed
		if !errors.As(err, &failed) {
			return Lease{}, err
		}
		switch failed.ownerRefusal {
		case brokerNoInstallation:
			return Lease{}, fmt.Errorf("%w: %w", notInstalled, err)
		case brokerNarrowingRefused:
			return Lease{}, fmt.Errorf("%w: the %s App's %s released no token for %s: %w",
				ErrNarrowingRefused, role, m.tokenCommandField(role), owner, err)
		case brokerTargetRefused:
			m.mu.Lock()
			known, recorded := m.installations[m.entryRole(role)]
			_, listed := known[strings.ToLower(owner)]
			m.mu.Unlock()
			if recorded && !listed {
				return Lease{}, fmt.Errorf("%w: %w", notInstalled, err)
			}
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

const TokenIdentityCaller = "token_identity"

func (m *Manager) tokenIdentity(ctx context.Context, role AppRole, appID, token string) (GitIdentity, error) {
	ctx = githubrate.WithCaller(ctx, TokenIdentityCaller)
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
		Errors githubrest.GraphQLErrors `json:"errors"`
	}
	decoded := json.Unmarshal(body, &answer)
	// GitHub answers a query its rate limit refused 200, with the limit in the answer's errors
	// and its headers, which is GitHub's trouble and no answer about the token. The answer is the
	// AnswerError's field, as every answer of this package's errors is.
	if limited := githubrest.GraphQLRateLimit(answer.Errors, response.Header, githubrest.PathUnder(m.baseURL, response.Request.URL)); decoded == nil && limited != nil {
		return "", &TransientError{Err: &AnswerError{Err: fmt.Errorf("read %s: GitHub answered its rate limit: %s", what, limited.Body), Answer: limited}}
	}
	if decoded != nil || answer.Data.Viewer.Login == "" {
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
