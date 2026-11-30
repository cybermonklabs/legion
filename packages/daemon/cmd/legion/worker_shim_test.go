package main

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/podsafety"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Every refusal the shipped command makes before it dials or spawns (worker-shim.ts:630-676,
// 590-620), each naming the flag or path at fault: the daemon's pane has nothing to show but
// this line, and a shim that dialled first would register a pane that can never start OMP.
func TestWorkerShimRefusesBeforeDialOrSpawn(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it runs `legion worker-shim` in this process, which points the process's standard logger at the test's own stderr (podLogs).
	dir := t.TempDir()
	socket := testtmp.Socket(t, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	connect := "unix://" + socket

	token := filepath.Join(dir, "token")
	blank := filepath.Join(dir, "blank")
	for path, body := range map[string]string{token: "boot\n", blank: "  \n"} {
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	providers := filepath.Join(dir, "providers")
	if err := os.Mkdir(providers, 0o700); err != nil {
		t.Fatal(err)
	}
	shadow := filepath.Join(providers, "LEGION_SHIM_TEST_SHADOWED")
	if err := os.WriteFile(shadow, []byte("value"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("LEGION_SHIM_TEST_SHADOWED", "")
	// This test may itself run inside a pod that names a workspace; the refusal is about a shim
	// told to warm one it was never told of.
	t.Setenv("LEGION_WORKSPACE", "")

	marker := filepath.Join(dir, "spawned")
	omp := []string{"--", "sh", "-c", "touch " + marker}
	for _, tc := range []struct {
		name string
		args []string
		code int
		says []string
	}{
		{"no --connect", append([]string{"--boot-token-file", token}, omp...), 1, []string{"--connect is required"}},
		{"a malformed --connect", append([]string{"--connect", "tcp://127.0.0.1", "--boot-token-file", token}, omp...), 1, []string{"--connect", `"tcp://127.0.0.1"`}},
		{"no --boot-token-file", append([]string{"--connect", connect}, omp...), 1, []string{"--boot-token-file"}},
		{"an unreadable token file", append([]string{"--connect", connect, "--boot-token-file", filepath.Join(dir, "absent")}, omp...), 1, []string{"--boot-token-file " + filepath.Join(dir, "absent") + " is unreadable"}},
		{"a blank token file", append([]string{"--connect", connect, "--boot-token-file", blank}, omp...), 1, []string{"--boot-token-file " + blank + " is blank"}},
		{"a providers key the shim's environment already has", append([]string{"--connect", connect, "--boot-token-file", token, "--provider-env-dir", providers}, omp...), 1, []string{"LEGION_SHIM_TEST_SHADOWED", shadow}},
		{"an unreadable providers directory", append([]string{"--connect", connect, "--boot-token-file", token, "--provider-env-dir", filepath.Join(dir, "absent")}, omp...), 1, []string{"--provider-env-dir " + filepath.Join(dir, "absent") + " is unreadable"}},
		{"no wrapped command", []string{"--connect", connect, "--boot-token-file", token, "--"}, 1, []string{"no wrapped command"}},
		{"--agent-secrets-key-dir alone", append([]string{"--connect", connect, "--boot-token-file", token, "--agent-secrets-key-dir", dir}, omp...), 1, []string{"given together or not at all"}},
		{"--warm-codegraph without LEGION_WORKSPACE", append([]string{"--connect", connect, "--boot-token-file", token, "--warm-codegraph"}, omp...), 1, []string{"--warm-codegraph", "LEGION_WORKSPACE"}},
		{"a --stop-grace that is not positive", append([]string{"--connect", connect, "--boot-token-file", token, "--stop-grace", "0s"}, omp...), 1, []string{"--stop-grace 0s is not a positive duration"}},
		{"--socket mode, which is not ported", append([]string{"--socket", socket}, omp...), 2, []string{"-socket"}},
		// A word before -- is no flag of the shim's and no part of the agent's command: Go's flag
		// package passed it on as the command's first word, and here it is a usage error.
		{"a word before --", append([]string{"--connect", connect, "--boot-token-file", token, "stray"}, omp...), 2,
			[]string{`legion worker-shim: unexpected argument "stray" before --`, "Run 'legion worker-shim --help' for usage."}},
		{"a word and no --", []string{"--connect", connect, "--boot-token-file", token, "stray"}, 2,
			[]string{`legion worker-shim: unexpected argument "stray": the command to run follows --`, "Run 'legion worker-shim --help' for usage."}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), append([]string{"legion", "worker-shim"}, tc.args...), &stdout, &stderr)
			if code != tc.code {
				t.Fatalf("exit %d, want %d; stderr: %s", code, tc.code, stderr.String())
			}
			for _, want := range tc.says {
				if !strings.Contains(stderr.String(), want) {
					t.Fatalf("stderr %q does not name %q", stderr.String(), want)
				}
			}
			if _, err := os.Stat(marker); err == nil {
				t.Fatal("the wrapped command was spawned before the refusal")
			}
			_ = ln.(*net.UnixListener).SetDeadline(time.Now().Add(20 * time.Millisecond))
			if conn, err := ln.Accept(); err == nil {
				_ = conn.Close()
				t.Fatal("the shim dialled the daemon before the refusal")
			} else if !errors.Is(err, os.ErrDeadlineExceeded) {
				t.Fatalf("accept: %v", err)
			}
		})
	}
}

// The command end to end: the hello carries the file's token, the providers directory reaches
// the child's environment only, and the shim's exit status is the child's — which is what the
// pane, and the runtime watching it, see.
func TestWorkerShimBridgesTheChildAndExitsWithItsStatus(t *testing.T) {
	// Not parallel: it runs `legion worker-shim` in this process, which points the process's standard logger at the test's own stderr (podLogs).
	dir := t.TempDir()
	socket := testtmp.Socket(t, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("boot-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	providers := filepath.Join(dir, "providers")
	if err := os.Mkdir(providers, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(providers, "LEGION_SHIM_TEST_PROVIDED"), []byte(" provided\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(dir, "seen")

	daemon := make(chan error, 1)
	go func() {
		daemon <- func() error {
			conn, err := ln.Accept()
			if err != nil {
				return err
			}
			defer conn.Close()
			line, err := shimwire.NewReader(conn).ReadLine()
			if err != nil {
				return err
			}
			if frame, err := shimwire.Decode(line); err != nil || frame != (shimwire.Hello2{BootToken: "boot-token", ModelTotals: true}) {
				return errors.New("the first frame was " + string(line))
			}
			return shimwire.NewWriter(conn).WriteFrame(shimwire.HelloAck{})
		}()
	}()

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"legion", "worker-shim",
		"--connect", "unix://" + socket, "--boot-token-file", token, "--provider-env-dir", providers,
		"--", "sh", "-c", `printf %s "$LEGION_SHIM_TEST_PROVIDED" > "$0"; exit 7`, seen}, &stdout, &stderr)
	if code != 7 {
		t.Fatalf("exit %d, want the child's 7; stderr: %s; stdout: %s", code, stderr.String(), stdout.String())
	}
	// The daemon side's report is waited for with no span of its own (testwait.Receive).
	if err := testwait.Receive(t, "the daemon side of the shim's handshake", daemon); err != nil {
		t.Fatalf("the daemon side: %v", err)
	}
	if got, err := os.ReadFile(seen); err != nil || string(got) != "provided" {
		t.Fatalf("the child saw LEGION_SHIM_TEST_PROVIDED=%q (%v), want the providers file's trimmed contents", got, err)
	}
	if _, ok := os.LookupEnv("LEGION_SHIM_TEST_PROVIDED"); ok {
		t.Fatal("the providers key leaked into the shim's own environment")
	}
}

// A tmux pane's shim is started with --path and --dir, and sets both before anything else it
// does: the agent it spawns runs in that directory under that PATH, and so does every child of
// the agent. The pane's command exports the same PATH for the pane's shell, and the flag sets it
// again inside the shim because a switch to the pane's own Unix user replaces it (sudo's
// secure_path); --dir stands where the pane's command used to `cd`. Each is refused before
// anything is dialled or spawned when it names what the shim cannot use.
func TestWorkerShimSetsPathAndDirectoryBeforeTheAgent(t *testing.T) {
	// Not parallel: it sets this process's PATH and working directory, which the shim changes; it runs `legion worker-shim` in this process, which points the process's standard logger at the test's own stderr (podLogs).
	dir := t.TempDir()
	workspace := filepath.Join(dir, "workspace")
	if err := os.Mkdir(workspace, 0o700); err != nil {
		t.Fatal(err)
	}
	// The shim changes this process's PATH and directory, so both are restored when the test
	// ends: t.Setenv and t.Chdir undo their own, whatever the shim set afterwards.
	t.Setenv("PATH", os.Getenv("PATH"))
	t.Chdir(dir)
	socket := testtmp.Socket(t, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("boot-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	daemon := make(chan error, 1)
	go func() { daemon <- acceptShimHello(ln, "boot-token") }()

	path := filepath.Join(dir, "bin") + string(filepath.ListSeparator) + "/usr/bin" + string(filepath.ListSeparator) + "/bin"
	seen := filepath.Join(dir, "seen")
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"legion", "worker-shim",
		"--connect", "unix://" + socket, "--boot-token-file", token, "--path", path, "--dir", workspace,
		"--", "/bin/sh", "-c", `printf '%s\n%s\n' "$PATH" "$(pwd -P)" > "$0"`, seen}, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit %d, want 0; stderr: %s; stdout: %s", code, stderr.String(), stdout.String())
	}
	if err := testwait.Receive(t, "the daemon side of the shim's handshake", daemon); err != nil {
		t.Fatalf("the daemon side: %v", err)
	}
	resolved, err := filepath.EvalSymlinks(workspace)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(seen); err != nil || string(got) != path+"\n"+resolved+"\n" {
		t.Fatalf("the agent ran under %q (%v), want PATH %s in %s", got, err, path, resolved)
	}
	if got := os.Getenv("PATH"); got != path {
		t.Errorf("the shim's own PATH = %q, want %q: it sets it for itself and for every child", got, path)
	}

	// Neither flag reaches a dial or a spawn when the shim cannot use it.
	for _, tc := range []struct {
		name, flag, value, says string
	}{
		{"an empty --path", "--path", "", "--path is empty"},
		{"a relative --dir", "--dir", "workspace", `--dir "workspace" is not an absolute path`},
		{"a --dir that is not there", "--dir", filepath.Join(dir, "absent"), "--dir could not be entered"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errb bytes.Buffer
			code := run(context.Background(), []string{"legion", "worker-shim",
				"--connect", "unix://" + socket, "--boot-token-file", token, tc.flag, tc.value,
				"--", "/bin/sh", "-c", "exit 0"}, &out, &errb)
			if code != 1 || !strings.Contains(errb.String(), tc.says) {
				t.Fatalf("exit %d, stderr %q; want 1 and a refusal naming %q", code, errb.String(), tc.says)
			}
		})
	}
}

// acceptShimHello answers one shim's handshake on ln: it reads the hello, holds it to token and
// acknowledges it, as the daemon's worker stream does.
func acceptShimHello(ln net.Listener, token string) error {
	conn, err := ln.Accept()
	if err != nil {
		return err
	}
	defer conn.Close()
	line, err := shimwire.NewReader(conn).ReadLine()
	if err != nil {
		return err
	}
	if frame, err := shimwire.Decode(line); err != nil || frame != (shimwire.Hello2{BootToken: token, ModelTotals: true}) {
		return errors.New("the first frame was " + string(line))
	}
	return shimwire.NewWriter(conn).WriteFrame(shimwire.HelloAck{})
}

// With --warm-codegraph (the Sandbox runtime passes it for a role in an issue pod; a pane never
// does) and LEGION_WORKSPACE set, the shim starts and, once the agent has written its first line,
// builds that workspace's CodeGraph index in the background: `codegraph status --json` on the
// workspace, then `init` on one never initialized. The agent's own exit status is still the
// shim's, and the build never holds it up — here the agent waits for the build, since a warm-up
// ends with the agent (the test below), and the shim returns the moment both are done.
func TestWorkerShimWarmsTheWorkspacesCodegraphIndexOnceTheAgentStarts(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it runs `legion worker-shim` in this process, which points the process's standard logger at the test's own stderr (podLogs).
	dir := t.TempDir()
	socket := testtmp.Socket(t, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("boot-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(filepath.Join(bin, "codegraph"), []byte(fakeCodegraph), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	workspaceDir := t.TempDir()
	t.Setenv("LEGION_WORKSPACE", workspaceDir)
	codegraphLog := filepath.Join(dir, "codegraph.log")

	daemon := acknowledgeHello(ln)

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"legion", "worker-shim",
		"--connect", "unix://" + socket, "--boot-token-file", token, "--warm-codegraph",
		"--", "sh", "-c", `echo '{"type":"fake_ready"}'; while ! grep -qs '^init$' "$0"; do sleep 0.01; done; exit 7`, codegraphLog}, &stdout, &stderr)
	if code != 7 {
		t.Fatalf("exit %d, want the child's 7; stderr: %s; stdout: %s", code, stderr.String(), stdout.String())
	}
	if err := <-daemon; err != nil {
		t.Fatalf("the daemon side: %v", err)
	}
	if calls := logLines(t, codegraphLog); !slices.Equal(calls, []string{"status --json", "init"}) {
		t.Fatalf("codegraph calls = %v, want status --json then init on the workspace; stdout: %s", calls, stdout.String())
	}
}

// A role's stop is one signal to its whole process group (internal/launcher's signalGeneration:
// `kill(-1)` in the role's PID namespace): Oh My Pi exits at once on its own SIGTERM, the shim
// follows its child, and the `codegraph init` the warm-up still has in flight dies with them. That
// build's lease, `.codegraph/legion-warm.lock`, is released by the warm-up once its dead child is
// reaped — which can only happen while the shim process is still alive. So the command returns
// only once an in-flight warm-up has let go, with the agent's exit status as before: a shim that
// exits the moment the agent does leaves the lease behind, and the role's relaunch within
// warmLeaseStale (60 s) reads it as a live build elsewhere and skips its own warm-up, so the
// issue's index stays partial until a launch a minute later takes the lease over. Measured in the
// LEGION-629 tester pod with the branch's `legion worker-shim --warm-codegraph` wrapping the real
// Oh My Pi: `kill -TERM -- -<shim pgid>` twelve seconds into the build left the lease, with no
// `[legion]` line logged, and the next launch logged `skipped: another process holds`.
//
// Here the agent exits the moment the lease exists, and the fake `codegraph init` ends half a
// second later, as the real one does when the group signal reaches it; at the command's return the
// lease must be gone.
func TestWorkerShimLetsAnInFlightWarmUpReleaseItsLeaseBeforeItExits(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it runs `legion worker-shim` in this process, which points the process's standard logger at the test's own stderr (podLogs).
	dir := t.TempDir()
	socket := testtmp.Socket(t, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("boot-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	const slowInit = `#!/bin/sh
case "$1" in
  status) printf '{"initialized":false}\n' ;;
  init) sleep 0.5; exit 1 ;;
esac
`
	if err := execfile.Write(filepath.Join(bin, "codegraph"), []byte(slowInit), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	workspaceDir := t.TempDir()
	t.Setenv("LEGION_WORKSPACE", workspaceDir)
	lease := filepath.Join(workspaceDir, ".codegraph", "legion-warm.lock")

	daemon := acknowledgeHello(ln)

	var stdout, stderr bytes.Buffer
	started := time.Now()
	// The shim's return is waited for with no span of its own: the wait for the warm-up must be
	// bounded, so a shim that waited on it for ever fails here by name before the test binary's
	// deadline (testwait.Receive), and a shim a loaded machine makes slow passes.
	returned := make(chan int, 1)
	go func() {
		returned <- run(context.Background(), []string{"legion", "worker-shim",
			"--connect", "unix://" + socket, "--boot-token-file", token, "--warm-codegraph",
			"--", "sh", "-c", `echo '{"type":"fake_ready"}'; while [ ! -e "$0" ]; do sleep 0.01; done; exit 7`, lease}, &stdout, &stderr)
	}()
	code := testwait.Receive(t, "the shim's return once the agent exited", returned)
	elapsed := time.Since(started)
	if code != 7 {
		t.Fatalf("exit %d, want the child's 7; stderr: %s; stdout: %s", code, stderr.String(), stdout.String())
	}
	if _, err := os.Stat(lease); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the shim returned %s after the agent exited with the warm-up's lease still at %s (stat: %v): a relaunch within the minute will skip its warm-up; stderr: %s", elapsed, lease, err, stderr.String())
	}
	if err := <-daemon; err != nil {
		t.Fatalf("the daemon side: %v", err)
	}
}

// A shim killed outright mid-build — at its stop grace, by the kernel's out-of-memory kill, with
// its pod — is the one end of a warm-up build that nothing of the warm-up sees: no line, no
// release, and the index the build left reads `indexing`. The record the warm-up wrote before the
// build, `.codegraph/legion-warm.build`, still says `running`, and the next shim's warm-up,
// once it holds the lease, reads that as a build that died unseen and builds nothing: before, it
// repaired the index with `codegraph index` at once, the loop that took INFRA-3080's pod down at
// every role start on 2026-11-24.
//
// The first shim runs as a process of its own (TestMain's rig) so it can be killed outright, and
// its stand-in `init` is killed with it, as role-init's kill of the role's namespace ends it. The
// lease the killed shim leaves is backdated past its stale bound, as a minute's wait would leave
// it, so the second shim, run here, takes it over and reads the workspace. Its agent stays up
// until that warm-up has released the lease after its `status`.
func TestWorkerShimDoesNotRepairAfterAShimKilledMidBuild(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (PATH, LEGION_WORKSPACE); it runs the second `legion worker-shim` in this process, which points the process's standard logger at that shim's stderr.
	dir := t.TempDir()
	socket := testtmp.Socket(t, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("boot-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	bin := filepath.Join(dir, "bin")
	if err := os.Mkdir(bin, 0o700); err != nil {
		t.Fatal(err)
	}
	codegraphLog, building := filepath.Join(dir, "codegraph.log"), filepath.Join(dir, "building")
	standIn := `#!/bin/sh
printf '%s\n' "$1" >> '` + codegraphLog + `'
case "$1" in
status) if [ -e .codegraph/begun ]; then echo '{"initialized":true,"index":{"state":"indexing"}}'; else echo '{"initialized":false}'; fi ;;
init) mkdir -p .codegraph; : > .codegraph/begun; echo $$ > '` + building + `'; exec sleep 60 ;;
index) exit 0 ;;
esac
`
	if err := execfile.Write(filepath.Join(bin, "codegraph"), []byte(standIn), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	workspaceDir := t.TempDir()
	t.Setenv("LEGION_WORKSPACE", workspaceDir)
	lease := filepath.Join(workspaceDir, ".codegraph", "legion-warm.lock")

	firstDaemon := acknowledgeHello(ln)
	agentPID := filepath.Join(dir, "agent.pid")
	first := exec.Command(os.Args[0], "worker-shim",
		"--connect", "unix://"+socket, "--boot-token-file", token, "--warm-codegraph",
		"--", "sh", "-c", `echo $$ > "$0"; echo '{"type":"fake_ready"}'; ticks=0; while [ "$ticks" -lt 1200 ]; do sleep 0.05; ticks=$((ticks+1)); done`, agentPID)
	first.Env = append(os.Environ(), testMainEnv+"=1")
	var printed bytes.Buffer
	first.Stdout, first.Stderr = &printed, &printed
	first.WaitDelay = testwait.Bounded(t, 1<<60, 30*time.Second)
	if err := first.Start(); err != nil {
		t.Fatalf("start the first shim: %v", err)
	}
	var agent, build int
	t.Cleanup(func() {
		_ = first.Process.Kill()
		for _, pid := range []int{agent, build} {
			if pid > 0 {
				_ = syscall.Kill(pid, syscall.SIGKILL)
			}
		}
	})
	readPID := func(path string) int {
		body, err := os.ReadFile(path)
		if err != nil {
			return 0
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
		if err != nil {
			return 0
		}
		return pid
	}
	testwait.Eventually(t, "the first shim's warm-up to be building", func() bool {
		agent, build = readPID(agentPID), readPID(building)
		return agent > 0 && build > 0
	})
	// The shim dies outright, and with it, as role-init's kill of the role's namespace ends them,
	// its agent and its build. Each signal goes to one pid alone, never to a group: the first shim
	// shares this test binary's own group.
	for _, pid := range []int{first.Process.Pid, agent, build} {
		if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
	}
	_ = first.Wait()
	testwait.Receive(t, "the daemon side of the killed shim's stream", firstDaemon)
	stale := time.Now().Add(-2 * time.Minute)
	if err := os.Chtimes(lease, stale, stale); err != nil {
		t.Fatalf("the killed shim left no lease to backdate: %v; it printed:\n%s", err, printed.String())
	}
	if calls := logLines(t, codegraphLog); !slices.Equal(calls, []string{"status", "init"}) {
		t.Fatalf("the first shim's codegraph calls = %v, want status then init", calls)
	}

	secondDaemon := acknowledgeHello(ln)
	var stdout, stderr bytes.Buffer
	// The agent waits for the warm-up's second `status`, which runs under the lease, then for the
	// lease's release, which follows whatever the warm-up decided; it gives up after a minute and
	// ends 9, which the exit status below reads as the failure it is.
	waiting := `echo '{"type":"fake_ready"}'; ticks=0
