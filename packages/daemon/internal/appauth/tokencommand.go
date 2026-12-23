package appauth

// Token mode: an App configured with github_apps.<role>.token_command, for a deployment whose App
// keys only a secrets broker holds. The Manager holds no key and signs no JWT for such an App: it
// runs the command, with `sh -c`, whenever it needs a lease (Token's refreshWindow governs when, as
// in key mode), and reads from its stdout the release the secrets broker's `agent-secrets
// <PROFILE> -- <cmd>` puts in <cmd>'s environment for a profile whose value is installations:
//
//	{"installations":{"<account login>":{"installation_id":<int>,"token":"ghs_…","expires_at":"<RFC3339>"}}}
//
// one entry per installation of the App the release covers. The command's environment names the
// owner, whether the daemon needs read-only permissions, and the role whose lease it is.
// It names no repository, so the release reaches the owner's whole installation.
// A token holds what its profile names, cut by the broker to what the installation grants.
//
// No token reaches a log or an error: the command's stdout is never quoted, and its stderr, which
// `agent-secrets` uses for the names and the request it waits on, goes to the daemon's stderr and
// into a failure's message.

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
	// TokenCommandOwner names, in a token_command's environment, the account whose installation
	// token the daemon wants, empty for every installation the command may release.
	TokenCommandOwner = "LEGION_GITHUB_OWNER"
	// TokenCommandReadOnly is "1" in a token_command's environment when the daemon wants a
	// read-only token (ReadToken), and empty otherwise.
	TokenCommandReadOnly = "LEGION_GITHUB_READ_ONLY"
	// TokenCommandRole names, in a token_command's environment, the role whose lease the daemon
	// wants (LeaseRoleFor): a role of Legion's by its name, and a role an issue's plan defines as
	// implementer or architect by its type. It is empty for a call that is
	// no role's: a read lease (ReadToken), the release of every installation (InstalledOwners,
	// AppLogin) and a write lease the daemon asks for itself (Token without leaseRoleOf).
	TokenCommandRole = "LEGION_GITHUB_ROLE"
)

// tokenCommandNamespace is the namespace the daemon reserves for its token command.
// execTokenCommand drops every inherited variable in that namespace before setting its own.
const tokenCommandNamespace = "LEGION_GITHUB_"

// leaseRoleKey is the context key of the role whose lease a Token call is for (withLeaseRole).
type leaseRoleKey struct{}

// withLeaseRole is ctx carrying role, the role a role's bundle mints its leases for
// (LeaseRoleFor), which Token tells a token_command (TokenCommandRole). It travels in the context
// rather than through Tokens, since a role's bundle is the one caller that names a role, and every
// other caller and every token source but the Manager has nothing to do with it.
func withLeaseRole(ctx context.Context, role string) context.Context {
	if role == "" {
		return ctx
	}
	return context.WithValue(ctx, leaseRoleKey{}, role)
}

// leaseRoleOf is the role ctx carries (withLeaseRole), "" for a call that is no role's.
func leaseRoleOf(ctx context.Context) string {
	role, _ := ctx.Value(leaseRoleKey{}).(string)
	return role
}

// leaseRoleNamer is a token source whose leases of an App differ by the role they are for: the
// Manager, for an App in token mode (namesRole). A role's bundle asks it whether to choose the
// role a lease tells (RoleApps.lease) and keys a walk's memo by that role too (Bundles), so no two
// roles share a bundle there. A source that is not one, a test's fake among them, mints the same
// lease for every role of an App.
type leaseRoleNamer interface {
	namesRole(app AppRole) bool
}

// namesRole reports whether app's leases tell their role: an App on token_command, whose command
// chooses what a role's release holds. An App the Manager holds a key for mints a role's lease
// from the App role's permissions alone (writePermissions).
func (m *Manager) namesRole(app AppRole) bool {
	configured, err := m.app(app)
	return err == nil && configured.TokenCommand != ""
}

// leaseRoleNames is source's namesRole, or nil for a source whose leases name no role.
func leaseRoleNames(source Tokens) func(AppRole) bool {
	if namer, ok := source.(leaseRoleNamer); ok {
		return namer.namesRole
	}
	return nil
}

// releaseLimit bounds what a token_command may print: a release of a few installations is a few
// kilobytes.
const releaseLimit = 1 << 20

