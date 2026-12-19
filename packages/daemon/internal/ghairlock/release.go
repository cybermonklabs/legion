// Package ghairlock keeps, for each owner a role's gh bundle marks (ghconfig.AirlockOf), a live
// broker grant whose placeholder the role's `legion gh` relay sends GitHub calls through, and
// reads it back for the relay. The keeper (Keeper) releases each grant with agent-secrets and
// writes it to a mirror directory, LEGION_GH_AIRLOCK_DIR, in the role's own state volume; the
// relay reads it there (Current, LastAttempt).
//
// The mirror holds:
//
//	current              a symbolic link to the version in force, replaced by rename(2)
//	v<N>/<owner>.json    one release per owner (Release)
//	v<N>/proxy-ca.pem    the certificates of the releases' bundles the system store lacks
//	attempts/<owner>.json the keeper's latest attempt for the owner (Attempt)
//	<owner>.stale        the relay's mark that the proxy refused the owner's grant (407)
//
// A version is written whole beside the one in force and switched to by renaming a new link over
// current, since a rename onto a non-empty directory fails on Linux, so a reader that resolved
// current once reads one whole version. A reader reads the release and the authority in the same
// call, so the keeper may remove a version it no longer names at its next tick.
package ghairlock

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
)

// DirVar is the launch variable that names the mirror. A role whose launch carries it is armed:
// its relay waits for the keeper's first attempt and its shim starts the keeper.
const DirVar = "LEGION_GH_AIRLOCK_DIR"

const (
	currentLink  = "current"
	attemptsDir  = "attempts"
	versionStart = "v"
	caFile       = "proxy-ca.pem"
	staleSuffix  = ".stale"
)

