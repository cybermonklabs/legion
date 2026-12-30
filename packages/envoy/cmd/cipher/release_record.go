package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/fileowner"
)

// A release record names, for one process that a use command became, each grant whose values it
// holds, so that whoever ends a session can find the processes that still hold that session's
// values and stop them. docs/site/src/content/docs/broker/guides/revoke-a-session.md documents
// the format for those readers. Messages name the directories by XDG_RUNTIME_DIR, never by its
// value.
const (
	releaseRecordVersion  = 1
	releaseRecordsDir     = "releases"
	releaseLockName       = ".lock"
	releaseTempName       = ".writing"
	releaseEndedPrefix    = ".ended-"
	releaseRecordMaxBytes = 1 << 20
	// releaseRecordWriteMaxBytes leaves a revoke room to mark every release ended: marking one puts
	// a quoted time of at most 37 bytes in place of null, and each release takes more than that.
	releaseRecordWriteMaxBytes = releaseRecordMaxBytes / 2
	runtimeDirShown            = "$XDG_RUNTIME_DIR"
	releaseRecordsShown        = runtimeDirShown + "/agent-secrets/" + releaseRecordsDir
)

// releasedPair is one variable a release put a granted name's value, or its placeholder, in.
type releasedPair struct {
	Name     string `json:"name"`
	Variable string `json:"variable"`
}

// recordedRelease is one release in a record. SessionID is the session this command named
// (requestSessionID), nil for none, which can differ from the session whose request got the grant
// when the broker answered with a live grant of the enrollment's. Names is empty until the broker
// has released the values and the command is about to run. EndedAt is when a revoke on this
// machine ended the grant; ExpiresAt, nil for a grant that lasts until its session ends, is when
// the broker ends it.
type recordedRelease struct {
	GrantID   string         `json:"grant_id"`
	RequestID string         `json:"request_id"`
	SessionID *string        `json:"session_id"`
	ExpiresAt *time.Time     `json:"expires_at"`
	EndedAt   *time.Time     `json:"ended_at"`
	Names     []releasedPair `json:"names"`
}

// releaseRecord is the file releases/<pid>. PIDNamespace is the /proc/self/ns/pid link of the
// process that wrote it, which the pid means something in. StartTime is field 22 of
// /proc/<pid>/stat as it was written, which exec leaves as it is, so a record whose start differs
// names an earlier process of that pid. A process holds a release for each use command it became,
// since one that runs another keeps the first one's variables. Every version keeps the four
// fields before Releases, so any reader can tell a stale record of any version.
type releaseRecord struct {
	Version      int               `json:"version"`
	PID          int               `json:"pid"`
	PIDNamespace string            `json:"pid_namespace"`
	StartTime    string            `json:"start_time"`
	Releases     []recordedRelease `json:"releases"`
}

// errNoRuntimeDir is a run with XDG_RUNTIME_DIR unset, which writes no record: the session that
// would read the records has the same environment, so it knows that there are none.
var errNoRuntimeDir = errors.New("XDG_RUNTIME_DIR is unset")

// errNoRecords is a revoke or a lookup that finds no releases directory, or no runtime directory,
// so no record to read.
var errNoRecords = errors.New("there are no release records")

// errProcessGone is a process that has exited: a zombie, or one being torn down, whose memory, and
// the values in its environment, are already freed.
var errProcessGone = errors.New("the process has ended")

// recordVariable reports a variable a use command reads to write its record: where the records
// are, and the session it names. A release into one would hand a nested use command a value as its
// runtime directory or its session, which it would write into its record or its messages.
func recordVariable(variable string) bool {
	return variable == "XDG_RUNTIME_DIR" || slices.Contains(requestSessionVars, variable)
}

// releaseLiveness reads a process's start time, as processStart does; tests stand in for /proc.
type releaseLiveness func(pid int) (string, error)

// releaseScope is the process whose record a call writes, and the pid namespace its pids mean
// something in.
type releaseScope struct {
	pid       int
	start     string
	namespace string
}

