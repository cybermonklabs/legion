package main

import (
	"bufio"
	"encoding/base64"
	"encoding/pem"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testkernel"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const sigtermStandIn = `#!/bin/sh
trap ': > "$STANDIN_TERMED"; exit 0' TERM
printf '%s' "$$" > "$STANDIN_PID.tmp" && mv "$STANDIN_PID.tmp" "$STANDIN_PID"
while :; do sleep 1; done
`

// A pod's end sends the launcher SIGTERM, a closed tmux pane sends it SIGHUP, and Ctrl-\ in that pane SIGQUIT.
func TestTheLauncherCatchesSIGTERMAndRunsItsOwnStop(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, network string
		end           syscall.Signal
	}{{"SIGTERM in a pod", "tcp", syscall.SIGTERM}, {"SIGHUP in a tmux pane", "unix", syscall.SIGHUP}, {"SIGQUIT in a tmux pane", "unix", syscall.SIGQUIT}} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testLauncherEnd(t, tc.network, tc.end)
		})
	}
}

func testLauncherEnd(t *testing.T, network string, end syscall.Signal) {
	dir, err := os.MkdirTemp("", "launcher-end-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	script, pidFile, termed := filepath.Join(dir, "shim"), filepath.Join(dir, "shim.pid"), filepath.Join(dir, "termed")
	if err := execfile.Write(script, []byte(sigtermStandIn), 0o700); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "LAUNCHER_TOKEN")
	if err := os.WriteFile(token, []byte("token-controller\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	private, temporary := filepath.Join(dir, "private"), filepath.Join(dir, "tmp")
	for _, made := range []string{private, temporary} {
		if err := os.Mkdir(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		if pid, ok := standInPID(pidFile); ok && standInRuns(pid, script) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})

	address, place := "127.0.0.1:0", []string{"--private-dir", private}
	if network == "unix" {
		address, place = filepath.Join(dir, "daemon.sock"), []string{"--reap-orphans"}
	}
	listener, err := net.Listen(network, address)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	deadline := time.Now().Add(testwait.Remaining(t))
	if err := listener.(interface{ SetDeadline(time.Time) error }).SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(dir, "launcher.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	logged := func() string {
		written, _ := os.ReadFile(logFile.Name())
		return string(written)
	}
	cmd := exec.Command(legionCopy(t), append([]string{"launcher", "--connect", network + "://" + listener.Addr().String(), "--sandbox", "s", "--pod-uid", "p",
		"--token-file", token, "--role", "controller", "--stop-grace", "10s"}, place...)...)
	cmd.Env = append(os.Environ(), testMainEnv+"=1", "TMPDIR="+temporary)
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
		_ = listener.Close()
	}()
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			_ = cmd.Process.Kill()
			<-exited
		}
	})

	conn, err := listener.Accept()
	if err != nil {
		t.Fatalf("accept the launcher's connection: %v; the launcher wrote: %s", err, logged())
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	reader, writer := bufio.NewReader(conn), shimwire.NewWriter(conn)
	next := func(what string) shimwire.Frame {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read %s: %v; the launcher wrote: %s", what, err, logged())
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return frame
	}
	if frame := next("the launcher's hello"); !isHelloOf(frame, "controller", "token-controller") {
		t.Fatalf("the launcher's first frame = %#v, want the controller's hello with its token", frame)
	}
	if err := writer.WriteFrame(shimwire.LauncherHelloAck{}); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteFrame(shimwire.LauncherStart{
		ID: "start-1", Generation: 1, Argv: []string{script},
		Env: []string{"STANDIN_PID=" + pidFile, "STANDIN_TERMED=" + termed},
	}); err != nil {
		t.Fatal(err)
	}
	for {
		frame := next("the launcher's answer to its start")
		if _, ok := frame.(shimwire.LauncherState); ok {
			continue
		}
		if result, ok := frame.(shimwire.LauncherStartResult); !ok || !result.OK {
			t.Fatalf("the launcher answered its start with %#v, want it started; it wrote: %s", frame, logged())
		}
		break
	}
	testwait.Eventually(t, "the stand-in shim to write its pid, or the launcher to exit", func() bool {
		select {
		case <-exited:
			return true
		default:
		}
		_, err := os.Stat(pidFile)
		return err == nil
	})
	pid, ok := standInPID(pidFile)
	if !ok {
		t.Fatalf("the launcher exited before its stand-in shim wrote its pid: %v; it wrote: %s", cmd.ProcessState, logged())
	}

	t.Run("the launcher's SigCgt holds the signal", func(t *testing.T) {
		testkernel.RequireSignalMasks(t, "SigCgt")
		status, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "status"))
		if err != nil {
			t.Fatalf("read the signal masks of the launcher (pid %d): %v", cmd.Process.Pid, err)
		}
		caught, ok := statusSignalMask(t, status, "SigCgt")
		switch {
		case !ok:
			t.Fatalf("the status of the launcher (pid %d) lacks SigCgt, which this kernel's probe found in a shell's:\n%s", cmd.Process.Pid, status)
		case caught&(uint64(1)<<(end-1)) == 0:
			t.Fatalf("the launcher holds no handler for %v (SigCgt %#x)", end, caught)
		}
	})

	if err := cmd.Process.Signal(end); err != nil {
		t.Fatalf("send the launcher %v: %v", end, err)
	}
	testwait.Receive(t, "the launcher's exit after its signal", exited)
	if state := cmd.ProcessState; !state.Exited() || state.ExitCode() != 0 {
		t.Errorf("the launcher ended with %v after its %v, want its own exit, status 0, at the end of its stop; it wrote: %s", state, end, logged())
	}
	if left, err := filepath.Glob(filepath.Join(temporary, "legion-launcher-*")); err != nil || len(left) != 0 {
		t.Errorf("the launcher left its private directory %v (%v)", left, err)
	}
	if _, err := os.Stat(termed); err != nil {
		t.Errorf("the stand-in shim had caught no SIGTERM by the launcher's exit (%v): the launcher did not ask its role to stop", err)
	}
	if standInRuns(pid, script) {
		t.Errorf("the stand-in shim (pid %d) still runs after the launcher exited: the launcher did not wait for its role to end", pid)
	}
}

// An actor's launcher, `legion launcher --actor`, takes SIGTERM, which Agent Substrate sends PID 1
// of an actor when it drains the actor's worker, as a drain to report: it sends launcher_drain on
// its actor link, whose daemon takes the actor's frames, stays up, and its role's connection still
// answers a command; SIGINT then stops it, exit 0. The control is a build whose main cancels the
// command on SIGTERM in actor mode as it does for a pod: the launcher stops its roles and exits,
// and this test fails. A role's agent child cannot start here, since a role of the roles-dir form
// starts under role-init in namespaces of its own, which need the container's paths; so this test
// holds the role at its connection. TestTheDrainCountsTheRolesWhoseAgentRunsAndLeavesThemRunning
// (internal/launcher) holds that a drain leaves a role's child running, and l5-suspend's
// v-no-restart-release test holds the real child, with the real launcher as PID 1 of an atefake
// actor.
func TestTheActorLauncherSendsDrainOnSIGTERMAndKeepsItsRoles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	metadata, rolesDir, workspace := filepath.Join(dir, "ate"), filepath.Join(dir, "roles"), filepath.Join(dir, "workspace")
	for _, made := range []string{metadata, rolesDir, workspace} {
		if err := os.Mkdir(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const actorName, actorUID = "legion-acme-controller-7f3a", "uid-actor-7f3a"
	for name, value := range map[string]string{"actor-name": actorName, "atespace": "legion-acme", "actor-uid": actorUID, "activation-uid": "activation-1"} {
		if err := os.WriteFile(filepath.Join(metadata, name), []byte(value+"\n"), 0o400); err != nil {
			t.Fatal(err)
		}
	}
	enc := base64.RawURLEncoding
	tokens := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != launcher.ActorTokenPath {
			http.NotFound(w, r)
			return
		}
		now := time.Now()
		_, _ = io.WriteString(w, enc.EncodeToString([]byte(`{"alg":"ES256"}`))+"."+
			enc.EncodeToString(fmt.Appendf(nil, `{"iat":%d,"exp":%d}`, now.Unix(), now.Add(600*time.Second).Unix()))+".no-signature\n")
	}))
	t.Cleanup(tokens.Close)
	caFile := filepath.Join(dir, "token-route-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: tokens.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	deadline := time.Now().Add(testwait.Remaining(t))
	if err := listener.(*net.TCPListener).SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(dir, "launcher.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	logged := func() string {
		written, _ := os.ReadFile(logFile.Name())
		return string(written)
	}
	cmd := exec.Command(legionCopy(t), "launcher", "--connect", "tcp://"+listener.Addr().String(), "--"+launcher.ActorFlag,
		"--"+launcher.ActorMetadataFlag, metadata, "--"+launcher.ActorTokenURLFlag, tokens.URL, "--"+launcher.ActorTokenCAFileFlag, caFile,
		"--roles-dir", rolesDir, "--stop-grace", "10s")
	cmd.Env = append(os.Environ(), testMainEnv+"=1")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
		_ = listener.Close()
	}()
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			_ = cmd.Process.Kill()
			<-exited
		}
	})
	accept := func(what string) (func(string) shimwire.Frame, *shimwire.Writer) {
		t.Helper()
		conn, err := listener.Accept()
		if err != nil {
			t.Fatalf("accept %s: %v; the launcher wrote: %s", what, err, logged())
		}
		t.Cleanup(func() { _ = conn.Close() })
		if err := conn.SetDeadline(deadline); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(conn)
		return func(what string) shimwire.Frame {
			t.Helper()
			line, err := reader.ReadBytes('\n')
			if err != nil {
				t.Fatalf("read %s: %v; the launcher wrote: %s", what, err, logged())
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				t.Fatalf("read %s: %v", what, err)
			}
			return frame
		}, shimwire.NewWriter(conn)
	}

	nextActor, actorWriter := accept("the actor link")
	hello, ok := nextActor("the actor hello").(shimwire.LauncherHello)
	if !ok || !hello.Actor || hello.Role != "" || hello.Sandbox != actorName || hello.PodUID != actorUID || !strings.Contains(hello.Token, ".") {
		t.Fatalf("the launcher's first hello = %#v, want the actor hello with the token route's token, naming the actor", hello)
	}
	adoption := shimwire.LauncherAdopt{ID: "adopt-controller", Issue: "ACME", Workspace: workspace, Actor: true,
		Roles: map[string]shimwire.LauncherAdoptRole{"controller": {GH: map[string]string{"acme/hosts.yml": "gh-controller"}}}}
	for _, frame := range []shimwire.Frame{shimwire.LauncherHelloAck{ActorFrames: true}, adoption} {
		if err := actorWriter.WriteFrame(frame); err != nil {
			t.Fatal(err)
		}
	}
	if answer, ok := nextActor("the adoption's answer").(shimwire.LauncherAdoptResult); !ok || !answer.OK {
		t.Fatalf("the adoption's answer = %#v, want OK; the launcher wrote: %s", answer, logged())
	}
	nextRole, roleWriter := accept("the controller's connection")
	if frame := nextRole("the controller's hello"); !isHelloOf(frame, "controller", hello.Token) {
		t.Fatalf("the controller's hello = %#v, want the controller's with the actor token", frame)
	}
	if err := roleWriter.WriteFrame(shimwire.LauncherHelloAck{}); err != nil {
		t.Fatal(err)
	}

	t.Run("the launcher's SigCgt holds SIGTERM", func(t *testing.T) {
		testkernel.RequireSignalMasks(t, "SigCgt")
		status, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "status"))
		if err != nil {
			t.Fatalf("read the signal masks of the launcher (pid %d): %v", cmd.Process.Pid, err)
		}
		caught, ok := statusSignalMask(t, status, "SigCgt")
		switch {
		case !ok:
			t.Fatalf("the status of the launcher (pid %d) lacks SigCgt, which this kernel's probe found in a shell's:\n%s", cmd.Process.Pid, status)
		case caught&(uint64(1)<<(syscall.SIGTERM-1)) == 0:
			t.Fatalf("the launcher holds no handler for SIGTERM (SigCgt %#x)", caught)
		}
	})

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM to the launcher: %v", err)
	}
	if frame := nextActor("the drain after SIGTERM"); frame != (shimwire.LauncherDrain{Reason: shimwire.LauncherDrainSIGTERM}) {
		t.Fatalf("the actor link sent %#v after SIGTERM, want launcher_drain{reason: sigterm, activeTurns: 0}; the launcher wrote: %s", frame, logged())
	}
	if err := roleWriter.WriteFrame(shimwire.LauncherRefreshGitHub{ID: "refresh-after-sigterm", GH: map[string]string{"acme/hosts.yml": "gh-after"}}); err != nil {
		t.Fatalf("the controller's connection after SIGTERM: %v", err)
	}
	for {
		frame := nextRole("the controller's answer after SIGTERM")
		if result, ok := frame.(shimwire.LauncherRefreshGitHubResult); ok {
			if !result.OK {
				t.Fatalf("the controller answered %#v after SIGTERM, want OK", result)
			}
			break
		}
	}
	select {
	case <-exited:
		t.Fatalf("the launcher exited after SIGTERM (%v), want it up with its roles; it wrote: %s", cmd.ProcessState, logged())
	default:
	}

	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatalf("send SIGINT to the launcher: %v", err)
	}
	testwait.Receive(t, "the launcher's exit after its SIGINT", exited)
	if state := cmd.ProcessState; !state.Exited() || state.ExitCode() != 0 {
		t.Errorf("the launcher ended with %v after its SIGINT, want its own exit, status 0; it wrote: %s", state, logged())
	}
}

func isHelloOf(frame shimwire.Frame, role, token string) bool {
	hello, ok := frame.(shimwire.LauncherHello)
	return ok && hello.Role == role && hello.Token == token
}

func standInPID(path string) (int, bool) {
	written, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(written)))
	return pid, err == nil && pid > 0
}

func standInRuns(pid int, script string) bool {
	cmdline, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	return err == nil && holdsArgument(cmdline, script)
}