// Release is one owner's live grant as the relay spends it.
type Release struct {
	Owner       string     `json:"-"`
	Profile     string     `json:"profile"`
	Targets     []string   `json:"targets"`
	Placeholder string     `json:"placeholder"`
	ProxyURL    string     `json:"proxy_url"`
	GrantID     string     `json:"grant_id"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	Enrollment  string     `json:"enrollment"`
	// CA is the version's proxy-ca.pem, read with the release.
	CA []byte `json:"-"`
}

// Live reports whether the release's grant has not ended at now. A grant with no end lasts until
// its session ends, which only the proxy's 407 tells.
func (r Release) Live(now time.Time) bool {
	return r.ExpiresAt == nil || now.Before(*r.ExpiresAt)
}

// Attempt is the keeper's latest release attempt for one owner: ok or failed, when, and why it
// failed, a refusal's code or an error, never a placeholder.
type Attempt struct {
	Outcome string    `json:"outcome"`
	At      time.Time `json:"at"`
	Reason  string    `json:"reason,omitempty"`
}

const (
	OutcomeOK     = "ok"
	OutcomeFailed = "failed"
)

func ownerName(owner string) error {
	if !ghconfig.IsOwner(owner) {
		return fmt.Errorf("%q is no GitHub owner's name", owner)
	}
	return nil
}

// Current is the release the mirror holds for owner in the version in force, with that version's
// authority, and false where the mirror or the owner's release is absent.
func Current(mirror, owner string) (Release, bool, error) {
	if err := ownerName(owner); err != nil {
		return Release{}, false, err
	}
	target, err := os.Readlink(filepath.Join(mirror, currentLink))
	if errors.Is(err, fs.ErrNotExist) {
		return Release{}, false, nil
	}
	if err != nil {
		return Release{}, false, err
	}
	version := filepath.Join(mirror, filepath.Base(target))
	data, err := ghconfig.ReadRegular(filepath.Join(version, owner+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return Release{}, false, nil
	}
	if err != nil {
		return Release{}, false, err
	}
	var release Release
	if err := json.Unmarshal(data, &release); err != nil {
		return Release{}, false, fmt.Errorf("read %s's release: %w", owner, err)
	}
	release.Owner = owner
	if release.CA, err = ghconfig.ReadRegular(filepath.Join(version, caFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return Release{}, false, err
	}
	return release, true, nil
}

// Owners names every owner the version in force holds a release for.
func Owners(mirror string) ([]string, error) {
	target, err := os.Readlink(filepath.Join(mirror, currentLink))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(filepath.Join(mirror, filepath.Base(target)))
	if err != nil {
		return nil, err
	}
	var owners []string
	for _, entry := range entries {
		if owner, ok := strings.CutSuffix(entry.Name(), ".json"); ok && ghconfig.IsOwner(owner) {
			owners = append(owners, owner)
		}
	}
	return owners, nil
}

// LastAttempt is the keeper's latest attempt for owner, and false before its first.
func LastAttempt(mirror, owner string) (Attempt, bool, error) {
	if err := ownerName(owner); err != nil {
		return Attempt{}, false, err
	}
	data, err := ghconfig.ReadRegular(filepath.Join(mirror, attemptsDir, owner+".json"))
	if errors.Is(err, fs.ErrNotExist) {
		return Attempt{}, false, nil
	}
	if err != nil {
		return Attempt{}, false, err
	}
	var attempt Attempt
	if err := json.Unmarshal(data, &attempt); err != nil {
		return Attempt{}, false, fmt.Errorf("read %s's attempt: %w", owner, err)
	}
	return attempt, true, nil
}

// WriteAttempt records the keeper's latest attempt for owner, by an atomic rename.
func WriteAttempt(mirror, owner string, attempt Attempt) error {
	if err := ownerName(owner); err != nil {
		return err
	}
	data, err := json.Marshal(attempt)
	if err != nil {
		return err
	}
	dir := filepath.Join(mirror, attemptsDir)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	return replace(dir, owner+".json", data)
}

// MarkStale records that the proxy refused owner's grant, so the keeper releases it again.
func MarkStale(mirror, owner string) error {
	if err := ownerName(owner); err != nil {
		return err
	}
	return replace(mirror, owner+staleSuffix, nil)
}

// Stale reports whether the relay marked owner's grant stale.
func Stale(mirror, owner string) bool {
	_, err := os.Lstat(filepath.Join(mirror, owner+staleSuffix))
	return err == nil
}

// ClearStale removes owner's stale mark, once the keeper released the owner again.
func ClearStale(mirror, owner string) error {
	if err := os.Remove(filepath.Join(mirror, owner+staleSuffix)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// WriteVersion writes releases and ca as a new version and makes it the one in force. The version
// before it stays until PruneVersions, so a reader that resolved current before the switch still
// reads it whole.
func WriteVersion(mirror string, releases []Release, ca []byte) error {
	if err := os.MkdirAll(mirror, 0o700); err != nil {
		return err
	}
	next, err := nextVersion(mirror)
	if err != nil {
		return err
	}
	version := filepath.Join(mirror, next)
	if err := os.Mkdir(version, 0o700); err != nil {
		return err
	}
	for _, release := range releases {
		if err := ownerName(release.Owner); err != nil {
			return err
		}
		data, err := json.Marshal(release)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(version, release.Owner+".json"), data, 0o600); err != nil {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(version, caFile), ca, 0o600); err != nil {
		return err
	}
	link := filepath.Join(mirror, currentLink+".next")
	_ = os.Remove(link)
	if err := os.Symlink(next, link); err != nil {
		return err
	}
	return os.Rename(link, filepath.Join(mirror, currentLink))
}

// PruneVersions removes every version but the one in force.
func PruneVersions(mirror string) error {
	target, err := os.Readlink(filepath.Join(mirror, currentLink))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	entries, err := os.ReadDir(mirror)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if _, ok := versionNumber(entry.Name()); ok && entry.Name() != filepath.Base(target) {
			if err := os.RemoveAll(filepath.Join(mirror, entry.Name())); err != nil {
				return err
			}
		}
	}
	return nil
}

func versionNumber(name string) (int, bool) {
	digits, ok := strings.CutPrefix(name, versionStart)
	if !ok {
		return 0, false
	}
	n, err := strconv.Atoi(digits)
	return n, err == nil && n > 0
}

func nextVersion(mirror string) (string, error) {
	entries, err := os.ReadDir(mirror)
	if err != nil {
		return "", err
	}
	highest := 0
	for _, entry := range entries {
		if n, ok := versionNumber(entry.Name()); ok && n > highest {
			highest = n
		}
	}
	return versionStart + strconv.Itoa(highest+1), nil
}

// replace writes data to name under dir by renaming a file of its own over it.
func replace(dir, name string, data []byte) error {
	file, err := os.CreateTemp(dir, "."+name+".*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	if _, err := file.Write(data); err != nil {
		file.Close()
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), filepath.Join(dir, name))
}
