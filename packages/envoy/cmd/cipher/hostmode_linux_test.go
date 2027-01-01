//go:build linux

// fakeHelperWithPids and TestRegisterExecStillPinsTheReplacedProcess need helper.PeerOf
// (SO_PEERPIDFD), which is Linux-only (internal/cipher/helper/peer.go carries the same
// //go:build linux), and the register tests below check the root a helper answers against this
// process's /proc ancestry; everything else in hostmode_test.go that never needs either stays
// untagged so a darwin build of this package's test binary isn't broken by a helper detail no
// darwin client build ever touches.
package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/helper"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testtmp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

// peerRequest is one connection fakeHelperWithPids answered: the pid the kernel names for its
// peer (0 when it named none) and the request line, as sent.
type peerRequest struct {
	pid  int
	line string
}

// fakeHelperWithPids answers one canned line per connection and records the peer pid and the
// request line of each — the pidfd pin only Linux provides.
func fakeHelperWithPids(t *testing.T, canned helper.Response) (string, <-chan peerRequest) {
	t.Helper()
	sock := filepath.Join(shortTempDir(t), "h.sock")
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: sock, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	seen := make(chan peerRequest, 8)
	go func() {
		for {
			conn, err := ln.AcceptUnix()
			if err != nil {
				return
			}
			var got peerRequest
			if peer, err := helper.PeerOf(conn); err == nil {
				got.pid = peer.PID()
				peer.Close()
			}
			line, _ := bufio.NewReader(conn).ReadBytes('\n')
			got.line = string(line)
			seen <- got
			data, _ := json.Marshal(canned)
			_, _ = conn.Write(append(data, '\n'))
			conn.Close()
		}
	}()
	return sock, seen
}

// TestRegisterExecStillPinsTheReplacedProcess must run in a subprocess: --exec replaces the
// process image. With --exec the client sends no root and does not attach — the pid the helper
// pins is the very pid the command runs as — and that is unchanged by the launcher ancestor the
// other forms now name.
func TestRegisterExecStillPinsTheReplacedProcess(t *testing.T) {
	t.Parallel()
	sock, requests := fakeHelperWithPids(t, helper.Response{OK: true, State: "enrolling", RuntimeID: "session-exec"})
	cmd := exec.Command(buildAgentSecrets(t), "register", "--session-id", "exec", "--exec", "--", "sh", "-c", "echo $$")
	cmd.Env = append(os.Environ(), "AGENT_SECRETS_HELPER_SOCK="+sock)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("register --exec: %v", err)
	}
	printed, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil {
		t.Fatalf("sh must print its pid, got %q", out)
	}
	seen, ok := testwait.Received(t, requests)
	if !ok {
		t.Fatalf("the helper saw no register, %s before the test binary's deadline", waitMargin())
	}
	if seen.pid != printed {
		t.Fatalf("the pid the helper pinned (%d) must be the pid the command runs as (%d)", seen.pid, printed)
	}
	if strings.Contains(seen.line, `"root_pid"`) || strings.Contains(seen.line, `"attach"`) {
		t.Fatalf("register --exec sent %s; want neither root_pid nor attach", strings.TrimSpace(seen.line))
	}
}

// registerExecRequester runs `register --exec` against the helper socket sock with an inherited
// OMP_SERVICE_REQUESTER, and answers the value its command started with and the command's own
// `<pid>:<start ticks>` (sh's comm holds no space, so field 22 of its stat is its start ticks).
// With a patience it runs the test build, which tries for that long to reach the helper.
// It must run in a subprocess: --exec replaces the process image.
func registerExecRequester(t *testing.T, sock, patience string) (value, self string) {
	t.Helper()
	return registerExecFrom(t, sock, patience, "OMP_SERVICE_REQUESTER=another-boot:1:1")
}

func registerExecFrom(t *testing.T, sock, patience string, extra ...string) (value, self string) {
	t.Helper()
	binary, env := buildAgentSecrets(t), os.Environ()
	if patience != "" {
		binary, env = buildRecordingBackoff(t), append(env, helperPatienceEnv+"="+patience)
	}
	script := `echo "$$:$(cut -d' ' -f22 /proc/$$/stat)"; tr '\0' '\n' </proc/$$/environ | grep '^OMP_SERVICE_REQUESTER='`
	cmd := exec.Command(binary, "register", "--exec", "--", "sh", "-c", script)
	// The tests may themselves run under an omp that names itself.
	env = slices.DeleteFunc(env, isRequester)
	cmd.Env = append(append(env, "AGENT_SECRETS_HELPER_SOCK="+sock), extra...)
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("register --exec: %v (stdout %q)", err, out)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if len(lines) != 2 {
		t.Fatalf("the command printed %q; want its pid and start ticks, then one OMP_SERVICE_REQUESTER", out)
	}
	return strings.TrimPrefix(lines[1], "OMP_SERVICE_REQUESTER="), lines[0]
}

// bootID is this boot's id, as the helper reads it.
func bootID(t *testing.T) string {
	t.Helper()
	boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(boot))
}

// TestRegisterExecNamesTheReplacedProcessAsServiceRequester: --exec starts its command with
// OMP_SERVICE_REQUESTER naming the very process the command runs as, the way the helper reads it
// (`<boot id>:<pid>:<start ticks>`), since the exec keeps the pid and the start ticks, where the
// helper names no other process as the session's root, and where the helper does not answer. omp
// passes the value to the services its service broker runs for it, and the helper signs them by
// it. A value the environment held already names another process, and the command gets the new
// one in its place, not beside it.
func TestRegisterExecNamesTheReplacedProcessAsServiceRequester(t *testing.T) {
	t.Parallel()
	answering, _ := fakeHelperWithPids(t, helper.Response{OK: true, State: "enrolling", RuntimeID: "session-exec"})
	for _, row := range []struct{ name, sock, patience string }{
		{"a helper naming no other root", answering, ""},
		{"no helper", filepath.Join(shortTempDir(t), "none.sock"), "100ms"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			value, self := registerExecRequester(t, row.sock, row.patience)
			if want := bootID(t) + ":" + self; value != want {
				t.Fatalf("the command started with OMP_SERVICE_REQUESTER=%s; want %s, naming itself", value, want)
			}
		})
	}
}

