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
	Version      int    `json:"version"`
	PID          int    `json:"pid"`
	PIDNamespace string `json:"pid_namespace"`
	StartTime    string `json:"start_time"`
	Releases     []struct {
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

func ownNamespace(t *testing.T) string {
	t.Helper()
	namespace, err := os.Readlink("/proc/self/ns/pid")
	if err != nil {
		t.Fatal(err)
	}
	return namespace
}

// plantRecord writes a record of this pid namespace, as an earlier process would have.
func plantRecord(t *testing.T, dir string, pid int, start, grant string) string {
	t.Helper()
	return plantRecordOf(t, dir, pid, ownNamespace(t), start, grant)
}

func plantRecordOf(t *testing.T, dir string, pid int, namespace, start, grant string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"version": 1, "pid": pid, "pid_namespace": namespace, "start_time": start,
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
	if record.Version != 1 || record.PID != pid || len(stat) < 20 || record.StartTime != stat[19] || record.PIDNamespace != ownNamespace(r.t) {
		r.t.Errorf("the release record %s names version %d, pid %d, start %q, pid namespace %q; want version 1, pid %d, the start /proc/%d/stat gives, %q, and %q",
			path, record.Version, record.PID, record.StartTime, record.PIDNamespace, pid, pid, stat, ownNamespace(r.t))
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

	if err := os.Chmod(releases, 0o711); err != nil {
		t.Fatal(err)
	}
	code, out, stderr := rig.as("session-a", "TEST_SECRET", "--reason", "read the invoices", "--ttl", firstTTL, "--wait", "0s", "--", "sh", "-c", "echo ran")
	if code != 1 || out != "" || !strings.Contains(stderr, "lets other users in") || !strings.Contains(stderr, "nothing was run") || strings.Contains(stderr, rig.machine.runtime) {
		t.Errorf("a use command whose releases directory others may enter: exit %d, stdout %q, stderr %q; want exit 1, nothing run, and a refusal that names the mode and not the directory's path", code, out, stderr)
	}
	if err := os.Chmod(releases, 0o700); err != nil {
		t.Fatal(err)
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
	return recordedRelease{GrantID: grant, RequestID: "request-of-" + grant, SessionID: &session}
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

// recordRun begins and completes one release of grant into names, its command starting from
// held and getting childEnv.
func recordRun(t *testing.T, environ []string, grant string, held, childEnv []string, names ...releasedPair) {
	t.Helper()
	pending, err := beginRelease(environ, unitRelease(grant))
	if err != nil || pending == nil {
		t.Fatalf("beginRelease(%s) = %v, %v; want a pending release", grant, pending, err)
	}
	if err := pending.complete(held, childEnv, nil, names); err != nil {
		t.Fatalf("complete(%s): %v", grant, err)
	}
}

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

// A use command that runs another as the same process leaves that process holding both runs'
// values, while a record an earlier process of the pid left is replaced.
func TestARunThatRunsAnotherKeepsBothReleases(t *testing.T) {
	t.Parallel()
	runtime := t.TempDir()
	environ := []string{"XDG_RUNTIME_DIR=" + runtime}
	plantRecord(t, makeRecordDirs(t, runtime, 0o700, 0o700), os.Getpid(), "1", "grant-of-an-earlier-process")
	recordRun(t, environ, "grant-outer", nil, []string{"OUTER=outer-value"}, releasedPair{Name: "OUTER", Variable: "OUTER"})
	recordRun(t, environ, "grant-inner", []string{"OUTER=outer-value"}, []string{"OUTER=outer-value", "INNER=inner-value"}, releasedPair{Name: "INNER", Variable: "INNER"})
	record := readOwnRecord(t, runtime)
	if len(record.Releases) != 2 || record.Releases[0].GrantID != "grant-outer" || len(record.Releases[0].Names) != 1 ||
		record.Releases[1].GrantID != "grant-inner" || len(record.Releases[1].Names) != 1 || record.PIDNamespace != ownNamespace(t) {
		t.Errorf("the record is %+v; want grant-outer in OUTER, then grant-inner in INNER, in pid namespace %s", record, ownNamespace(t))
	}
}

// The command a nested use command runs no longer holds an earlier release's value in a variable
// the nested run replaced or took away, and an earlier release left with no variable is no longer
// held at all.
func TestARunThatReplacesAVariableTakesItFromTheEarlierRelease(t *testing.T) {
	t.Parallel()
	runtime := t.TempDir()
	environ := []string{"XDG_RUNTIME_DIR=" + runtime}
	outer := []string{"SHARED=a-value", "KEPT=kept-value", "TAKEN=taken-value"}
	recordRun(t, environ, "grant-a", nil, outer,
		releasedPair{Name: "A", Variable: "SHARED"}, releasedPair{Name: "KEEP", Variable: "KEPT"}, releasedPair{Name: "TAKE", Variable: "TAKEN"})
	recordRun(t, environ, "grant-b", outer, []string{"SHARED=b-value", "KEPT=kept-value"}, releasedPair{Name: "B", Variable: "SHARED"})
	record := readOwnRecord(t, runtime)
	want := []releasedPair{{Name: "KEEP", Variable: "KEPT"}}
	if len(record.Releases) != 2 || !slices.Equal(record.Releases[0].Names, want) || record.Releases[1].GrantID != "grant-b" {
		t.Fatalf("the record holds %+v; want grant-a in KEPT alone, then grant-b", record.Releases)
	}
	recordRun(t, environ, "grant-c", []string{"SHARED=b-value", "KEPT=kept-value"}, []string{"SHARED=c-value", "KEPT=c-value"},
		releasedPair{Name: "C", Variable: "SHARED"}, releasedPair{Name: "C2", Variable: "KEPT"})
	if record := readOwnRecord(t, runtime); len(record.Releases) != 1 || record.Releases[0].GrantID != "grant-c" {
		t.Errorf("the record holds %+v; want grant-c alone, since it replaced every variable of the others", record.Releases)
	}
}

// A revoke on this machine can land after the broker released a run's values and before its
// command runs; the run must then run nothing, or a reader that read the records after the revoke
// would miss the process. The control revokes after the command runs.
func TestARevokeBetweenReleaseAndRunRunsNothing(t *testing.T) {
	t.Parallel()
	runtime := t.TempDir()
	environ := []string{"XDG_RUNTIME_DIR=" + runtime}
	const grant = "4f0e9b6d-58a7-4c1e-9d0b-2a6c7e5f3b18"
	pending, err := beginRelease(environ, unitRelease(grant))
	if err != nil {
		t.Fatal(err)
	}
	if err := endReleaseRecords(environ, grant, time.Now()); err != nil {
		t.Fatal(err)
	}
	err = pending.complete(nil, []string{"DEMO=value"}, nil, []releasedPair{{Name: "DEMO", Variable: "DEMO"}})
	var ended errEndedBeforeRun
	if !errors.As(err, &ended) || ended.grantID != grant {
		t.Errorf("complete after a revoke = %v; want errEndedBeforeRun for %s", err, grant)
	}
	if record := readOwnRecord(t, runtime); len(record.Releases) != 1 || record.Releases[0].EndedAt == nil || len(record.Releases[0].Names) != 0 {
		t.Errorf("the record holds %+v; want the release ended, with no names", record.Releases)
	}

	runtime = t.TempDir()
	environ = []string{"XDG_RUNTIME_DIR=" + runtime}
	recordRun(t, environ, grant, nil, []string{"DEMO=value"}, releasedPair{Name: "DEMO", Variable: "DEMO"})
	if err := endReleaseRecords(environ, grant, time.Now()); err != nil {
		t.Fatal(err)
	}
	if record := readOwnRecord(t, runtime); len(record.Releases) != 1 || record.Releases[0].EndedAt == nil || len(record.Releases[0].Names) != 1 {
		t.Errorf("control: the record holds %+v; want the run's release ended, with its name", record.Releases)
	}
}

func TestNoReleaseRecordIsWrittenThroughALink(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, linked, refusal string
	}{
		{"XDG_RUNTIME_DIR is a link", "", "$XDG_RUNTIME_DIR is a symbolic link"},
		{"agent-secrets is a link", "agent-secrets", "$XDG_RUNTIME_DIR/agent-secrets is a symbolic link"},
		{"releases is a link", filepath.Join("agent-secrets", "releases"), "$XDG_RUNTIME_DIR/agent-secrets/releases is a symbolic link"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			runtime, elsewhere := filepath.Join(t.TempDir(), "run"), t.TempDir()
			if err := os.MkdirAll(filepath.Dir(filepath.Join(runtime, row.linked)), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, filepath.Join(runtime, row.linked)); err != nil {
				t.Fatal(err)
			}
			pending, err := beginRelease([]string{"XDG_RUNTIME_DIR=" + runtime}, unitRelease("grant-one"))
			if pending != nil || err == nil || !strings.Contains(err.Error(), row.refusal) || strings.Contains(err.Error(), runtime) {
				t.Errorf("beginRelease = %v, %v; want the refusal %q, which does not print the path", pending, err, row.refusal)
			}
			if entries, err := os.ReadDir(elsewhere); err != nil || len(entries) != 0 {
				t.Errorf("the link's target holds %d entries (read error %v); want none", len(entries), err)
			}
		})
	}
	t.Run("the lock is a link", func(t *testing.T) {
		t.Parallel()
		runtime := t.TempDir()
		dir := makeRecordDirs(t, runtime, 0o700, 0o700)
		if err := os.WriteFile(filepath.Join(dir, "sibling"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("sibling", filepath.Join(dir, ".lock")); err != nil {
			t.Fatal(err)
		}
		pending, err := beginRelease([]string{"XDG_RUNTIME_DIR=" + runtime}, unitRelease("grant-one"))
		if pending != nil || err == nil || !strings.Contains(err.Error(), "is not a regular file of its own") {
			t.Errorf("beginRelease = %v, %v; want the refusal of the lock", pending, err)
		}
		if _, err := os.Lstat(ownRecordPath(runtime)); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("stat of the record: %v; want no record", err)
		}
	})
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
		recordRun(t, []string{"XDG_RUNTIME_DIR=" + runtime}, "grant-one", nil, nil)
		if data, err := os.ReadFile(target); err != nil || string(data) != "kept" {
			t.Errorf("the link's target holds %q (read error %v); want it untouched", data, err)
		}
		if info, err := os.Lstat(ownRecordPath(runtime)); err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Errorf("the record is %v (stat error %v); want a regular file of mode 0600 in the link's place", info, err)
		}
	})
}

