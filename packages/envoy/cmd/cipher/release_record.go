package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/fileowner"
)

// A release record names, for one process that a use command became, each grant whose values it
// holds, so that whoever ends a session can find the processes that still hold that session's
// values and stop them. docs/site/src/content/docs/broker/guides/revoke-a-session.md documents
// the format for those readers.
const (
	releaseRecordVersion  = 1
	releaseRecordsDir     = "releases"
	releaseLockName       = ".lock"
	releaseTempName       = ".writing"
	releaseRecordMaxBytes = 1 << 20
)

// releasedPair is one variable a release put a granted name's value, or its placeholder, in.
type releasedPair struct {
	Name     string `json:"name"`
	Variable string `json:"variable"`
}

// recordedRelease is one release in a record. SessionID is the session this command named
// (requestSessionID), nil for none, which can differ from the session whose request got the grant
// when the broker answered with a live grant of the enrollment's. EndedAt is when a revoke on this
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

// releaseRecord is the file releases/<pid>. StartTime is field 22 of /proc/<pid>/stat as it was
// written, which exec leaves as it is, so a record whose start differs names an earlier process of
// that pid. A process holds a release for each use command it became, since one that runs another
// keeps the first one's variables.
type releaseRecord struct {
	Version   int               `json:"version"`
	PID       int               `json:"pid"`
	StartTime string            `json:"start_time"`
	Releases  []recordedRelease `json:"releases"`
}

// errNoRuntimeDir is a run with XDG_RUNTIME_DIR unset, which writes no record: the session that
// would read the records has the same environment, so it knows that there are none.
var errNoRuntimeDir = errors.New("XDG_RUNTIME_DIR is unset")

// recordRelease writes this process's release record before the command takes its place. A record
// it cannot write leaves the command to run with a warning: the record helps end a session and
// grants nothing, so it never stops a command.
func recordRelease(environ []string, release recordedRelease, stderr io.Writer) {
	err := writeReleaseRecord(environ, os.Getpid(), release)
	if err == nil || errors.Is(err, errNoRuntimeDir) || errors.Is(err, errors.ErrUnsupported) {
		return
	}
	fmt.Fprintf(stderr, "agent-secrets: no release record names this command (%v), so ending its session will not find it to stop it\n", err)
}

func writeReleaseRecord(environ []string, pid int, release recordedRelease) error {
	start, err := processStart(pid)
	if err != nil {
		return err
	}
	root, err := openReleaseRecords(environ, true)
	if err != nil {
		return err
	}
	defer root.Close()
	unlock, err := lockReleaseRecords(root)
	if err != nil {
		return err
	}
	defer unlock()
	tidyReleaseRecords(root, func(int, *releaseRecord) error { return nil })
	record := releaseRecord{Version: releaseRecordVersion, PID: pid, StartTime: start}
	if held, err := readReleaseRecord(root, strconv.Itoa(pid)); err == nil && held.Version == releaseRecordVersion && held.StartTime == start {
		record.Releases = held.Releases
	}
	record.Releases = append(record.Releases, release)
	return putReleaseRecord(root, record)
}

// endReleaseRecords marks ended each live record's release of grantID, once its revoke has
// succeeded. A machine with no record has nothing to mark.
func endReleaseRecords(environ []string, grantID string, at time.Time) error {
	root, err := openReleaseRecords(environ, false)
	if errors.Is(err, errNoRuntimeDir) || errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer root.Close()
	unlock, err := lockReleaseRecords(root)
	if errors.Is(err, errors.ErrUnsupported) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()
	ended := at.UTC()
	return tidyReleaseRecords(root, func(_ int, record *releaseRecord) error {
		if record.Version != releaseRecordVersion {
			return nil
		}
		changed := false
		for i := range record.Releases {
			if record.Releases[i].GrantID == grantID && record.Releases[i].EndedAt == nil {
				record.Releases[i].EndedAt, changed = &ended, true
			}
		}
		if !changed {
			return nil
		}
		return putReleaseRecord(root, *record)
	})
}

// warnUnendedRecords reports a revoke whose records could not be marked ended. The grant has ended
// at the broker all the same.
func warnUnendedRecords(stderr io.Writer, prefix, grantID string) {
	if err := endReleaseRecords(os.Environ(), grantID, time.Now()); err != nil {
		fmt.Fprintf(stderr, "%s: grant %s has ended, but its release records were not marked ended: %v\n", prefix, grantID, err)
	}
}

