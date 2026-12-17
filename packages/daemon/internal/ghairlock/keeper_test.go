package ghairlock_test

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghairlock"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
)

const (
	agentSecretsBin = "/opt/legion/bin/agent-secrets"
	legionBin       = "/opt/legion/bin/legion"
	brokerProxy     = "broker.internal.example:13381"
)

var keeperStart = time.Date(2026, 12, 17, 18, 0, 0, 0, time.UTC)

// agentSecretsCall is one run of the fake agent-secrets: its argv, read as agent-secrets reads it,
// and the XDG_RUNTIME_DIR and TMPDIR it was given.
type agentSecretsCall struct {
	argv                     []string
	profile                  string
	targets                  []string
	ttl, wait, replaces, out string
	runtimeDir, temporaryDir string
}

// fakeAgentSecrets is the keeper's Run in place of `agent-secrets NAME ... -- <legion> gh-airlock
// capture ...`: it records the argv, answers the release as the broker would, and runs the real
// capture (ghairlock.Capture) with the environment agent-secrets gives its child, after writing
// the grant's trust bundle under XDG_RUNTIME_DIR as agent-secrets does, for the grant's life.
type fakeAgentSecrets struct {
	t      *testing.T
	now    func() time.Time
	mirror string
	calls  []agentSecretsCall
	// answer, where set, is the broker's answer to a call: a refusal, or the end of the grant it
	// hands back, nil for one with no end. Unset, each call gets a grant of the lifetime it asked.
	answer func(c agentSecretsCall) (*time.Time, error)
	// proxyPassword, where set, is the password the child's HTTPS_PROXY carries in place of the
	// grant's placeholder.
	proxyPassword string
	// held, where set, names for a call the session's live grant the broker hands back to it, with
	// that grant's own placeholder, as the broker answers a new release of a held grant's names;
	// "" is a new grant, as every grant is where held is unset.
	held func(c agentSecretsCall) string
}

// mirrorHoldsEachOKRelease checks the mirror at a moment a relay may read it, a release in the
// middle of a tick: the relay reads an owner's attempt before its release and routes an armed call
// with an attempt and no release direct, so an owner whose latest attempt is ok has its release in
// the version in force.
func (f *fakeAgentSecrets) mirrorHoldsEachOKRelease() {
	entries, err := os.ReadDir(filepath.Join(f.mirror, "attempts"))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		f.t.Error(err)
		return
	}
	for _, entry := range entries {
		owner, ok := strings.CutSuffix(entry.Name(), ".json")
		if !ok {
			continue
		}
		attempt, _, err := ghairlock.LastAttempt(f.mirror, owner)
		if err != nil {
			f.t.Error(err)
			continue
		}
		if _, held, err := ghairlock.Current(f.mirror, owner); attempt.Outcome == ghairlock.OutcomeOK && (!held || err != nil) {
			f.t.Errorf("%s's attempt is ok while the mirror holds no release of it (%v)", owner, err)
		}
	}
}

func parseAgentSecretsArgv(argv []string) (agentSecretsCall, error) {
	c := agentSecretsCall{argv: slices.Clone(argv)}
	if len(argv) < 2 || argv[0] != agentSecretsBin {
		return c, errors.New("not the agent-secrets binary and a profile")
	}
	c.profile = argv[1]
	i := 2
	for ; i < len(argv) && argv[i] != "--"; i += 2 {
		if i+1 == len(argv) {
			return c, fmt.Errorf("%s has no value", argv[i])
		}
		switch value := argv[i+1]; argv[i] {
		case "--target":
			c.targets = append(c.targets, value)
		case "--ttl":
			c.ttl = value
		case "--wait":
			c.wait = value
		case "--replaces":
			c.replaces = value
		default:
			return c, fmt.Errorf("unknown flag %s", argv[i])
		}
	}
	if i == len(argv) {
		return c, errors.New("no -- before the command")
	}
	tail := argv[i+1:]
	if want := []string{legionBin, "gh-airlock", "capture", "--profile", c.profile, "--out"}; len(tail) != len(want)+1 || !slices.Equal(tail[:len(want)], want) {
		return c, fmt.Errorf("the command %q is not %q <file>", tail, want)
	}
	c.out = tail[len(tail)-1]
	return c, nil
}