// An agent-secrets directory others may only read is allowed because the key directory may
// already be one. A refusal names the directory by XDG_RUNTIME_DIR, since its path is a value.
func TestReleaseRecordsStayOutOfADirectoryOthersCanReach(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                    string
		runtime, base, releases fs.FileMode
		refused                 string
	}{
		{"an XDG_RUNTIME_DIR others may write in", 0o777, 0o700, 0o700, "$XDG_RUNTIME_DIR is mode 0777"},
		{"a releases directory others may enter", 0o700, 0o700, 0o711, "$XDG_RUNTIME_DIR/agent-secrets/releases is mode 0711"},
		{"an agent-secrets directory others may write in", 0o700, 0o730, 0o700, "$XDG_RUNTIME_DIR/agent-secrets is mode 0730"},
		{"an XDG_RUNTIME_DIR and an agent-secrets directory others may read", 0o755, 0o755, 0o700, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			runtime := t.TempDir()
			makeRecordDirs(t, runtime, row.base, row.releases)
			if err := os.Chmod(runtime, row.runtime); err != nil {
				t.Fatal(err)
			}
			pending, err := beginRelease([]string{"XDG_RUNTIME_DIR=" + runtime}, unitRelease("grant-one"))
			_, statErr := os.Lstat(ownRecordPath(runtime))
			switch {
			case row.refused == "" && (err != nil || pending == nil || statErr != nil):
				t.Errorf("beginRelease = %v, %v, stat error %v; want the record written", pending, err, statErr)
			case row.refused != "" && (pending != nil || err == nil || !strings.Contains(err.Error(), row.refused) || strings.Contains(err.Error(), runtime) || !errors.Is(statErr, fs.ErrNotExist)):
				t.Errorf("beginRelease = %v, %v, stat error %v; want no record and the refusal %q, which does not print the path", pending, err, statErr, row.refused)
			}
		})
	}
}