// openReleaseRecords opens $XDG_RUNTIME_DIR/agent-secrets/releases through an os.Root, so no link
// inside it leads a write outside it. It makes each of the two directories mode 0700 where create
// is set and it is absent. It refuses either one that is a symbolic link, is no directory or is
// another user's, an agent-secrets directory others may write in, and a releases directory others
// may enter at all.
func openReleaseRecords(environ []string, create bool) (*os.Root, error) {
	base := envValue(environ, "XDG_RUNTIME_DIR")
	if base == "" {
		return nil, errNoRuntimeDir
	}
	if !filepath.IsAbs(base) {
		return nil, fmt.Errorf("XDG_RUNTIME_DIR %q is not an absolute path, which the XDG base directory specification makes invalid", base)
	}
	root, err := os.OpenRoot(base)
	if err != nil {
		return nil, fmt.Errorf("open XDG_RUNTIME_DIR: %w", err)
	}
	path := base
	for _, step := range []struct {
		name  string
		shuts fs.FileMode
	}{{"agent-secrets", 0o022}, {releaseRecordsDir, 0o077}} {
		path = filepath.Join(path, step.name)
		next, err := openPrivateDir(root, path, step.name, step.shuts, create)
		root.Close()
		if err != nil {
			return nil, err
		}
		root = next
	}
	return root, nil
}

func openPrivateDir(parent *os.Root, path, name string, shuts fs.FileMode, create bool) (*os.Root, error) {
	if create {
		if err := parent.Mkdir(name, 0o700); err == nil {
			if err := parent.Chmod(name, 0o700); err != nil {
				return nil, fmt.Errorf("make %s private: %w", path, err)
			}
		} else if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("make %s: %w", path, err)
		}
	}
	info, err := parent.Lstat(name)
	if err != nil {
		return nil, err
	}
	switch uid, known := fileowner.Of(info); {
	case info.Mode()&fs.ModeSymlink != 0:
		return nil, fmt.Errorf("%s is a symbolic link, which no record is written through", path)
	case !info.IsDir():
		return nil, fmt.Errorf("%s is not a directory", path)
	case known && uid != os.Getuid():
		return nil, fmt.Errorf("%s is owned by uid %d, not this user (uid %d)", path, uid, os.Getuid())
	case info.Mode().Perm()&shuts != 0:
		return nil, fmt.Errorf("%s is mode %04o, which lets other users in; run: chmod 700 %s", path, info.Mode().Perm(), path)
	}
	dir, err := parent.OpenRoot(name)
	if err != nil {
		return nil, fmt.Errorf("open %s: %w", path, err)
	}
	if opened, err := dir.Stat("."); err != nil || !os.SameFile(info, opened) {
		dir.Close()
		return nil, fmt.Errorf("%s changed while it was opened", path)
	}
	return dir, nil
}

// tidyReleaseRecords removes each record whose process is gone or whose pid another process now
// has, and hands each other record to keep, which may rewrite it. A file it cannot read as a
// record stays: it may be another release's.
func tidyReleaseRecords(root *os.Root, keep func(pid int, record *releaseRecord) error) error {
	dir, err := root.Open(".")
	if err != nil {
		return fmt.Errorf("read the release records: %w", err)
	}
	entries, err := dir.ReadDir(-1)
	dir.Close()
	if err != nil {
		return fmt.Errorf("read the release records: %w", err)
	}
	var kept error
	for _, entry := range entries {
		pid, ok := recordPID(entry.Name())
		if !ok {
			continue
		}
		record, err := readReleaseRecord(root, entry.Name())
		if err != nil {
			continue
		}
		if start, err := processStart(pid); err != nil || start != record.StartTime {
			_ = root.Remove(entry.Name())
			continue
		}
		kept = errors.Join(kept, keep(pid, &record))
	}
	return kept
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

func readReleaseRecord(root *os.Root, name string) (releaseRecord, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return releaseRecord{}, err
	}
	if !info.Mode().IsRegular() {
		return releaseRecord{}, fmt.Errorf("the release record %s is not a regular file", name)
	}
	f, err := root.Open(name)
	if err != nil {
		return releaseRecord{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, releaseRecordMaxBytes+1))
	if err != nil {
		return releaseRecord{}, err
	}
	if len(data) > releaseRecordMaxBytes {
		return releaseRecord{}, fmt.Errorf("the release record %s is longer than %d bytes", name, releaseRecordMaxBytes)
	}
	var record releaseRecord
	if err := json.Unmarshal(data, &record); err != nil {
		return releaseRecord{}, err
	}
	if strconv.Itoa(record.PID) != name {
		return releaseRecord{}, fmt.Errorf("the release record %s names pid %d", name, record.PID)
	}
	return record, nil
}

// putReleaseRecord replaces releases/<pid> with record: written in full to a file only the lock's
// holder writes, made owner-only, then renamed into place, so a reader sees the old record or the
// new one, and a link left at either name is replaced and never followed.
func putReleaseRecord(root *os.Root, record releaseRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	if err := root.Remove(releaseTempName); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("clear the release record's temporary file: %w", err)
	}
	f, err := root.OpenFile(releaseTempName, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("write the release record: %w", err)
	}
	defer root.Remove(releaseTempName)
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return fmt.Errorf("make the release record private: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("write the release record: %w", err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write the release record: %w", err)
	}
	if err := root.Rename(releaseTempName, strconv.Itoa(record.PID)); err != nil {
		return fmt.Errorf("put the release record in place: %w", err)
	}
	return nil
}