// pendingRelease is this run's release in its process's record, written before the broker
// releases the values, so that a revoke on this machine finds it however the two interleave.
type pendingRelease struct {
	environ []string
	scope   releaseScope
	index   int
	grantID string
}

// errEndedBeforeRun is a revoke on this machine that marked this run's release ended after
// beginRelease wrote it and before the command ran.
type errEndedBeforeRun struct{ grantID string }

func (e errEndedBeforeRun) Error() string {
	return fmt.Sprintf("grant %s was revoked on this machine before its command ran", e.grantID)
}

// beginRelease writes release, with no names yet, into this process's record before the broker
// releases its values. Where XDG_RUNTIME_DIR is set, a run that cannot write it runs nothing: a
// reader can then trust that every process that holds a released value has a record. It answers
// nil, and no error, where no record is written: XDG_RUNTIME_DIR unset, or no /proc.
func beginRelease(environ []string, release recordedRelease) (*pendingRelease, error) {
	release.Names, release.ExpiresAt, release.EndedAt = []releasedPair{}, nil, nil
	pending := &pendingRelease{environ: environ, grantID: release.GrantID}
	err := withReleaseRecords(environ, true, func(root *os.Root, scope releaseScope) error {
		_ = tidyReleaseRecords(root, scope, processStart, nil)
		record, err := ownRecord(root, scope)
		if err != nil {
			return err
		}
		record.Releases = append(record.Releases, release)
		pending.scope, pending.index = scope, len(record.Releases)-1
		return putReleaseRecord(root, record, releaseRecordWriteMaxBytes)
	})
	switch {
	case errors.Is(err, errNoRuntimeDir) || errors.Is(err, errors.ErrUnsupported):
		return nil, nil
	case err != nil:
		return nil, err
	}
	return pending, nil
}

// complete fills in the names this run put its values in and the grant's expiry, just before the
// command takes the process's place, unless a revoke on this machine has marked the release ended
// since beginRelease: then the grant has ended, and the command does not run. Each earlier release
// keeps only the variables the command gets as the process has them, since the others no longer
// hold that release's values, and a release left with none is no longer held. held is this
// process's environment, which an earlier release's command started with.
//
// It returns still holding the records' lock, so no revoke on this machine marks the release
// between this check and the exec. The lock file is close-on-exec, so the exec lets go of it;
// call done where the command does not take the process's place.
func (p *pendingRelease) complete(held, childEnv []string, expiresAt *time.Time, names []releasedPair) (done func(), err error) {
	if p == nil {
		return func() {}, nil
	}
	return holdReleaseRecords(p.environ, false, func(root *os.Root, scope releaseScope) error {
		name := strconv.Itoa(p.scope.pid)
		record, err := readReleaseRecord(root, name)
		if err != nil {
			return fmt.Errorf("read the release record %s/%s again: %w", releaseRecordsShown, name, err)
		}
		if scope != p.scope || record.PIDNamespace != scope.namespace || record.StartTime != scope.start ||
			record.Version != releaseRecordVersion || p.index >= len(record.Releases) || record.Releases[p.index].GrantID != p.grantID {
			return fmt.Errorf("the release record %s/%s no longer holds this run's release", releaseRecordsShown, name)
		}
		own := record.Releases[p.index]
		if own.EndedAt != nil {
			return errEndedBeforeRun{p.grantID}
		}
		switch _, err := root.Lstat(releaseEndedPrefix + canonicalGrantID(p.grantID)); {
		case err == nil:
			return errEndedBeforeRun{p.grantID}
		case !errors.Is(err, fs.ErrNotExist):
			return fmt.Errorf("read whether grant %s was revoked on this machine: %w", p.grantID, withoutPath(err))
		}
		own.Names, own.ExpiresAt = names, expiresAt
		kept := make([]recordedRelease, 0, len(record.Releases))
		for _, earlier := range record.Releases[:p.index] {
			earlier.Names = slices.DeleteFunc(earlier.Names, func(pair releasedPair) bool {
				now, heldNow := lookupEnv(held, pair.Variable)
				next, heldNext := lookupEnv(childEnv, pair.Variable)
				return !heldNow || !heldNext || now != next
			})
			if len(earlier.Names) > 0 {
				kept = append(kept, earlier)
			}
		}
		record.Releases = append(kept, own)
		return putReleaseRecord(root, record, releaseRecordWriteMaxBytes)
	})
}

