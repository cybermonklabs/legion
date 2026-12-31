package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/leasetime"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/googleidentity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

const (
	renewalLockFile    = "lock"
	renewalUsedFile    = "used"
	renewalPendingDir  = "pending"
	renewalLogFile     = "renewer.log"
	renewalRenewersDir = "renewers"
)

const renewalLogLimit = 256 << 10

const renewerPoll = 30 * time.Second

const renewerStageVar = "AGENT_SECRETS_SIGNIN_RENEWER_STAGE"
const renewerLineageVar = "AGENT_SECRETS_SIGNIN_RENEWER_LINEAGE"

const renewerStageDetach = "detach"

const renewalName = "the sign-in's renewal directory in " + cipherclient.SignInStoreName

const signInRenewFlag = "renew this machine's sign-in enrollment while it is in use; the commands that sign as the sign-in start this themselves"

var errRenewerSelectionChanged = errors.New("the selected sign-in changed before renewal")

type renewerKeep int

const (
	renewerDrops renewerKeep = iota
	renewerKeepsValue
	renewerKeepsPath
	renewerKeepsPathList
)

var renewerEnvironment = map[string]renewerKeep{
	"HOME": renewerKeepsPath, "USER": renewerKeepsValue, "LOGNAME": renewerKeepsValue,
	"PATH": renewerKeepsValue, "TMPDIR": renewerKeepsPath, "TZ": renewerKeepsValue,
	"XDG_CONFIG_HOME": renewerKeepsPath, "XDG_STATE_HOME": renewerKeepsPath, "XDG_RUNTIME_DIR": renewerKeepsPath,
	"SSL_CERT_FILE": renewerKeepsPath, "SSL_CERT_DIR": renewerKeepsPathList,
	"HTTPS_PROXY": renewerKeepsValue, "https_proxy": renewerKeepsValue, "HTTP_PROXY": renewerKeepsValue,
	"http_proxy": renewerKeepsValue, "NO_PROXY": renewerKeepsValue, "no_proxy": renewerKeepsValue,
	"ALL_PROXY": renewerKeepsValue, "all_proxy": renewerKeepsValue,
	"GOOGLE_APPLICATION_CREDENTIALS": renewerKeepsPath, googleidentity.MetadataHostVar: renewerKeepsValue,
}

var renewerPathSuffixes = []string{"_FILE", "_DIR", "_SOCK"}

func renewerKeepOf(name string) renewerKeep {
	if keep, listed := renewerEnvironment[name]; listed {
		return keep
	}
	if name == cipherclient.PersonVar || name == renewerStageVar || !strings.HasPrefix(name, "AGENT_SECRETS_") {
		return renewerDrops
	}
	for _, suffix := range renewerPathSuffixes {
		if strings.HasSuffix(name, suffix) {
			return renewerKeepsPath
		}
	}
	return renewerKeepsValue
}

type keptSignIn struct {
	person, record, dir string
	lineage             string
	broker              cipheraddr.Address
}

func renewalFor(store cipherclient.SignInStore, record cipherclient.SignInRecord, broker cipheraddr.Address) keptSignIn {
	lineage := record.Binding().Lineage
	owner := identityDigest(broker.Raw() + "\x00" + lineage)
	return keptSignIn{
		person: record.Person, record: store.PathOf(record),
		dir: filepath.Join(store.RenewalDir(record.Person), owner), lineage: lineage, broker: broker,
	}
}

func (r keptSignIn) read(store cipherclient.SignInStore) (cipherclient.SignInRecord, error) {
	record, err := store.Read(r.record)
	if err != nil {
		return cipherclient.SignInRecord{}, err
	}
	if r.lineage != "" && record.Binding().Lineage != r.lineage {
		return cipherclient.SignInRecord{}, errRenewerSelectionChanged
	}
	return record, nil
}

func (r keptSignIn) path(name string) string { return filepath.Join(r.dir, name) }