// With XDG_RUNTIME_DIR unset, the session that would read the records has the same environment,
// so it knows there are none, and a run goes ahead without one.
func TestARunWithoutXDGRuntimeDirWritesNoRecord(t *testing.T) {
	t.Parallel()
	environ := []string{"HOME=" + t.TempDir()}
	pending, err := beginRelease(environ, unitRelease("grant-one"))
	if pending != nil || err != nil {
		t.Errorf("beginRelease without XDG_RUNTIME_DIR = %v, %v; want nil, nil", pending, err)
	}
	if err := pending.complete(nil, nil, nil, nil); err != nil {
		t.Errorf("complete of no pending release = %v; want nil", err)
	}
	if err := endReleaseRecords(environ, "grant-one", time.Now()); err != nil {
		t.Errorf("endReleaseRecords without XDG_RUNTIME_DIR = %v; want nil", err)
	}
}

// A relative XDG_RUNTIME_DIR names a different directory in each working directory, so a reader
// would look elsewhere.
func TestAnUnusableXDGRuntimeDirStopsTheRunWithoutPrintingIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ value, refusal string }{
		{"relative-secret-value", "is not an absolute path"},
		{filepath.Join(t.TempDir(), "absent-secret-value"), "$XDG_RUNTIME_DIR: no such file or directory"},
	} {
		pending, err := beginRelease([]string{"XDG_RUNTIME_DIR=" + row.value}, unitRelease("grant-one"))
		if pending != nil || err == nil || !strings.Contains(err.Error(), row.refusal) || strings.Contains(err.Error(), "secret-value") {
			t.Errorf("beginRelease with XDG_RUNTIME_DIR %q = %v, %v; want the refusal %q, which does not print the value", row.value, pending, err, row.refusal)
		}
	}
	if _, err := os.Lstat("relative-secret-value"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stat of ./relative-secret-value: %v; want it absent", err)
	}
}