// tokenCommandLimit bounds one run of a token_command. A run is not its caller's: a caller whose
// own deadline ends first returns ErrCommandPending while the run goes on, and the next caller
// asking the same thing joins it, so a grant that waits on a person's approval is one request,
// never killed and asked again. `agent-secrets` waits 30 minutes for a decision by default, then
// exits 75; the limit leaves it that.
var tokenCommandLimit = 35 * time.Minute

// exitPending is `agent-secrets`' exit status for a request still waiting on a person's approval
// when its wait ended: no answer about the App, so a later run may pass.
const exitPending = 75

// The broker refuses an overlapping pending request of the same session if it cannot join.
// An exit of exitRefused with this code or the enrollment cap below gives no answer about
// the App. A later run can succeed.
const brokerRequestPending = "(REQUEST_PENDING)"

// The shared enrollment can be full even though this session has no pending request of its own.
const brokerPendingRequestLimit = "(PENDING_REQUEST_LIMIT)"

// exitRefused is `agent-secrets`' exit status for a refusal its message names.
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

// ErrCommandPending is a token_command still running when its caller's deadline ended, wrapped in
// a TransientError: most often a grant that waits on a person's approval. The run goes on, and the
// caller's next attempt joins it.
var ErrCommandPending = errors.New("token_command is still running")

// ErrApprovalPending means a token_command is waiting for a broker approval or that the
// enrollment has no room for another pending request. Its TransientError carries the command's
// own failure, which reads as this error too (approvalPending).
var ErrApprovalPending = errors.New("the secrets broker's request waits on a person's approval")

// approvalPending is a token_command's failure that ErrApprovalPending names, with the failure's
// own text.
type approvalPending struct{ err error }

func (e approvalPending) Error() string        { return e.err.Error() }
func (e approvalPending) Unwrap() error        { return e.err }
func (e approvalPending) Is(target error) bool { return target == ErrApprovalPending }

// commandFailed is a token_command run that ended in a failure whose stderr no rule of this package
// reads as an answer: not the broker's request waiting on a person (approvalPending), not a request
// denied (exitDenied) nor a usage error (exitUsage), not a code the broker calls final
// (brokerRefused), and, once mintFromCommand has read it, not the broker's refusal of an owner or a
// profile either. Its exit status and its stderr are the command's own, and nothing in them tells a
// refusal from a broker out of reach, so a launch reads it as trouble a later run may not meet
// (LaunchFailure): the claim waits rather than spending its launch budget. retryAfter is
// the wait GitHub's rate limit asked the broker for, where the broker's refusal names one
// (brokerRateLimitWait).
type commandFailed struct {
	err        error
	retryAfter time.Duration
}

func (e *commandFailed) Error() string { return e.err.Error() }
func (e *commandFailed) Unwrap() error { return e.err }

// brokerRefused is a token_command run the secrets broker refused with a code it calls final
// (brokerFinalRefusals). A launch holds on it, as on GitHub's refusal of an installation
// (LaunchFailure), with the broker's refusal on the claim for the person who fixes it.
type brokerRefused struct{ err error }

func (e *brokerRefused) Error() string { return e.err.Error() }
func (e *brokerRefused) Unwrap() error { return e.err }

// Pending reports a token_command's grant that waits rather than an answer of GitHub's: the
// command still running past its caller's deadline (ErrCommandPending), or the broker's request
// waiting on a person (ErrApprovalPending). Each is a TransientError, since a later run may
// pass, but it is about one owner's grant at the broker, never GitHub's rate limit or its own
// trouble, so a caller that holds every owner's GitHub calls on GitHub's trouble holds none on it
// (internal/daemon's reviewAppClient).
func Pending(err error) bool {
	return errors.Is(err, ErrCommandPending) || errors.Is(err, ErrApprovalPending)
}

// releasedInstallation is one installation of a token_command's release: the account, the
// installation's id, its token and the token's expiry.
type releasedInstallation struct {
	owner     string
	id        string
	token     string
	expiresAt time.Time
}

// commandRun is one run of a token_command, which every caller asking for the same owner,
// repositories, read-only flag and role while it runs shares.
type commandRun struct {
	done          chan struct{}
	installations map[string]releasedInstallation
	err           error
}

// tokenCommandField is the configuration key of the token_command role runs (entryRole), the name
// its failures carry.
func (m *Manager) tokenCommandField(role AppRole) string {
	return "github_apps." + string(m.entryRole(role)) + ".token_command"
}

