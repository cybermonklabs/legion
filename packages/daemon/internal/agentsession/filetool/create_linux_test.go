package filetool

import (
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Some sandboxes and file systems (gVisor, NFS, some FUSE) lack
// renameat2(RENAME_NOREPLACE). These tests take it away from a child process of
// this test binary with a seccomp filter, as such a sandbox answers it, let the
// child publish, and check the directory it leaves.

const faultChildEnv = "LEGION_FILETOOL_FAULT_CHILD"

type syscallFault struct {
	call   uintptr
	action uint32
}

var (
	noRenameat2  = syscallFault{unix.SYS_RENAMEAT2, unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS)}
	noLink       = syscallFault{unix.SYS_LINKAT, unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM)}
	killAtUnlink = syscallFault{unix.SYS_UNLINKAT, unix.SECCOMP_RET_KILL_PROCESS}
)

// TestNewFileCreationCall logs the call that creates a new file here, so a run
// in a sandbox shows whether it needs the link fallback.
func TestNewFileCreationCall(t *testing.T) {
	dir := t.TempDir()
	d, err := os.Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	temp, taken, fresh := filepath.Join(dir, ".legion-file-probe"), filepath.Join(dir, "taken"), filepath.Join(dir, "fresh")
	writeTestFile(t, temp, "new\n")
	writeTestFile(t, taken, "old\n")
	if _, err := createNew(temp, int(d.Fd()), "taken"); !errors.Is(err, unix.EEXIST) {
		t.Fatalf("creating over an existing name: %v, want EEXIST", err)
	}
	linked, err := createNew(temp, int(d.Fd()), "fresh")
	if err != nil {
		t.Fatal(err)
	}
	call := "renameat2(RENAME_NOREPLACE)"
	if linked {
		call = "link, then unlink of the staging name"
		if !sameTestFile(t, temp, fresh) {
			t.Fatal("link left a staging name that is not the new file")
		}
		if err := os.Remove(temp); err != nil {
			t.Fatal(err)
		}
	} else if _, err := os.Lstat(temp); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("renameat2 left the staging name: %v", err)
	}
	t.Logf("new files are created with %s", call)
	for path, want := range map[string]string{taken: "old\n", fresh: "new\n"} {
		if got := readTestFile(t, path); got != want {
			t.Errorf("%s = %q, want %q", filepath.Base(path), got, want)
		}
	}
}