// TestRegisterExecJoiningASessionNamesItsRoot: a register --exec the helper answers with another
// process as the session's root (it joined the session it runs inside, the helper's Signer by
// ancestry, as an omp run through the wrapper as another omp's service does) starts its command
// with OMP_SERVICE_REQUESTER naming that root: here this test's process, the command's parent. The
// helper follows a requester under omp's service broker to the value it was started with, and the
// command's own process would name only itself. A root the reply names that is no ancestor of the
// command, as a process that took an exited root's pid is not, is not named: the command names
// itself.
func TestRegisterExecJoiningASessionNamesItsRoot(t *testing.T) {
	t.Parallel()
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	sock, _ := fakeHelperWithPids(t, helper.Response{OK: true, State: "enrolled", RuntimeID: "session-a", RootPID: os.Getpid()})
	value, _ := registerExecRequester(t, sock, "")
	if want := fmt.Sprintf("%s:%d:%s", bootID(t), os.Getpid(), strings.Fields(string(stat))[21]); value != want {
		t.Fatalf("the command started with OMP_SERVICE_REQUESTER=%s; want %s, naming the session's root", value, want)
	}

	buildAgentSecrets(t)
	stranger := exec.Command("sleep", "30")
	if err := stranger.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = stranger.Process.Kill(); _ = stranger.Wait() })
	sock, _ = fakeHelperWithPids(t, helper.Response{OK: true, State: "enrolled", RuntimeID: "session-a", RootPID: stranger.Process.Pid})
	value, self := registerExecRequester(t, sock, "")
	if want := bootID(t) + ":" + self; value != want {
		t.Fatalf("with a root that is no ancestor, the command started with OMP_SERVICE_REQUESTER=%s; want %s, naming itself", value, want)
	}
}

// TestRegisterExecOfAServiceKeepsItsRequester: a service's own value leads the helper to its
// session, whose root is not above it, or to the reason it has none, so the command starts with it.
// A service with no value starts its command with an empty one, which the helper refuses: without
// the variable, the command's own services would take the value of the broker's session.
func TestRegisterExecOfAServiceKeepsItsRequester(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]helper.Response{
		"joined to the session that asked for it": {OK: true, State: "enrolled", RuntimeID: "session-b", RootPID: 1, Service: true},
		"refused, since it names no session":      {Code: helper.CodeServiceSession, Error: "pid 5 names none", Service: true},
		"refused another name for its session":    {Code: helper.CodeBadRequest, Error: "named already", Service: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			sock, _ := fakeHelperWithPids(t, answer)
			if value, _ := registerExecRequester(t, sock, ""); value != "another-boot:1:1" {
				t.Fatalf("the command started with OMP_SERVICE_REQUESTER=%s; want the service's own another-boot:1:1", value)
			}
			if value, _ := registerExecFrom(t, sock, ""); value != "" {
				t.Fatalf("without the variable, the command started with OMP_SERVICE_REQUESTER=%s; want it empty", value)
			}
		})
	}
}

// TestWithRequesterSetsAnEmptyValueWhereThisProcessCannotBeNamed: where `register --exec` cannot
// name its own process, its command still starts with OMP_SERVICE_REQUESTER, empty, which the
// helper refuses, in place of every value the environment held: a variable a service's environment
// lacks takes the service broker's own value. The other variables stay, and the error is returned
// for register's warning.
func TestWithRequesterSetsAnEmptyValueWhereThisProcessCannotBeNamed(t *testing.T) {
	t.Parallel()
	unread := errors.New("/proc/sys/kernel/random/boot_id cannot be read")
	inherited := []string{"HOME=/home/ada", "OMP_SERVICE_REQUESTER=another-boot:1:1", "PATH=/bin", "OMP_SERVICE_REQUESTER=another-boot:2:2"}
	env, err := withRequester(slices.Clone(inherited), func() (string, error) { return "", unread })
	if !errors.Is(err, unread) {
		t.Fatalf("withRequester's error is %v; want the naming's, %v", err, unread)
	}
	if want := []string{"HOME=/home/ada", "PATH=/bin", "OMP_SERVICE_REQUESTER="}; !slices.Equal(env, want) {
		t.Fatalf("withRequester of %q, naming nothing, is %q; want %q", inherited, env, want)
	}
	env, err = withRequester(slices.Clone(inherited), func() (string, error) { return "boot:3:3", nil })
	if want := []string{"HOME=/home/ada", "PATH=/bin", "OMP_SERVICE_REQUESTER=boot:3:3"}; err != nil || !slices.Equal(env, want) {
		t.Fatalf("withRequester of %q, naming boot:3:3, is %q, %v; want %q", inherited, env, err, want)
	}
}

// TestWithServiceRequesterNamesThisProcessAsANewRoot: where the helper answers this process as the
// session's root, a new one, or answers no root (it did not answer), the value names this process,
// read apart from helper.Requester: field 22 of its stat (the test binary's comm holds no space).
func TestWithServiceRequesterNamesThisProcessAsANewRoot(t *testing.T) {
	t.Parallel()
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("OMP_SERVICE_REQUESTER=%s:%d:%s", bootID(t), os.Getpid(), strings.Fields(string(stat))[21])
	for _, root := range []int{os.Getpid(), 0} {
		env, err := withServiceRequester([]string{"OMP_SERVICE_REQUESTER=another-boot:1:1"}, root, false)
		if err != nil || !slices.Equal(env, []string{want}) {
			t.Fatalf("withServiceRequester with root %d = %q, %v; want %q", root, env, err, want)
		}
	}
}

// TestWalkAncestorsMatchesInitAndStopsPastIt: the walk register checks a session's root against
// matches pid 1, the root of a container whose `register --exec` omp is its init, as the helper's
// own walk does, so a register joined to that session names it; the walk ends after pid 1, and a
// process whose parent is 0 (one that entered the pid namespace from outside) has no init above it.
func TestWalkAncestorsMatchesInitAndStopsPastIt(t *testing.T) {
	t.Parallel()
	parents := map[int]int{30: 20, 20: 1, 1: 0, 40: 0}
	read := func(pid int) (string, int, error) {
		parent, ok := parents[pid]
		if !ok {
			return "", 0, fmt.Errorf("pid %d is in no fake process", pid)
		}
		return "omp", parent, nil
	}
	for _, tc := range []struct {
		from, root int
		found      bool
	}{
		{30, 1, true},
		{30, 20, true},
		{40, 1, false},
		{30, 7, false},
	} {
		got, found, err := walkAncestorsFrom(tc.from, read, func(pid int, _ string) bool { return pid == tc.root })
		if err != nil || found != tc.found || (found && got != tc.root) {
			t.Fatalf("the walk from %d for %d = %d, %v, %v; want found %v", tc.from, tc.root, got, found, err, tc.found)
		}
	}
}

