package filetool

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

const faultChildEnv = "LEGION_FILETOOL_FAULT_CHILD"

type syscallFault struct {
	call   uintptr
	action uint32
	dirFD  int
}

var (
	noRenameat2 = syscallFault{call: unix.SYS_RENAMEAT2, action: unix.SECCOMP_RET_ERRNO | uint32(unix.ENOSYS), dirFD: -1}
	noLink      = syscallFault{call: unix.SYS_LINKAT, action: unix.SECCOMP_RET_ERRNO | uint32(unix.EPERM), dirFD: -1}
	dieAtUnlink = syscallFault{call: unix.SYS_UNLINKAT, action: unix.SECCOMP_RET_TRAP, dirFD: -1}
)

func failUnlinkIn(t target) syscallFault {
	return syscallFault{call: unix.SYS_UNLINKAT, action: unix.SECCOMP_RET_ERRNO | uint32(unix.EIO), dirFD: t.dir.fd()}
}

const faultChildDeadline = 10 * time.Second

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
	if _, err := createNew(int(d.Fd()), filepath.Base(temp), "taken"); !errors.Is(err, unix.EEXIST) {
		t.Fatalf("creating over an existing name: %v, want EEXIST", err)
	}
	linked, err := createNew(int(d.Fd()), filepath.Base(temp), "fresh")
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
		if linked, err := createNew(int(d.Fd()), filepath.Base(temp), "taken"); linked || !errors.Is(err, unix.EEXIST) {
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
		for _, part := range []string{"renameat2(RENAME_NOREPLACE) (function not implemented)", "link (operation not permitted)", "create the file with a shell command instead", "(no files changed)"} {
			if err == nil || !strings.Contains(err.Error(), part) {
				t.Errorf("refusal %v lacks %q", err, part)
			}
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
		injectFaults(t, noRenameat2, dieAtUnlink)
		err = rev.publishChanges([]fileChange{{target: targets[fresh], text: "fresh\n"}})
		t.Fatalf("publication returned (%v) instead of dying at its unlink", err)
	}
	for _, follow := range []string{"write", "edit", "apply_patch", "refused edit"} {
		base := faultBase(t)
		out, err := runFaultChild(t, base)
		var exit *exec.ExitError
		if !errors.As(err, &exit) || exit.ExitCode() != 2 || !bytes.Contains(out, []byte("SIGSYS: bad system call")) {
			t.Fatalf("child did not die of SIGSYS at its unlink: %v\n%s", err, out)
		}
		fresh := requireSpareName(t, base, "the kill did not land between link and unlink")
		changeAfterFault(t, base, fresh, follow)
	}
}

func TestUnlinkFailureAfterLinkKeepsTheSpareTracked(t *testing.T) {
	if base := os.Getenv(faultChildEnv); base != "" {
		fresh := filepath.Join(base, "work", "fresh")
		targets, unlock, err := lockTargets(map[string]bool{fresh: true})
		if err != nil {
			t.Fatal(err)
		}
		defer unlock()
		rev := faultRevisions(t, base, "child", 2)
		injectFaults(t, noRenameat2, failUnlinkIn(targets[fresh]))
		if err := rev.publishChanges([]fileChange{{target: targets[fresh], text: "fresh\n"}}); err != nil {
			t.Fatalf("publication with a failing unlink: %v", err)
		}
		return
	}
	base := faultBase(t)
	if out, err := runFaultChild(t, base); err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	fresh := requireSpareName(t, base, "a failed unlink did not leave the spare name")
	changeAfterFault(t, base, fresh, "write")
}

func requireSpareName(t *testing.T, base, why string) string {
	t.Helper()
	dir := filepath.Join(base, "work")
	fresh := filepath.Join(dir, "fresh")
	if got := readTestFile(t, fresh); got != "fresh\n" {
		t.Fatalf("linked file = %q, want %q", got, "fresh\n")
	}
	if spare := stagingNames(t, dir); len(spare) != 1 || !sameTestFile(t, filepath.Join(dir, spare[0]), fresh) {
		t.Fatalf("%s: staging names %q", why, spare)
	}
	return fresh
}

func changeAfterFault(t *testing.T, base, fresh, follow string) {
	t.Helper()
	reader := faultRevisions(t, base, "child", 3)
	if err := reader.read(readArgs{Path: fresh}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := reader.root.WriteFile("receipts/"+digestName("test-call"), []byte("4"), 0o600); err != nil {
		t.Fatal(err)
	}
	rev := faultRevisions(t, base, "child", 5)
	want, from, to, absent, x := "changed\n", "fresh", "changed", "absent", "x"
	var err error
	switch follow {
	case "write":
		err = rev.write(writeArgs{Path: fresh, Content: &want})
	case "edit":
		err = rev.edit(editArgs{Path: fresh, OldString: &from, NewString: &to}, io.Discard)
	case "apply_patch":
		err = rev.applyPatch(fmt.Sprintf("*** Begin Patch\n*** Update File: %s\n@@\n-fresh\n+changed\n*** End Patch", fresh), io.Discard)
	case "refused edit":
		want = "fresh\n"
		if err := rev.edit(editArgs{Path: fresh, OldString: &absent, NewString: &x}, io.Discard); err == nil || !strings.Contains(err.Error(), "old_string is not in") {
			t.Fatalf("refused edit after the fault: %v, want the refusal for absent text", err)
		}
	default:
		t.Fatalf("no follow-up %q", follow)
	}
	if err != nil {
		t.Fatalf("%s after the fault: %v", follow, err)
	}
	if got := readTestFile(t, fresh); got != want {
		t.Fatalf("%s: file = %q, want %q", follow, got, want)
	}
	requireOneLink(t, fresh)
	requireNoStaging(t, base)
}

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

func runFaultChild(t *testing.T, base string) ([]byte, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), faultChildDeadline)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	cmd.Env = append(cmd.Environ(), faultChildEnv+"="+base)
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGQUIT) }
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("fault child of %s did not finish within %v and was killed (%v); its output:\n%s", t.Name(), faultChildDeadline, err, out)
	}
	return out, err
}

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
	prog := []unix.SockFilter{
		{Code: load, K: 4},
		{Code: equal, Jt: 1, K: arch},
		{Code: ret, K: unix.SECCOMP_RET_ALLOW},
		{Code: load, K: 0},
	}
	for _, f := range faults {
		if f.dirFD < 0 {
			prog = append(prog, unix.SockFilter{Code: equal, Jf: 1, K: uint32(f.call)}, unix.SockFilter{Code: ret, K: f.action})
			continue
		}
		prog = append(prog,
			unix.SockFilter{Code: equal, Jf: 4, K: uint32(f.call)},
			unix.SockFilter{Code: load, K: 16},
			unix.SockFilter{Code: equal, Jf: 1, K: uint32(f.dirFD)},
			unix.SockFilter{Code: ret, K: f.action},
			unix.SockFilter{Code: load, K: 0},
		)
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