func signerRenewal(signer Signer) *keptSignIn {
	signIn, ok := signer.(*fileSigner)
	if !ok || !renewalSupported {
		return nil
	}
	return signIn.renewal
}

func signInPerson(signer Signer) (string, bool) {
	if r := signerRenewal(signer); r != nil {
		return r.person, true
	}
	return "", false
}

func keepSignIn(r keptSignIn) error {
	if !renewalSupported {
		return nil
	}
	if err := r.prepare(); err != nil {
		return err
	}
	now := time.Now()
	if err := os.Chtimes(r.path(renewalUsedFile), now, now); err != nil {
		return fmt.Errorf("record this use in %s: %w", renewalName, redact.File(err))
	}
	return r.ensureRenewer()
}

func keepPending(signer Signer, requestID string, stderr io.Writer) {
	renewal := signerRenewal(signer)
	if renewal == nil {
		return
	}
	if err := renewal.notePending(requestID); err != nil {
		fmt.Fprintf(stderr, "agent-secrets: %s\n", notKept(renewal.person, err))
	}
}

func watchRenewer(signer Signer) (stop func()) {
	renewal := signerRenewal(signer)
	if renewal == nil {
		return func() {}
	}
	done, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		tick := time.NewTicker(renewerWatch)
		defer tick.Stop()
		for {
			select {
			case <-done:
				return
			case <-tick.C:
				err := renewal.ensureRenewer()
				if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errRenewerSelectionChanged) {
					return
				}
			}
		}
	}()
	return func() {
		close(done)
		<-ended
	}
}

const renewerWatch = time.Second

func notKept(person string, err error) string {
	return fmt.Sprintf("%s's sign-in enrollment is not kept renewed (%v), so its grants and its requests waiting for a person end when its lease lapses", person, err)
}

func (r keptSignIn) notePending(requestID string) error {
	if err := pathID("a request id", requestID); err != nil {
		return err
	}
	if requestID == "" || requestID == "." || requestID == ".." || filepath.Base(requestID) != requestID {
		return errors.New("the broker's request id is not a single path element (not printed)")
	}
	if err := r.prepare(); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(r.dir, renewalPendingDir, requestID), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("record the pending request in %s: %w", renewalName, redact.File(err))
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("record the pending request in %s: %w", renewalName, redact.File(err))
	}
	return r.ensureRenewer()
}

func (r keptSignIn) prepare() error {
	if r.lineage != "" {
		if _, err := r.read(cipherclient.SignIns(homeGetenv)); err != nil {
			return err
		}
	}
	for _, dir := range []string{r.dir, r.path(renewalPendingDir), r.path(renewalRenewersDir)} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("make %s: %w", renewalName, redact.File(err))
		}
	}
	f, err := os.OpenFile(r.path(renewalUsedFile), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("make %s: %w", renewalName, redact.File(err))
	}
	return f.Close()
}

func (r keptSignIn) refused() string {
	raw, err := os.ReadFile(r.path(renewalLockFile))
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(raw))
}

func (r keptSignIn) recordRefused(enrollmentID string) {
	f, err := os.OpenFile(r.path(renewalLockFile), os.O_WRONLY|os.O_TRUNC, 0)
	if err != nil {
		return
	}
	_, _ = f.WriteString(enrollmentID + "\n")
	_ = f.Close()
}

func (r keptSignIn) ensureRenewer() error {
	record, err := r.read(cipherclient.SignIns(homeGetenv))
	if err != nil {
		return err
	}
	if record.EnrollmentID != "" && record.EnrollmentID == r.refused() {
		return nil
	}
	release, held, err := tryRenewerLock(r.path(renewalLockFile), true)
	if err != nil {
		return fmt.Errorf("lock %s: %w", renewalName, redact.File(err))
	}
	if held {
		return nil
	}
	release()
	return launchRenewer(r)
}

var launchRenewer = keptSignIn.startRenewer