func envValue(env []string, name string) string {
	for _, entry := range slices.Backward(env) {
		if value, ok := strings.CutPrefix(entry, name+"="); ok {
			return value
		}
	}
	return ""
}

func (f *fakeAgentSecrets) run(_ context.Context, argv, env []string) error {
	f.mirrorHoldsEachOKRelease()
	c, err := parseAgentSecretsArgv(argv)
	if err != nil {
		f.t.Errorf("agent-secrets run as %q: %v", argv, err)
		return err
	}
	c.runtimeDir, c.temporaryDir = envValue(env, "XDG_RUNTIME_DIR"), envValue(env, "TMPDIR")
	f.calls = append(f.calls, c)
	ttl, err := time.ParseDuration(c.ttl)
	if err != nil {
		return fmt.Errorf("agent-secrets: --ttl %q: %w", c.ttl, err)
	}
	end := f.now().Add(ttl)
	ends := &end
	if f.answer != nil {
		if ends, err = f.answer(c); err != nil {
			return err
		}
	}
	grant := fmt.Sprintf("grant-%d", len(f.calls))
	if f.held != nil {
		if id := f.held(c); id != "" {
			grant = id
		}
	}
	placeholder := "airlock-placeholder-" + strings.TrimPrefix(grant, "grant-")
	password := placeholder
	if f.proxyPassword != "" {
		password = f.proxyPassword
	}
	expires := ""
	if ends != nil {
		expires = ends.Format(time.RFC3339)
	}
	bundleDir := filepath.Join(c.runtimeDir, "agent-secrets", "airlock", grant+".0011223344556677")
	if err := os.MkdirAll(bundleDir, 0o700); err != nil {
		return err
	}
	bundle := filepath.Join(bundleDir, "ca-bundle.pem")
	if err := os.WriteFile(bundle, proxyCA, 0o600); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(bundleDir, "expires"), []byte(expires), 0o600); err != nil {
		return err
	}
	proxy := "http://agent-secrets:" + password + "@" + brokerProxy
	child := append(slices.Clone(env), c.profile+"="+placeholder, "HTTPS_PROXY="+proxy, "https_proxy="+proxy,
		"CIPHER_GRANT_ID="+grant, "CIPHER_GRANT_EXPIRES_AT="+expires, "SSL_CERT_FILE="+bundle)
	return ghairlock.Capture(child, c.profile, c.out)
}

// keeperRig is one role's keeper: its gh projection laid out as a pod's Secret volume shows it
// (each owner's directory a link into `..data`, beside the bundle's own files), its key directory
// holding key.pem and the enrollment, its mirror in the role's state directory, and a fake clock.
type keeperRig struct {
	t                          *testing.T
	projection, mirror, keyDir string
	now                        time.Time
	fake                       *fakeAgentSecrets
	keeper                     *ghairlock.Keeper
}