// realHelper serves a real helper.Server — the daemon's own registry, pidfd pinning and sign op —
// on a socket, with a broker that can never enroll anyone (no launcher credential, and a port
// this test holds that refuses each dial), so every session it registers stays unenrolled. It
// answers the socket and that broker's address, which the helper signs launcher calls for.
func realHelper(t *testing.T) (sock, broker string) {
	t.Helper()
	broker = "http://" + testport.Refused(t)
	_, sock = serveRealHelper(t, broker, "ada@example.com")
	return sock, broker
}

// serveRealHelper is serveRealHelperWith sending the helper's broker calls through a client of
// its own. It is not http.DefaultClient: the helper fires a session's revoke off and that revoke
// outlives the call it belongs to, so a test that replaces http.DefaultTransport (reachedAs,
// useGoogleAPIsStandIn) would be writing what the revoke reads.
func serveRealHelper(t *testing.T, brokerURL, operator string) (*helper.Server, string) {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{}}
	t.Cleanup(client.CloseIdleConnections)
	return serveRealHelperWith(t, brokerURL, operator, client)
}

func helperSessions(t *testing.T, sock string) []helper.SessionInfo {
	t.Helper()
	resp, err := helper.CallContext(testwait.Context(t), sock, helper.Request{Op: "sessions"})
	if err != nil || !resp.OK {
		t.Fatalf("sessions: %+v %v", resp, err)
	}
	return resp.Sessions
}

// TestIdentityAsksARealHelperWithoutRegistering runs identity against the real helper from a
// process no session registered: it answers 1 (NOT_A_SESSION) and leaves the helper's sessions
// exactly as they were — identity must never become a registration, which is what `register`
// from an unregistered process is. nocredential_linux_test.go covers identity inside a
// registered session.
func TestIdentityAsksARealHelperWithoutRegistering(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock, _ := realHelper(t)
	env := append(os.Environ(), "AGENT_SECRETS_HELPER_SOCK="+sock, "AGENT_SECRETS_KEY_DIR=", "XDG_RUNTIME_DIR="+t.TempDir(), "HOME="+t.TempDir())

	before := helperSessions(t, sock)
	cmd := exec.Command(binary, "identity")
	cmd.Env = env
	out, err := cmd.CombinedOutput()
	if code := cmd.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("identity from an unregistered process: exit %d (%v), output %q; want 1", code, err, out)
	}
	if after := helperSessions(t, sock); len(after) != len(before) {
		t.Fatalf("identity changed the helper's sessions: before %+v, after %+v", before, after)
	}
}

// launcherReport is what the launcher helper below tells its parent: its own pid, which is the
// session root the helper must pin, and what `register` and `identity` answered inside it.
type launcherReport struct {
	PID          int    `json:"pid"`
	RegisterCode int    `json:"register_code"`
	RegisterOut  string `json:"register_out"`
	RegisterErr  string `json:"register_err"`
	IdentityCode int    `json:"identity_code"`
	IdentityErr  string `json:"identity_err"`
}

// TestRegisterLauncherHelper is the session launcher the test below runs: this same test binary,
// started through a symlink named `omp`, so the kernel's comm for it is `omp` exactly as a real
// session launcher's is, and no session registered it. It runs `register --session-id` and then
// `identity` as its own children, reports both, and stays alive until its parent closes its
// stdin, so the parent can read the helper's sessions while the launcher is still there.
func TestRegisterLauncherHelper(t *testing.T) {
	t.Parallel()
	if os.Getenv("AGENT_SECRETS_LAUNCHER_HELPER") == "" {
		t.Fatal("AGENT_SECRETS_LAUNCHER_HELPER is unset: the parent sets it when it starts this child")
	}
	binary := os.Getenv("AGENT_SECRETS_LAUNCHER_BINARY")
	run := func(args ...string) (int, string, string) {
		cmd := exec.Command(binary, args...)
		var out, errOut strings.Builder
		cmd.Stdout, cmd.Stderr = &out, &errOut
		_ = cmd.Run()
		return cmd.ProcessState.ExitCode(), out.String(), errOut.String()
	}
	report := launcherReport{PID: os.Getpid()}
	report.RegisterCode, report.RegisterOut, report.RegisterErr =
		run("register", "--session-id", os.Getenv("AGENT_SECRETS_LAUNCHER_SESSION"), "--wait", "5")
	report.IdentityCode, _, report.IdentityErr = run("identity")
	line, err := json.Marshal(report)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(string(line))
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}

// TestRegisterSessionIDInsideAnUnregisteredOmpAttachesTheOmpTree is this change's own
// case: a session launcher that registered nothing at launch, and `register --session-id` run
// from inside it. The session must be the launcher's process tree, so the next `agent-secrets
// identity` from inside that tree exits 0 — before this change the helper pinned the register
// command itself, which had already exited, and identity answered NOT_A_SESSION while register
// had printed `enrolled` and exited 0.
func TestRegisterSessionIDInsideAnUnregisteredOmpAttachesTheOmpTree(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	binary := buildAgentSecrets(t)
	h := serveLoginHelper(t, rig.URL, rig.Operator, 5*time.Second, nil)
	if code, exit, stderr := machineLoginAround(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("machine login (code %s): exit %d, stderr %q", code, exit, stderr)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	launcher := filepath.Join(t.TempDir(), "omp")
	if err := os.Symlink(self, launcher); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(launcher, "-test.run", "^TestRegisterLauncherHelper$")
	cmd.Env = append(os.Environ(),
		"AGENT_SECRETS_LAUNCHER_HELPER=1",
		"AGENT_SECRETS_LAUNCHER_BINARY="+binary,
		"AGENT_SECRETS_LAUNCHER_SESSION=s-3890",
		"AGENT_SECRETS_HELPER_SOCK="+h.sock,
		"AGENT_SECRETS_URL="+rig.URL,
		"AGENT_SECRETS_KEY_DIR=",
		"XDG_RUNTIME_DIR="+t.TempDir(),
		"HOME="+t.TempDir())
	stdin, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the launcher's stderr: %q", stderr.String())
		}
	})
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	stopOnInputClose(t, "the launcher to exit once its input closed", cmd, stdin, waited)

	reports := make(chan launcherReport, 1)
	go func() {
		lines := bufio.NewScanner(stdout)
		for lines.Scan() {
			var report launcherReport
			if err := json.Unmarshal(lines.Bytes(), &report); err == nil && report.PID != 0 {
				reports <- report
				return
			}
		}
	}()
	report := testwait.Receive(t, "the launcher's report", reports)

	if report.RegisterCode != 0 || !strings.HasSuffix(strings.TrimSpace(report.RegisterOut), "enrolled") {
		t.Fatalf("register --session-id inside the launcher: exit %d, stdout %q, stderr %q; want 0 and an enrolled line",
			report.RegisterCode, report.RegisterOut, report.RegisterErr)
	}
	if report.IdentityCode != 0 {
		t.Fatalf("identity after register --session-id: exit %d, stderr %q; want 0 — the session must be the launcher's tree",
			report.IdentityCode, report.IdentityErr)
	}
	sessions := helperSessions(t, h.sock)
	if len(sessions) != 1 || sessions[0].PID != report.PID || sessions[0].RuntimeID != "session-s-3890" {
		t.Fatalf("the helper's sessions are %+v, want one rooted at the launcher %d as session-s-3890", sessions, report.PID)
	}
}