func (r keptSignIn) startRenewer() error {
	self, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find this program to start the renewer: %w", redact.File(err))
	}
	logPath := r.path(renewalLogFile)
	if info, err := os.Stat(logPath); err == nil && info.Size() > renewalLogLimit {
		_ = os.Truncate(logPath, 0)
	}
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		return fmt.Errorf("open the renewer's log in %s: %w", renewalName, redact.File(err))
	}
	defer log.Close()
	ctx, cancel := context.WithTimeout(context.Background(), renewerStartBound)
	defer cancel()
	cmd := firstStageCommand(ctx, self, os.Environ(), r.person)
	cmd.Env = append(cmd.Env, brokerURLVar+"="+r.broker.Raw(), renewerLineageVar+"="+r.lineage)
	cmd.Stdout, cmd.Stderr = log, log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("start the renewer: %w", err)
	}
	return nil
}

const renewerStartBound = 10 * time.Second

func firstStageCommand(ctx context.Context, self string, environ []string, person string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, self, "renew", "--sign-in")
	cmd.Env = append(renewerEnv(environ, person, ""), renewerStageVar+"="+renewerStageDetach)
	return cmd
}

func renewerCommand(self string, environ []string, person, dir string) *exec.Cmd {
	cmd := exec.Command(self, "renew", "--sign-in")
	cmd.Env = renewerEnv(environ, person, dir)
	cmd.Dir = "/"
	return cmd
}

func renewerEnv(environ []string, person, dir string) []string {
	kept := make([]string, 0, len(renewerEnvironment)+8)
	for _, variable := range environ {
		name, value, _ := strings.Cut(variable, "=")
		if keep := renewerKeepOf(name); keep != renewerDrops {
			kept = append(kept, name+"="+absoluteIn(dir, keep, value))
		}
	}
	return append(kept, cipherclient.PersonVar+"="+person)
}

func absoluteIn(dir string, keep renewerKeep, value string) string {
	if dir == "" || value == "" {
		return value
	}
	switch keep {
	case renewerKeepsPathList:
		entries := filepath.SplitList(value)
		for i, entry := range entries {
			if entry != "" && !filepath.IsAbs(entry) {
				entries[i] = filepath.Join(dir, entry)
			}
		}
		return strings.Join(entries, string(filepath.ListSeparator))
	case renewerKeepsPath:
		if !filepath.IsAbs(value) {
			return filepath.Join(dir, value)
		}
	}
	return value
}

func cmdRenewSignIn(stderr io.Writer) int {
	const prefix = "agent-secrets renew --sign-in"
	if !renewalSupported {
		fmt.Fprintf(stderr, "%s: this platform has no flock, which keeps one renewer for each login and broker\n", prefix)
		return 1
	}
	if os.Getenv(renewerStageVar) == renewerStageDetach {
		return startDetachedRenewer(stderr)
	}
	store := cipherclient.SignIns(homeGetenv)
	record, err := store.Choose(os.Getenv(cipherclient.PersonVar))
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		return 1
	}
	base := brokerBaseURL()
	if base.Empty() {
		fmt.Fprintf(stderr, "%s: %s is required: it names the secrets broker the sign-in's enrollment is renewed at\n", prefix, brokerURLVar)
		return exitUsageError
	}
	renewal := renewalFor(store, record, base)
	if selected := os.Getenv(renewerLineageVar); selected != "" && selected != renewal.lineage {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, errRenewerSelectionChanged)
		return 1
	}
	release, held, err := tryRenewerLock(renewal.path(renewalLockFile), false)
	switch {
	case errors.Is(err, fs.ErrNotExist), held:
		return 0
	case err != nil:
		fmt.Fprintf(stderr, "%s: lock %s: %v\n", prefix, renewalName, redact.File(err))
		return 1
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	renewer := &signInRenewer{renewal: renewal, store: store, broker: newClient(base), trade: tradeForRenewal(base),
		stderr: stderr, after: time.After, now: time.Now, bounds: clock.Real(), release: release}
	return runSignInRenewer(ctx, renewer)
}