func newKeeperRig(t *testing.T) *keeperRig {
	t.Helper()
	dir := t.TempDir()
	r := &keeperRig{t: t, projection: filepath.Join(dir, "gh"), mirror: filepath.Join(dir, "state", "gh-airlock"),
		keyDir: filepath.Join(dir, "agent-secrets"), now: keeperStart}
	for _, made := range []string{filepath.Join(r.projection, "..data"), filepath.Join(dir, "state"), r.keyDir} {
		if err := os.MkdirAll(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(r.keyDir, "key.pem"), []byte("fake key\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.enroll("enr-1")
	if err := os.WriteFile(filepath.Join(r.projection, "..data", ghconfig.PairsFile), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join("..data", ghconfig.PairsFile), filepath.Join(r.projection, ghconfig.PairsFile)); err != nil {
		t.Fatal(err)
	}
	r.fake = &fakeAgentSecrets{t: t, now: func() time.Time { return r.now }, mirror: r.mirror}
	r.keeper = &ghairlock.Keeper{
		Projection: r.projection, Mirror: r.mirror, KeyDir: r.keyDir, AgentSecrets: agentSecretsBin, Legion: legionBin,
		TTL: ghairlock.DefaultTTL, RenewBefore: ghairlock.DefaultRenewBefore,
		Env: []string{"PATH=/usr/bin:/bin", "AGENT_SECRETS_KEY_DIR=" + r.keyDir, "AGENT_SECRETS_URL=https://secrets.internal.example",
			"XDG_RUNTIME_DIR=" + filepath.Join(dir, "run"), "TMPDIR=" + filepath.Join(dir, "tmp")},
		Now: func() time.Time { return r.now }, Run: r.fake.run,
	}
	return r
}

func (r *keeperRig) enroll(id string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.keyDir, "enrollment"), []byte(id+"\n"), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// project writes owner's two gh files as the daemon renders them, with airlock's marker where it
// is not nil.
func (r *keeperRig) project(owner string, airlock *ghconfig.Airlock) {
	r.t.Helper()
	rendered := ghconfig.Render("ghs_"+owner+"_lease", "implement", r.now.Add(time.Hour))
	if airlock != nil {
		rendered = ghconfig.RenderAirlock(rendered, *airlock)
	}
	data := filepath.Join(r.projection, "..data", owner)
	if err := os.MkdirAll(data, 0o700); err != nil {
		r.t.Fatal(err)
	}
	for name, content := range map[string]string{ghconfig.HostsFile: rendered.Hosts, ghconfig.ConfigFile: rendered.Config} {
		if err := os.WriteFile(filepath.Join(data, name), []byte(content), 0o600); err != nil {
			r.t.Fatal(err)
		}
	}
	link := filepath.Join(r.projection, owner)
	if _, err := os.Lstat(link); errors.Is(err, fs.ErrNotExist) {
		if err := os.Symlink(filepath.Join("..data", owner), link); err != nil {
			r.t.Fatal(err)
		}
	}
}

func (r *keeperRig) mark(owner, profile string, targets ...string) {
	r.project(owner, &ghconfig.Airlock{Profile: profile, Targets: targets})
}

func (r *keeperRig) unmark(owner string) { r.project(owner, nil) }

func (r *keeperRig) tick() {
	r.t.Helper()
	if err := r.keeper.Tick(context.Background()); err != nil {
		r.t.Fatalf("Tick at %s: %v", r.now.Format(time.RFC3339), err)
	}
}

func (r *keeperRig) release(owner string) ghairlock.Release {
	r.t.Helper()
	release, ok, err := ghairlock.Current(r.mirror, owner)
	if !ok || err != nil {
		r.t.Fatalf("Current(%s) = %v, %v; want the owner's release", owner, ok, err)
	}
	return release
}

func (r *keeperRig) attempt(owner string) ghairlock.Attempt {
	r.t.Helper()
	attempt, ok, err := ghairlock.LastAttempt(r.mirror, owner)
	if !ok || err != nil {
		r.t.Fatalf("LastAttempt(%s) = %v, %v; want the keeper's attempt", owner, ok, err)
	}
	return attempt
}

func (r *keeperRig) calls(want int) []agentSecretsCall {
	r.t.Helper()
	if len(r.fake.calls) != want {
		r.t.Fatalf("agent-secrets ran %d times, want %d: %q", len(r.fake.calls), want, r.fake.calls)
	}
	return r.fake.calls
}

func endsAt(at time.Time) func(agentSecretsCall) (*time.Time, error) {
	return func(agentSecretsCall) (*time.Time, error) { return &at, nil }
}

func TestTheKeeperReleasesEachMarkedOwnerOnce(t *testing.T) {
	t.Parallel()
	r := newKeeperRig(t)
	r.mark("acme", "POD_GITHUB_WRITE", "acme/widget")
	r.mark("beta", "POD_GITHUB_WRITE", "beta")
	r.unmark("gamma")
	r.tick()

	calls := r.calls(2)
	want := []string{agentSecretsBin, "POD_GITHUB_WRITE", "--target", "acme/widget", "--ttl", "168h", "--wait", "60s",
		"--", legionBin, "gh-airlock", "capture", "--profile", "POD_GITHUB_WRITE", "--out", calls[0].out}
	if !slices.Equal(calls[0].argv, want) {
		t.Errorf("acme's release ran\n%q\nwant\n%q", calls[0].argv, want)
	}
	if !strings.HasPrefix(calls[0].out, r.mirror+string(filepath.Separator)) {
		t.Errorf("the capture file %s is not under the mirror %s", calls[0].out, r.mirror)
	}
	if calls[1].profile != "POD_GITHUB_WRITE" || !slices.Equal(calls[1].targets, []string{"beta"}) {
		t.Errorf("beta's release ran %q", calls[1].argv)
	}
	acme := r.release("acme")
	ends := keeperStart.Add(ghairlock.DefaultTTL)
	if acme.Profile != "POD_GITHUB_WRITE" || !slices.Equal(acme.Targets, []string{"acme/widget"}) || acme.Placeholder != "airlock-placeholder-1" ||
		acme.ProxyURL != "http://agent-secrets:airlock-placeholder-1@"+brokerProxy || acme.GrantID != "grant-1" ||
		acme.ExpiresAt == nil || !acme.ExpiresAt.Equal(ends) || acme.Enrollment != "enr-1" || string(acme.CA) != string(proxyCA) {
		t.Errorf("acme's release = %+v", acme)
	}
	if owners, err := ghairlock.Owners(r.mirror); err != nil || !slices.Equal(owners, []string{"acme", "beta"}) {
		t.Errorf("the mirror holds %q (%v), want acme and beta, and not gamma, whose gh files carry no marker", owners, err)
	}
	if attempt := r.attempt("acme"); attempt.Outcome != ghairlock.OutcomeOK || !attempt.At.Equal(keeperStart) {
		t.Errorf("acme's attempt = %+v, want ok at %s", attempt, keeperStart)
	}

	r.now = r.now.Add(30 * time.Second)
	r.tick()
	r.calls(2)
}

// A release of a grant the session already holds is that grant, whose end is its own, not the
// lifetime the release asked for: the keeper renews it by the end agent-secrets names.
func TestTheKeeperRenewsAReusedGrantByItsRealEnd(t *testing.T) {
	t.Parallel()
	r := newKeeperRig(t)
	r.fake.answer = endsAt(keeperStart.Add(2 * time.Hour))
	r.mark("acme", "GITHUB_WRITE", "acme/widget")
	r.tick()
	if ends := r.release("acme").ExpiresAt; ends == nil || !ends.Equal(keeperStart.Add(2*time.Hour)) {
		t.Fatalf("the release ends %v, want the reused grant's end %s", ends, keeperStart.Add(2*time.Hour))
	}

	r.fake.answer = nil
	r.now = keeperStart.Add(time.Hour - time.Second)
	r.tick()
	r.calls(1)

	r.now = keeperStart.Add(time.Hour + time.Second)
	r.tick()
	calls := r.calls(2)
	if calls[1].replaces != "grant-1" || !slices.Equal(calls[1].targets, []string{"acme/widget"}) || calls[1].ttl != "168h" {
		t.Fatalf("the renewal ran %q, want acme/widget for 168h --replaces grant-1", calls[1].argv)
	}
	if release := r.release("acme"); release.GrantID != "grant-2" || release.ExpiresAt == nil || !release.ExpiresAt.Equal(r.now.Add(ghairlock.DefaultTTL)) {
		t.Errorf("after the renewal the release = %+v, want grant-2 to %s", release, r.now.Add(ghairlock.DefaultTTL))
	}
}

// The broker refuses a successor for a grant that has ended or that it does not know (404) and for
// one that would not end later (409); either way the keeper releases again in the same tick
// without --replaces, and holds a live release.
func TestTheKeeperReleasesAnewWhenReplacesIsRefused(t *testing.T) {
	t.Parallel()
	for _, refusal := range []string{
		"agent-secrets: exit status 1: no live grant of this session has that id (NOT_FOUND)",
		"agent-secrets: exit status 1: the successor would not end later than the grant it replaces (SUCCESSOR_NOT_LATER)",
	} {
		t.Run(refusal[strings.LastIndex(refusal, "(")+1:len(refusal)-1], func(t *testing.T) {
			t.Parallel()
			r := newKeeperRig(t)
			r.fake.answer = endsAt(keeperStart.Add(2 * time.Hour))
			r.mark("acme", "GITHUB_WRITE", "acme/widget")
			r.tick()

			r.fake.answer = func(c agentSecretsCall) (*time.Time, error) {
				if c.replaces != "" {
					return nil, errors.New(refusal)
				}
				end := r.now.Add(ghairlock.DefaultTTL)
				return &end, nil
			}
			r.now = keeperStart.Add(time.Hour + time.Second)
			r.tick()
			calls := r.calls(3)
			if calls[1].replaces != "grant-1" || calls[2].replaces != "" || !slices.Equal(calls[2].targets, []string{"acme/widget"}) {
				t.Fatalf("the tick ran %q then %q, want --replaces grant-1 and then a release without it", calls[1].argv, calls[2].argv)
			}
			release := r.release("acme")
			if release.GrantID != "grant-3" || !release.Live(r.now) {
				t.Errorf("the release = %+v, want grant-3, live at %s", release, r.now)
			}
			if attempt := r.attempt("acme"); attempt.Outcome != ghairlock.OutcomeOK {
				t.Errorf("the attempt = %+v, want ok", attempt)
			}
		})
	}
}

// A release without --replaces, after the broker refused the held grant's successor, can be
// answered with that same live grant: the keeper keeps it as the owner's release with its own end
// and releases nothing more for it while it lives, then releases anew once it has ended.
func TestTheKeeperKeepsAGrantTheBrokerHandsBackUntilItEnds(t *testing.T) {
	t.Parallel()
	r := newKeeperRig(t)
	ends := keeperStart.Add(2 * time.Hour)
	r.fake.answer = endsAt(ends)
	r.mark("acme", "GITHUB_WRITE", "acme/widget")
	r.tick()

	r.fake.answer = func(c agentSecretsCall) (*time.Time, error) {
		if c.replaces != "" {
			return nil, errors.New("agent-secrets: exit status 1: the successor would not end later than the grant it replaces (SUCCESSOR_NOT_LATER)")
		}
		return &ends, nil
	}
	r.fake.held = func(c agentSecretsCall) string {
		if len(r.fake.calls) > 1 {
			return "grant-1"
		}
		return ""
	}
	r.now = keeperStart.Add(time.Hour + time.Second)
	r.tick()
	calls := r.calls(3)
	if calls[1].replaces != "grant-1" || calls[2].replaces != "" {
		t.Fatalf("the tick ran %q then %q, want --replaces grant-1 and then a release without it", calls[1].argv, calls[2].argv)
	}
	if release := r.release("acme"); release.GrantID != "grant-1" || release.ExpiresAt == nil || !release.ExpiresAt.Equal(ends) || !release.Live(r.now) {
		t.Fatalf("the release = %+v, want grant-1, live, to its own end %s", release, ends)
	}
	for _, at := range []time.Duration{30 * time.Second, time.Minute, 59 * time.Minute} {
		r.now = keeperStart.Add(time.Hour + time.Second + at)
		r.tick()
		r.calls(3)
	}

	r.fake.answer, r.fake.held = nil, nil
	r.now = ends
	r.tick()
	if calls := r.calls(4); calls[3].replaces != "" {
		t.Fatalf("once grant-1 ended the keeper ran %q, want a release without --replaces", calls[3].argv)
	}
	if release := r.release("acme"); release.GrantID != "grant-4" || !release.Live(r.now) {
		t.Errorf("after grant-1 ended the release = %+v, want grant-4, live", release)
	}
}

// Each attempt is recorded as it ends: a refusal as failed with its code, a capture that failed
// after the grant as failed with no placeholder in it, and the next release that succeeds as ok.
func TestTheKeeperRecordsEachAttempt(t *testing.T) {
	t.Parallel()
	r := newKeeperRig(t)
	r.mark("acme", "GITHUB_WRITE", "acme/widget")
	r.fake.answer = func(agentSecretsCall) (*time.Time, error) {
		return nil, errors.New("agent-secrets: exit status 1: this session may not hold GITHUB_WRITE (PROFILE_NOT_ALLOWED)")
	}
	if err := r.keeper.Tick(context.Background()); err == nil || !strings.Contains(err.Error(), "PROFILE_NOT_ALLOWED") {
		t.Fatalf("Tick = %v, want the refusal", err)
	}
	if attempt := r.attempt("acme"); attempt.Outcome != ghairlock.OutcomeFailed || !attempt.At.Equal(r.now) || !strings.Contains(attempt.Reason, "PROFILE_NOT_ALLOWED") {
		t.Errorf("the refused attempt = %+v, want failed at %s naming PROFILE_NOT_ALLOWED", attempt, r.now)
	}
	if _, ok, _ := ghairlock.Current(r.mirror, "acme"); ok {
		t.Error("a refused release is in the mirror")
	}

	r.fake.answer, r.fake.proxyPassword = nil, "airlock-placeholder-other"
	r.now = r.now.Add(30 * time.Second)
	if err := r.keeper.Tick(context.Background()); err == nil {
		t.Fatal("Tick of a capture that failed = nil")
	}
	attempt := r.attempt("acme")
	raw, err := os.ReadFile(filepath.Join(r.mirror, "attempts", "acme.json"))
	if err != nil {
		t.Fatal(err)
	}
	if attempt.Outcome != ghairlock.OutcomeFailed || !attempt.At.Equal(r.now) || !strings.Contains(attempt.Reason, "HTTPS_PROXY") || strings.Contains(string(raw), "airlock-placeholder") {
		t.Errorf("the failed capture's attempt = %s, want failed at %s naming HTTPS_PROXY and no placeholder", raw, r.now)
	}

	r.fake.proxyPassword = ""
	r.now = r.now.Add(30 * time.Second)
	r.tick()
	if attempt := r.attempt("acme"); attempt.Outcome != ghairlock.OutcomeOK || !attempt.At.Equal(r.now) || attempt.Reason != "" {
		t.Errorf("the attempt after a release = %+v, want ok at %s with no reason", attempt, r.now)
	}
}

// A re-enrollment rewrites the enrollment file, and the keeper releases each owner again under it.
func TestTheKeeperReadsTheEnrollmentEachTick(t *testing.T) {
	t.Parallel()
	r := newKeeperRig(t)
	r.mark("acme", "GITHUB_WRITE", "acme/widget")
	r.tick()
	r.enroll("enr-2")
	r.now = r.now.Add(30 * time.Second)
	r.tick()
	r.calls(2)
	if release := r.release("acme"); release.Enrollment != "enr-2" || release.GrantID != "grant-2" {
		t.Errorf("after the re-enrollment the release = %+v, want grant-2 under enr-2", release)
	}
}

func TestTheKeeperReleasesAgainWhenTargetsChange(t *testing.T) {
	t.Parallel()
	r := newKeeperRig(t)
	r.mark("acme", "GITHUB_WRITE", "acme/widget")
	r.tick()
	r.mark("acme", "GITHUB_WRITE", "acme/widget", "acme/gadget")
	r.now = r.now.Add(30 * time.Second)
	r.tick()
	calls := r.calls(2)
	if !slices.Equal(calls[1].targets, []string{"acme/gadget", "acme/widget"}) || calls[1].replaces != "" {
		t.Fatalf("after the targets changed the keeper ran %q, want both targets and no --replaces", calls[1].argv)
	}
	if release := r.release("acme"); !slices.Equal(release.Targets, []string{"acme/gadget", "acme/widget"}) || release.GrantID != "grant-2" {
		t.Errorf("the release = %+v, want grant-2 for both targets", release)
	}
	r.mark("acme", "GITHUB_REVIEW", "acme/widget", "acme/gadget")
	r.now = r.now.Add(30 * time.Second)
	r.tick()
	if calls := r.calls(3); calls[2].profile != "GITHUB_REVIEW" || r.release("acme").Profile != "GITHUB_REVIEW" {
		t.Errorf("after the profile changed the keeper ran %q", calls[2].argv)
	}
}

// An owner whose marker the daemon removed, or whose directory it no longer serves, leaves the
// mirror with its attempt, and nothing is released for it.
func TestTheKeeperRemovesAnUnmarkedOwner(t *testing.T) {
	t.Parallel()
	r := newKeeperRig(t)
	r.mark("acme", "GITHUB_WRITE", "acme/widget")
	r.mark("beta", "GITHUB_WRITE", "beta")
	r.tick()
	r.unmark("acme")
	r.now = r.now.Add(30 * time.Second)
	r.tick()
	r.calls(2)
	if owners, err := ghairlock.Owners(r.mirror); err != nil || !slices.Equal(owners, []string{"beta"}) {
		t.Fatalf("the mirror holds %q (%v), want beta alone", owners, err)
	}
	if _, ok, err := ghairlock.LastAttempt(r.mirror, "acme"); ok || err != nil {
		t.Errorf("acme's attempt outlived its marker (%v)", err)
	}
	if err := os.Remove(filepath.Join(r.projection, "beta")); err != nil {
		t.Fatal(err)
	}
	r.now = r.now.Add(30 * time.Second)
	r.tick()
	r.calls(2)
	if owners, err := ghairlock.Owners(r.mirror); err != nil || len(owners) != 0 {
		t.Errorf("the mirror holds %q (%v) once the bundle serves no owner, want none", owners, err)
	}
}

// Every capture runs in a directory of its own under the mirror, which agent-secrets takes for
// XDG_RUNTIME_DIR and TMPDIR and keeps its bundle in, and which is gone when the tick ends: the
// key directory, a 1 MiB memory volume, holds key.pem and the enrollment alone.
func TestTheKeeperWritesNothingInTheKeyDirectory(t *testing.T) {
	t.Parallel()
	r := newKeeperRig(t)
	r.fake.answer = func(c agentSecretsCall) (*time.Time, error) {
		end := r.now.Add(ghairlock.DefaultTTL)
		if c.targets[0] == "acme/widget" && c.replaces == "" {
			end = keeperStart.Add(2 * time.Hour)
		}
		return &end, nil
	}
	r.mark("acme", "GITHUB_WRITE", "acme/widget")
	r.mark("beta", "GITHUB_WRITE", "beta")
	r.mark("gamma", "GITHUB_WRITE", "gamma/tool")
	r.tick()
	r.now = keeperStart.Add(time.Hour + time.Second)
	r.tick()
	r.mark("beta", "GITHUB_WRITE", "beta/app", "beta/lib")
	r.now = r.now.Add(30 * time.Second)
	r.tick()
	r.now = r.now.Add(30 * time.Second)
	r.tick()

	calls := r.calls(5)
	if calls[3].replaces != "grant-1" || !slices.Equal(calls[4].targets, []string{"beta/app", "beta/lib"}) {
		t.Fatalf("the keeper ran %q and %q, want acme's renewal and beta's new targets", calls[3].argv, calls[4].argv)
	}
	for _, c := range calls {
		if c.runtimeDir == "" || c.runtimeDir != c.temporaryDir || filepath.Dir(c.runtimeDir) != r.mirror {
			t.Errorf("agent-secrets ran with XDG_RUNTIME_DIR %q and TMPDIR %q, want one directory of its own under the mirror %s", c.runtimeDir, c.temporaryDir, r.mirror)
		}
		if _, err := os.Lstat(c.runtimeDir); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the capture directory %s outlived its tick (%v)", c.runtimeDir, err)
		}
	}
	if got := entryNames(t, r.keyDir); !slices.Equal(got, []string{"enrollment", "key.pem"}) {
		t.Errorf("the key directory holds %q, want enrollment and key.pem alone", got)
	}
	if got := entryNames(t, r.mirror); len(got) != 3 || got[0] != "attempts" || got[1] != "current" || !strings.HasPrefix(got[2], "v") {
		t.Errorf("the mirror holds %q, want attempts, current and one version", got)
	}
}

func entryNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	names := make([]string, len(entries))
	for i, entry := range entries {
		names[i] = entry.Name()
	}
	return names
}