while [ "$(grep -c '^status$' "$0")" -lt 2 ] || [ -e "$1" ]; do
  [ "$ticks" -lt 1200 ] || exit 9
  sleep 0.05; ticks=$((ticks+1))
done
exit 7`
	returned := make(chan int, 1)
	go func() {
		returned <- run(context.Background(), []string{"legion", "worker-shim",
			"--connect", "unix://" + socket, "--boot-token-file", token, "--warm-codegraph",
			"--", "sh", "-c", waiting, codegraphLog, lease}, &stdout, &stderr)
	}()
	if code := testwait.Receive(t, "the second shim's return", returned); code != 7 {
		t.Fatalf("the second shim = exit %d, want the agent's 7; stderr: %s; stdout: %s", code, stderr.String(), stdout.String())
	}
	if err := testwait.Receive(t, "the daemon side of the second shim's stream", secondDaemon); err != nil {
		t.Fatalf("the daemon side: %v", err)
	}
	if calls := logLines(t, codegraphLog); !slices.Equal(calls, []string{"status", "init", "status"}) {
		t.Fatalf("codegraph calls across both shims = %v, want the second shim's warm-up to run status alone: the first shim's build died with it, and a repair would run it again", calls)
	}
}

// With --pod-safety (the Sandbox runtime passes it; a pane never does) the shim starts the agent on
// the pod's baseline: PI_CONFIG_FILES as the pod carries it, the operator's overlays and the
// role's own and no overlay of Legion's, the two session-placing variables where the pod
// leaves them unset, Oh My Pi's profile directory made under the role's XDG_STATE_HOME, and every
// directory the role is told to scratch in (podsafety.ScratchVariables) made on the role's own
// scratch — its TMPDIR above all, which no tool makes for itself and whose absence fails a role's
// first mktemp. Without it the agent starts on the environment it always had, and nothing is made:
// not under its state home, not on its scratch. With --pod-safety and a state home whose profile
// directory cannot be made, the shim refuses naming it, before anything is dialled or spawned.
func TestWorkerShimStartsAPodsAgentOnTheBaselineAndAPanesAsBefore(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it runs `legion worker-shim` in this process, which points the process's standard logger at the test's own stderr (podLogs).
	dir := t.TempDir()
	socket := testtmp.Socket(t, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("boot-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PI_CONFIG_FILES", "/etc/operator.yml")
	t.Setenv("OMP_PROFILE", "legion")
	marker := filepath.Join(dir, "spawned")
	// told is every scratch directory the role was told of, as the child reads it: the shim's own
	// list, so a variable the runtime starts naming is one this test holds the shim to making.
	told := ""
	for _, name := range podsafety.ScratchVariables {
		told += ` "$` + name + `"`
	}
	// $3 is the directory the pod's shim made under the state home, or "" for a pane, whose state
	// home must then hold nothing. $4 is the temporary directory the pod's shim made on the role's
	// scratch, or "" for a pane, which must find none of the scratch it was told of made at all.
	check := `touch "$0"; [ "$PI_CONFIG_FILES" = "$1" ] && [ "${OMP_SESSION_STORAGE-unset}" = "$2" ]` +
		` && case "$3" in "") [ ! -e "$XDG_STATE_HOME/omp" ];; *) [ -d "$3" ];; esac` +
		` && case "$4" in "") [ -n "$TMPDIR" ];; *) [ "$TMPDIR" = "$4" ] && [ -d "$4" ];; esac` +
		` && for d in` + told + `; do case "$4" in "") [ ! -e "$d" ] || exit 8;; *) [ -d "$d" ] || exit 8;; esac; done` +
		` && exit 7; echo "PI_CONFIG_FILES=$PI_CONFIG_FILES OMP_SESSION_STORAGE=${OMP_SESSION_STORAGE-unset}` +
		` under XDG_STATE_HOME=$XDG_STATE_HOME: $(ls -R "$XDG_STATE_HOME" 2>&1); told TMPDIR=$TMPDIR:` +
		` $(ls -Rd` + told + ` 2>&1)" >&2; exit 8`
	shim := func(podSafety bool, overlays, sessions, stateDir, scratch string) []string {
		args := []string{"legion", "worker-shim", "--connect", "unix://" + socket, "--boot-token-file", token}
		if podSafety {
			args = append(args, "--pod-safety")
		}
		return append(args, "--", "sh", "-c", check, marker, overlays, sessions, stateDir, scratch)
	}
	refuses := func(args []string, naming string) {
		t.Helper()
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), args, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), naming) {
			t.Fatalf("exit %d, stderr %q; want exit 1 naming %s", code, stderr.String(), naming)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("the agent was spawned with no baseline to start it on")
		}
		_ = ln.(*net.UnixListener).SetDeadline(time.Now().Add(20 * time.Millisecond))
		if conn, err := ln.Accept(); err == nil {
			_ = conn.Close()
			t.Fatal("the shim dialled the daemon with no baseline to start the agent on")
		}
		_ = ln.(*net.UnixListener).SetDeadline(time.Time{})
	}

	blocked := filepath.Join(dir, "blocked")
	if err := os.WriteFile(blocked, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("XDG_STATE_HOME", filepath.Join(blocked, "tester"))
	refuses(shim(true, "", "", "", ""), filepath.Join(blocked, "tester", "omp", "profiles", "legion"))

	for name, tc := range map[string]struct {
		podSafety          bool
		overlays, sessions string
		// makes is the profile directory the shim makes under the state home, "" for none, and
		// scratches whether it makes the directories the role is told to scratch in: a pod gets
		// both, a pane neither.
		makes     string
		scratches bool
	}{
		"a pod":  {true, "/etc/operator.yml", "file", "omp/profiles/legion", true},
		"a pane": {false, "/etc/operator.yml", "unset", "", false},
	} {
		// Under dir rather than t.TempDir: this row points TMPDIR at a directory nothing has made,
		// and t.TempDir makes the next row's under it.
		home := filepath.Join(dir, strings.ReplaceAll(name, " ", "-"))
		stateHome := filepath.Join(home, "tester")
		t.Setenv("XDG_STATE_HOME", stateHome)
		// The scratch the runtime hands a role, named after the variable that tells it,
		// under a root nothing has made: every assertion below is about the shim making them.
		scratch := filepath.Join(home, "scratch")
		for _, variable := range podsafety.ScratchVariables {
			t.Setenv(variable, filepath.Join(scratch, variable))
		}
		made, tmp := "", ""
		if tc.makes != "" {
			made = filepath.Join(stateHome, tc.makes)
		}
		if tc.scratches {
			tmp = filepath.Join(scratch, "TMPDIR")
		}
		daemon := acknowledgeHello(ln)
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), shim(tc.podSafety, tc.overlays, tc.sessions, made, tmp), &stdout, &stderr); code != 7 {
			t.Fatalf("%s: exit %d, want 7: the agent starts with PI_CONFIG_FILES %q, OMP_SESSION_STORAGE %q, %q made under the state home and %q on the scratch; stderr: %s", name, code, tc.overlays, tc.sessions, made, tmp, stderr.String())
		}
		if err := <-daemon; err != nil {
			t.Fatalf("%s: the daemon side: %v", name, err)
		}
	}
}