func (r *signInRenewer) noteRenewer() func() {
	path := filepath.Join(r.renewal.path(renewalRenewersDir), strconv.Itoa(os.Getpid()))
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		r.logf("record this renewer in %s: %v", renewalName, redact.File(err))
		return func() {}
	}
	return func() { _ = os.Remove(path) }
}

func tradeForRenewal(base cipheraddr.Address) func(context.Context, cipherclient.SignInRecord, *ecdsa.PrivateKey) (time.Time, error) {
	return func(ctx context.Context, record cipherclient.SignInRecord, key *ecdsa.PrivateKey) (time.Time, error) {
		token, err := tradeSignIn(ctx, base, record, key)
		if err != nil {
			return time.Time{}, err
		}
		return token.CredentialExpiresAt, nil
	}
}

func startDetachedRenewer(stderr io.Writer) int {
	self, err := os.Executable()
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets renew --sign-in: find this program: %v\n", redact.File(err))
		return 1
	}
	cmd := detachedRenewerCommand(self)
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	detach(cmd)
	if err := cmd.Start(); err != nil {
		fmt.Fprintf(stderr, "agent-secrets renew --sign-in: start the renewer: %v\n", err)
		return 1
	}
	_ = cmd.Process.Release()
	return 0
}

func detachedRenewerCommand(self string) *exec.Cmd {
	dir, _ := os.Getwd()
	return renewerCommand(self, os.Environ(), os.Getenv(cipherclient.PersonVar), dir)
}

type signInRenewer struct {
	renewal keptSignIn
	store   cipherclient.SignInStore
	broker  *client
	trade   func(context.Context, cipherclient.SignInRecord, *ecdsa.PrivateKey) (time.Time, error)
	stderr  io.Writer
	after   func(time.Duration) <-chan time.Time
	now     func() time.Time
	bounds  clock.Clock
	release func()
}

const renewerBlindLimit = 30 * time.Minute

func blindLimit(lease time.Duration) time.Duration { return max(renewerBlindLimit, 2*lease) }

type renewalState struct {
	record    cipherclient.SignInRecord
	recordErr error
	used      time.Time
	pending   []string
}

func (s renewalState) enrollment() string {
	if s.recordErr != nil {
		return ""
	}
	return s.record.EnrollmentID
}

func (r *signInRenewer) state() renewalState {
	var s renewalState
	s.record, s.recordErr = r.renewal.read(r.store)
	if info, err := os.Stat(r.renewal.path(renewalUsedFile)); err == nil {
		s.used = info.ModTime()
	}
	if entries, err := os.ReadDir(r.renewal.path(renewalPendingDir)); err == nil {
		for _, entry := range entries {
			s.pending = append(s.pending, entry.Name())
		}
	}
	return s
}

func (s renewalState) movedOn(next renewalState) bool {
	if next.enrollment() != s.enrollment() || !next.used.Equal(s.used) {
		return true
	}
	for _, id := range next.pending {
		if !slices.Contains(s.pending, id) {
			return true
		}
	}
	return false
}

func (r *signInRenewer) logf(format string, args ...any) {
	fmt.Fprintf(r.stderr, "%s agent-secrets renew --sign-in: %s's sign-in: %s\n", r.now().UTC().Format(time.RFC3339), r.renewal.person, fmt.Sprintf(format, args...))
}

func (r *signInRenewer) stop(goOn func(next renewalState) bool) bool {
	r.release()
	r.release = func() {}
	if !goOn(r.state()) {
		return false
	}
	release, held, err := tryRenewerLock(r.renewal.path(renewalLockFile), false)
	if err != nil || held {
		return false
	}
	r.release = release
	return true
}

func (r *signInRenewer) end(decided renewalState, format string, args ...any) bool {
	if r.stop(decided.movedOn) {
		return true
	}
	r.logf(format, args...)
	return false
}

type renewalNeed int

const (
	stillNeeded renewalNeed = iota
	notNeeded
	cannotTell
)

