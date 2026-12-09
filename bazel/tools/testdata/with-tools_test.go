package checkout_test

import (
	"bufio"
	"bytes"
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
)

// The helper executable supplies the installer's mv barrier and traces the unchanged checker's
// real Python interpreter. No injected Python or changed walker rule supplies the walk barrier.
func TestMain(m *testing.M) {
	var err error
	switch filepath.Base(os.Args[0]) {
	case "mv":
		events := os.NewFile(3, "install-events")
		gate := os.NewFile(4, "install-gate")
		_, err = fmt.Fprintln(events, os.Args[1])
		if err == nil {
			var release [1]byte
			_, err = io.ReadFull(gate, release[:])
		}
		if err == nil {
			err = syscall.Exec(os.Getenv("CHECKOUT_REAL_MV"), append([]string{"mv"}, os.Args[1:]...), os.Environ())
		}
	case "python3":
		err = traceWalk()
	default:
		os.Exit(m.Run())
	}
	fmt.Fprintln(os.Stderr, err)
	os.Exit(3)
}

// PTRACE_GETREGSET's NT_PRSTATUS layout is Linux's user_regs_struct on amd64 and
// user_pt_regs on arm64. Other hosts fail rather than skip a barrier.
func openPath(pid int) (string, error) {
	var registers syscall.PtraceRegs
	if err := syscall.PtraceGetRegs(pid, &registers); err != nil {
		return "", fmt.Errorf("PTRACE_GETREGSET: %w", err)
	}
	regs := unsafe.Slice((*uint64)(unsafe.Pointer(&registers)), unsafe.Sizeof(registers)/8)
	var number, address uint64
	switch runtime.GOARCH {
	case "amd64":
		number, address = regs[15], regs[13] // orig_rax, rsi
	case "arm64":
		number, address = regs[8], regs[1] // x8, x1
	default:
		return "", fmt.Errorf("unsupported ptrace architecture %s", runtime.GOARCH)
	}
	if number != uint64(syscall.SYS_OPENAT) {
		return "", nil
	}
	var name []byte
	for len(name) < 4096 {
		var word [8]byte
		aligned := uintptr(address) &^ uintptr(len(word)-1)
		if _, err := syscall.PtracePeekData(pid, aligned, word[:]); err != nil {
			return "", err
		}
		for _, character := range word[uintptr(address)-aligned:] {
			if character == 0 {
				return string(name), nil
			}
			name = append(name, character)
			address++
		}
	}
	return "", fmt.Errorf("openat path exceeds PATH_MAX")
}