// acknowledgeHello is a daemon that accepts one shim, acks its hello and then holds the stream
// open until the shim closes it: a stream the daemon drops is one the shim dials again, which
// would outlive the agent's exit. Its result is the daemon side's error, once.
func acknowledgeHello(ln net.Listener) chan error {
	daemon := make(chan error, 1)
	go func() {
		daemon <- func() error {
			conn, err := ln.Accept()
			if err != nil {
				return err
			}
			defer conn.Close()
			if _, err := shimwire.NewReader(conn).ReadLine(); err != nil {
				return err
			}
			if err := shimwire.NewWriter(conn).WriteFrame(shimwire.HelloAck{}); err != nil {
				return err
			}
			_, err = io.Copy(io.Discard, conn)
			return err
		}()
	}()
	return daemon
}

// A tmux pane's server gives every process of the pane SIGHUP when the pane is killed
// (internal/runtime/tmux's stop, which ends a pane with `kill-pane`), and `legion worker-shim`
// runs on it the stop it runs for SIGTERM: Oh My Pi is SIGTERMed, the shim exits with its
// status, and the git and jj the shim has running end with it, each of them in a process group
// of its own the pane's signal never reaches (internal/procgroup, internal/shim's Run, whose
// context every command site builds from). Before, the hangup's default action killed the shim
// outright: the agent was never told, and a save's or an adoption's jj ran on against the clone
// every role of the issue shares until its own budget ended it, up to five minutes after the
// pane was gone.
//
// Each signal runs a real `legion worker-shim` of its own (TestMain's rig), because what is
// under test is this process's disposition for the signal, and reads the same three things of
// both: the line the stop logs to the pane, the agent's own SIGTERM, and the agent's status as
// the command's.
func TestWorkerShimStopsOnSIGHUP(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		signal syscall.Signal
	}{
		{"the hangup a killed pane gives every process of the pane", syscall.SIGHUP},
		{"the SIGTERM it has always stopped on", syscall.SIGTERM},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			socket := testtmp.Socket(t, "s")
			ln, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatalf("listen: %v", err)
			}
			t.Cleanup(func() { _ = ln.Close() })
			token := filepath.Join(dir, "token")
			if err := os.WriteFile(token, []byte("boot-token\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			record, running := filepath.Join(dir, "agent"), filepath.Join(dir, "running")
			daemon := acknowledgeHello(ln)

			// The stand-in Oh My Pi: it says it is running once its trap is set — a stop that
			// landed before that line would kill it under the default disposition, with nothing
			// recorded — and ends 7 on the shim's SIGTERM, which is then the shim's own status.
			//
			// It waits in a loop of short foreground sleeps, and never in a loop of `sleep &
			// wait $!`: a shell runs no trap while a foreground command of its own is still
			// going, so this trap is acted on within one 50 ms tick of the shim's signal, and
			// nothing is in flight when it runs. A `wait $!` would return on that signal and the
			// loop would fork its next sleep before the shell ran the pending trap, and the
			// trap's exit would leave that sleep behind holding the shim's output pipes with no
			// signal of its own, the shim signalling the process it wrapped and not a group
			// (measured on this machine: 3 of 60 stops of that shape left one behind, and 0 of
			// 60 of the loop below). The loop gives up after a minute, so a run whose stop never
			// arrives leaves nothing behind for long, and ends 9, which the exit status below
			// reads as the failure it is.
			agent := `trap 'printf "the agent caught SIGTERM\n" >>"$1"; exit 7' TERM
: >"$2"
ticks=0
while [ "$ticks" -lt 1200 ]; do sleep 0.05; ticks=$((ticks+1)); done
exit 9
`
			command := exec.Command(legionCopy(t), "worker-shim",
				"--connect", "unix://"+socket, "--boot-token-file", token,
				"--", "sh", "-c", agent, "sh", record, running)
			command.Env = append(os.Environ(), testMainEnv+"=1")
			var printed bytes.Buffer
			command.Stdout, command.Stderr = &printed, &printed
			// A shim that ran no stop leaves the agent holding these pipes until it gives up on
			// its own, a minute on, and Wait reads them to their end. The delay that cuts that
			// read short has no span of its own, only what is left of the test binary's deadline
			// less 30 s (testwait.Bounded): a span would cut short a read of the shim's last lines
			// that a loaded machine made slow, and fail the row where the stop ran.
			command.WaitDelay = testwait.Bounded(t, 1<<60, 30*time.Second)
			if err := command.Start(); err != nil {
				t.Fatalf("start the shim: %v", err)
			}
			// The signal is sent once the agent is up: before that there is no child to stop,
			// and the shim's answer to a signal is a different one (it exits 143 itself).
			testwait.Eventually(t, "the stand-in Oh My Pi to be running", func() bool {
				_, err := os.Stat(running)
				return err == nil
			})
			// The signal goes to this one pid, never to the group: the shim shares this test
			// binary's own group, and a group signal would end the test run with it.
			if err := command.Process.Signal(tc.signal); err != nil {
				t.Fatal(err)
			}

			waited := command.Wait()
			if code := command.ProcessState.ExitCode(); code != 7 {
				t.Fatalf("the shim under %s = %v, exit %d, want the agent's own 7: it ran no stop; it printed:\n%s", tc.signal, waited, code, printed.String())
			}
			if want := "[worker-shim] signalled to stop: sending SIGTERM to the wrapped process"; !strings.Contains(printed.String(), want) {
				t.Errorf("the shim under %s printed:\n%swant the pane to be told %q", tc.signal, printed.String(), want)
			}
			if got := readRecord(t, record); !strings.Contains(got, "the agent caught SIGTERM\n") {
				t.Errorf("the agent recorded %q under %s, want the shim's SIGTERM", got, tc.signal)
			}
			if err := <-daemon; err != nil {
				t.Fatalf("the daemon side: %v", err)
			}
		})
	}
}

