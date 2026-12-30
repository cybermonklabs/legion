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
	args := slices.Concat(names, []string{"--reason", "read the invoices", "--ttl", firstTTL, "--wait", "0s", "--", "sh", "-c", `printf '%s\n' "$$"; read -r _`})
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