// A nested use command reads its runtime directory and its session from these variables, and would
// write a value an outer run released there into its record or print it.
func TestNoReleaseGoesInAVariableARecordIsWrittenFrom(t *testing.T) {
	t.Parallel()
	kinds := []SettingsKind{{Name: "stest", Variables: []string{"XDG_RUNTIME_DIR"}}}
	for _, words := range [][]string{
		{"DEMO=XDG_RUNTIME_DIR"}, {"DEMO=OMP_SESSION_ID"}, {"DEMO=ENVOY_SESSION_ID"}, {"DEMO=CLAUDE_CODE_SESSION_ID"}, {"DEMO=CODEX_THREAD_ID"},
		{"OMP_SESSION_ID"}, {"stest.demo"},
	} {
		args, err := parseNameArgs(words)
		if err != nil {
			t.Fatal(err)
		}
		if err := refuseNameArgs(args, kinds, nil); err == nil || !strings.Contains(err.Error(), "reads to record its release") {
			t.Errorf("refuseNameArgs(%q) = %v; want the refusal of a variable a record is written from", words, err)
		}
	}
	args, err := parseNameArgs([]string{"DEMO=OTHER"})
	if err != nil {
		t.Fatal(err)
	}
	if err := refuseNameArgs(args, kinds, nil); err != nil {
		t.Errorf("control: refuseNameArgs(DEMO=OTHER) = %v; want nil", err)
	}
}