// The shim's lines and its refusals pass the URL rule. An Oh My Pi extension that failed on a
// URL carrying a user name and a token in its query is shown on the pane as the shim summarizes
// an extension_error event (internal/shim's summarize), and a --connect the shim refuses is
// quoted in its refusal: each shows the URL as the URL rule writes it (redact.URLCredentials, read
// from the rule, never written out here), and neither the user name nor the token reaches the
// pane.
func TestWorkerShimWritesNoURLCredentials(t *testing.T) {
	// Not parallel: it runs `legion worker-shim` in this process, which points the process's standard logger at the test's own stderr (podLogs).
	dir := t.TempDir()
	socket := testtmp.Socket(t, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("boot-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const fetchFailed = "fetch https://legion-reader@daemon.example/legion/v1/claims?token=planted-query-token-1 failed"
	failed := `{"type":"extension_error","extensionPath":"/opt/legion/pi-legion/dist/legion.js","event":"session_start",` +
		`"error":"` + fetchFailed + `: connection refused"}`
	const connect = "tcp://legion-reader@127.0.0.1:1/?token=planted-query-token-2"
	for _, tc := range []struct {
		name string
		args []string
		// daemon is whether the shim reaches a daemon that acks it, and so starts the agent.
		daemon bool
		code   int
		// shown is the URL as the line must show it, on stdout or on stderr; planted is the token.
		shown, planted string
	}{
		{
			name:   "the agent's extension_error, summarized on the pane",
			args:   []string{"--connect", "unix://" + socket, "--boot-token-file", token, "--", "sh", "-c", `printf '%s\n' "$0"; exit 7`, failed},
			daemon: true, code: 7,
			shown: redact.URLCredentials(fetchFailed), planted: "planted-query-token-1",
		},
		{
			name:  "a --connect the shim refuses",
			args:  []string{"--connect", connect, "--boot-token-file", token, "--", "true"},
			code:  1,
			shown: "got " + redact.URLCredentials(`"`+connect+`"`), planted: "planted-query-token-2",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var daemon chan error
			if tc.daemon {
				daemon = acknowledgeHello(ln)
			}
			var stdout, stderr bytes.Buffer
			code := run(context.Background(), append([]string{"legion", "worker-shim"}, tc.args...), &stdout, &stderr)
			if daemon != nil {
				if err := <-daemon; err != nil {
					t.Fatalf("the daemon side: %v", err)
				}
			}
			printed := stdout.String() + stderr.String()
			if code != tc.code || !strings.Contains(printed, tc.shown) {
				t.Fatalf("exit %d, printed %q; want %d with %q", code, printed, tc.code, tc.shown)
			}
			for _, credential := range []string{"legion-reader", tc.planted} {
				if strings.Contains(printed, credential) {
					t.Errorf("the shim printed %q, which holds %q", printed, credential)
				}
			}
		})
	}
}

// A line the daemon's side sends before its hello_ack is logged cut to 80 runes ("ignoring a frame
// received before hello_ack"). A cut made before the URL rule would stop inside a URL's userinfo,
// before its "@", where the rule finds no userinfo in what is left and keeps the start of the user
// name and the password as the URL's host. The shim writes no part of either.
func TestWorkerShimWritesNoPartOfAUserinfoCutBeforeItsAt(t *testing.T) {
	// Not parallel: it runs `legion worker-shim` in this process, which points the process's standard logger at the test's own stderr (podLogs).
	// Built as the other tests of this package build one, so the pre-push leak check reads no
	// credential in the source. The line's first 80 bytes end inside the password, before the "@".
	const user, pass = "legion-reader", "demopass-not-a-secret-48c1-48c1-48c1-48c1-48c1-48c1"
	early := strings.Replace("moved to https://d.example/launch", "://", "://"+user+":"+pass+"@", 1)
	dir := t.TempDir()
	socket := testtmp.Socket(t, "s")
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	token := filepath.Join(dir, "token")
	if err := os.WriteFile(token, []byte("boot-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	daemon := make(chan error, 1)
	go func() {
		daemon <- func() error {
			conn, err := ln.Accept()
			if err != nil {
				return err
			}
			defer conn.Close()
			if _, err := shimwire.NewReader(conn).ReadLine(); err != nil {
				return err
			}
			if _, err := io.WriteString(conn, early+"\n"); err != nil {
				return err
			}
			if err := shimwire.NewWriter(conn).WriteFrame(shimwire.HelloAck{}); err != nil {
				return err
			}
			_, err = io.Copy(io.Discard, conn)
			return err
		}()
	}()
	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{"legion", "worker-shim", "--connect", "unix://" + socket, "--boot-token-file", token, "--", "true"}, &stdout, &stderr)
	if err := <-daemon; err != nil {
		t.Fatalf("the daemon side: %v", err)
	}
	printed := stdout.String() + stderr.String()
	if code != 0 || !strings.Contains(printed, "ignoring a frame received before hello_ack") {
		t.Fatalf("exit %d, printed %q; want 0 with the early line ignored", code, printed)
	}
	for _, credential := range []string{user, pass[:12]} {
		if strings.Contains(printed, credential) {
			t.Errorf("the shim printed %q, which holds %q", printed, credential)
		}
	}
}