// keepsRecordVariables refuses a command environment that sets, changes or takes away a variable a
// record is written from, whichever release named it: the command line or the broker's answer. A
// use command in the command would read the value there as its runtime directory or its session.
func keepsRecordVariables(environ, childEnv []string, pairs []releasedPair) error {
	for _, variable := range append([]string{"XDG_RUNTIME_DIR"}, requestSessionVars...) {
		before, had := lookupEnv(environ, variable)
		after, has := lookupEnv(childEnv, variable)
		if had == has && before == after {
			continue
		}
		for _, pair := range pairs {
			if pair.Variable == variable {
				return refuseRelease("%s would go in %s, which a use command reads to record its release, so no release goes there", pair.Name, variableWords(variable))
			}
		}
		return refuseRelease("the release would change %s, which a use command reads to record its release", variableWords(variable))
	}
	return nil
}

// endReleaseRecords marks ended each record's release of grantID, once its revoke has succeeded,
// so that a run between its release and its command runs nothing. A machine with no record has
// nothing to mark.
func endReleaseRecords(environ []string, grantID string, at time.Time) error {
	return endReleaseRecordsWith(environ, grantID, at, processStart)
}

func endReleaseRecordsWith(environ []string, grantID string, at time.Time, liveness releaseLiveness) error {
	ended, grant := at.UTC(), canonicalGrantID(grantID)
	marked := markGrantEnded(environ, grant)
	err := withReleaseRecords(environ, false, func(root *os.Root, scope releaseScope) error {
		return tidyReleaseRecords(root, scope, liveness, func(record *releaseRecord) (bool, error) {
			if record.Version != releaseRecordVersion {
				return false, fmt.Errorf("the release record %s/%d is of version %d, which this client cannot read or mark ended", releaseRecordsShown, record.PID, record.Version)
			}
			changed := false
			for i := range record.Releases {
				if canonicalGrantID(record.Releases[i].GrantID) == grant && record.Releases[i].EndedAt == nil {
					record.Releases[i].EndedAt, changed = &ended, true
				}
			}
			return changed, nil
		})
	})
	return errors.Join(noRecordsIsNil(marked), noRecordsIsNil(err))
}

// noRecordsIsNil is err, or nil where it says there are no records to mark.
func noRecordsIsNil(err error) error {
	if errors.Is(err, errNoRuntimeDir) || errors.Is(err, errors.ErrUnsupported) || errors.Is(err, errNoRecords) {
		return nil
	}
	return err
}