// TestRegisterWithoutAnOmpAncestorRefusesAndSendsNothing: with no session launcher anywhere above
// it and in no session, `register --session-id` is refused NOT_A_SESSION by the helper, which
// alone knows the caller is in no session, and nothing is registered, rather than a session whose
// root is the command's own process, with `enrolled` printed for it. The register request does
// reach the helper: the name, which the verification's check k1 runs, now means no registration.
func TestRegisterWithoutAnOmpAncestorRefusesAndSendsNothing(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	sock, _ := realHelper(t)
	code, stdout, stderr := runWithNoLauncherAbove(t, binary,
		[]string{"AGENT_SECRETS_HELPER_SOCK=" + sock, "AGENT_SECRETS_KEY_DIR=", "HOME=" + t.TempDir(), "XDG_RUNTIME_DIR=" + t.TempDir()},
		"register", "--session-id", "s-3890", "--wait", "5")
	if code != 1 || stdout != "" {
		t.Fatalf("register with no launcher above it: exit %d, stdout %q, stderr %q; want 1 and nothing on stdout", code, stdout, stderr)
	}
	for _, want := range []string{helper.CodeNotASession, "no session launcher (omp)", "register --exec"} {
		if !strings.Contains(stderr, want) {
			t.Fatalf("the helper's refusal names %q: %q", want, stderr)
		}
	}
	if sessions := helperSessions(t, sock); len(sessions) != 0 {
		t.Fatalf("a refused register registered %+v", sessions)
	}
}

// TestRegisterSessionIDInsideAnExecSessionWithNoOmpNamesIt: a session `register --exec` started
// for a command that is no launcher — the operator's dotfiles start Claude Code sessions as
// `register --exec -- claude`, and their SessionStart hook runs `register --session-id` from
// inside — has no `omp` above the hook. The helper finds the caller inside that session and names
// it, so the register prints the session-scoped runtime id and `enrolled` and exits 0, and
// identity from the same tree exits 0. `sh` stands for `claude` here.
func TestRegisterSessionIDInsideAnExecSessionWithNoOmpNamesIt(t *testing.T) {
	t.Parallel()
	rig := ciphertest.NewRig(t)
	binary := buildAgentSecrets(t)
	h := serveLoginHelper(t, rig.URL, rig.Operator, 5*time.Second, nil)
	if code, exit, stderr := machineLoginAround(t, rig, binary, h, "approve", nil); exit != 0 {
		t.Fatalf("machine login (code %s): exit %d, stderr %q", code, exit, stderr)
	}
	code, stdout, stderr := runWithNoLauncherAbove(t, binary,
		[]string{"AGENT_SECRETS_HELPER_SOCK=" + h.sock, "AGENT_SECRETS_URL=" + rig.URL, "AGENT_SECRETS_KEY_DIR=", "HOME=" + t.TempDir(), "XDG_RUNTIME_DIR=" + t.TempDir()},
		"register", "--exec", "--", "sh", "-c", `"$0" register --session-id s-exec --wait 5 || exit $?; "$0" identity >/dev/null || exit 10`, binary)
	if code != 0 || !strings.HasPrefix(stdout, "session-s-exec\t") || !strings.HasSuffix(strings.TrimSpace(stdout), "enrolled") {
		t.Fatalf("register --session-id inside an --exec session with no omp: exit %d (10: identity refused), stdout %q, stderr %q; want 0 and session-s-exec enrolled", code, stdout, stderr)
	}
}

