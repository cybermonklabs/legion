package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// goneProcess is a pid no Linux process has: pids stay below PID_MAX_LIMIT, 2^22 on a 64-bit kernel.
const goneProcess = 1 << 22

// recordFile is the release record's documented format, read apart from the code that writes it.
type recordFile struct {
	Version   int    `json:"version"`
	PID       int    `json:"pid"`
	StartTime string `json:"start_time"`
	Releases  []struct {
		GrantID   string     `json:"grant_id"`
		RequestID string     `json:"request_id"`
		SessionID *string    `json:"session_id"`
		ExpiresAt *time.Time `json:"expires_at"`
		EndedAt   *time.Time `json:"ended_at"`
		Names     []struct {
			Name     string `json:"name"`
			Variable string `json:"variable"`
		} `json:"names"`
	} `json:"releases"`
}

// heldUse is a use command whose child prints its pid, which is the use command's own, and then
// holds its values until its standard input closes.
type heldUse struct {
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stderr strings.Builder
	pid    int
	code   int
	ended  bool
}

func (r *pendingRig) startHeld(session string, names ...string) *heldUse {
	r.t.Helper()
	r.machine.env["OMP_SESSION_ID"] = session
	args := slices.Concat(names, []string{"--reason", "read the invoices", "--ttl", firstTTL, "--wait", "0s", "--", "sh", "-c", `printf '%s\n' "$$"; read -r _ || :`})
	h := &heldUse{cmd: r.machine.command(args...)}
	h.cmd.Stderr = &h.stderr
	var err error
	if h.stdin, err = h.cmd.StdinPipe(); err != nil {
		r.t.Fatal(err)
	}
	stdout, err := h.cmd.StdoutPipe()
	if err != nil {
		r.t.Fatal(err)
	}
	if err := h.cmd.Start(); err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { h.end() })
	line, err := bufio.NewReader(stdout).ReadString('\n')
	if err != nil {
		code := h.end()
		r.t.Fatalf("use command %v: exit %d, stderr %q; want its child to print its pid", names, code, h.stderr.String())
	}
	if h.pid, err = strconv.Atoi(strings.TrimSpace(line)); err != nil {
		r.t.Fatalf("use command %v printed %q, not a pid", names, line)
	}
	return h
}

func (h *heldUse) end() int {
	if !h.ended {
		h.ended = true
		_ = h.stdin.Close()
		_ = h.cmd.Wait()
		h.code = h.cmd.ProcessState.ExitCode()
	}
	return h.code
}

func plantRecord(t *testing.T, dir string, pid int, start, grant string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"version": 1, "pid": pid, "start_time": start,
		"releases": []map[string]any{{"grant_id": grant, "request_id": "planted", "session_id": nil, "expires_at": nil, "ended_at": nil, "names": []any{}}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, strconv.Itoa(pid))
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func requireGone(t *testing.T, path, why string) {
	t.Helper()
	if _, err := os.Lstat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("%s is still there (stat error %v); want it removed: %s", path, err, why)
	}
}