func TestCreateWithoutRenameat2UsesLink(t *testing.T) {
	if base := os.Getenv(faultChildEnv); base != "" {
		dir := filepath.Join(base, "work")
		fresh, taken, temp := filepath.Join(dir, "fresh"), filepath.Join(dir, "taken"), filepath.Join(dir, ".legion-file-direct")
		targets, unlock, err := lockTargets(map[string]bool{fresh: true})
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		rev := faultRevisions(t, base, "child", 2)
		writeTestFile(t, taken, "external\n")
		writeTestFile(t, temp, "mine\n")
		d, err := os.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		defer d.Close()
		injectFaults(t, noRenameat2)
		requireSyscallFault(t, base, unix.ENOSYS, func(old, new string) error {
			return unix.Renameat2(unix.AT_FDCWD, old, unix.AT_FDCWD, new, unix.RENAME_NOREPLACE)
		})
		// A name another writer created after publish's last check is never
		// replaced: publish's own snapshot check hides this case, so call
		// createNew directly.
		if linked, err := createNew(temp, int(d.Fd()), "taken"); linked || !errors.Is(err, unix.EEXIST) {
			t.Fatalf("creating over an existing name with link: linked=%v %v, want EEXIST", linked, err)
		}
		if err := os.Remove(temp); err != nil {
			t.Fatal(err)
		}
		if err := rev.publishChanges([]fileChange{{target: targets[fresh], text: "fresh\n"}}); err != nil {
			t.Fatalf("publication without renameat2: %v", err)
		}
		return
	}
	base := faultBase(t)
	if out, err := runFaultChild(t, base); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	dir := filepath.Join(base, "work")
	for name, want := range map[string]string{"fresh": "fresh\n", "taken": "external\n"} {
		if got := readTestFile(t, filepath.Join(dir, name)); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
	requireOneLink(t, filepath.Join(dir, "fresh"))
	requireNoStaging(t, base)
}

func TestCreateRefusedWithoutRenameat2OrLink(t *testing.T) {
	if base := os.Getenv(faultChildEnv); base != "" {
		fresh := filepath.Join(base, "work", "fresh")
		targets, unlock, err := lockTargets(map[string]bool{fresh: true})
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		rev := faultRevisions(t, base, "child", 2)
		injectFaults(t, noRenameat2, noLink)
		requireSyscallFault(t, base, unix.EPERM, func(old, new string) error {
			return unix.Linkat(unix.AT_FDCWD, old, unix.AT_FDCWD, new, 0)
		})
		err = rev.publishChanges([]fileChange{{target: targets[fresh], text: "fresh\n"}})
		if err == nil || !strings.Contains(err.Error(), "neither renameat2(RENAME_NOREPLACE)") || !strings.Contains(err.Error(), "(no files changed)") {
			t.Fatalf("publication: %v; want a refusal that names both calls", err)
		}
		return
	}
	base := faultBase(t)
	if out, err := runFaultChild(t, base); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	if _, err := os.Lstat(filepath.Join(base, "work", "fresh")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("refused creation left the target: %v", err)
	}
	requireNoStaging(t, base)
}

func TestKillBetweenLinkAndUnlinkLeavesNoStagingFile(t *testing.T) {
	if base := os.Getenv(faultChildEnv); base != "" {
		fresh := filepath.Join(base, "work", "fresh")
		targets, unlock, err := lockTargets(map[string]bool{fresh: true})
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		rev := faultRevisions(t, base, "child", 2)
		// The first unlinkat after the filter is the staging name's, after the link.
		injectFaults(t, noRenameat2, killAtUnlink)
		err = rev.publishChanges([]fileChange{{target: targets[fresh], text: "fresh\n"}})
		t.Fatalf("publication returned (%v) instead of being killed at its unlink", err)
	}
	base := faultBase(t)
	out, err := runFaultChild(t, base)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || !exit.Sys().(syscall.WaitStatus).Signaled() || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGSYS {
		t.Fatalf("child was not killed at its unlink: %v\n%s", err, out)
	}
	dir := filepath.Join(base, "work")
	fresh := filepath.Join(dir, "fresh")
	if got := readTestFile(t, fresh); got != "fresh\n" {
		t.Fatalf("linked file = %q, want %q", got, "fresh\n")
	}
	spare := stagingNames(t, dir)
	if len(spare) != 1 || !sameTestFile(t, filepath.Join(dir, spare[0]), fresh) {
		t.Fatalf("the kill did not land between link and unlink: staging names %q", spare)
	}
	// The killed session reads the file it created, sees the result in a later
	// reply and writes the file again. The write takes the spare name before it
	// inspects the file, which would otherwise count as a hard link.
	reader := faultRevisions(t, base, "child", 3)
	if err := reader.read(readArgs{Path: fresh}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := reader.root.WriteFile("receipts/"+digestName("test-call"), []byte("4"), 0o600); err != nil {
		t.Fatal(err)
	}
	again := "again\n"
	if err := faultRevisions(t, base, "child", 5).write(writeArgs{Path: fresh, Content: &again}); err != nil {
		t.Fatalf("writing the created file again: %v", err)
	}
	if got := readTestFile(t, fresh); got != again {
		t.Fatalf("rewritten file = %q, want %q", got, again)
	}
	requireOneLink(t, fresh)
	requireNoStaging(t, base)
}

// faultBase makes the directories a fault child and its parent share: the
// workspace directory and the executor's stage records.
func faultBase(t *testing.T) string {
	t.Helper()
	base := t.TempDir()
	for _, name := range []string{"work", "stages"} {
		if err := os.Mkdir(filepath.Join(base, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	return base
}

// runFaultChild runs the calling test again in a child process that finds base
// in its environment.
func runFaultChild(t *testing.T, base string) ([]byte, error) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	cmd.Env = append(cmd.Environ(), faultChildEnv+"="+base)
	return cmd.CombinedOutput()
}

// faultRevisions is a session's records under base, sharing base's stage records.
func faultRevisions(t *testing.T, base, session string, reply int64) revisions {
	t.Helper()
	for _, name := range []string{"cache", "receipts"} {
		if err := os.MkdirAll(filepath.Join(base, session, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	root, err := os.OpenRoot(filepath.Join(base, session))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = root.Close() })
	stages, err := os.OpenRoot(filepath.Join(base, "stages"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stages.Close() })
	rev, err := newRevisions(root, stages, digestName("test-call"), reply)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = rev.cache.Close() })
	return rev
}

// injectFaults makes every thread of this process fail the given system calls.
// It cannot be undone, so only a fault child calls it.
func injectFaults(t *testing.T, faults ...syscallFault) {
	t.Helper()
	arch, ok := map[string]uint32{"amd64": unix.AUDIT_ARCH_X86_64, "arm64": unix.AUDIT_ARCH_AARCH64}[runtime.GOARCH]
	if !ok {
		t.Fatalf("no seccomp architecture for GOARCH %s", runtime.GOARCH)
	}
	const (
		load  = unix.BPF_LD | unix.BPF_W | unix.BPF_ABS
		equal = unix.BPF_JMP | unix.BPF_JEQ | unix.BPF_K
		ret   = unix.BPF_RET | unix.BPF_K
	)
	// struct seccomp_data starts with int nr, then u32 arch.
	prog := []unix.SockFilter{
		{Code: load, K: 4},
		{Code: equal, Jt: 1, K: arch},
		{Code: ret, K: unix.SECCOMP_RET_ALLOW},
		{Code: load, K: 0},
	}
	for _, f := range faults {
		prog = append(prog, unix.SockFilter{Code: equal, Jf: 1, K: uint32(f.call)}, unix.SockFilter{Code: ret, K: f.action})
	}
	prog = append(prog, unix.SockFilter{Code: ret, K: unix.SECCOMP_RET_ALLOW})
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	fprog := unix.SockFprog{Len: uint16(len(prog)), Filter: &prog[0]}
	r, _, errno := unix.Syscall(unix.SYS_SECCOMP, unix.SECCOMP_SET_MODE_FILTER, unix.SECCOMP_FILTER_FLAG_TSYNC, uintptr(unsafe.Pointer(&fprog)))
	runtime.KeepAlive(prog)
	if errno != 0 || r != 0 {
		t.Fatalf("install seccomp filter: returned %d, %v", r, errno)
	}
}

// requireSyscallFault shows the filter is live: call on scratch files fails with want.
func requireSyscallFault(t *testing.T, base string, want unix.Errno, call func(old, new string) error) {
	t.Helper()
	old := filepath.Join(base, "probe")
	writeTestFile(t, old, "probe\n")
	if err := call(old, old+"-new"); !errors.Is(err, want) {
		t.Fatalf("the seccomp filter did not inject %v: %v", want, err)
	}
	if err := os.Remove(old); err != nil {
		t.Fatal(err)
	}
}

func stagingNames(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".legion-file-") {
			names = append(names, e.Name())
		}
	}
	return names
}

// requireNoStaging checks that no staging file and no stage record is left.
func requireNoStaging(t *testing.T, base string) {
	t.Helper()
	if names := stagingNames(t, filepath.Join(base, "work")); len(names) != 0 {
		t.Errorf("staging files left: %q", names)
	}
	if entries, err := os.ReadDir(filepath.Join(base, "stages")); err != nil || len(entries) != 0 {
		t.Errorf("stage records left: %v %v", entries, err)
	}
}

func requireOneLink(t *testing.T, path string) {
	t.Helper()
	var st unix.Stat_t
	if err := unix.Lstat(path, &st); err != nil {
		t.Fatal(err)
	}
	if st.Nlink != 1 {
		t.Errorf("%s has %d links, want 1", filepath.Base(path), st.Nlink)
	}
}

func sameTestFile(t *testing.T, a, b string) bool {
	t.Helper()
	ai, err := os.Lstat(a)
	if err != nil {
		t.Fatal(err)
	}
	bi, err := os.Lstat(b)
	if err != nil {
		t.Fatal(err)
	}
	return os.SameFile(ai, bi)
}

func writeTestFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}

func readTestFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
