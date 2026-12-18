package fault_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"golang.org/x/sys/unix"
)

// TestTheProcPolicyReadsEachStatALiveDyingAndDeadProcessGives drives the same
// parser and directory checks on the pod's captured rows and the planted dead,
// dying and live processes.
func TestTheProcPolicyReadsEachStatALiveDyingAndDeadProcessGives(t *testing.T) {
	t.Parallel()
	live, zombie, leader, exiting, reaped := procFixture(t, "live"), procFixture(t, "zombie"), procFixture(t, "leader"), procFixture(t, "exiting"), procFixture(t, "reaped")
	for _, row := range []struct {
		f        procCapture
		name     string
		state    byte
		threads  int
		flags    uint64
		link, fd string
	}{
		{live, "fault-live", 'S', 1, 0, "fault-capture", "0\n1\n2\n3"},
		{zombie, "fault-zombie", 'Z', 1, 0, "Permission denied", ""},
		{leader, "fault-leader", 'Z', 2, 0, "Permission denied", "0\n1\n2"},
		{exiting, "fault-exiting", 'R', 2, 4, "Permission denied", "0\n1\n2"},
	} {
		stat, err := fault.ParseProcStat([]byte(row.f.stat))
		if err != nil || stat.Name != row.name || stat.State != row.state || stat.Threads != row.threads || stat.Flags != row.flags {
			t.Errorf("parse %s: %+v, %v", row.name, stat, err)
		}
		if !strings.HasSuffix(row.f.link, row.link) || row.f.fd != row.fd {
			t.Errorf("fixture %s: readlink = %q, ls = %q", row.name, row.f.link, row.f.fd)
		}
	}
	if reaped.stat != "" || !strings.HasSuffix(reaped.link, "No such file or directory") || !strings.HasSuffix(reaped.fd, "No such file or directory") {
		t.Fatalf("reaped capture %+v still has /proc data", reaped)
	}
	replaceName := func(name string) string {
		return strings.Replace(live.stat, "(fault-live)", "("+name+")", 1)
	}
	for _, row := range []struct {
		name, stat, next string
		missingDir       bool
		skipStat         bool
		fdRead           bool
		lastPoll         bool
		readErr          error
		class            fault.Class
		code             string
		refusal          []string
		wait             time.Duration
	}{
		{name: "live process whose read was refused", stat: live.stat, readErr: syscall.EACCES, class: fault.Permanent, code: "EACCES", refusal: []string{`"fault-live"`, "state=S", "threads=1"}},
		{name: "EACCES wins before EPERM on a refused read", stat: live.stat, readErr: errors.Join(syscall.EPERM, syscall.EACCES), class: fault.Permanent, code: "EACCES"},
		{name: "ENOENT during an exit skips stat", stat: exiting.stat, skipStat: true, readErr: syscall.ENOENT, class: fault.Gone, code: "ENOENT"},
		{name: "ESRCH during an exit skips stat", stat: exiting.stat, skipStat: true, readErr: syscall.ESRCH, class: fault.Gone, code: "ESRCH"},
		{name: "ENOENT wins before ESRCH", stat: exiting.stat, skipStat: true, readErr: errors.Join(syscall.ESRCH, fs.ErrNotExist), class: fault.Gone, code: "ENOENT"},
		{name: "single thread zombie", stat: zombie.stat, readErr: zombie.linkError(), class: fault.Gone, code: "exited"},
		{name: "single thread dead X", stat: strings.Replace(zombie.stat, ") Z ", ") X ", 1), readErr: syscall.EACCES, class: fault.Gone, code: "exited"},
		{name: "zombie leader with live sibling", stat: leader.stat, readErr: leader.linkError(), class: fault.Permanent, code: "EACCES", refusal: []string{`"fault-leader"`, "state=Z", "threads=2"}},
		{name: "reaped process", missingDir: true, readErr: reaped.linkError(), class: fault.Gone, code: "ENOENT"},
		{name: "reaped after a refusal", missingDir: true, readErr: syscall.EACCES, class: fault.Gone, code: "ENOENT"},
		{name: "missing stat in an existing directory", readErr: syscall.EACCES, class: fault.Permanent, code: "EACCES", refusal: []string{`"unknown"`, "state=unknown", "threads=unknown"}},
		{name: "malformed stat cannot prove death", stat: "5 (short) Z 0 0", readErr: syscall.EACCES, class: fault.Permanent, code: "EACCES", refusal: []string{`"short"`, "threads=unknown"}},
		{name: "exit completes during the wait", stat: exiting.stat, next: zombie.stat, readErr: exiting.linkError(), class: fault.Gone, code: "exited", wait: 5 * time.Millisecond},
		{name: "exit completes on the last poll after a sleep overruns the deadline", stat: exiting.stat, next: zombie.stat, lastPoll: true, readErr: exiting.linkError(), class: fault.Gone, code: "exited", wait: 101 * time.Millisecond},
		{name: "still exiting at the deadline", stat: exiting.stat, readErr: exiting.linkError(), class: fault.Permanent, code: "EACCES", refusal: []string{`"fault-exiting"`, "state=R", "threads=2"}, wait: 100 * time.Millisecond},
		{name: "process name with closing parenthesis", stat: replaceName("n) Z fake"), readErr: syscall.EACCES, class: fault.Permanent, code: "EACCES", refusal: []string{`"n) Z fake"`, "state=S", "threads=1"}},
		{name: "process name forges a status line", stat: replaceName("n\nState:\tZ"), readErr: syscall.EACCES, class: fault.Permanent, code: "EACCES", refusal: []string{`"n\nState:\tZ"`, "state=S", "threads=1"}},
		{name: "fd entry is not a directory", stat: live.stat, fdRead: true, readErr: syscall.ENOTDIR, class: fault.Permanent, code: "read_refused", refusal: []string{`"fault-live"`, "state=S", "threads=1"}},
		{name: "fd directory denies access", stat: live.stat, fdRead: true, readErr: syscall.EACCES, class: fault.Permanent, code: "EACCES", refusal: []string{`"fault-live"`, "state=S", "threads=1"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "9366")
			if !row.missingDir {
				if err := os.Mkdir(dir, 0700); err != nil {
					t.Fatal(err)
				}
			}
			write := func(stat string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, "stat"), []byte(stat), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if row.stat != "" {
				write(row.stat)
			}
			start := time.Unix(1, 0)
			now := start
			clock := fault.ProcReadClock{
				Now: func() time.Time {
					if row.skipStat {
						t.Fatal("an absent entry must return before entering the stat check")
					}
					return now
				},
				Sleep: func(wait time.Duration) {
					now = now.Add(wait)
					if now.Sub(start) > 100*time.Millisecond || wait <= 0 {
						t.Fatalf("unbounded poll: slept %s, total %s", wait, now.Sub(start))
					}
					if row.lastPoll && now.Sub(start) == 100*time.Millisecond {
						now = now.Add(time.Millisecond)
					}
					if row.next != "" && (!row.lastPoll || now.Sub(start) > 100*time.Millisecond) {
						write(row.next)
					}
				},
			}
			if row.readErr == nil {
				t.Fatal("the fixture did not give the refused read this case needs")
			}
			readErr := &fs.PathError{Op: "readlink", Path: filepath.Join(dir, "exe"), Err: row.readErr}
			if row.fdRead {
				readErr.Op, readErr.Path = "readdir", filepath.Join(dir, "fd")
			}
			got := fault.ProcReadError(dir, readErr, clock)
			checkFault(t, got, fault.ProcBoundary, fault.ProcRead, row.class, row.code, readErr)
			if now.Sub(start) != row.wait {
				t.Errorf("waited %s, want %s", now.Sub(start), row.wait)
			}
			for _, fragment := range row.refusal {
				if !strings.Contains(got.Error(), fragment) {
					t.Errorf("%v does not contain %q", got, fragment)
				}
			}
		})
	}
	t.Run("memory guard scan reads", testProcScanReads)
	t.Run("probes waits and signals", testProcErrnos)
}