func (r *pendingRig) readRecord(dir string, pid int) recordFile {
	r.t.Helper()
	path := filepath.Join(dir, strconv.Itoa(pid))
	info, err := os.Lstat(path)
	if err != nil {
		r.t.Fatalf("the release record of pid %d: %v", pid, err)
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
		r.t.Errorf("the release record %s is %s; want a regular file of mode 0600", path, info.Mode())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	if bytes.Contains(data, []byte(renewalSecretValue)) {
		r.t.Errorf("the release record %s holds the secret's value: %s", path, data)
	}
	var record recordFile
	if err := json.Unmarshal(data, &record); err != nil {
		r.t.Fatalf("the release record %s is no JSON record: %v: %s", path, err, data)
	}
	stat, _ := r.statFields(pid)
	if record.Version != 1 || record.PID != pid || len(stat) < 20 || record.StartTime != stat[19] {
		r.t.Errorf("the release record %s names version %d, pid %d, start %q; want version 1, pid %d and the start /proc/%d/stat gives, %q",
			path, record.Version, record.PID, record.StartTime, pid, pid, stat)
	}
	return record
}

// TestAUseCommandRecordsItsReleaseUntilItsGrantIsRevoked: before it runs its command, a use command
// writes an owner-only record of its release under $XDG_RUNTIME_DIR/agent-secrets/releases/<pid>,
// the pid its command runs as: the grant, the request, the session, the process's start and each
// name with the variable it went in, and no value. A revoke of the grant marks every live record of
// it ended, and each run removes the records of processes that are gone or whose pid another
// process took.
func TestAUseCommandRecordsItsReleaseUntilItsGrantIsRevoked(t *testing.T) {
	t.Parallel()
	rig := newPendingRig(t)
	rig.broker.Decide(t, *rig.first.RecordID, true)
	grant, _, live := rig.grantOf(rig.first.RequestID)
	if !live {
		t.Fatal("session A's approval did not create a live grant")
	}
	base := filepath.Join(rig.machine.runtime, "agent-secrets")
	releases := filepath.Join(base, "releases")

	aliased := rig.startHeld("session-a", "TEST_SECRET=ALIAS")
	for _, dir := range []string{base, releases} {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() || info.Mode().Perm() != 0o700 {
			t.Fatalf("%s: %v, stat error %v; want a directory of mode 0700", dir, info, err)
		}
	}
	gone := plantRecord(t, releases, goneProcess, "1", grant)
	taken := plantRecord(t, releases, os.Getpid(), "1", grant)
	bare := rig.startHeld("session-a", "TEST_SECRET")
	requireGone(t, gone, "its pid names no process")
	requireGone(t, taken, "its pid names a process that started at another time")

	for _, row := range []struct {
		held     *heldUse
		variable string
	}{{aliased, "ALIAS"}, {bare, "TEST_SECRET"}} {
		record := rig.readRecord(releases, row.held.pid)
		if len(record.Releases) != 1 {
			t.Fatalf("the record of TEST_SECRET into %s holds %d releases; want 1: %+v", row.variable, len(record.Releases), record)
		}
		got := record.Releases[0]
		if got.GrantID != grant || got.RequestID != rig.first.RequestID || got.SessionID == nil || *got.SessionID != "session-a" ||
			got.ExpiresAt == nil || got.EndedAt != nil || len(got.Names) != 1 || got.Names[0].Name != "TEST_SECRET" || got.Names[0].Variable != row.variable {
			t.Errorf("the record of TEST_SECRET into %s is %+v; want grant %s, request %s, session-a, an expiry, not ended, and TEST_SECRET in %s",
				row.variable, got, grant, rig.first.RequestID, row.variable)
		}
	}

	stale := plantRecord(t, releases, goneProcess, "1", grant)
	if code, out, stderr := rig.as("session-a", "revoke", grant); code != 0 {
		t.Fatalf("revoke %s: exit %d, stdout %q, stderr %q", grant, code, out, stderr)
	}
	requireGone(t, stale, "a revoke leaves no record of a process that is gone")
	for _, held := range []*heldUse{aliased, bare} {
		record := rig.readRecord(releases, held.pid)
		if len(record.Releases) != 1 || record.Releases[0].GrantID != grant || record.Releases[0].EndedAt == nil {
			t.Errorf("after the revoke, the record of pid %d is %+v; want grant %s marked ended", held.pid, record, grant)
		}
	}
	for _, held := range []*heldUse{aliased, bare} {
		if code := held.end(); code != 0 {
			t.Errorf("the held use command of pid %d: exit %d, stderr %q; want 0", held.pid, code, held.stderr.String())
		}
	}
}

func unitRelease(grant string) recordedRelease {
	session := "session-unit"
	return recordedRelease{GrantID: grant, RequestID: "request-of-" + grant, SessionID: &session, Names: []releasedPair{{Name: "DEMO", Variable: "DEMO"}}}
}

func ownRecordPath(runtime string) string {
	return filepath.Join(runtime, "agent-secrets", "releases", strconv.Itoa(os.Getpid()))
}

func readOwnRecord(t *testing.T, runtime string) releaseRecord {
	t.Helper()
	data, err := os.ReadFile(ownRecordPath(runtime))
	if err != nil {
		t.Fatal(err)
	}
	var record releaseRecord
	if err := json.Unmarshal(data, &record); err != nil {
		t.Fatalf("%s: %v", data, err)
	}
	return record
}

func makeRecordDirs(t *testing.T, runtime string, base, releases fs.FileMode) string {
	t.Helper()
	dir := filepath.Join(runtime, "agent-secrets", "releases")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for path, mode := range map[string]fs.FileMode{filepath.Dir(dir): base, dir: releases} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestAReleaseRecordsEachNameWithTheVariableItWentIn: NAME goes in NAME and NAME=VARIABLE in
// VARIABLE alone, and the record says which.
func TestAReleaseRecordsEachNameWithTheVariableItWentIn(t *testing.T) {
	t.Parallel()
	args, err := parseNameArgs([]string{"PLAIN", "MOVED=ELSEWHERE"})
	if err != nil {
		t.Fatal(err)
	}
	released, err := releasedVariables(nil, args, map[string]string{"PLAIN": "plain-value", "MOVED": "moved-value"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if want := []releasedPair{{Name: "PLAIN", Variable: "PLAIN"}, {Name: "MOVED", Variable: "ELSEWHERE"}}; !slices.Equal(released.pairs, want) {
		t.Errorf("the release's pairs are %+v; want %+v", released.pairs, want)
	}
}

// TestARunThatRunsAnotherKeepsBothReleases: a use command that runs another as the same process
// leaves that process holding both runs' values, so its record holds both releases; a record an
// earlier process of the pid left is replaced.
func TestARunThatRunsAnotherKeepsBothReleases(t *testing.T) {
	t.Parallel()
	runtime := t.TempDir()
	environ := []string{"XDG_RUNTIME_DIR=" + runtime}
	releases := makeRecordDirs(t, runtime, 0o700, 0o700)
	plantRecord(t, releases, os.Getpid(), "1", "grant-of-an-earlier-process")
	for _, grant := range []string{"grant-outer", "grant-inner"} {
		if err := writeReleaseRecord(environ, os.Getpid(), unitRelease(grant)); err != nil {
			t.Fatal(err)
		}
	}
	record := readOwnRecord(t, runtime)
	if len(record.Releases) != 2 || record.Releases[0].GrantID != "grant-outer" || record.Releases[1].GrantID != "grant-inner" {
		t.Errorf("the record holds %+v; want grant-outer, then grant-inner", record.Releases)
	}
}

// TestNoReleaseRecordIsWrittenThroughALink: a link where a directory of the records should be
// stops the write, and one at the record's own name is replaced, never followed.
func TestNoReleaseRecordIsWrittenThroughALink(t *testing.T) {
	t.Parallel()
	for _, linked := range []string{"agent-secrets", filepath.Join("agent-secrets", "releases")} {
		t.Run(linked+" is a link", func(t *testing.T) {
			t.Parallel()
			runtime, elsewhere := t.TempDir(), t.TempDir()
			if err := os.MkdirAll(filepath.Dir(filepath.Join(runtime, linked)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, filepath.Join(runtime, linked)); err != nil {
				t.Fatal(err)
			}
			var stderr strings.Builder
			recordRelease([]string{"XDG_RUNTIME_DIR=" + runtime}, unitRelease("grant-one"), &stderr)
			if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
				t.Errorf("the link's target holds %d entries (read error %v); want none", len(entries), err)
			}
			if !strings.Contains(stderr.String(), "is a symbolic link") || !strings.Contains(stderr.String(), "no release record names this command") {
				t.Errorf("stderr %q; want the warning that names the link", stderr.String())
			}
		})
	}
	t.Run("the record's name is a link", func(t *testing.T) {
		t.Parallel()
		runtime := t.TempDir()
		target := filepath.Join(t.TempDir(), "target")
		if err := os.WriteFile(target, []byte("kept"), 0o600); err != nil {
			t.Fatal(err)
		}
		makeRecordDirs(t, runtime, 0o700, 0o700)
		if err := os.Symlink(target, ownRecordPath(runtime)); err != nil {
			t.Fatal(err)
		}
		if err := writeReleaseRecord([]string{"XDG_RUNTIME_DIR=" + runtime}, os.Getpid(), unitRelease("grant-one")); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(target); err != nil || string(data) != "kept" {
			t.Errorf("the link's target holds %q (read error %v); want it untouched", data, err)
		}
		if info, err := os.Lstat(ownRecordPath(runtime)); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Errorf("the record is %v (stat error %v); want a regular file of mode 0600 in the link's place", info, err)
		}
	})
}

// TestReleaseRecordsStayOutOfADirectoryOthersCanReach: no record goes in a releases directory
// another user may enter, or under an agent-secrets directory another user may write in; one that
// another user may only read is the one the key directory may already be.
func TestReleaseRecordsStayOutOfADirectoryOthersCanReach(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		base, releases fs.FileMode
		written        bool
	}{
		{"a releases directory others may enter", 0o700, 0o711, false},
		{"an agent-secrets directory others may write in", 0o730, 0o700, false},
		{"an agent-secrets directory others may read", 0o755, 0o700, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			runtime := t.TempDir()
			makeRecordDirs(t, runtime, row.base, row.releases)
			var stderr strings.Builder
			recordRelease([]string{"XDG_RUNTIME_DIR=" + runtime}, unitRelease("grant-one"), &stderr)
			_, err := os.Lstat(ownRecordPath(runtime))
			switch {
			case row.written && (err != nil || stderr.Len() != 0):
				t.Errorf("stat error %v, stderr %q; want the record written and no warning", err, stderr.String())
			case !row.written && (!errors.Is(err, fs.ErrNotExist) || !strings.Contains(stderr.String(), "which lets other users in")):
				t.Errorf("stat error %v, stderr %q; want no record and the warning that names the mode", err, stderr.String())
			}
		})
	}
}

// TestARunWithoutXDGRuntimeDirWritesNoRecordAndSaysNothing: with XDG_RUNTIME_DIR unset, the run
// writes no record and, since the session that would read the records has the same environment
// and so knows there are none, warns of nothing; a revoke has nothing to mark.
func TestARunWithoutXDGRuntimeDirWritesNoRecordAndSaysNothing(t *testing.T) {
	t.Parallel()
	environ := []string{"HOME=" + t.TempDir()}
	if err := writeReleaseRecord(environ, os.Getpid(), unitRelease("grant-one")); !errors.Is(err, errNoRuntimeDir) {
		t.Errorf("writeReleaseRecord without XDG_RUNTIME_DIR = %v; want errNoRuntimeDir", err)
	}
	var stderr strings.Builder
	recordRelease(environ, unitRelease("grant-one"), &stderr)
	if stderr.Len() != 0 {
		t.Errorf("stderr %q; want nothing", stderr.String())
	}
	if err := endReleaseRecords(environ, "grant-one", time.Now()); err != nil {
		t.Errorf("endReleaseRecords without XDG_RUNTIME_DIR = %v; want nil", err)
	}
}

// TestARelativeXDGRuntimeDirIsRefused: a relative XDG_RUNTIME_DIR names a different directory for
// each working directory, so a reader would look somewhere else; the run writes nothing there and
// says why.
func TestARelativeXDGRuntimeDirIsRefused(t *testing.T) {
	t.Parallel()
	var stderr strings.Builder
	recordRelease([]string{"XDG_RUNTIME_DIR=relative/runtime"}, unitRelease("grant-one"), &stderr)
	if !strings.Contains(stderr.String(), "is not an absolute path") || !strings.Contains(stderr.String(), "no release record names this command") {
		t.Errorf("stderr %q; want the warning that names the relative path", stderr.String())
	}
	if _, err := os.Lstat("relative"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat of ./relative: %v; want it absent", err)
	}
}

// TestARevokeMarksOnlyLiveRecordsOfItsGrant: a revoke marks its grant's release ended, once, in
// each record whose process still runs, removes the records of processes that are gone, and leaves
// every other release and every file that is no record as it was.
func TestARevokeMarksOnlyLiveRecordsOfItsGrant(t *testing.T) {
	t.Parallel()
	runtime := t.TempDir()
	environ := []string{"XDG_RUNTIME_DIR=" + runtime}
	for _, grant := range []string{"grant-a", "grant-b"} {
		if err := writeReleaseRecord(environ, os.Getpid(), unitRelease(grant)); err != nil {
			t.Fatal(err)
		}
	}
	releases := filepath.Join(runtime, "agent-secrets", "releases")
	gone := plantRecord(t, releases, goneProcess, "1", "grant-a")
	notes := filepath.Join(releases, "0042")
	if err := os.WriteFile(notes, []byte("not a record"), 0o600); err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{first, first.Add(time.Hour)} {
		if err := endReleaseRecords(environ, "grant-a", at); err != nil {
			t.Fatal(err)
		}
	}
	record := readOwnRecord(t, runtime)
	if len(record.Releases) != 2 || record.Releases[0].EndedAt == nil || !record.Releases[0].EndedAt.Equal(first) || record.Releases[1].EndedAt != nil {
		t.Errorf("the record holds %+v; want grant-a ended at %s and grant-b not ended", record.Releases, first)
	}
	requireGone(t, gone, "its pid names no process")
	if data, err := os.ReadFile(notes); err != nil || string(data) != "not a record" {
		t.Errorf("%s holds %q (read error %v); want it untouched", notes, data, err)
	}
}

// TestAZombieHoldsNoValues: a process that has exited but is not yet reaped has freed its memory,
// so its record is stale.
func TestAZombieHoldsNoValues(t *testing.T) {
	t.Parallel()
	child := exec.Command("true")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	defer child.Wait()
	testwait.Eventually(t, "the unreaped child to become a zombie", func() bool {
		_, err := processStart(child.Process.Pid)
		return errors.Is(err, errProcessGone)
	})
	if _, err := processStart(os.Getpid()); err != nil {
		t.Errorf("processStart of this running process: %v", err)
	}
}