// markGrantEnded leaves releases/.ended-<grant>, which a run checks before its command runs. It
// takes no lock, so a holder that keeps the lock from the revoke cannot keep the mark from a run
// that began before the revoke. Only a run that began before the broker ended the grant got its
// values, and that run's record names the grant, so tidyReleaseRecords removes the mark once no
// record does.
func markGrantEnded(environ []string, grant string) error {
	base := envValue(environ, "XDG_RUNTIME_DIR")
	if base == "" {
		return errNoRuntimeDir
	}
	root, err := openReleaseRecords(base, false)
	if err != nil {
		return err
	}
	defer root.Close()
	if _, err := uuid.Parse(grant); err != nil || grant != canonicalGrantID(grant) {
		return fmt.Errorf("grant id %q is not a UUID as the broker spells one, which the mark is named by", grant)
	}
	f, err := root.OpenFile(releaseEndedPrefix+grant, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	switch {
	case errors.Is(err, fs.ErrExist):
		return nil
	case err != nil:
		return fmt.Errorf("mark grant %s ended in %s: %w", grant, releaseRecordsShown, withoutPath(err))
	}
	return f.Close()
}

// canonicalGrantID is the spelling the broker answers a grant id in, which it accepts in any of
// the spellings uuid.Parse reads.
func canonicalGrantID(id string) string {
	if parsed, err := uuid.Parse(id); err == nil {
		return parsed.String()
	}
	return id
}

// warnUnendedRecords reports a revoke whose records could not be marked ended. The grant has ended
// at the broker all the same.
func warnUnendedRecords(stderr io.Writer, prefix, grantID string) {
	if err := endReleaseRecords(os.Environ(), grantID, time.Now()); err != nil {
		fmt.Fprintf(stderr, "%s: grant %s has ended, but its release records were not marked ended: %v\n", prefix, grantID, err)
	}
}

// withReleaseRecords runs fn on the releases directory, holding its lock, for this process.
// With create unset, a releases directory, or a runtime directory, that is not there is
// errNoRecords.
func withReleaseRecords(environ []string, create bool, fn func(root *os.Root, scope releaseScope) error) error {
	unlock, err := holdReleaseRecords(environ, create, fn)
	if err != nil {
		return err
	}
	unlock()
	return nil
}

// holdReleaseRecords is withReleaseRecords, but where fn succeeds it returns still holding the
// lock, and unlock lets go of it.
func holdReleaseRecords(environ []string, create bool, fn func(root *os.Root, scope releaseScope) error) (unlock func(), err error) {
	base := envValue(environ, "XDG_RUNTIME_DIR")
	if base == "" {
		return nil, errNoRuntimeDir
	}
	namespace, err := pidNamespace()
	if err != nil {
		return nil, err
	}
	scope := releaseScope{pid: os.Getpid(), namespace: namespace}
	if err := procShowsOwnPIDs(scope.pid); err != nil {
		return nil, err
	}
	if scope.start, err = processStart(scope.pid); err != nil {
		return nil, fmt.Errorf("read this process's start in /proc: %w", err)
	}
	root, err := openReleaseRecords(base, create)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if unlock, err = lockReleaseRecords(root); err != nil {
		return nil, err
	}
	if err := fn(root, scope); err != nil {
		unlock()
		return nil, err
	}
	return unlock, nil
}

// openReleaseRecords opens $XDG_RUNTIME_DIR/agent-secrets/releases through an os.Root, so no link
// inside it leads a write outside it. It refuses XDG_RUNTIME_DIR, and each of the two directories
// under it, where it is a symbolic link, is no directory or is another user's; XDG_RUNTIME_DIR or
// an agent-secrets directory others may write in; and a releases directory others may enter at
// all. Where create is set, it makes each of the two directories mode 0700 where it is absent.
func openReleaseRecords(base string, create bool) (*os.Root, error) {
	if !filepath.IsAbs(base) {
		return nil, errors.New("XDG_RUNTIME_DIR is not an absolute path (its value is not printed), which the XDG base directory specification makes invalid")
	}
	// A trailing slash would make Lstat follow a link at the last name.
	base = filepath.Clean(base)
	err := checkRuntimePath(base)
	if errors.Is(err, fs.ErrNotExist) && !create {
		return nil, errNoRecords
	}
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(base)
	if errors.Is(err, fs.ErrNotExist) && !create {
		return nil, errNoRecords
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", runtimeDirShown, withoutPath(err))
	}
	if err := checkPrivateDir(info, runtimeDirShown, 0o022); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", runtimeDirShown, withoutPath(err))
	}
	if opened, err := root.Stat("."); err != nil || !os.SameFile(info, opened) {
		root.Close()
		return nil, fmt.Errorf("%s changed while it was opened", runtimeDirShown)
	}
	shown := runtimeDirShown
	for _, step := range []struct {
		name  string
		shuts fs.FileMode
	}{{"agent-secrets", 0o022}, {releaseRecordsDir, 0o077}} {
		shown += "/" + step.name
		next, err := openPrivateDir(root, shown, step.name, step.shuts, create)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = next
	}
	return root, nil
}

