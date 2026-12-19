package ghairlock

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
)

// DefaultTTL is the lifetime a release asks for, and DefaultRenewBefore how much of a grant's end
// is left when the keeper releases its successor. The broker hands a session's live grant back
// with its own end whatever lifetime was asked, and a grant moves to the session's next enrollment,
// so the keeper renews by the end agent-secrets names, never by one it computed.
const (
	DefaultTTL         = 168 * time.Hour
	DefaultRenewBefore = time.Hour
)

const (
	// captureWait is each release's --wait: an agent-tier profile needs no person's decision, so a
	// release still waiting after it is one the next tick tries again.
	captureWait = "60s"
	// attemptBound bounds one release, its wait and the broker calls around it, so a release that
	// hangs holds up no other owner's for longer.
	attemptBound = 2 * time.Minute
	// captureDirPrefix names the directory each capture runs in under the mirror, which a tick
	// removes once the release ends, and the next tick removes when a keeper was killed during one.
	captureDirPrefix = ".capture-"
	// enrollmentFile is the file of the key directory that names the session's enrollment, which
	// a re-enrollment rewrites.
	enrollmentFile = "enrollment"
)

// Keeper keeps one live broker grant of the role's enrollment for each owner whose gh files carry
// the airlock marker (ghconfig.AirlockOf), and writes each to the mirror.
//
// Projection is the role's gh bundle as its pod projects it (LEGION_GH_OWNERS_DIR), one directory
// per owner; Mirror is LEGION_GH_AIRLOCK_DIR; KeyDir is AGENT_SECRETS_KEY_DIR, whose enrollment the
// grants are of. AgentSecrets releases each grant, running Legion's `gh-airlock capture` as its
// child (Capture). A release asks for TTL, and a grant with less than RenewBefore of its end left
// is renewed. Env is the environment each release runs in, Now the clock, and Run runs one
// release's argv under its environment, answering an error that names the refusal when it fails.
type Keeper struct {
	Projection, Mirror, KeyDir, AgentSecrets, Legion string
	TTL, RenewBefore                                 time.Duration
	Env                                              []string
	Now                                              func() time.Time
	Run                                              func(ctx context.Context, argv, env []string) error

	// unrenewed is, for each owner, the grant a renewal got back unchanged: the broker hands a
	// session's live grant back to a new release of its names, so once it has refused that grant a
	// successor and handed the grant back, every later renewal before the grant ends would do the
	// same. It lives as long as the keeper's process; a keeper started again renews such a grant
	// once more and learns it again.
	unrenewed map[string]string
}

// Tick brings the mirror to the marked owners, reading the enrollment again. An owner is released
// anew when the mirror lacks it, when its grant has ended, when its profile, its targets or the
// enrollment differ from its release, or when the relay marked it stale; a release with less than
// RenewBefore of its end left is released with --replaces its grant, and released again without it
// in the same tick when that is refused for any reason, the held grant kept if both fail. A
// renewal answered with the held grant itself keeps it, with its own end, and the keeper renews it
// no more: it is released anew once it has ended. Each release attempt is recorded once the
// version that holds its outcome is in force, as are the stale marks it clears, since the relay
// reads an owner's attempt before its release. An owner whose marker is gone leaves the mirror
// with its attempt and its stale mark. The version before the one a tick writes is removed at the
// next tick. The error names each owner left without the release its marker asks for.
func (k *Keeper) Tick(ctx context.Context) error {
	if k.unrenewed == nil {
		k.unrenewed = map[string]string{}
	}
	if err := k.tidy(); err != nil {
		return err
	}
	enrollment, err := k.enrollment()
	if err != nil {
		return err
	}
	marked, unreadable, err := k.markers()
	if err != nil {
		return err
	}
	t := &tick{Keeper: k, ctx: ctx, enrollment: enrollment, now: k.Now()}
	held := t.held()
	var releases []Release
	changed := false
	for _, owner := range slices.Sorted(maps.Keys(marked)) {
		old, has := held[owner]
		release, kept, differs := t.keep(owner, marked[owner], old, has)
		if kept {
			releases = append(releases, release)
		}
		changed = changed || differs
	}
	for _, owner := range slices.Sorted(maps.Keys(unreadable)) {
		err := fmt.Errorf("read %s's gh files: %w", owner, unreadable[owner])
		t.attempts = append(t.attempts, ownerAttempt{owner, Attempt{Outcome: OutcomeFailed, At: t.now, Reason: err.Error()}})
		t.errs = append(t.errs, err)
	}
	for owner := range held {
		if _, still := marked[owner]; !still {
			changed = true
			delete(k.unrenewed, owner)
		}
	}
	if changed {
		if err := WriteVersion(k.Mirror, releases, unionCA(releases)); err != nil {
			t.errs = append(t.errs, fmt.Errorf("write the mirror: %w", err))
			t.cleared = nil
			for i, attempt := range t.attempts {
				if attempt.Outcome == OutcomeOK {
					t.attempts[i].Attempt = Attempt{Outcome: OutcomeFailed, At: attempt.At, Reason: "write the mirror: " + err.Error()}
				}
			}
		}
	}
	for _, owner := range t.cleared {
		if err := ClearStale(k.Mirror, owner); err != nil {
			t.errs = append(t.errs, err)
		}
	}
	for _, attempt := range t.attempts {
		if err := WriteAttempt(k.Mirror, attempt.owner, attempt.Attempt); err != nil {
			t.errs = append(t.errs, err)
		}
	}
	t.forget(func(owner string) bool {
		_, isMarked := marked[owner]
		_, isUnreadable := unreadable[owner]
		return isMarked || isUnreadable
	})
	return errors.Join(t.errs...)
}

