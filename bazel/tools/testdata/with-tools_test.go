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
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// The helper executable gates the actual compiled publisher or an interrupted workspace copy,
// and traces the unchanged checker's real Python interpreter without changing either walker.
func TestMain(m *testing.M) {
	var err error
	switch filepath.Base(os.Args[0]) {
	case "publish-barrier":
		if len(os.Args) != 3 {
			err = fmt.Errorf("publisher barrier needs source and destination")
			break
		}
		if os.Args[2] == os.Getenv("CHECKOUT_PUBLISH_DEST") {
			events := os.NewFile(3, "install-events")
			gate := os.NewFile(4, "install-gate")
			_, err = fmt.Fprintln(events, filepath.Dir(os.Args[1]))
			if err == nil {
				var release [1]byte
				_, err = io.ReadFull(gate, release[:])
			}
		}
		if err == nil {
			err = syscall.Exec(os.Getenv("CHECKOUT_REAL_RENAME_ONLY"), append([]string{"rename-only"}, os.Args[1:]...), os.Environ())
		}
	case "cp":
		if len(os.Args) != 4 || !strings.HasSuffix(filepath.Clean(os.Args[2]), "/"+os.Getenv("CHECKOUT_COPY_SUFFIX")) {
			err = syscall.Exec(os.Getenv("CHECKOUT_REAL_CP"), append([]string{"cp"}, os.Args[1:]...), os.Environ())
			break
		}
		destination := filepath.Join(os.Args[3], "node_modules")
		err = os.MkdirAll(destination, 0o755)
		if err == nil {
			copy := exec.Command(os.Getenv("CHECKOUT_REAL_CP"), "-a", filepath.Join(os.Args[2], "dependency"), destination)
			err = copy.Run()
		}
		if err == nil {
			_, err = fmt.Fprintf(os.NewFile(3, "copy-events"), "%d %s\n", os.Getpid(), destination)
		}
		if err == nil {
			var release [1]byte
			_, err = io.ReadFull(os.NewFile(4, "copy-gate"), release[:])
		}
		if err == nil {
			os.Exit(27)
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
	for name, target := range map[string]string{"_main": f.root, "deps": f.deps, "rename-only": os.Getenv("LEGION_RENAME_ONLY")} {
		// The declared binary is used even though each fixture has its own runfiles root.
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
	return map[string]string{
		"TEST_SRCDIR":                 f.runfiles,
		"LEGION_TOOL_FILES":           "LEGION_BUN_CHECKOUT_INSTALL LEGION_RENAME_ONLY",
		"LEGION_BUN_CHECKOUT_INSTALL": "deps/install_fields.json",
		"LEGION_RENAME_ONLY":          "rename-only",
	}
}

func (f fixture) publicationBarrierEnv(t *testing.T) map[string]string {
	t.Helper()
	env := f.installEnv()
	env["LEGION_RENAME_ONLY"] = helper(t, "publish-barrier") + "/publish-barrier"
	env["LEGION_TOOL_FILES"] = "LEGION_BUN_CHECKOUT_INSTALL"
	env["CHECKOUT_PUBLISH_DEST"] = filepath.Join(f.root, "node_modules")
	env["CHECKOUT_REAL_RENAME_ONLY"] = os.Getenv("LEGION_RENAME_ONLY")
	return env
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
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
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
	installer := start(t, f.publicationBarrierEnv(t), []*os.File{write, gate}, "bash", os.Getenv("WITH_TOOLS_SCRIPT"), "true")
	write.Close()
	gate.Close()
	staged := filepath.Clean(receive(t, lines(events)))
	if got := read(t, filepath.Join(f.root, "packages/app/node_modules/dependency")); got != "workspace\n" {
		t.Fatalf("workspace was not published completely before the root: %q", got)
	}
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

func TestCheckoutRecoversInterruptedWorkspaceCopy(t *testing.T) {
	for _, mode := range []string{"failed", "interrupted"} {
		t.Run(mode, func(t *testing.T) {
			f := makeFixture(t)
			required := map[string]string{
				"dependency":        "workspace\n",
				"required/index.js": "export const complete = true;\n",
				".hidden":           "workspace hidden\n",
			}
			extract := exec.Command("tar", "-xf", filepath.Join(f.deps, "install.tar"), "-C", f.deps)
			if out, err := extract.CombinedOutput(); err != nil {
				t.Fatalf("extract fixture install: %v\n%s", err, out)
			}
			for path, text := range required {
				put(t, filepath.Join(f.deps, "packages/app/node_modules", path), text)
			}
			const storeLink = "../../../node_modules/.bun/package/index.js"
			if err := os.Symlink(storeLink, filepath.Join(f.deps, "packages/app/node_modules/store-link")); err != nil {
				t.Fatal(err)
			}
			archive := exec.Command("tar", "-cf", filepath.Join(f.deps, "install.tar"), "-C", f.deps,
				"install_fields.json", "workspaces.txt", "node_modules", "packages")
			if out, err := archive.CombinedOutput(); err != nil {
				t.Fatalf("rearchive fixture install: %v\n%s", err, out)
			}
			for _, path := range []string{"node_modules", "packages", "workspaces.txt"} {
				if err := os.RemoveAll(filepath.Join(f.deps, path)); err != nil {
					t.Fatal(err)
				}
			}
			kept, err := os.Stat(filepath.Join(f.root, "packages/kept/node_modules"))
			if err != nil {
				t.Fatal(err)
			}
			events, write, gate, release := gates(t)
			env := f.installEnv()
			env["PATH"] = helper(t, "cp") + ":" + os.Getenv("PATH")
			env["CHECKOUT_REAL_CP"] = tool(t, "cp")
			env["CHECKOUT_COPY_SUFFIX"] = "packages/app/node_modules"
			installer := start(t, env, []*os.File{write, gate}, "bash", os.Getenv("WITH_TOOLS_SCRIPT"), "true")
			write.Close()
			gate.Close()
			pidText, partial, ok := strings.Cut(receive(t, lines(events)), " ")
			if !ok {
				t.Fatal("copy barrier did not report its process and destination")
			}
			pid, err := strconv.Atoi(pidText)
			if err != nil {
				t.Fatal(err)
			}
			relative, err := filepath.Rel(filepath.Dir(f.root), partial)
			stageName, _, _ := strings.Cut(relative, string(filepath.Separator))
			if err != nil || !strings.HasPrefix(stageName, ".node_modules.") {
				t.Errorf("workspace copy was not staged beside the checkout: %s: %v", partial, err)
			}
			if got := read(t, filepath.Join(partial, "dependency")); got != required["dependency"] {
				t.Fatalf("partial copy = %q", got)
			}
			if _, err := os.Lstat(filepath.Join(partial, "required/index.js")); !os.IsNotExist(err) {
				t.Fatalf("copy barrier did not interrupt an incomplete copy: %v", err)
			}
			if mode == "interrupted" {
				if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
					t.Fatal(err)
				}
			} else if _, err := release.Write([]byte("g")); err != nil {
				t.Fatal(err)
			}
			select {
			case <-installer.done:
				wantStatus := 27
				if mode == "interrupted" {
					wantStatus = 128 + int(syscall.SIGTERM)
				}
				var exit *exec.ExitError
				if !errors.As(installer.err, &exit) || exit.ExitCode() != wantStatus {
					t.Fatalf("copy failure = %v, want exit %d\n%s", installer.err, wantStatus, installer.out.String())
				}
				t.Logf("%s copy: %v\n%s", mode, installer.err, installer.out.String())
			case <-time.After(20 * time.Second):
				t.Fatal("installer did not observe the failed copy")
			}
			for _, path := range []string{"node_modules", "packages/app/node_modules"} {
				if _, err := os.Lstat(filepath.Join(f.root, path)); !os.IsNotExist(err) {
					t.Errorf("incomplete final path %s survived: %v", path, err)
				}
			}
			if _, err := os.Lstat(partial); !os.IsNotExist(err) {
				t.Errorf("unpublished copy remains: %v", err)
			}
			start(t, f.installEnv(), nil, "bash", os.Getenv("WITH_TOOLS_SCRIPT"), "true").wait(t)
			for path, want := range required {
				if got := read(t, filepath.Join(f.root, "packages/app/node_modules", path)); got != want {
					t.Fatalf("retry file %s = %q, want %q", path, got, want)
				}
			}
			link := filepath.Join(f.root, "packages/app/node_modules/store-link")
			if got, err := os.Readlink(link); err != nil || got != storeLink {
				t.Fatalf("workspace store link = %q: %v", got, err)
			}
			if got := read(t, link); got != "store\n" {
				t.Fatalf("workspace store link bytes = %q", got)
			}
			after, err := os.Stat(filepath.Join(f.root, "packages/kept/node_modules"))
			if err != nil || !os.SameFile(kept, after) {
				t.Fatalf("developer workspace replaced: %v", err)
			}
			if got := read(t, filepath.Join(f.root, "packages/kept/node_modules/dependency")); got != "developer's workspace\n" {
				t.Fatalf("developer workspace = %q", got)
			}
			if got := read(t, filepath.Join(f.root, "node_modules/package/index.js")); got != "package\n" {
				t.Fatalf("retry root package = %q", got)
			}
			if got := read(t, filepath.Join(f.root, "node_modules/.bun/package/index.js")); got != "store\n" {
				t.Fatalf("retry store = %q, want store contents from the declared archive", got)
			}
		})
	}
}

func TestCheckoutPreservesPublishedWorkspaceOnFailure(t *testing.T) {
	f := makeFixture(t)
	events, write, gate, release := gates(t)
	installer := start(t, f.publicationBarrierEnv(t), []*os.File{write, gate}, "bash", os.Getenv("WITH_TOOLS_SCRIPT"), "true")
	write.Close()
	gate.Close()
	staged := filepath.Clean(receive(t, lines(events)))
	workspace := filepath.Join(f.root, "packages/app/node_modules")
	before, err := os.Stat(workspace)
	if err != nil {
		t.Fatal(err)
	}
	// Remove only this fixture's unpublished root to make the actual helper's rename fail.
	if err := os.RemoveAll(filepath.Join(staged, "node_modules")); err != nil {
		t.Fatal(err)
	}
	if _, err := release.Write([]byte("g")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-installer.done:
		var exit *exec.ExitError
		if !errors.As(installer.err, &exit) || exit.ExitCode() != 1 {
			t.Fatalf("publication failure = %v\n%s", installer.err, installer.out.String())
		}
		t.Logf("actual renamer refused missing source: %v\n%s", installer.err, installer.out.String())
	case <-time.After(20 * time.Second):
		t.Fatal("installer did not observe the failed publication")
	}
	if _, err := os.Lstat(staged); !os.IsNotExist(err) {
		t.Fatalf("unpublished staging remains: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(f.root, "node_modules")); !os.IsNotExist(err) {
		t.Fatalf("failed publication created root install: %v", err)
	}
	if got := read(t, filepath.Join(workspace, "dependency")); got != "workspace\n" {
		t.Fatalf("published workspace changed: %q", got)
	}
	start(t, f.installEnv(), nil, "bash", os.Getenv("WITH_TOOLS_SCRIPT"), "true").wait(t)
	after, err := os.Stat(workspace)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("retry replaced published workspace: %v", err)
	}
	if got := read(t, filepath.Join(f.root, "node_modules/package/index.js")); got != "package\n" {
		t.Fatalf("retry root package = %q", got)
	}
	if got := read(t, filepath.Join(f.root, "packages/kept/node_modules/dependency")); got != "developer's workspace\n" {
		t.Fatalf("developer workspace changed: %q", got)
	}
}

func helperCopyRefusal() error {
	switch filepath.Base(os.Args[0]) {
	case "publish-barrier", "cp", "python3":
		return fmt.Errorf("a checkout helper cannot start another test copy")
	}
	return nil
}

func TestCheckoutHelperCopyRefusal(t *testing.T) {
	original := os.Args
	defer func() { os.Args = original }()
	for _, name := range []string{"publish-barrier", "cp", "python3"} {
		os.Args = []string{name}
		if helperCopyRefusal() == nil {
			t.Fatalf("accepted helper role %s", name)
		}
	}
	os.Args = []string{"checkout.test"}
	if err := helperCopyRefusal(); err != nil {
		t.Fatal(err)
	}
}

func TestCheckoutHelperRole(t *testing.T) {
	p := start(t, nil, nil, filepath.Join(helper(t, "publish-barrier"), "publish-barrier"), "-h")
	select {
	case <-p.done:
		var exit *exec.ExitError
		if !errors.As(p.err, &exit) || exit.ExitCode() != 3 {
			t.Fatalf("helper role did not intercept testing flags: %v\n%s", p.err, p.out.String())
		}
	case <-time.After(20 * time.Second):
		t.Fatal("helper role did not exit")
	}
}