// checkRuntimePath refuses a path to XDG_RUNTIME_DIR that another user could point elsewhere, so
// that a writer and a later reader find one directory: one that passes through a directory, after
// any link on the way, that is neither root's nor this user's, or that others may write in, unless
// it is sticky and the entry the path takes there is root's or this user's, which then nobody else
// can move or replace. It follows each link before the last name as the kernel does; the last name
// itself, which openReleaseRecords checks, is not followed.
func checkRuntimePath(base string) error {
	pending := strings.Split(strings.TrimPrefix(filepath.Dir(base), "/"), "/")
	dir, links := "/", 0
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		switch name {
		case "", ".":
			continue
		case "..":
			dir = filepath.Dir(dir)
			continue
		}
		next := filepath.Join(dir, name)
		info, err := trustedEntry(dir, next, "a directory on the way to "+runtimeDirShown)
		if err != nil {
			return err
		}
		if info.Mode()&fs.ModeSymlink == 0 {
			dir = next
			continue
		}
		if links++; links > 40 {
			return fmt.Errorf("the way to %s passes through more than 40 symbolic links", runtimeDirShown)
		}
		target, err := os.Readlink(next)
		if err != nil {
			return fmt.Errorf("a link on the way to %s: %w", runtimeDirShown, withoutPath(err))
		}
		if filepath.IsAbs(target) {
			dir = "/"
		}
		pending = append(strings.Split(target, "/"), pending...)
	}
	_, err := trustedEntry(dir, filepath.Join(dir, filepath.Base(base)), runtimeDirShown)
	return err
}

// trustedEntry is the entry at path, in dir, a directory with no link on its path, where no user but
// root and this one can change what path names. shown names path in a message.
func trustedEntry(dir, path, shown string) (fs.FileInfo, error) {
	dirInfo, err := os.Lstat(dir)
	if err != nil {
		return nil, fmt.Errorf("a directory on the way to %s: %w", runtimeDirShown, withoutPath(err))
	}
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", shown, withoutPath(err))
	}
	me := os.Getuid()
	ours := func(info fs.FileInfo) bool {
		uid, known := fileowner.Of(info)
		return !known || uid == 0 || uid == me
	}
	switch {
	case !ours(dirInfo):
		return nil, fmt.Errorf("a directory on the way to %s is another user's", runtimeDirShown)
	case dirInfo.Mode().Perm()&0o022 == 0, dirInfo.Mode()&fs.ModeSticky != 0 && ours(info):
		return info, nil
	}
	return nil, fmt.Errorf("a directory on the way to %s lets other users write in it", runtimeDirShown)
}

func openPrivateDir(parent *os.Root, shown, name string, shuts fs.FileMode, create bool) (*os.Root, error) {
	if create {
		if err := parent.Mkdir(name, 0o700); err == nil {
			if err := parent.Chmod(name, 0o700); err != nil {
				return nil, fmt.Errorf("make %s private: %w", shown, withoutPath(err))
			}
		} else if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("make %s: %w", shown, withoutPath(err))
		}
	}
	info, err := parent.Lstat(name)
	if errors.Is(err, fs.ErrNotExist) && !create {
		return nil, errNoRecords
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", shown, withoutPath(err))
	}
	if err := checkPrivateDir(info, shown, shuts); err != nil {
		return nil, err
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", shown, withoutPath(err))
	}
	if opened, err := dir.Stat("."); err != nil || !os.SameFile(info, opened) {
		dir.Close()
		return nil, fmt.Errorf("%s changed while it was opened", shown)
	}
	return dir, nil
}