// tick is one Tick's reading of the enrollment and the clock, and what it writes once the version
// is in force: each attempt, and each stale mark a release answered.
type tick struct {
	*Keeper
	ctx        context.Context
	enrollment string
	now        time.Time
	attempts   []ownerAttempt
	cleared    []string
	errs       []error
}

type ownerAttempt struct {
	owner string
	Attempt
}

// tidy makes the mirror, removes every version but the one in force, which the last tick wrote,
// and every capture directory a keeper killed during a release left.
func (k *Keeper) tidy() error {
	if err := os.MkdirAll(k.Mirror, 0o700); err != nil {
		return err
	}
	if err := PruneVersions(k.Mirror); err != nil {
		return err
	}
	entries, err := os.ReadDir(k.Mirror)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), captureDirPrefix) {
			if err := os.RemoveAll(filepath.Join(k.Mirror, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func (k *Keeper) enrollment() (string, error) {
	data, err := os.ReadFile(filepath.Join(k.KeyDir, enrollmentFile))
	if err != nil {
		return "", fmt.Errorf("read the enrollment: %w", err)
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return "", fmt.Errorf("%s names no enrollment", filepath.Join(k.KeyDir, enrollmentFile))
	}
	return id, nil
}

// markers is the marker of each owner directory of the projection that carries one, and the
// error of each whose hosts.yml cannot be read or names a marker AirlockOf refuses. The volume's
// own entries (`..data`) and the bundle's files name no owner (ghconfig.IsOwner).
func (k *Keeper) markers() (marked map[string]ghconfig.Airlock, unreadable map[string]error, err error) {
	entries, err := os.ReadDir(k.Projection)
	if err != nil {
		return nil, nil, fmt.Errorf("read the gh bundle: %w", err)
	}
	marked, unreadable = map[string]ghconfig.Airlock{}, map[string]error{}
	for _, entry := range entries {
		owner := entry.Name()
		if !ghconfig.IsOwner(owner) {
			continue
		}
		hosts, err := ghconfig.ReadRegular(filepath.Join(k.Projection, owner, ghconfig.HostsFile))
		if err == nil {
			var marker ghconfig.Airlock
			var ok bool
			if marker, ok, err = ghconfig.AirlockOf(hosts); err == nil && ok {
				marked[owner] = marker
			}
		}
		if err != nil {
			unreadable[owner] = err
		}
	}
	return marked, unreadable, nil
}

// held is each release of the version in force. A release that cannot be read is not held, so it
// is released anew and the version written without it.
func (t *tick) held() map[string]Release {
	owners, err := Owners(t.Mirror)
	if err != nil {
		t.errs = append(t.errs, fmt.Errorf("read the mirror: %w", err))
		return nil
	}
	held := make(map[string]Release, len(owners))
	for _, owner := range owners {
		release, ok, err := Current(t.Mirror, owner)
		if err != nil {
			t.errs = append(t.errs, err)
			continue
		}
		if ok {
			held[owner] = release
		}
	}
	return held
}

// keep is owner's release in the version this tick writes, whether it has one, and whether that
// differs from old, the release held (has).
func (t *tick) keep(owner string, marker ghconfig.Airlock, old Release, has bool) (release Release, kept, differs bool) {
	stale := Stale(t.Mirror, owner)
	fresh := !has || stale || !old.Live(t.now) || old.Profile != marker.Profile || !slices.Equal(old.Targets, marker.Targets) || old.Enrollment != t.enrollment
	renew := !fresh && old.ExpiresAt != nil && old.ExpiresAt.Sub(t.now) < t.RenewBefore && t.unrenewed[owner] != old.GrantID
	if !fresh && !renew {
		return old, true, false
	}
	if stale {
		t.cleared = append(t.cleared, owner)
	}
	var err error
	if renew {
		release, err = t.release(owner, marker, old.GrantID)
	}
	if !renew || err != nil {
		release, err = t.release(owner, marker, "")
	}
	if err != nil {
		t.errs = append(t.errs, fmt.Errorf("%s: %w", owner, err))
		if renew {
			return old, true, false
		}
		return Release{}, false, has
	}
	if renew && release.GrantID == old.GrantID {
		t.unrenewed[owner] = old.GrantID
	} else {
		delete(t.unrenewed, owner)
	}
	return release, true, true
}

// release is one release attempt for owner, recorded for the end of the tick.
func (t *tick) release(owner string, marker ghconfig.Airlock, replaces string) (Release, error) {
	release, err := t.capture(marker, replaces)
	attempt := Attempt{Outcome: OutcomeOK, At: t.Now()}
	if err != nil {
		attempt = Attempt{Outcome: OutcomeFailed, At: attempt.At, Reason: err.Error()}
	}
	t.attempts = append(t.attempts, ownerAttempt{owner, attempt})
	release.Owner = owner
	return release, err
}

// capture runs `agent-secrets <profile> --target <t>... --ttl <TTL> --wait 60s [--replaces <grant>]
// -- <legion> gh-airlock capture --profile <profile> --out <file>` and reads the file. Its
// XDG_RUNTIME_DIR and TMPDIR are a directory of its own under the mirror, removed when it ends,
// where agent-secrets keeps the grant's trust bundle: so no bundle outlives the release, and none
// lands in the key directory, a 1 MiB memory volume that holds the key.
func (t *tick) capture(marker ghconfig.Airlock, replaces string) (Release, error) {
	dir, err := os.MkdirTemp(t.Mirror, captureDirPrefix)
	if err != nil {
		return Release{}, err
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			t.errs = append(t.errs, err)
		}
	}()
	out := filepath.Join(dir, "capture.json")
	argv := []string{t.AgentSecrets, marker.Profile}
	for _, target := range marker.Targets {
		argv = append(argv, "--target", target)
	}
	argv = append(argv, "--ttl", durationWord(t.TTL), "--wait", captureWait)
	if replaces != "" {
		argv = append(argv, "--replaces", replaces)
	}
	argv = append(argv, "--", t.Legion, "gh-airlock", "capture", "--profile", marker.Profile, "--out", out)
	ctx, cancel := context.WithTimeout(t.ctx, attemptBound)
	defer cancel()
	if err := t.Run(ctx, argv, withVar(withVar(t.Env, "XDG_RUNTIME_DIR", dir), "TMPDIR", dir)); err != nil {
		return Release{}, err
	}
	return readCaptured(out, marker, t.enrollment)
}

// readCaptured is the release the capture at path describes, for marker under enrollment.
func readCaptured(path string, marker ghconfig.Airlock, enrollment string) (Release, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Release{}, fmt.Errorf("read the capture: %w", err)
	}
	var c captured
	if err := json.Unmarshal(data, &c); err != nil {
		return Release{}, fmt.Errorf("read the capture: %w", err)
	}
	if c.Placeholder == "" || c.ProxyURL == "" || c.GrantID == "" {
		return Release{}, errors.New("the capture names no placeholder, proxy or grant")
	}
	release := Release{Profile: marker.Profile, Targets: slices.Clone(marker.Targets), Placeholder: c.Placeholder, ProxyURL: c.ProxyURL,
		GrantID: c.GrantID, Enrollment: enrollment, CA: []byte(c.CAPEM)}
	if c.ExpiresAt != "" {
		end, err := time.Parse(time.RFC3339, c.ExpiresAt)
		if err != nil {
			return Release{}, fmt.Errorf("the capture's grant end %q is no RFC 3339 time", c.ExpiresAt)
		}
		release.ExpiresAt = &end
	}
	return release, nil
}

// forget removes the attempt and the stale mark of each owner keep does not name.
func (t *tick) forget(keep func(owner string) bool) {
	entries, err := os.ReadDir(filepath.Join(t.Mirror, attemptsDir))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.errs = append(t.errs, err)
	}
	for _, entry := range entries {
		if owner, ok := strings.CutSuffix(entry.Name(), ".json"); ok && ghconfig.IsOwner(owner) && !keep(owner) {
			if err := os.Remove(filepath.Join(t.Mirror, attemptsDir, entry.Name())); err != nil {
				t.errs = append(t.errs, err)
			}
		}
	}
	entries, err = os.ReadDir(t.Mirror)
	if err != nil {
		t.errs = append(t.errs, err)
	}
	for _, entry := range entries {
		if owner, ok := strings.CutSuffix(entry.Name(), staleSuffix); ok && ghconfig.IsOwner(owner) && !keep(owner) {
			if err := ClearStale(t.Mirror, owner); err != nil {
				t.errs = append(t.errs, err)
			}
		}
	}
}

// unionCA is each certificate of the releases' authorities once, in the releases' order.
func unionCA(releases []Release) []byte {
	seen := map[string]bool{}
	var ca []byte
	for _, release := range releases {
		for _, der := range certificates(release.CA) {
			if !seen[string(der)] {
				seen[string(der)] = true
				ca = append(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
			}
		}
	}
	return ca
}

// durationWord is d as --ttl takes it, with no zero units after the last that is not: 168h, not
// 168h0m0s.
func durationWord(d time.Duration) string {
	word := d.String()
	if strings.HasSuffix(word, "m0s") {
		word = word[:len(word)-2]
	}
	if strings.HasSuffix(word, "h0m") {
		word = word[:len(word)-2]
	}
	return word
}

// withVar is environ with name set to value alone.
func withVar(environ []string, name, value string) []string {
	set := make([]string, 0, len(environ)+1)
	for _, entry := range environ {
		if !strings.HasPrefix(entry, name+"=") {
			set = append(set, entry)
		}
	}
	return append(set, name+"="+value)
}