// runWithNoLauncherAbove runs binary in a process tree with no `omp` anywhere above it: the test
// process itself may well be inside a session launcher (every agent session on a developer box
// is), so the command is started from a shell this test orphans — the kernel reparents it to the
// nearest subreaper, or to init — and the shell waits for a go-ahead file so this test can read
// its ancestry before the command runs. It fails, rather than skipping, when an `omp` is still
// above that shell: a check that cannot see the thing it is for must say so.
//
// The orphan cannot be waited on, so it reports through files: its process ID, its stdout, its
// stderr and its exit code. The process ID and the exit code are written under another name and
// renamed, so a read of either is never a partial write. The orphan waits for the go-ahead with
// no span of its own: it gives up when this test writes the stop file (its cleanup) or when this
// test's process is gone, so it outlives neither.
func runWithNoLauncherAbove(t *testing.T, binary string, env []string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	dir := t.TempDir()
	script := filepath.Join(dir, "orphan.sh")
	const body = `d=$1
test=$2
shift 2
printf '%s\n' "$$" > "$d/shell.pid.tmp"
mv "$d/shell.pid.tmp" "$d/shell.pid"
while [ ! -e "$d/go" ]; do
	if [ -e "$d/stop" ] || ! kill -0 "$test" 2>/dev/null; then exit 1; fi
	sleep 0.02
done
"$@" > "$d/out" 2> "$d/err"
printf '%s\n' "$?" > "$d/code.tmp"
mv "$d/code.tmp" "$d/code"
`
	if err := testexec.WriteFile(script, []byte(body), 0o700); err != nil {
		t.Fatal(err)
	}
	outer := exec.Command("sh", "-c", `sh "$0" "$@" &`, script, dir, strconv.Itoa(os.Getpid()), binary)
	outer.Args = append(outer.Args, args...)
	outer.Env = append(os.Environ(), env...)
	if err := outer.Start(); err != nil {
		t.Fatalf("starting the orphaned shell: %v", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- outer.Wait() }()
	if err := testwait.Receive(t, "the outer shell to put the orphan in the background and exit", exited); err != nil {
		t.Fatalf("starting the orphaned shell: %v", err)
	}
	shellPID := atoiFile(t, filepath.Join(dir, "shell.pid"))
	t.Cleanup(func() { _ = os.WriteFile(filepath.Join(dir, "stop"), nil, 0o600) })
	if pid, found := ancestorNamed(t, shellPID, "omp"); found {
		t.Fatalf("pid %d is still an `omp` above the orphaned shell %d, so this test could not show the refusal it is for", pid, shellPID)
	}
	if err := os.WriteFile(filepath.Join(dir, "go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	code = atoiFile(t, filepath.Join(dir, "code"))
	return code, readFile(t, filepath.Join(dir, "out")), readFile(t, filepath.Join(dir, "err"))
}

// atoiFile is the number in path once it is there, waiting for it.
func atoiFile(t *testing.T, path string) int {
	t.Helper()
	var data []byte
	testwait.Until(t, path+" to be written (the last read's error)", func() (string, bool) {
		var err error
		if data, err = os.ReadFile(path); err != nil {
			return err.Error(), false
		}
		return "", true
	})
	n, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil {
		t.Fatalf("%s holds %q, want a number", path, data)
	}
	return n
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s: %v", path, err)
	}
	return string(data)
}

// ancestorNamed is the nearest ancestor of pid, pid itself included, whose /proc comm is name.
// It reads /proc itself rather than calling the code under test, so it can contradict it.
func ancestorNamed(t *testing.T, pid int, name string) (int, bool) {
	t.Helper()
	for hops := 0; hops < 64 && pid > 1; hops++ {
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			t.Fatalf("reading the ancestry of the orphaned shell at pid %d: %v", pid, err)
		}
		stat := string(data)
		open, close := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
		if open < 0 || close < open+1 || close+2 > len(stat) {
			t.Fatalf("/proc/%d/stat has no comm: %q", pid, stat)
		}
		if stat[open+1:close] == name {
			return pid, true
		}
		fields := strings.Fields(stat[close+2:])
		if len(fields) < 2 {
			t.Fatalf("/proc/%d/stat has %d fields after its comm", pid, len(fields))
		}
		parent, err := strconv.Atoi(fields[1])
		if err != nil {
			t.Fatalf("/proc/%d/stat names the parent %q: %v", pid, fields[1], err)
		}
		pid = parent
	}
	return 0, false
}

// parentPID is pid's parent as /proc names it, read here rather than through the code under
// test so it can contradict it.
func parentPID(t *testing.T, pid int) int {
	t.Helper()
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		t.Fatal(err)
	}
	stat := string(data)
	fields := strings.Fields(stat[strings.LastIndexByte(stat, ')')+2:])
	parent, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatalf("/proc/%d/stat names the parent %q: %v", pid, fields[1], err)
	}
	return parent
}

// stubLauncher makes nearestLauncher answer pid and err for this test: every register without
// --exec asks it which ancestor to name, and a test process is not started by a session
// launcher.
func stubLauncher(t *testing.T, pid int, err error) {
	t.Helper()
	previous := nearestLauncher
	nearestLauncher = func() (int, error) { return pid, err }
	t.Cleanup(func() { nearestLauncher = previous })
}

// fixedLauncher makes this test process's parent its launcher: a real ancestor, since the
// command checks that the root the helper answers is one. It returns that pid.
func fixedLauncher(t *testing.T) int {
	t.Helper()
	launcher := os.Getppid()
	stubLauncher(t, launcher, nil)
	return launcher
}

// TestRegisterWithoutExecPrintsRuntimeEnrollmentState covers register's contract without
// --exec: "<runtime_id>\t<enrollment_id>\t<state>" on stdout, exit 0.
func TestRegisterWithoutExecPrintsRuntimeEnrollmentState(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestLauncher, through fixedLauncher and stubLauncher).
	launcher := fixedLauncher(t)
	sock, _ := fakeHelper(t, helper.Response{OK: true, RuntimeID: "h:1:1", EnrollmentID: "enr-h", State: "enrolled", RootPID: launcher})
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
	var stdout, stderr bytes.Buffer
	code := cmdRegister(nil, &stdout, &stderr)
	if code != 0 {
		t.Fatalf("register: exit %d, stderr %q", code, stderr.String())
	}
	if got, want := stdout.String(), "h:1:1\tenr-h\tenrolled\n"; got != want {
		t.Fatalf("register output: got %q, want %q", got, want)
	}
}

// TestRegisterPrintsTheBrokersEnrollmentOnOneLine: the enrollment register prints, which the
// broker made, and the runtime id and state beside it print as they came where they hold no
// control character and Go-quoted where they hold one, as TestTheEnrollmentIDsPrintOnOneLine
// checks for the other forms that print an enrollment. It is here because register without
// --exec takes the helper's answer only for a root above this process, which only Linux can check.
func TestRegisterPrintsTheBrokersEnrollmentOnOneLine(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestLauncher, through fixedLauncher and stubLauncher).
	launcher := fixedLauncher(t)
	sock, _ := fakeHelperByOp(t, map[string]helper.Response{"register": {OK: true, RuntimeID: forged, EnrollmentID: forged, State: forged, RootPID: launcher}})
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
	var stdout, stderr bytes.Buffer
	if code := cmdRegister(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("register = %d (stderr %q), want 0", code, stderr.String())
	}
	everyLineIsOne(t, "register's stdout", stdout.String(), 3)
}