// runTokenCommand returns the release of app's token_command for the request's owner ("" for
// every installation) and read, keyed by lowercased account login. A release of every
// installation records its accounts as the role's installations (recordOwners), the set a
// narrowed run that fails is read against. Every read of a token_command goes through it
// (mintFromCommand, anyInstallation, readInstalledOwners), and these are the rules of its run.
//
// The run belongs to no caller: it runs on the Manager's own context, bounded by
// tokenCommandLimit, and every caller of the same scope joins it while it runs, so a caller that
// leaves ends neither the run nor the wait of a caller that joined it. The run is keyed by the
// request's own scope (leaseScope), the key its lease is cached under: a read-only run must never
// answer a caller that asked for a write token, and one encoding of a scope serves both.
//
// A caller whose ctx ends before the run does is answered ErrCommandPending in a TransientError,
// which wraps ctx's error too, while the command goes on, so a caller that tells its own
// context's end by that error reads it as such. The error names the owner, or every installation
// where the owner is "". The boot's key proof reads that answer as pending and spends no attempt
// on it (internal/daemon's appAttempt), so a grant that waits on a person's approval holds the
// boot without ending it.
//
// A run that finishes with no caller waiting is kept for finishedRunKeep, so a caller's next
// attempt gets the release of the run its earlier attempt started, and a grant a person approved
// is not asked for again. A caller that gets a finished run's result forgets the run (forgetRun),
// so the next caller of the scope joins another run in flight or runs the command again.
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
			// A caller whose deadline ended may come back after the run finished: keep the result
			// for finishedRunKeep, or until a caller reads it, so that caller gets it and the
			// command is not run again.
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

// finishedRunKeep is how long a finished token_command run's result waits for a caller whose own
// deadline ended before the run did: longer than the boot's longest wait between attempts
// (the production App-call retry's Max, 30 s; internal/daemon's productionAppCalls), far shorter than a released token's life.
var finishedRunKeep = 2 * time.Minute

// forgetRun drops run from the shared runs if it is still key's run.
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

// recordOwners holds the accounts and ids of a whole release as the App's current installations.
func (m *Manager) recordOwners(role AppRole, installations map[string]releasedInstallation) {
	owners := make(map[string]string, len(installations))
	for owner, installation := range installations {
		owners[owner] = installation.id
	}
	m.holdInstallations(role, owners)
}

// execTokenCommand runs app's token_command for the request's owner, permissions and role.
// A pending broker request is transient. Its stderr reaches the daemon with GitHub tokens redacted.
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
	// Every variable of the daemon's namespace it inherited is dropped (tokenCommandNamespace),
	// and its own three are set, empty where the daemon asks nothing by them.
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
		if end.ExitedWith(exitRefused) && slices.ContainsFunc(brokerFinalRefusals, func(code string) bool { return strings.Contains(stderr.String(), code) }) {
			return nil, &brokerRefused{err: failed}
		}
		retryAfter := time.Duration(0)
		if end.ExitedWith(exitRefused) {
			retryAfter = brokerRateLimitWait(stderr.String())
		}
		return nil, &commandFailed{err: failed, retryAfter: retryAfter}
	}
	read := m.now()
	installations, err := parseRelease(stdout.buf.Bytes(), field, read)
	if err != nil {
		return nil, err
	}
	// Every token of the release is an installation token the release names the installation
	// of, whichever of them a caller goes on to use (Options.Counter).
	for _, released := range installations {
		m.register(released.token, released.id)
	}
	// And every installation it names is one the daemon's github_rate messages read as this
	// App's (Options.Released).
	if m.released != nil && len(installations) > 0 {
		releases := make([]Release, 0, len(installations))
		for _, released := range installations {
			releases = append(releases, Release{AppID: strings.TrimSpace(app.AppID), Installation: released.id, Account: released.owner, At: read})
		}
		m.released(ctx, releases)
	}
	return installations, nil
}

// boundedBuffer keeps at most limit bytes of a command's stdout; the first write past it marks the
// output overflowed and calls overflow, which ends the command, so no broken command fills the
// daemon's memory.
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

// tokenPattern matches the GitHub token forms (installation, OAuth, user-to-server, refresh,
// personal, fine-grained personal), which a command's stderr may carry and no log or error may.
var tokenPattern = regexp.MustCompile(`(gh[opsur]_[A-Za-z0-9]{16,}|github_pat_[A-Za-z0-9_]{16,})`)

// redactingLines writes each whole line of a command's stderr to out, and to keep for the failure's
// message, with every GitHub token in it replaced, so `agent-secrets`' line naming a pending request
// reaches the daemon's log as it is written while a token never does; flush writes a last line with
// no newline. Past limit bytes in all it marks the stream overflowed, calls overflow, which ends the
// command, and relays nothing more.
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