func runSignInRenewer(ctx context.Context, r *signInRenewer) int {
	defer func() { r.release() }()
	defer r.noteRenewer()()
	var lease time.Duration
	var cred credentialKeep
	renewed, sure := r.now(), r.now()
cycle:
	for {
		decided := r.state()
		id := decided.enrollment()
		switch {
		case errors.Is(decided.recordErr, errRenewerSelectionChanged):
			r.logf("stopped: %v", decided.recordErr)
			return 1
		case errors.Is(decided.recordErr, fs.ErrNotExist):
			if !r.end(decided, "stopped: the sign-in is no longer on this machine") {
				return 0
			}
			continue
		case decided.recordErr != nil:
			if !r.end(decided, "stopped: %v", decided.recordErr) {
				return 1
			}
			continue
		case id == "":
			if !r.end(decided, "stopped: the sign-in holds no enrollment") {
				return 0
			}
			continue
		case id == r.renewal.refused():
			if !r.endRefused(id) {
				return exitRenewRefused
			}
			lease = 0
			continue
		}
		key, err := decided.record.Key()
		if err != nil {
			if !r.end(decided, "stopped: %v", err) {
				return 1
			}
			continue
		}
		signer := &fileSigner{key: key, enrollmentID: id}
		if lease > 0 {
			switch r.need(ctx, signer, decided, lease) {
			case stillNeeded:
				sure = r.now()
			case notNeeded:
				if !r.end(decided, "stopped: nothing has used it for %s, no request of enrollment %s waits for a person, and no grant of it that has an end is live", lease.Round(time.Second), id) {
					return 0
				}
				continue
			case cannotTell:
				if limit := blindLimit(lease); r.now().Sub(sure) >= limit {
					if !r.end(decided, "stopped: for %s no answer of the broker said whether anything needs enrollment %s", limit, id) {
						return 1
					}
					continue
				}
			}
		}
		backoff := leasetime.RenewBackoffInitial
		for {
			expires, err := r.broker.RenewEnrollment(ctx, signer, id, "")
			if err == nil {
				renewed = r.now()
				lease = max(expires.Sub(renewed), time.Second)
				break
			}
			if ctx.Err() != nil {
				return 0
			}
			var refused *apiError
			if errors.As(err, &refused) && refused.Permanent() {
				r.logf("enrollment %s permanently refused by %s: %s", id, brokerSource(r.broker.baseURL), refusalWords(refused))
				r.renewal.recordRefused(id)
				if !r.endRefused(id) {
					return exitRenewRefused
				}
				lease = 0
				continue cycle
			}
			if failing, limit := r.now().Sub(renewed), blindLimit(lease); failing >= limit {
				if !r.end(decided, "stopped: no renewal of enrollment %s got through for %s; the last failed: %v", id, failing.Round(time.Second), err) {
					return 1
				}
				continue cycle
			}
			r.logf("enrollment %s: %v; retrying in %s", id, err, backoff)
			if !r.sleep(ctx, backoff) {
				return 0
			}
			backoff = leasetime.NextBackoff(backoff)
			if r.state().enrollment() != id {
				continue cycle
			}
		}
		if cred.box != decided.record.Thumbprint {
			cred = credentialKeep{box: decided.record.Thumbprint}
		}
		if !cred.off && !r.now().Before(cred.next) {
			if _, err := r.renewal.read(r.store); err != nil {
				continue cycle
			}
			cred = r.keepCredential(ctx, decided.record, key, lease, cred)
		}
		if !r.sleep(ctx, cred.wait(r.now(), leasetime.RenewAfter(lease))) {
			return 0
		}
	}
}

type credentialKeep struct {
	box           string
	expires, next time.Time
	off           bool
}

func (c credentialKeep) wait(now time.Time, renewAfter time.Duration) time.Duration {
	if c.off || c.next.IsZero() {
		return renewAfter
	}
	return max(min(renewAfter, c.next.Sub(now)), time.Second)
}