// TestRegisterWithoutAWaitPrintsEnrollingAndExitsZero: with no positive --wait, a confirmed root
// whose session is still enrolling is printed as that state, and the command exits 0.
func TestRegisterWithoutAWaitPrintsEnrollingAndExitsZero(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestLauncher, through fixedLauncher and stubLauncher).
	launcher := fixedLauncher(t)
	sock, _ := fakeHelper(t, helper.Response{OK: true, RuntimeID: "h:1:1", EnrollmentID: "enr-h", State: "enrolling", Error: "waiting on approver", RootPID: launcher})
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
	var stdout, stderr bytes.Buffer
	code := cmdRegister(nil, &stdout, &stderr)
	if code != 0 || stdout.String() != "h:1:1\tenr-h\tenrolling\n" || stderr.String() != "" {
		t.Fatalf("register with no wait, still enrolling: exit %d, stdout %q, stderr %q; want 0, the enrolling line and nothing on stderr", code, stdout.String(), stderr.String())
	}
}

// If this test fails because it is brittle, delete it.
// TestRegisterSendsTheNearestLauncherAsRoot: without --exec the client attaches (the helper must
// never pin its own process, which ends with the command) and names the session launcher it found
// above itself as the root to pin. The fields go on the wire as attach and root_pid.
func TestRegisterSendsTheNearestLauncherAsRoot(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestLauncher, through fixedLauncher and stubLauncher).
	launcher := fixedLauncher(t)
	sock, reqs := fakeHelper(t, helper.Response{OK: true, RuntimeID: "session-s", EnrollmentID: "enr-h", State: "enrolled", RootPID: launcher})
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
	var stdout, stderr bytes.Buffer
	if code := cmdRegister([]string{"--session-id", "s"}, &stdout, &stderr); code != 0 {
		t.Fatalf("register --session-id: exit %d, stderr %q", code, stderr.String())
	}
	req, ok := testwait.Received(t, reqs)
	if !ok {
		t.Fatalf("the fake helper saw no request, %s before the test binary's deadline", waitMargin())
	}
	if req.Op != "register" || !req.Attach || req.RootPID != launcher {
		t.Fatalf("the request the helper saw: %+v; want register, attach, root_pid %d", req, launcher)
	}
	wire, err := json.Marshal(helper.Request{Op: "register", Attach: true, RootPID: 4242})
	if err != nil || !strings.Contains(string(wire), `"attach":true`) || !strings.Contains(string(wire), `"root_pid":4242`) {
		t.Fatalf("the fields go on the wire as attach and root_pid: %s %v", wire, err)
	}
}

// TestRegisterWithNoLauncherStillAsksTheHelper: with no `omp` above it, register attaches and
// names no root, and the helper decides: it alone knows whether the caller is inside a session
// already (one `register --exec -- claude` started, say). Its answer for that session, rooted
// above this process, is printed, and the command exits 0.
func TestRegisterWithNoLauncherStillAsksTheHelper(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestLauncher, through stubLauncher).
	stubLauncher(t, 0, errNoLauncher)
	root := os.Getppid()
	sock, reqs := fakeHelper(t, helper.Response{OK: true, RuntimeID: "session-s", EnrollmentID: "enr-h", State: "enrolled", RootPID: root})
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
	var stdout, stderr bytes.Buffer
	code := cmdRegister([]string{"--session-id", "s"}, &stdout, &stderr)
	if code != 0 || stdout.String() != "session-s\tenr-h\tenrolled\n" {
		t.Fatalf("register with no launcher inside a session: exit %d, stdout %q, stderr %q; want 0 and the session's line", code, stdout.String(), stderr.String())
	}
	req, ok := testwait.Received(t, reqs)
	if !ok {
		t.Fatalf("the fake helper saw no request, %s before the test binary's deadline", waitMargin())
	}
	if req.Op != "register" || !req.Attach || req.RootPID != 0 {
		t.Fatalf("the request the helper saw: %+v; want register, attach, no root_pid", req)
	}
}

// TestRegisterAcceptsARootAboveTheLauncher: inside a registered session whose root is not the
// nearest `omp` — an `omp` run under a shell the docs register with `--exec -- bash` — the
// helper answers that session, rooted above the launcher this command named. A root that is an
// ancestor of this process is this session's, so the command prints it and exits 0.
//
// The test builds the tree it needs rather than reading the one `go test` ran in, where the
// parent of the test process's parent may be init: `go test` started by a container's first
// process has nothing between them. It starts a shell, the root, which starts a second shell,
// the launcher, which writes its own pid to a file and runs this test binary as
// TestRegisterAcceptsARootAboveTheLauncherHelper; that process runs the command and reports the
// root and launcher it named. The root it reports must be the shell this test started, and the
// launcher the pid the launcher shell wrote. The helper runs with a TMPDIR of this test's own, so
// the directories it makes go when this test ends, even when a stall kills it before its own
// cleanup runs.
func TestRegisterAcceptsARootAboveTheLauncher(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	launcherScript := filepath.Join(dir, "launcher.sh")
	rootScript := filepath.Join(dir, "root.sh")
	launcherPIDFile := filepath.Join(dir, "launcher.pid")
	for path, body := range map[string]string{
		launcherScript: "printf '%s\\n' \"$$\" > \"$(dirname \"$0\")/launcher.pid\"\n\"$@\"\nexit $?\n",
		rootScript:     "sh \"$(dirname \"$0\")/launcher.sh\" \"$@\"\nexit $?\n",
	} {
		if err := testexec.WriteFile(path, []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	helperTmp := testtmp.Dir(t, filepath.Join("lg4294967295", "agent-secrets", "helper.sock"))
	root := exec.Command("sh", rootScript, self, "-test.run=^TestRegisterAcceptsARootAboveTheLauncherHelper$", "-test.count=1")
	root.Env = append(os.Environ(), "AGENT_SECRETS_ROOT_ABOVE_HELPER=1", "TMPDIR="+helperTmp)
	var out bytes.Buffer
	root.Stdout, root.Stderr = &out, &out
	root.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	root.WaitDelay = 5 * time.Second
	if err := root.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- root.Wait() }()
	err, ended := testwait.Received(t, waited)
	if !ended {
		_ = syscall.Kill(-root.Process.Pid, syscall.SIGKILL)
		<-waited
		t.Fatalf("the root shell's tree had not ended %s before the test binary's deadline; output %q", waitMargin(), out.String())
	}
	if err != nil {
		t.Fatalf("the root shell's tree ended with %v, want exit 0; output %q", err, out.String())
	}
	var report rootAboveReport
	for _, line := range strings.Split(out.String(), "\n") {
		if json.Unmarshal([]byte(line), &report) == nil && report.Launcher != 0 {
			break
		}
	}
	if report.Launcher == 0 {
		t.Fatalf("the helper in the built tree reported nothing; output %q", out.String())
	}
	if report.Root != root.Process.Pid {
		t.Fatalf("the helper named root %d, want the root shell this test started, %d; output %q", report.Root, root.Process.Pid, out.String())
	}
	written, err := os.ReadFile(launcherPIDFile)
	if err != nil {
		t.Fatalf("the launcher shell wrote no pid: %v; output %q", err, out.String())
	}
	if launcher, err := strconv.Atoi(strings.TrimSpace(string(written))); err != nil || report.Launcher != launcher {
		t.Fatalf("the helper named launcher %d, want the launcher shell, which wrote %q; output %q", report.Launcher, written, out.String())
	}
	if report.Code != 0 || report.Stdout != "session-s\tenr-h\tenrolled\n" {
		t.Fatalf("register answered a root above its launcher: exit %d, stdout %q, stderr %q; want 0 and the session's line", report.Code, report.Stdout, report.Stderr)
	}
}

// rootAboveReport is what TestRegisterAcceptsARootAboveTheLauncherHelper tells its test: the
// launcher it named (its parent), the root above that the helper answered (the launcher's
// parent), and what register printed and exited with.
type rootAboveReport struct {
	Launcher int    `json:"launcher"`
	Root     int    `json:"root"`
	Code     int    `json:"code"`
	Stdout   string `json:"stdout"`
	Stderr   string `json:"stderr"`
}

// TestRegisterAcceptsARootAboveTheLauncherHelper is the process at the bottom of the tree the
// test above builds: it names its parent the launcher, has the helper answer the launcher's
// parent as the session's root, runs register, and prints a rootAboveReport line.
func TestRegisterAcceptsARootAboveTheLauncherHelper(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestLauncher, through fixedLauncher and stubLauncher).
	if os.Getenv("AGENT_SECRETS_ROOT_ABOVE_HELPER") == "" {
		t.Fatal("AGENT_SECRETS_ROOT_ABOVE_HELPER is unset: the parent sets it when it starts this child")
	}
	launcher := fixedLauncher(t)
	above := parentPID(t, launcher)
	sock, _ := fakeHelper(t, helper.Response{OK: true, RuntimeID: "session-s", EnrollmentID: "enr-h", State: "enrolled", RootPID: above})
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
	var stdout, stderr bytes.Buffer
	code := cmdRegister([]string{"--session-id", "s"}, &stdout, &stderr)
	line, err := json.Marshal(rootAboveReport{Launcher: launcher, Root: above, Code: code, Stdout: stdout.String(), Stderr: stderr.String()})
	if err != nil {
		t.Fatal(err)
	}
	fmt.Println(string(line))
}