// loginPattern is a GitHub account login, ghrepo's ownerName: what a release may name an
// installation by, and the only owner text a refusal of a release quotes. It is a letter or digit
// and then up to 38 letters, digits, hyphens and underscores. An underscore is admitted because a
// managed user's login ends in `_<shortcode>` (`mona-cat_octo`), and the broker releases such an
// account's installation like any other: a rule here narrower than ghrepo's refused the whole
// release, so no owner of it was minted for. The 39 characters are GitHub's own bound, which no
// login exceeds.
var loginPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}$`)

// parseRelease reads a token_command's stdout as the broker's release. Every refusal names the
// field and the account and never quotes the output, which holds tokens.
func parseRelease(output []byte, field string, now time.Time) (map[string]releasedInstallation, error) {
	var release struct {
		Installations map[string]struct {
			InstallationID json.RawMessage `json:"installation_id"`
			Token          string          `json:"token"`
			ExpiresAt      string          `json:"expires_at"`
		} `json:"installations"`
	}
	// encoding/json's syntax errors quote the offending input, which holds tokens: the error is
	// dropped and named.
	if json.Unmarshal(bytes.TrimSpace(output), &release) != nil || release.Installations == nil {
		return nil, fmt.Errorf(`%s printed no release (want {"installations":{"<account>":{"installation_id":…,"token":…,"expires_at":…}}})`, field)
	}
	installations := make(map[string]releasedInstallation, len(release.Installations))
	for owner, entry := range release.Installations {
		// Every refusal after this one quotes the key, and a token's text is what no error may
		// carry, so a key holding a token form tokenPattern names is refused here, unquoted. A
		// real token is 40 characters or more and already fails loginPattern's 39; this closes
		// the shorter text spelled as one, which the underscore a login holds would otherwise let
		// through. A login that merely opens like a token (`ghs_acme`) holds no token form and is
		// read.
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

// brokerNoInstallation is the secrets broker's refusal of a release for an account the App has no
// installation on (packages/envoy/internal/cipher/secrets/githubapp.go, GitHubApp.Mint), which
// `agent-secrets` prints on stderr and runTokenCommand's error carries.
const brokerNoInstallation = "has no installation on"

// brokerNarrowingRefused is the secrets broker's refusal of a profile it cannot serve for the
// owner (packages/envoy/internal/cipher/secrets/minterr.go, ErrMintNarrowingRefused), carried the
// same way: the profile's permissions, cut to what the installation holds, leave none but
// metadata (ErrMintEmptyCut), or GitHub answered its token request 422, which a repository the
// targets name that the installation does not hold draws as well as a permission. Either is the
// key mode's ErrNarrowingRefused by another road. The broker's text never quotes GitHub's own and
// never a token.
const brokerNarrowingRefused = "the narrowing cannot be served"

// brokerTargetRefused is the broker's refusal of a target outside a profile's scope.
const brokerTargetRefused = "(TARGET_REFUSED)"

// mintFromCommand is mint in token mode: the command's release for the request's owner, of the
// read profile where it is the read token, and the token checked to be the configured App's on
// every release (tokenIdentity, since a later release could carry another App's token). A
// release without owner's installation is ErrNotInstalled, and so is a run that failed with the
// broker's refusal for an account with no installation, or with its refusal of a target outside
// the profile's scope (brokerTargetRefused) for an owner the last release of every installation
// did not name, such as an account outside the profile: no second, wider release is asked for to
// decide it, so a read-only request never mints a write token.
//
// A run the broker refused for the profile's scope itself (brokerNarrowingRefused), or for a
// target outside it (brokerTargetRefused) on an owner the last release of every installation did
// not leave out, is ErrNarrowingRefused, the refusal a key-mode exchange answers a 422 with, and a
// caller that can act on that reads it the same way in either mode (ErrNarrowingRefused): a gh
// bundle leaves that one directory out (leaveOutReason). Every other failed run is answered as it
// failed, whatever that release named: a broker out of reach, GitHub's rate limit or a request
// denied says nothing about whether the App is installed on the owner.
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
		case strings.Contains(err.Error(), brokerTargetRefused):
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

// anyInstallation takes a token to identify the App at boot only when no App operations
// endpoint is configured. No particular owner is needed for that check.
//
// It is the one release the daemon asks for that names no owner, and it is the write profile's:
// the run is told no owner and no read-only flag. The release is what lists the installations
// themselves, and the login it is read for is read before any owner of the project is known. What
// it is used for is read-only: the GraphQL viewer read that names the App's bot login and the GET
// /apps/<slug> that checks the App's id (tokenIdentity), and the token is never cached as a lease
// nor handed to a role.
//
// It asks for the scope InstalledOwners reads in token mode (mintRequest{role: role}), so the two
// share what runTokenCommand shares and keeps of a run: a login read joins a run in flight that
// an installation read started, or takes a finished run kept for finishedRunKeep and forgets it,
// as every caller that takes a run does, so the next installation read of the role does not get
// that release but joins another run in flight or runs the command again. At the boot the logins
// read runs before the key proof (internal/daemon's openWorkflow) and passes only once it has
// taken a run's release for each role, so the key proof never takes a release the logins read
// was answered with: its first read of each role joins a run in flight or runs the command again.
// The installation AppLogin took stays its own (loginRelease), never the shared run's.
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

// loginRelease is the installation role's AppLogin reads the App's login under in token mode:
// the one an earlier AppLogin of the role took and kept (loginReleases), while more than
// refreshWindow of it is left, as a lease is served; else one of a release the command gives now
// (anyInstallation), which it keeps. Each run of the command asks the secrets broker for a
// release, which may wait on a person's approval of a grant, so a login read that failed after
// it took its release (GitHub's trouble on the viewer read, its attempt's bound) reads again
// under the same token rather than run the command a second time. A kept installation that has
// come within refreshWindow of its expiry, as one can across the start's waits for GitHub's rate
// limit, is replaced by a new release: the command runs again.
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

// forgetLoginRelease drops the installation role's AppLogin kept, once the App's login is read
// under it.
func (m *Manager) forgetLoginRelease(role AppRole) {
	m.mu.Lock()
	delete(m.loginReleases, role)
	m.mu.Unlock()
}

// TokenIdentityCaller is the caller kind of tokenIdentity's reads (githubrate.WithCaller), which
// the daemon's rate reading and its github_rate messages count token mode's checks of a released
// token by.
const TokenIdentityCaller = "token_identity"

// tokenIdentity is the bot identity of the App whose installation token token is, with no JWT:
// verifyTokenApp checks the token is appID's App's and names its bot login, run for every token,
// and GET /users/<login> gives the bot user's id for its noreply email, read once per App. Its
// three reads, the GraphQL viewer among them, are counted as TokenIdentityCaller's.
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

// verifyTokenApp returns the bot login token acts as, refusing a token that is not the App appID's:
// GraphQL's viewer names the bot login, `<slug>[bot]`, and GET /apps/<slug> must answer appID, so a
// command that releases another App's token is refused rather than acted as.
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

// viewerLogin is the login GitHub's GraphQL viewer answers for token.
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

// checkAppID reads GET /apps/<slug> and refuses an App whose id is not appID.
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

// installedFromCommand is InstalledOn in token mode: the App is installed on repo when the release
// for repo's owner names an installation whose repositories (GET /installation/repositories, every
// page) include repo. GET /repos/{owner}/{repo} would not do: an installation token reads any
// public repository, installed or not. A cached lease GitHub answers 401 (an App uninstalled while
// its token lived) is dropped and minted once again, so an uninstall reads as not installed rather
// than an error until the lease expires.
func (m *Manager) installedFromCommand(ctx context.Context, role AppRole, repo ghrepo.Repository) (bool, error) {
	for attempt := 0; ; attempt++ {
		installed, refused, err := m.listInstallation(ctx, role, repo)
		if !refused || attempt > 0 {
			return installed, err
		}
		m.Forget(role, repo.Owner())
	}
}

// listInstallation reads whether repo is among the repositories of its owner's installation.
// It uses the owner's installation-wide read lease; refused reports a 401.
//
// The read is that answer's one source, so it drops whatever the Manager remembers of that
// scope's refusal first (forgetNarrowingRefusal) and mints: a repository's preparation makes the
// check precisely when an operator may have changed something — the App's installation above all
// — and a refusal served from the five minutes one is remembered for would fail the check for an
// account the App was just installed on (lease, narrowingRefusalWindow). A refusal the mint itself
// meets is remembered as any mint's is: it is GitHub's answer of this moment, which the next
// preparation's check drops again as this one did.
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

// tokenHeaders sets an installation token's headers on request.
func tokenHeaders(request *http.Request, token string) {
	request.Header.Set("Authorization", "token "+token)
	request.Header.Set("Accept", "application/vnd.github+json")
	request.Header.Set("User-Agent", "legion-daemon")
}