func (r *signInRenewer) keepCredential(ctx context.Context, record cipherclient.SignInRecord, key *ecdsa.PrivateKey, lease time.Duration, c credentialKeep) credentialKeep {
	expires, err := r.trade(ctx, record, key)
	now := r.now()
	if err == nil && !expires.After(now) {
		err = noLiveExpiry(expires)
	}
	switch {
	case ctx.Err() != nil:
		return c
	case err == nil:
		c.expires, c.next = expires, now.Add(leasetime.RenewAfter(expires.Sub(now)))
		return c
	case errors.Is(err, errSignInUnrenewable):
		r.logf("this machine cannot trade the person's identity (%v), so enrollment %s ends once its sign-in credential expires", err, record.EnrollmentID)
		c.off = true
		return c
	case errors.Is(err, errNoLiveExpiry):
		r.logf("the trade of the person's identity got an answer no retry mends (%v), so this renewer trades no more and enrollment %s ends once its sign-in credential expires", err, record.EnrollmentID)
		c.off = true
		return c
	}
	retry := leasetime.RenewAfter(lease)
	if c.expires.After(now) {
		retry = min(retry, leasetime.RenewAfter(c.expires.Sub(now)))
	}
	c.next = now.Add(max(retry, leasetime.RenewBackoffMax))
	if c.expires.IsZero() {
		r.logf("the trade of the person's identity failed (%v); trying again in %s", err, c.next.Sub(now).Round(time.Second))
	} else {
		r.logf("the trade of the person's identity failed (%v); trying again in %s, before its sign-in credential expires at %s",
			err, c.next.Sub(now).Round(time.Second), c.expires.UTC().Format(time.RFC3339))
	}
	return c
}

var errNoLiveExpiry = errors.New("the broker's answer names no expiry of the sign-in credential still to come")

func noLiveExpiry(expires time.Time) error {
	if expires.IsZero() {
		return fmt.Errorf("%w: it named no %s", errNoLiveExpiry, oauthwire.ExtraCredentialExpiresAt)
	}
	return fmt.Errorf("%w: it named %s, already past", errNoLiveExpiry, expires.UTC().Format(time.RFC3339))
}

func (r *signInRenewer) endRefused(id string) bool {
	return r.stop(func(next renewalState) bool { return next.enrollment() != "" && next.enrollment() != id })
}

func (r *signInRenewer) need(ctx context.Context, signer *fileSigner, s renewalState, lease time.Duration) renewalNeed {
	if r.now().Sub(s.used) < lease {
		return stillNeeded
	}
	ctx, cancel := r.bounds.WithTimeout(ctx, leasetime.RenewAfter(lease))
	defer cancel()
	unreadable := false
	for _, id := range s.pending {
		status, _, err := r.broker.GetRequest(ctx, signer, id, 0)
		var refused *apiError
		switch {
		case err == nil && status.State == "pending":
			return stillNeeded
		case err == nil, errors.As(err, &refused) && (refused.Status == 403 || refused.Status == 404):
			_ = os.Remove(filepath.Join(r.renewal.path(renewalPendingDir), id))
		case enrollmentNotLive(err):
			return stillNeeded
		default:
			unreadable = true
		}
	}
	self, _, err := r.broker.Self(ctx, signer)
	switch {
	case enrollmentNotLive(err):
		return stillNeeded
	case err != nil:
		return cannotTell
	}
	now := r.now()
	for _, grant := range self.Grants {
		if grant.ExpiresAt != nil && grant.ExpiresAt.After(now) {
			return stillNeeded
		}
	}
	if unreadable {
		return cannotTell
	}
	return notNeeded
}

func (r *signInRenewer) sleep(ctx context.Context, d time.Duration) bool {
	for d > 0 {
		step := min(d, renewerPoll)
		select {
		case <-ctx.Done():
			return false
		case <-r.after(step):
		}
		d -= step
		if _, err := os.Stat(r.renewal.record); errors.Is(err, fs.ErrNotExist) {
			return true
		}
	}
	return true
}