// TestAProcListingThatRepeatsANameGivesEachNameOnce: gVisor's /proc repeats pid names within one
// listing (google/gvisor#15504), so each reader of a whole listing takes it through ProcEntries or
// ProcNames. The entries are a real os.ReadDir listing with names repeated as gVisor repeats them.
func TestAProcListingThatRepeatsANameGivesEachNameOnce(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, name := range []string{"1", "12", "204", "self"} {
		if err := os.Mkdir(filepath.Join(root, name), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	listed, err := os.ReadDir(root)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"1", "12", "204", "self"}
	// os.ReadDir's order, sorted by name, so each repeat is beside its first.
	repeated := []os.DirEntry{listed[0], listed[0], listed[1], listed[2], listed[2], listed[2], listed[3]}
	var got []string
	for _, entry := range fault.ProcEntries(repeated) {
		got = append(got, entry.Name())
	}
	if !slices.Equal(got, want) {
		t.Errorf("ProcEntries of a listing that repeats 1 and 204 = %q, want %q", got, want)
	}
	// Readdirnames' order, the directory's own, where a repeat can come anywhere.
	if got := fault.ProcNames([]string{"204", "1", "self", "12", "204", "1"}); !slices.Equal(got, want) {
		t.Errorf("ProcNames of a listing that repeats 1 and 204 = %q, want %q", got, want)
	}
}

// procCapture keeps a stat row and the two commands' output, separated from
// comments that describe how the process reached that state.
type procCapture struct{ stat, link, fd string }

func procFixture(t *testing.T, name string) procCapture {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "proc", name+".proc"))
	if err != nil {
		t.Fatal(err)
	}
	var sections [3][]string
	var section int
	for line := range strings.SplitSeq(string(raw), "\n") {
		switch {
		case strings.HasPrefix(line, "# exe"):
			section = 1
		case strings.HasPrefix(line, "# fd"):
			section = 2
		case line != "" && !strings.HasPrefix(line, "#"):
			sections[section] = append(sections[section], line)
		}
	}
	var stat string
	if len(sections[0]) == 1 {
		if pid, _, _ := strings.Cut(sections[0][0], " "); pid != "cat:" {
			if _, err := strconv.Atoi(pid); err != nil {
				t.Fatalf("fixture %s does not begin with a stat row: %q", name, sections[0][0])
			}
			stat = sections[0][0]
		}
	} else {
		t.Fatalf("fixture %s has %d stat lines, want 1", name, len(sections[0]))
	}
	return procCapture{stat, strings.Join(sections[1], "\n"), strings.Join(sections[2], "\n")}
}