func checkPrivateDir(info fs.FileInfo, shown string, shuts fs.FileMode) error {
	switch uid, known := fileowner.Of(info); {
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s is a symbolic link, which no record is written through", shown)
	case !info.IsDir():
		return fmt.Errorf("%s is not a directory", shown)
	case known && uid != os.Getuid():
		return fmt.Errorf("%s is owned by uid %d, not this user (uid %d)", shown, uid, os.Getuid())
	case info.Mode().Perm()&shuts != 0:
		return fmt.Errorf("%s is mode %04o, which lets other users in; run: chmod 700 \"%s\"", shown, info.Mode().Perm(), shown)
	}
	return nil
}

// withoutPath is err without the path an fs.PathError or os.LinkError names, which holds
// XDG_RUNTIME_DIR's value.
func withoutPath(err error) error {
	var path *fs.PathError
	if errors.As(err, &path) {
		return path.Err
	}
	var link *os.LinkError
	if errors.As(err, &link) {
		return link.Err
	}
	return err
}

// ownRecord is the record this run adds its release to: the one its process already holds, as a
// process that a use command ran a use command in does, or else a new one, which replaces anything
// at its name that is no regular file. A record it cannot read,
// or one of another version for this process, it does not replace, since that would lose what it
// names; nor one of another pid namespace that has this pid.
func ownRecord(root *os.Root, scope releaseScope) (releaseRecord, error) {
	name := strconv.Itoa(scope.pid)
	fresh := releaseRecord{Version: releaseRecordVersion, PID: scope.pid, PIDNamespace: scope.namespace, StartTime: scope.start}
	record, err := readReleaseRecord(root, name)
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, errNotRegular):
		return fresh, nil
	case err != nil:
		return releaseRecord{}, fmt.Errorf("the release record %s/%s cannot be read (%v), and a run does not replace a record it cannot read; remove it once no process holds what it names", releaseRecordsShown, name, err)
	case record.PIDNamespace != scope.namespace:
		return releaseRecord{}, fmt.Errorf("the release record %s/%s is of pid namespace %s, not this process's %s: the records of two pid namespaces cannot share one XDG_RUNTIME_DIR", releaseRecordsShown, name, record.PIDNamespace, scope.namespace)
	case record.StartTime != scope.start:
		return fresh, nil
	case record.Version != releaseRecordVersion:
		return releaseRecord{}, fmt.Errorf("the release record %s/%s is of version %d, which this client cannot add to", releaseRecordsShown, name, record.Version)
	}
	return record, nil
}

// tidyReleaseRecords removes each record whose process is gone, and hands each other record to
// keep, which may change it. A record is gone only on evidence: one of this pid namespace, while
// /proc answers for this process, whose pid names no process, a process that has ended, or one
// that started at another time. A record of another pid namespace, or one whose process cannot be
// read, stays. A file that it cannot read as a record stays, and so does its error.
func tidyReleaseRecords(root *os.Root, scope releaseScope, liveness releaseLiveness, keep func(record *releaseRecord) (bool, error)) error {
	dir, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("read %s: %w", releaseRecordsShown, withoutPath(err))
	}
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return fmt.Errorf("read %s: %w", releaseRecordsShown, withoutPath(err))
	}
	_, procErr := liveness(scope.pid)
	var errs error
	named, allNamed := map[string]bool{}, true
	for _, entry := range entries {
		pid, ok := recordPID(entry.Name())
		if !ok {
			continue
		}
		record, err := readReleaseRecord(root, entry.Name())
		if err != nil {
			allNamed = false
			errs = errors.Join(errs, fmt.Errorf("the release record %s/%s cannot be read: %w", releaseRecordsShown, entry.Name(), err))
			continue
		}
		if procErr == nil && record.PIDNamespace == scope.namespace {
			start, err := liveness(pid)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, errProcessGone) || err == nil && start != record.StartTime {
				_ = root.Remove(entry.Name())
				continue
			}
		}
		allNamed = allNamed && record.Version == releaseRecordVersion
		for _, release := range record.Releases {
			named[canonicalGrantID(release.GrantID)] = true
		}
		if keep == nil {
			continue
		}
		changed, err := keep(&record)
		if err == nil && changed {
			err = putReleaseRecord(root, record, releaseRecordMaxBytes)
		}
		errs = errors.Join(errs, err)
	}
	for _, entry := range entries {
		if grant, ok := strings.CutPrefix(entry.Name(), releaseEndedPrefix); ok && allNamed && !named[grant] {
			_ = root.Remove(entry.Name())
		}
	}
	return errs
}