func waitTrace(pid int, status *syscall.WaitStatus) error {
	for {
		_, err := syscall.Wait4(pid, status, 0, nil)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

func traceWalk() error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	events := os.NewFile(3, "walk-events")
	gate := os.NewFile(4, "walk-gate")
	cmd := exec.Command(os.Getenv("CHECKOUT_REAL_PYTHON"), os.Args[1:]...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Ptrace: true}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer cmd.Process.Release()
	pid := cmd.Process.Pid
	defer syscall.Kill(pid, syscall.SIGKILL)
	var status syscall.WaitStatus
	if err := waitTrace(pid, &status); err != nil {
		return err
	}
	if !status.Stopped() {
		return fmt.Errorf("Python did not stop at exec: %v", status)
	}
	if err := syscall.PtraceSetOptions(pid, syscall.PTRACE_O_TRACESYSGOOD); err != nil {
		return err
	}
	entry, pending := false, 0
	for {
		if err := syscall.PtraceSyscall(pid, pending); err != nil {
			return err
		}
		if err := waitTrace(pid, &status); err != nil {
			return err
		}
		if status.Exited() {
			if status.ExitStatus() != 0 {
				return fmt.Errorf("unchanged version checker exited %d", status.ExitStatus())
			}
			os.Exit(0)
		}
		if status.Signaled() {
			return fmt.Errorf("Python terminated by %s", status.Signal())
		}
		pending = int(status.StopSignal())
		if pending != int(syscall.SIGTRAP)|0x80 {
			continue
		}
		pending = 0
		entry = !entry
		if !entry {
			continue
		}
		path, err := openPath(pid)
		if err != nil {
			return err
		}
		if path == "" || filepath.IsAbs(path) {
			continue
		}
		if strings.HasPrefix(filepath.Base(path), ".node_modules.") {
			if _, err := fmt.Fprintln(events, "hold "+path); err != nil {
				return err
			}
			var release [1]byte
			if _, err := io.ReadFull(gate, release[:]); err != nil {
				return err
			}
		}
		if _, err := fmt.Fprintln(events, "open "+path); err != nil {
			return err
		}
	}
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

type fixture struct{ root, deps, runfiles string }

func makeFixture(t *testing.T) fixture {
	t.Helper()
	work := t.TempDir()
	f := fixture{filepath.Join(work, "checkout"), filepath.Join(work, "deps"), filepath.Join(work, "runfiles")}
	for path, text := range map[string]string{
		".bazelrc": "", ".bun-version": "1.3.14\n",
		".github/actions/setup-bun/action.yml": `name: Setup Bun
runs:
  using: composite
  steps:
    - uses: oven-sh/setup-bun@v2
      with:
        bun-version-file: .bun-version
    - shell: bash
      run: |
        bun=$(command -v bun)
        ci_tools_verify bun-linux-x64 "$bun" github-release
`,
		"packages/app/fixture": "", "packages/kept/node_modules/dependency": "developer's workspace\n",
	} {
		put(t, filepath.Join(f.root, path), text)
	}
	for _, name := range []string{"check-bun-version.sh", "ci_images.py"} {
		put(t, filepath.Join(f.root, ".github/scripts", name), read(t, filepath.Join(os.Getenv("CHECKOUT_SOURCE_ROOT"), ".github/scripts", name)))
	}
	for path, text := range map[string]string{
		"install_fields.json": "{}\n", "workspaces.txt": "packages/app\npackages/kept\npackages/absent\n",
		"node_modules/.bun/package/index.js": "store\n", "node_modules/package/index.js": "package\n",
		"node_modules/.bin/command": "command\n", "node_modules/.hidden": "hidden\n",
		"packages/app/node_modules/dependency": "workspace\n", "packages/kept/node_modules/dependency": "not the developer's\n",
	} {
		put(t, filepath.Join(f.deps, path), text)
	}
	archive := exec.Command("tar", "-cf", filepath.Join(f.deps, "install.tar"), "-C", f.deps,
		"install_fields.json", "workspaces.txt", "node_modules", "packages")
	if out, err := archive.CombinedOutput(); err != nil {
		t.Fatalf("archive fixture install: %v\n%s", err, out)
	}
	for _, path := range []string{"node_modules", "packages", "workspaces.txt"} {
		if err := os.RemoveAll(filepath.Join(f.deps, path)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Mkdir(f.runfiles, 0o755); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"_main": f.root, "deps": f.deps} {
		if err := os.Symlink(target, filepath.Join(f.runfiles, name)); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func environment(values map[string]string) []string {
	env := make([]string, 0, len(os.Environ())+len(values))
	for _, pair := range os.Environ() {
		key, _, _ := strings.Cut(pair, "=")
		if _, replaced := values[key]; replaced || strings.HasPrefix(key, "LEGION_TOOL_") || key == "BASH_ENV" || key == "LEGION_BUN_CHECKOUT_INSTALL" {
			continue
		}
		env = append(env, pair)
	}
	for key, value := range values {
		env = append(env, key+"="+value)
	}
	return env
}

func (f fixture) installEnv() map[string]string {
	return map[string]string{"TEST_SRCDIR": f.runfiles, "LEGION_TOOL_FILES": "LEGION_BUN_CHECKOUT_INSTALL", "LEGION_BUN_CHECKOUT_INSTALL": "deps/install_fields.json"}
}

type process struct {
	cmd  *exec.Cmd
	out  bytes.Buffer
	done chan struct{}
	err  error
}

func start(t *testing.T, values map[string]string, files []*os.File, args ...string) *process {
	t.Helper()
	p := &process{cmd: exec.Command(args[0], args[1:]...), done: make(chan struct{})}
	p.cmd.Env, p.cmd.ExtraFiles = environment(values), files
	p.cmd.Stdout, p.cmd.Stderr = &p.out, &p.out
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := p.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() { p.err = p.cmd.Wait(); close(p.done) }()
	t.Cleanup(func() {
		select {
		case <-p.done:
		default:
			syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
			<-p.done
		}
	})
	return p
}

func (p *process) wait(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
		if p.err != nil {
			t.Fatalf("process failed: %v\n%s", p.err, p.out.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("process did not finish after its barrier was released")
	}
}

func gates(t *testing.T) (*os.File, *os.File, *os.File, *os.File) {
	t.Helper()
	events, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	gate, release, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { events.Close(); write.Close(); gate.Close(); release.Close() })
	return events, write, gate, release
}

func lines(file *os.File) <-chan string {
	result := make(chan string, 128)
	go func() {
		defer close(result)
		scanner := bufio.NewScanner(file)
		for scanner.Scan() {
			result <- scanner.Text()
		}
	}()
	return result
}

func receive(t *testing.T, events <-chan string) string {
	t.Helper()
	select {
	case line, ok := <-events:
		if !ok {
			t.Fatal("process exited before its barrier")
		}
		return line
	case <-time.After(20 * time.Second):
		t.Fatal("process did not reach its barrier")
		return ""
	}
}

func helper(t *testing.T, name string) string {
	t.Helper()
	directory := t.TempDir()
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(binary, filepath.Join(directory, name)); err != nil {
		t.Fatal(err)
	}
	return directory
}

func tool(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

func TestCheckoutInstallAndVersionWalk(t *testing.T) {
	f := makeFixture(t)
	events, write, gate, release := gates(t)
	env := f.installEnv()
	env["PATH"], env["CHECKOUT_REAL_MV"] = helper(t, "mv")+":"+os.Getenv("PATH"), tool(t, "mv")
	installer := start(t, env, []*os.File{write, gate}, "bash", os.Getenv("WITH_TOOLS_SCRIPT"), "true")
	write.Close()
	gate.Close()
	staged := filepath.Clean(receive(t, lines(events)))
	rootInfo, err := os.Stat(f.root)
	if err != nil {
		t.Fatal(err)
	}
	stageInfo, err := os.Stat(staged)
	if err != nil {
		t.Fatal(err)
	}
	if rootInfo.Sys().(*syscall.Stat_t).Dev != stageInfo.Sys().(*syscall.Stat_t).Dev {
		t.Fatal("staging crossed a filesystem")
	}
	lock, err := os.OpenFile("/tmp/legion-checkout-install.lock", os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("installer did not hold checkout lock: %v", err)
	}
	follower := start(t, f.installEnv(), nil, "bash", os.Getenv("WITH_TOOLS_SCRIPT"), "true")
	walkEvents, walkWrite, walkGate, walkRelease := gates(t)
	walker := start(t, map[string]string{
		"PATH": helper(t, "python3") + ":" + os.Getenv("PATH"), "CHECKOUT_REAL_PYTHON": tool(t, "python3"),
		"PYTHONDONTWRITEBYTECODE": "1",
	}, []*os.File{walkWrite, walkGate}, "bash", filepath.Join(f.root, ".github/scripts/check-bun-version.sh"))
	walkWrite.Close()
	walkGate.Close()
	opened, held := map[string]bool{}, false
	walkLines := lines(walkEvents)
	deadline := time.After(20 * time.Second)
walking:
	for {
		select {
		case line, ok := <-walkLines:
			if !ok {
				break walking
			}
			if strings.HasPrefix(line, "hold ") {
				t.Log("version walker stopped before opening " + strings.TrimPrefix(line, "hold "))
				held = true
				release.Write([]byte("g"))
				installer.wait(t)
				follower.wait(t)
				walkRelease.Write([]byte("g"))
			}
			if path, ok := strings.CutPrefix(line, "open "); ok {
				opened[filepath.Clean(path)] = true
			}
		case <-deadline:
			t.Fatal("version walker did not finish or reach its syscall barrier")
		}
	}
	walker.wait(t)
	if held {
		t.Fatal("version walk entered transient install staging")
	}
	for _, path := range []string{"packages/app", ".github/actions/setup-bun"} {
		if !opened[path] {
			t.Fatalf("ptrace did not observe the real walk opening %s", path)
		}
	}
	t.Log("unchanged version walk finished while the real install remained staged outside the checkout")
	release.Write([]byte("g"))
	installer.wait(t)
	follower.wait(t)
	if filepath.Dir(staged) != filepath.Dir(f.root) {
		t.Fatalf("staging is not beside the checkout: %s", staged)
	}
	if _, err := os.Stat(staged); !os.IsNotExist(err) {
		t.Fatalf("staging remains after rename: %v", err)
	}
	for path, want := range map[string]string{
		"node_modules/package/index.js": "package\n", "node_modules/.hidden": "hidden\n", "node_modules/.bin/command": "command\n",
		"packages/app/node_modules/dependency": "workspace\n", "packages/kept/node_modules/dependency": "developer's workspace\n",
	} {
		if got := read(t, filepath.Join(f.root, path)); got != want {
			t.Fatalf("%s = %q, want %q", path, got, want)
		}
	}
	if got := read(t, filepath.Join(f.root, "node_modules/.bun/package/index.js")); got != "store\n" {
		t.Fatalf("installed store = %q, want store contents from the declared archive", got)
	}
	t.Log("same-filesystem placement, checkout lock, concurrent caller and workspace installs preserved")
}

func TestCheckoutPreservesDeveloperInstall(t *testing.T) {
	f := makeFixture(t)
	put(t, filepath.Join(f.root, "node_modules/developer"), "keep\n")
	before, err := os.Stat(filepath.Join(f.root, "node_modules"))
	if err != nil {
		t.Fatal(err)
	}
	start(t, f.installEnv(), nil, "bash", os.Getenv("WITH_TOOLS_SCRIPT"), "true").wait(t)
	after, err := os.Stat(filepath.Join(f.root, "node_modules"))
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("developer node_modules replaced: %v", err)
	}
	if got := read(t, filepath.Join(f.root, "node_modules/developer")); got != "keep\n" {
		t.Fatal("developer install changed")
	}
	if _, err := os.Stat(filepath.Join(f.root, "packages/app/node_modules")); !os.IsNotExist(err) {
		t.Fatalf("developer install unexpectedly populated a workspace: %v", err)
	}
}