// If this test fails because it is brittle, delete it.
// TestRegisterRefusesAHelperThatNamesNoRoot: a helper from before this change pins the caller,
// which ends with the command, and says nothing about the root it pinned. Its `enrolled` is
// never printed as success: the command refuses, naming the helper and the relaunch.
func TestRegisterRefusesAHelperThatNamesNoRoot(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestLauncher, through fixedLauncher and stubLauncher).
	fixedLauncher(t)
	sock, _ := fakeHelper(t, helper.Response{OK: true, RuntimeID: "session-s", EnrollmentID: "enr-h", State: "enrolled"})
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
	var stdout, stderr bytes.Buffer
	code := cmdRegister([]string{"--session-id", "s"}, &stdout, &stderr)
	if code != 1 || stdout.String() != "" {
		t.Fatalf("register against a helper that names no root: exit %d, stdout %q, stderr %q; want 1 and nothing on stdout", code, stdout.String(), stderr.String())
	}
	if msg := stderr.String(); !strings.Contains(msg, sock) || !strings.Contains(msg, "before this fix") || !strings.Contains(msg, "register --exec") {
		t.Fatalf("the refusal names the helper's socket, its age and --exec: %q", msg)
	}
}

// TestRegisterRefusesARootThatIsNotAnAncestor: a root the helper answers that is not a process
// above this command — the command's own process, which ends with it, or a child of it — is not
// this session's root, so its `enrolled` is never printed.
func TestRegisterRefusesARootThatIsNotAnAncestor(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestLauncher, through fixedLauncher and stubLauncher).
	fixedLauncher(t)
	child := exec.Command("sleep", "30")
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = child.Process.Kill(); _ = child.Wait() })
	for _, tc := range []struct {
		name string
		root int
	}{
		{"this process", os.Getpid()},
		{"a child of it", child.Process.Pid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sock, _ := fakeHelper(t, helper.Response{OK: true, RuntimeID: "session-s", EnrollmentID: "enr-h", State: "enrolled", RootPID: tc.root})
			t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
			var stdout, stderr bytes.Buffer
			code := cmdRegister([]string{"--session-id", "s"}, &stdout, &stderr)
			if code != 1 || stdout.String() != "" || !strings.Contains(stderr.String(), "not an ancestor") {
				t.Fatalf("register answered %s as the root: exit %d, stdout %q, stderr %q; want 1, nothing on stdout, and not an ancestor", tc.name, code, stdout.String(), stderr.String())
			}
		})
	}
}

func TestRegisterFromAServiceAcceptsItsSessionsRoot(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestLauncher, through fixedLauncher and stubLauncher).
	fixedLauncher(t)
	sock, _ := fakeHelper(t, helper.Response{OK: true, RuntimeID: "session-b", EnrollmentID: "enr-b", State: "enrolled", RootPID: os.Getpid(), Service: true})
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
	var stdout, stderr bytes.Buffer
	if code := cmdRegister([]string{"--session-id", "b"}, &stdout, &stderr); code != 0 || stdout.String() != "session-b\tenr-b\tenrolled\n" {
		t.Fatalf("register from a service: exit %d, stdout %q, stderr %q; want 0 and its session's line", code, stdout.String(), stderr.String())
	}
}