// recordPID is the pid a record's file name gives: decimal digits, with no sign and no leading
// zero, which is how strconv.Itoa writes a pid.
func recordPID(name string) (int, bool) {
	pid, err := strconv.Atoi(name)
	if err != nil || pid <= 0 || strconv.Itoa(pid) != name {
		return 0, false
	}
	return pid, true
}

// readReleaseRecord reads releases/<name>. A record of another version answers its first four
// fields alone, with nil Releases. A name that holds no regular file is errNotRegular: no writer
// puts one there, since each renames a regular file into place.
func readReleaseRecord(root *os.Root, name string) (releaseRecord, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return releaseRecord{}, withoutPath(err)
	}
	if !info.Mode().IsRegular() {
		return releaseRecord{}, errNotRegular
	}
	f, err := root.Open(name)
	if err != nil {
		return releaseRecord{}, withoutPath(err)
	}
	defer f.Close()
	if opened, err := f.Stat(); err != nil || !os.SameFile(info, opened) {
		return releaseRecord{}, errors.New("it changed while it was opened")
	}
	data, err := io.ReadAll(io.LimitReader(f, releaseRecordMaxBytes+1))
	if err != nil {
		return releaseRecord{}, withoutPath(err)
	}
	if len(data) > releaseRecordMaxBytes {
		return releaseRecord{}, fmt.Errorf("it is longer than %d bytes", releaseRecordMaxBytes)
	}
	var record releaseRecord
	if err := json.Unmarshal(data, &struct {
		Version      *int    `json:"version"`
		PID          *int    `json:"pid"`
		PIDNamespace *string `json:"pid_namespace"`
		StartTime    *string `json:"start_time"`
	}{&record.Version, &record.PID, &record.PIDNamespace, &record.StartTime}); err != nil {
		return releaseRecord{}, err
	}
	if strconv.Itoa(record.PID) != name {
		return releaseRecord{}, fmt.Errorf("it names pid %d", record.PID)
	}
	if record.Version == releaseRecordVersion {
		if err := json.Unmarshal(data, &record); err != nil {
			return releaseRecord{}, err
		}
	}
	return record, nil
}

// putReleaseRecord replaces releases/<pid> with record: written in full to a file only the lock's
// holder writes, made owner-only, then renamed into place, so a reader sees the old record or the
// new one, and a link left at either name is replaced and never followed. A record longer than
// limit is never written: releaseRecordWriteMaxBytes for a run, and releaseRecordMaxBytes, all a
// reader takes, for a revoke.
func putReleaseRecord(root *os.Root, record releaseRecord, limit int) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if len(data) > limit {
		return fmt.Errorf("the release record would be %d bytes, more than the %d it may take", len(data), limit)
	}
	if err := root.Remove(releaseTempName); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clear the release record's temporary file: %w", withoutPath(err))
	}
	f, err := root.OpenFile(releaseTempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("write the release record: %w", withoutPath(err))
	}
	defer root.Remove(releaseTempName)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return fmt.Errorf("make the release record private: %w", withoutPath(err))
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("write the release record: %w", withoutPath(err))
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write the release record: %w", withoutPath(err))
	}
	if err := root.Rename(releaseTempName, strconv.Itoa(record.PID)); err != nil {
		return fmt.Errorf("put the release record in place: %w", withoutPath(err))
	}
	return nil
}

// lookupEnv is the value environ gives key, as envValue reads it, and whether it gives one.
func lookupEnv(environ []string, key string) (string, bool) {
	value, found := "", false
	for _, e := range environ {
		if k, v, ok := strings.Cut(e, "="); ok && k == key {
			value, found = v, true
		}
	}
	return value, found
}