func (f procCapture) linkError() error {
	switch {
	case strings.HasSuffix(f.link, "Permission denied"):
		return unix.EACCES
	case strings.HasSuffix(f.link, "No such file or directory"):
		return unix.ENOENT
	}
	return nil
}

func testProcScanReads(t *testing.T) {
	if got := fault.ProcScanClass(nil); got != fault.Transient {
		t.Errorf("scan with no error = %v, want transient", got)
	}
	for _, row := range []struct {
		err   error
		class fault.Class
	}{
		{fs.ErrNotExist, fault.Gone},
		{&fs.PathError{Op: "read", Path: "/proc/123/stat", Err: unix.ENOENT}, fault.Gone},
		{errors.Join(syscall.ESRCH, fs.ErrNotExist), fault.Gone},
		{syscall.ESRCH, fault.Transient},
		{syscall.EACCES, fault.Transient},
		{syscall.EPERM, fault.Transient},
		{syscall.ENOTDIR, fault.Transient},
	} {
		err := fmt.Errorf("process: %w", row.err)
		if got := fault.ProcScanClass(err); got != row.class {
			t.Errorf("scan read %v = %v, want %v", err, got, row.class)
		}
	}
}

// testProcErrnos holds the meanings of an errno for a liveness probe, wait or
// signal. Permission is not a death verdict, even when the caller skips it.
func testProcErrnos(t *testing.T) {
	for _, row := range []struct {
		op    fault.Op
		err   error
		class fault.Class
		code  string
	}{
		{fault.ProcAlive, fs.ErrNotExist, fault.Gone, "ENOENT"},
		{fault.ProcScan, fs.ErrNotExist, fault.Transient, "unknown"},
		{fault.ProcRead, fs.ErrNotExist, fault.Transient, "unknown"},
		{fault.ProcAlive, unix.ENOENT, fault.Gone, "ENOENT"},
		{fault.ProcAlive, syscall.ESRCH, fault.Gone, "ESRCH"},
		{fault.ProcAlive, errors.Join(syscall.ESRCH, fs.ErrNotExist), fault.Gone, "ENOENT"},
		{fault.ProcAlive, syscall.ECHILD, fault.Transient, "unknown"},
		{fault.ProcAlive, syscall.EPERM, fault.Permanent, "EPERM"},
		{fault.ProcAlive, syscall.EACCES, fault.Permanent, "EACCES"},
		{fault.ProcSignal, syscall.ESRCH, fault.Gone, "ESRCH"},
		{fault.ProcSignal, os.ErrProcessDone, fault.Transient, "unknown"},
		{fault.ProcSignal, syscall.EPERM, fault.Permanent, "EPERM"},
		{fault.ProcSignal, syscall.EACCES, fault.Permanent, "EACCES"},
		{fault.ProcSignal, errors.ErrUnsupported, fault.Permanent, "unsupported"},
		{fault.ProcSignal, errors.Join(syscall.ESRCH, errors.ErrUnsupported), fault.Permanent, "unsupported"},
		{fault.ProcSignal, syscall.EINVAL, fault.Transient, "unknown"},
	} {
		err := fmt.Errorf("process: %w", row.err)
		checkFault(t, fault.ProcError(row.op, err), fault.ProcBoundary, row.op, row.class, row.code, err)
	}
	if fault.ProcProbeExists(syscall.ESRCH) || fault.ProcProbeExists(syscall.EACCES) || !fault.ProcProbeExists(syscall.EPERM) || !fault.ProcProbeExists(nil) {
		t.Fatal("signal zero must preserve EPERM as proof of existence, but no other error")
	}
	for _, row := range []struct {
		name  string
		sort  func(error) *fault.Error
		op    fault.Op
		err   error
		class fault.Class
		code  string
	}{
		{"a wait ignores an interruption", fault.ProcWaitError, fault.ProcAlive, syscall.EINTR, 0, ""},
		{"a wait ignores an interruption before a permission error", fault.ProcWaitError, fault.ProcAlive, errors.Join(syscall.EPERM, syscall.EINTR), 0, ""},
		{"a wait passes over another parent's child", fault.ProcWaitError, fault.ProcAlive, syscall.ECHILD, fault.Gone, "ECHILD"},
		{"a wait passes over a process that exited", fault.ProcWaitError, fault.ProcAlive, syscall.ESRCH, fault.Gone, "ESRCH"},
		{"a wait reads ECHILD before ESRCH and EINTR", fault.ProcWaitError, fault.ProcAlive, errors.Join(syscall.EINTR, syscall.ESRCH, syscall.ECHILD), fault.Gone, "ECHILD"},
		{"a wait reports ENOENT", fault.ProcWaitError, fault.ProcAlive, fs.ErrNotExist, fault.Transient, "unknown"},
		{"a descendant wait passes over another parent's child", fault.ProcDescendantWaitError, fault.ProcAlive, syscall.ECHILD, fault.Gone, "ECHILD"},
		{"a descendant wait leaves an interruption for a later pass", fault.ProcDescendantWaitError, fault.ProcAlive, syscall.EINTR, 0, ""},
		{"a descendant wait reports ESRCH", fault.ProcDescendantWaitError, fault.ProcAlive, syscall.ESRCH, fault.Transient, "ESRCH"},
		{"a namespace walk stops when its parent is outside the caller's scope", fault.ProcNamespaceParentError, fault.ProcAlive, syscall.EPERM, 0, ""},
		{"a namespace walk reports EACCES from a parent read", fault.ProcNamespaceParentError, fault.ProcAlive, syscall.EACCES, fault.Permanent, "EACCES"},
		{"a namespace walk reports an unsupported parent read", fault.ProcNamespaceParentError, fault.ProcAlive, syscall.ENOTTY, fault.Transient, "unknown"},
		{"a missing namespace link is gone", fault.ProcNamespaceLinkError, fault.ProcAlive, syscall.ENOENT, fault.Gone, "ENOENT"},
		{"a namespace link disappears during a process exit", fault.ProcNamespaceLinkError, fault.ProcAlive, syscall.ESRCH, fault.Gone, "ESRCH"},
		{"a namespace link open skips EACCES", fault.ProcNamespaceLinkError, fault.ProcAlive, syscall.EACCES, 0, ""},
		{"a namespace link open skips EPERM", fault.ProcNamespaceLinkError, fault.ProcAlive, syscall.EPERM, 0, ""},
		{"a namespace link open reports descriptor exhaustion", fault.ProcNamespaceLinkError, fault.ProcAlive, syscall.EMFILE, fault.Transient, "unknown"},
		{"a raw kill passes over ESRCH", fault.ProcKillError, fault.ProcSignal, syscall.ESRCH, fault.Gone, "ESRCH"},
		{"a raw kill does not pass over a handle error", fault.ProcKillError, fault.ProcSignal, os.ErrProcessDone, fault.Transient, "unknown"},
		{"a raw kill does not pass over EPERM", fault.ProcKillError, fault.ProcSignal, syscall.EPERM, fault.Permanent, "EPERM"},
		{"a handle reports a reaped process before ESRCH", fault.ProcHandleSignalError, fault.ProcSignal, errors.Join(syscall.ESRCH, os.ErrProcessDone), fault.Gone, "process_done"},
		{"a handle passes over ESRCH even with unsupported", fault.ProcHandleSignalError, fault.ProcSignal, errors.Join(errors.ErrUnsupported, syscall.ESRCH), fault.Gone, "ESRCH"},
		{"a broadcast skips EPERM", fault.ProcSignalEachError, fault.ProcSignal, syscall.EPERM, 0, ""},
		{"a broadcast skips EPERM before EACCES", fault.ProcSignalEachError, fault.ProcSignal, errors.Join(syscall.EACCES, syscall.EPERM), 0, ""},
		{"a broadcast passes over ESRCH before EPERM", fault.ProcSignalEachError, fault.ProcSignal, errors.Join(syscall.EPERM, syscall.ESRCH), fault.Gone, "ESRCH"},
		{"a broadcast does not skip EACCES", fault.ProcSignalEachError, fault.ProcSignal, syscall.EACCES, fault.Permanent, "EACCES"},
		{"a broadcast does not skip a handle error", fault.ProcSignalEachError, fault.ProcSignal, os.ErrProcessDone, fault.Transient, "unknown"},
	} {
		t.Run(row.name, func(t *testing.T) {
			err := fmt.Errorf("process: %w", row.err)
			got := row.sort(err)
			if row.class == 0 {
				if got != nil {
					t.Fatalf("classification of %v = %v, want the error ignored", err, got)
				}
				return
			}
			checkFault(t, got, fault.ProcBoundary, row.op, row.class, row.code, err)
		})
	}
}