// The broker takes a grant id in any spelling uuid.Parse reads. A record is removed only on
// evidence that its process is gone: one of another pid namespace, one whose process cannot be
// read, and every record while /proc does not answer for this process stay, and are marked.
func TestARevokeMarksOnlyItsGrantsReleases(t *testing.T) {
	t.Parallel()
	const grant, other = "bdbfa865-aa2f-4374-89a6-eccbbc1f2219", "0f1e5b3a-18ef-4508-9146-b17ed6398b0a"
	const foreign, unread = goneProcess + 1, goneProcess + 2
	plant := func(t *testing.T) ([]string, string) {
		runtime := t.TempDir()
		environ := []string{"XDG_RUNTIME_DIR=" + runtime}
		recordRun(t, environ, grant, nil, []string{"A=value"}, releasedPair{Name: "A", Variable: "A"})
		recordRun(t, environ, other, []string{"A=value"}, []string{"A=value", "B=value"}, releasedPair{Name: "B", Variable: "B"})
		dir := filepath.Join(runtime, "agent-secrets", "releases")
		plantRecord(t, dir, goneProcess, "1", grant)
		plantRecordOf(t, dir, foreign, "pid:[1]", "1", grant)
		plantRecord(t, dir, unread, "1", grant)
		if err := os.WriteFile(filepath.Join(dir, "0042"), []byte("not a record"), 0o600); err != nil {
			t.Fatal(err)
		}
		return environ, dir
	}
	unreadable := func(procAnswers bool) releaseLiveness {
		return func(pid int) (string, error) {
			switch {
			case pid == os.Getpid() && !procAnswers, pid == unread:
				return "", fs.ErrPermission
			}
			return processStart(pid)
		}
	}
	endedOf := func(t *testing.T, dir string, pid int) []bool {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(pid)))
		if err != nil {
			t.Fatalf("the record of pid %d: %v", pid, err)
		}
		var record releaseRecord
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatal(err)
		}
		var ended []bool
		for _, r := range record.Releases {
			ended = append(ended, r.EndedAt != nil)
		}
		return ended
	}

	environ, dir := plant(t)
	first := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	for _, at := range []time.Time{first, first.Add(time.Hour)} {
		if err := endReleaseRecordsWith(environ, strings.ToUpper(grant), at, unreadable(true)); err != nil {
			t.Fatal(err)
		}
	}
	record := readOwnRecord(t, filepath.Dir(filepath.Dir(dir)))
	if len(record.Releases) != 2 || record.Releases[0].EndedAt == nil || !record.Releases[0].EndedAt.Equal(first) || record.Releases[1].EndedAt != nil {
		t.Errorf("this process's record holds %+v; want %s ended at %s and %s not ended", record.Releases, grant, first, other)
	}
	requireGone(t, filepath.Join(dir, strconv.Itoa(goneProcess)), "its pid names no process")
	for _, pid := range []int{foreign, unread} {
		if got := endedOf(t, dir, pid); !slices.Equal(got, []bool{true}) {
			t.Errorf("the record of pid %d: ended %v; want it kept, and marked ended", pid, got)
		}
	}
	if data, err := os.ReadFile(filepath.Join(dir, "0042")); err != nil || string(data) != "not a record" {
		t.Errorf("0042 holds %q (read error %v); want it untouched", data, err)
	}

	environ, dir = plant(t)
	if err := endReleaseRecordsWith(environ, grant, first, unreadable(false)); err != nil {
		t.Fatal(err)
	}
	if got := endedOf(t, dir, goneProcess); !slices.Equal(got, []bool{true}) {
		t.Errorf("with /proc not answering for this process, the record of a pid it cannot see: ended %v; want it kept, and marked ended", got)
	}

	environ, dir = plant(t)
	newer, err := json.Marshal(map[string]any{"version": 2, "pid": unread, "pid_namespace": ownNamespace(t), "start_time": "1", "holds": "anything"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(unread)), newer, 0o600); err != nil {
		t.Fatal(err)
	}
	err = endReleaseRecordsWith(environ, grant, first, unreadable(true))
	if err == nil || !strings.Contains(err.Error(), "is of version 2") {
		t.Errorf("endReleaseRecords with a record of version 2 = %v; want the error that names it", err)
	}
	if data, err := os.ReadFile(filepath.Join(dir, strconv.Itoa(unread))); err != nil || !bytes.Equal(data, newer) {
		t.Errorf("the record of version 2 holds %s (read error %v); want it untouched", data, err)
	}
}

// A record longer than a reader takes would be dropped by the next write, and one a run cannot read
// may name what another process holds.
func TestARecordTooLongToReadIsNeverWritten(t *testing.T) {
	t.Parallel()
	runtime := t.TempDir()
	environ := []string{"XDG_RUNTIME_DIR=" + runtime}
	pending, err := beginRelease(environ, unitRelease("grant-big"))
	if err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(ownRecordPath(runtime))
	if err != nil {
		t.Fatal(err)
	}
	names := make([]releasedPair, releaseRecordMaxBytes/32)
	for i := range names {
		names[i] = releasedPair{Name: "N", Variable: "PADDING_" + strconv.Itoa(i)}
	}
	if err := pending.complete(nil, nil, nil, names); err == nil || !strings.Contains(err.Error(), "more than the") {
		t.Errorf("complete with %d names = %v; want the refusal of a record too long to read", len(names), err)
	}
	if after, err := os.ReadFile(ownRecordPath(runtime)); err != nil || !bytes.Equal(after, before) {
		t.Errorf("the record holds %d bytes (read error %v); want the record before, %s", len(after), err, before)
	}

	if err := os.WriteFile(ownRecordPath(runtime), []byte("{not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pending, err := beginRelease(environ, unitRelease("grant-next")); pending != nil || err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Errorf("beginRelease over an unreadable record = %v, %v; want the refusal", pending, err)
	}
	if data, err := os.ReadFile(ownRecordPath(runtime)); err != nil || string(data) != "{not json" {
		t.Errorf("the unreadable record holds %q (read error %v); want it untouched", data, err)
	}
}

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