// TestRegisterWithoutExecExitsOneWhenWaitedButNotEnrolled covers "exits 1 if --wait was given
// and state isn't enrolled": the state is printed, and stderr says it is not enrolled yet and why.
func TestRegisterWithoutExecExitsOneWhenWaitedButNotEnrolled(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestLauncher, through fixedLauncher and stubLauncher).
	launcher := fixedLauncher(t)
	sock, _ := fakeHelper(t, helper.Response{OK: true, RuntimeID: "h:1:1", EnrollmentID: "enr-h", State: "enrolling", Error: "waiting on approver", RootPID: launcher})
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
	var stdout, stderr bytes.Buffer
	code := cmdRegister([]string{"--wait", "1"}, &stdout, &stderr)
	if code != 1 || stdout.String() != "h:1:1\tenr-h\tenrolling\n" || !strings.Contains(stderr.String(), "not enrolled yet: waiting on approver") {
		t.Fatalf("register --wait, not enrolled: exit %d, stdout %q, stderr %q; want 1, the enrolling line, and not enrolled yet: waiting on approver", code, stdout.String(), stderr.String())
	}
}

// TestRegisterExitsOneWhenTheBrokerRefusesTheSessionForGood: a helper whose one enroll call the
// broker refused for good (403 RESTRICTED_MEMBER_ENROLLS_NOTHING, or 400 SESSION_INVALID for the
// session's name) answers state refused and asks no more, so register prints the session's line
// and exits 1 naming the refusal, whether it was asked to wait or not: there is no enrollment to
// wait for. The refusal is printed whole, so a refused name's remedy, the command that starts the
// session again under another name, reaches the person as the helper wrote it.
func TestRegisterExitsOneWhenTheBrokerRefusesTheSessionForGood(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestLauncher, through fixedLauncher and stubLauncher).
	const remedy = "agent-secrets register --session-id <name> --exec -- <agent>"
	for _, refusal := range []string{
		"broker 403 RESTRICTED_MEMBER_ENROLLS_NOTHING: a restricted member's machine login enrolls no session",
		"broker 400 SESSION_INVALID: an enrolment's session name breaks the broker's rule for one; start the session again under a session id the broker's rule takes: " + remedy,
	} {
		for _, args := range [][]string{nil, {"--wait", "5"}} {
			t.Run(strings.Join(append([]string{"register"}, args...), " ")+" "+strings.TrimSuffix(strings.Fields(refusal)[2], ":"), func(t *testing.T) {
				launcher := fixedLauncher(t)
				sock, _ := fakeHelper(t, helper.Response{OK: true, RuntimeID: "h:1:1", State: "refused", Error: refusal, RootPID: launcher})
				t.Setenv("AGENT_SECRETS_HELPER_SOCK", sock)
				var stdout, stderr bytes.Buffer
				code := cmdRegister(args, &stdout, &stderr)
				if code != 1 || stdout.String() != "h:1:1\t\trefused\n" ||
					stderr.String() != "agent-secrets register: the broker refuses to enroll this session, and the helper asks no more: "+refusal+"\n" {
					t.Fatalf("register against a refused session: exit %d, stdout %q, stderr %q; want 1, the refused line and the refusal whole", code, stdout.String(), stderr.String())
				}
			})
		}
	}
}

// TestRegisterExecLaunchesARefusedSessionWithNoSecretsAccess: `register --exec` never blocks a
// launch on the broker, a refusal included: against a helper that answers the session refused
// (403 RESTRICTED_MEMBER_ENROLLS_NOTHING, or 400 SESSION_INVALID with the remedy the helper
// writes), the command still runs, and stderr says the broker refuses the session, the helper asks
// no more, with the refusal whole, and the session launches with no secrets access.
func TestRegisterExecLaunchesARefusedSessionWithNoSecretsAccess(t *testing.T) {
	t.Parallel()
	binary := buildAgentSecrets(t)
	for _, refusal := range []string{
		"broker 403 RESTRICTED_MEMBER_ENROLLS_NOTHING: a restricted member's machine login enrolls no session",
		"broker 400 SESSION_INVALID: an enrolment's session name breaks the broker's rule for one; start the session again under a session id the broker's rule takes: agent-secrets register --session-id <name> --exec -- <agent>",
	} {
		sock, _ := fakeHelper(t, helper.Response{OK: true, RuntimeID: "h:1:1", State: "refused", Error: refusal})
		cmd := exec.Command(binary, "register", "--exec", "--", "sh", "-c", "echo ran")
		cmd.Env = append(os.Environ(), "AGENT_SECRETS_HELPER_SOCK="+sock, "AGENT_SECRETS_KEY_DIR=")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil || strings.TrimSpace(string(out)) != "ran" {
			t.Fatalf("register --exec of a refused session: %q, %v (stderr %q); want the command run", out, err, stderr.String())
		}
		want := "agent-secrets register: the broker refuses to enroll this session, and the helper asks no more (" + refusal + "); launching anyway, with no secrets access\n"
		if stderr.String() != want {
			t.Fatalf("register --exec of a refused session: stderr %q, want %q", stderr.String(), want)
		}
	}
}

// TestRegisterFindsTheHelperOnItsDefaultSocket pins that register, like machine login and every
// other helper-mode form, reaches a helper listening on its default socket
// ($XDG_RUNTIME_DIR/agent-secrets/helper.sock) with AGENT_SECRETS_HELPER_SOCK unset: a machine set
// up by starting the helper with no settings registers its sessions without exporting the variable.
func TestRegisterFindsTheHelperOnItsDefaultSocket(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv); it sets a package variable the package's other tests read (nearestLauncher, through fixedLauncher and stubLauncher).
	launcher := fixedLauncher(t)
	runtimeDir := shortTempDir(t)
	t.Setenv("XDG_RUNTIME_DIR", runtimeDir)
	t.Setenv("AGENT_SECRETS_HELPER_SOCK", "")
	reqs := fakeHelperAt(t, filepath.Join(runtimeDir, "agent-secrets", "helper.sock"),
		helper.Response{OK: true, RuntimeID: "h:1:1", EnrollmentID: "enr-h", State: "enrolled", RootPID: launcher})
	var stdout, stderr bytes.Buffer
	if code := cmdRegister(nil, &stdout, &stderr); code != 0 {
		t.Fatalf("register with only the default socket: exit %d, stderr %q", code, stderr.String())
	}
	if got, want := stdout.String(), "h:1:1\tenr-h\tenrolled\n"; got != want {
		t.Fatalf("register output: got %q, want %q", got, want)
	}
	req, ok := testwait.Received(t, reqs)
	if !ok {
		t.Fatalf("the helper on the default socket never saw a request, %s before the test binary's deadline", waitMargin())
	}
	if req.Op != "register" {
		t.Fatalf("request sent to the default socket: %+v", req)
	}
}
