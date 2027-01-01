//go:build linux && (amd64 || arm64)

package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/shellword"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const gcloudSignalAt = "AGENT_SECRETS_GCLOUD_SIGNAL_AT"

const gcloudSignInDeadline = "AGENT_SECRETS_GCLOUD_DEADLINE"

const gcloudLauncher = "AGENT_SECRETS_GCLOUD_LAUNCHER"

const (
	gcloudExecs             = "exec"
	gcloudClearsDeathSignal = "clears-death-signal"
	gcloudThroughCapability = "capability"
	gcloudSetpgid           = "setpgid"
	gcloudSetsid            = "setsid"
)

const gcloudPidName = "gcloud.pid"

const gcloudCapabilityLauncher = "AGENT_SECRETS_GCLOUD_CAPABILITY_LAUNCHER"

const vfsCapRevision2 = 0x02000000

const gcloudStubPidFile = "AGENT_SECRETS_GCLOUD_PID_FILE"

func gcloudStubLast(t *testing.T, launcher, pidFile string) string {
	t.Helper()
	switch launcher {
	case gcloudExecs:
		return "echo $$ >" + shellword.Word(pidFile) + "\nexec sleep 3600"
	case gcloudClearsDeathSignal, gcloudSetpgid, gcloudSetsid, gcloudThroughCapability:
		program := os.Args[0]
		if launcher == gcloudThroughCapability {
			program = os.Getenv(gcloudCapabilityLauncher)
		}
		return gcloudLauncherInit + "=" + launcher + " " + gcloudStubPidFile + "=" + shellword.Word(pidFile) + " exec " + shellword.Word(program) + " -test.run='^$'"
	}
	t.Fatalf("%s names no launcher: %q", gcloudLauncher, launcher)
	return ""
}

const gcloudLauncherInit = "AGENT_SECRETS_GCLOUD_LAUNCHER_INIT"

func init() {
	how := os.Getenv(gcloudLauncherInit)
	if how == "" {
		return
	}
	var err error
	switch how {
	case gcloudClearsDeathSignal:
		err = unix.Prctl(unix.PR_SET_PDEATHSIG, 0, 0, 0, 0)
	case gcloudSetpgid:
		err = unix.Setpgid(0, 0)
	case gcloudSetsid:
		_, err = unix.Setsid()
	case gcloudThroughCapability:
		header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
		var data [2]unix.CapUserData
		if err = unix.Capget(&header, &data[0]); err == nil && data[0].Permitted&(1<<unix.CAP_NET_BIND_SERVICE) == 0 {
			err = fmt.Errorf("the launcher's exec gave it no cap_net_bind_service: its file capability did nothing, so the exec was not secure and the kernel kept its parent-death signal (%s)", launcherCredentials())
		}
	default:
		err = fmt.Errorf("%s names no launcher: %q", gcloudLauncherInit, how)
	}
	if err == nil {
		err = os.WriteFile(os.Getenv(gcloudStubPidFile), []byte(strconv.Itoa(os.Getpid())+"\n"), 0o600)
	}
	if err == nil {
		signal.Ignore(syscall.SIGTERM)
		var sleep string
		if sleep, err = exec.LookPath("sleep"); err == nil {
			err = syscall.Exec(sleep, []string{"sleep", "3600"}, os.Environ())
		}
	}
	message := fmt.Sprintf("the stub gcloud's %s launcher: %v\n", how, err)
	if pidFile := os.Getenv(gcloudStubPidFile); pidFile != "" {
		_ = os.WriteFile(pidFile+".err", []byte(message), 0o600)
	}
	fmt.Fprint(os.Stderr, message)
	os.Exit(1)
}

func launcherCredentials() string {
	var facts [][]byte
	if status, err := os.ReadFile("/proc/self/status"); err == nil {
		for _, line := range bytes.Split(status, []byte("\n")) {
			for _, name := range []string{"Uid:", "CapPrm:", "CapBnd:", "NoNewPrivs:"} {
				if bytes.HasPrefix(line, []byte(name)) {
					facts = append(facts, bytes.Join(bytes.Fields(line), []byte(" ")))
				}
			}
		}
	} else {
		facts = append(facts, []byte(err.Error()))
	}
	self, err := os.Executable()
	if err != nil {
		return string(bytes.Join(append(facts, []byte(err.Error())), []byte("; ")))
	}
	dir := filepath.Dir(self)
	mount := []byte("no mount at " + dir)
	if mounts, err := os.ReadFile("/proc/self/mountinfo"); err != nil {
		mount = []byte(err.Error())
	} else {
		for _, line := range bytes.Split(mounts, []byte("\n")) {
			if fields := bytes.Fields(line); len(fields) > 5 && string(fields[4]) == dir {
				mount = line
			}
		}
	}
	return string(bytes.Join(append(facts, mount), []byte("; ")))
}

const gcloudTestBinaryPid = "AGENT_SECRETS_GCLOUD_TEST_BINARY_PID"

const gcloudOutputWait = 20 * time.Millisecond

func TestGcloudSignInSignalHelper(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv of PATH and CLOUDSDK_CORE_ACCOUNT); it signals the test process or changes its signal handling (main.runSecretIn, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (onChildStep).
	pidFile := os.Getenv("AGENT_SECRETS_GCLOUD_SIGNAL_HELPER")
	if pidFile == "" {
		t.Fatal("AGENT_SECRETS_GCLOUD_SIGNAL_HELPER is unset: the parent sets it when it starts this child")
	}
	testBinary, err := strconv.Atoi(os.Getenv(gcloudTestBinaryPid))
	if err != nil || testBinary <= 0 {
		t.Fatalf("%s=%q names no test binary's pid: %v", gcloudTestBinaryPid, os.Getenv(gcloudTestBinaryPid), err)
	}
	fake := gcptest.NewFakeSecretManager()
	stores := newTestStores(t)
	if d := os.Getenv(gcloudSignInDeadline); d != "" {
		deadline, err := time.ParseDuration(d)
		if err != nil {
			t.Fatal(err)
		}
		stores.callDeadline = secretstore.CallDeadline(deadline)
	}
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseNoADC(t, &stores.gcp)
	at := os.Getenv(gcloudSignalAt)
	last := "wait"
	if at == childWaited {
		last = "exit 0"
	}
	if launcher := os.Getenv(gcloudLauncher); launcher != "" {
		last = gcloudStubLast(t, launcher, filepath.Join(filepath.Dir(pidFile), gcloudPidName))
	}
	gcloud, child := gcptest.GcloudStubWatchingIn(t, filepath.Dir(pidFile), last, testBinary)
	if at != "" {
		restore := onChildStep
		t.Cleanup(func() { onChildStep = restore })
		onChildStep = func(step string) {
			if step != at {
				return
			}
			for child.Pid() == 0 {
				time.Sleep(testwait.Poll)
			}
			runtime.LockOSThread()
			_ = syscall.Tgkill(os.Getpid(), syscall.Gettid(), syscall.SIGINT)
			runtime.UnlockOSThread()
		}
	}
	t.Setenv("PATH", filepath.Dir(gcloud)+":/usr/bin:/bin")
	gcptest.UsePathGcloud(&stores.gcp)
	t.Setenv("CLOUDSDK_CORE_ACCOUNT", "")
	startSecretBrokerWith(t, gcpTestSettings(), gcpServedBy(fake, gcpTestSettings()))
	opts := stores.env()
	opts.Run = func(cmd *exec.Cmd) error {
		cmd.WaitDelay = gcloudOutputWait
		return runChild(cmd)
	}
	_, stderr, code := runSecretIn(opts, "list")
	fmt.Println("RETURNED", code, stderr)
}

type signInHelper struct {
	cmd    *exec.Cmd
	out    *bytes.Buffer
	waited chan struct{}
}

func startSignInHelper(t *testing.T, child gcptest.GcloudChild, env ...string) *signInHelper {
	t.Helper()
	return startSignInHelperUnder(t, child, &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}, env...)
}

func startSignInHelperUnder(t *testing.T, child gcptest.GcloudChild, attr *syscall.SysProcAttr, env ...string) *signInHelper {
	t.Helper()
	return startSignInHelperPrepared(t, child, attr, nil, env...)
}

func startSignInHelperPrepared(t *testing.T, child gcptest.GcloudChild, attr *syscall.SysProcAttr, prepare func() error, env ...string) *signInHelper {
	t.Helper()
	cmd := exec.Command("env", "--default-signal=INT", os.Args[0], "-test.run=^TestGcloudSignInSignalHelper$", "-test.count=1")
	cmd.Env = append(append(os.Environ(), "AGENT_SECRETS_GCLOUD_SIGNAL_HELPER="+child.PidFile, gcloudTestBinaryPid+"="+strconv.Itoa(os.Getpid())), env...)
	cmd.SysProcAttr = attr
	h := &signInHelper{cmd: cmd, out: &bytes.Buffer{}, waited: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = h.out, h.out
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		if prepare == nil {
			defer runtime.UnlockOSThread()
		} else if err := prepare(); err != nil {
			started <- err
			return
		}
		if err := cmd.Start(); err != nil {
			started <- err
			return
		}
		started <- nil
		_ = cmd.Wait()
		close(h.waited)
	}()
	if err := <-started; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(h.stop)
	return h
}

func (h *signInHelper) ended(within time.Duration) bool {
	select {
	case <-h.waited:
		return true
	case <-time.After(within):
		return false
	}
}

func (h *signInHelper) stop() {
	select {
	case <-h.waited:
		return
	default:
	}
	_ = h.cmd.Process.Signal(syscall.SIGINT)
	if !h.ended(testwait.CleanupShare()) {
		_ = h.cmd.Process.Kill()
		<-h.waited
	}
}

func (h *signInHelper) requireEndedByInterrupt(t *testing.T) {
	t.Helper()
	status := h.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !(status.Signaled() && status.Signal() == syscall.SIGINT) && status.ExitStatus() != 130 {
		t.Fatalf("agent-secrets ended %v, saying %q; want it ended by its interrupt (SIGINT, a shell's 130)", h.cmd.ProcessState, h.out.String())
	}
}

func TestGcloudSignInEndedByASignalKillsGcloudsChild(t *testing.T) {
	t.Parallel()
	child := gcptest.GcloudChild{PidFile: filepath.Join(t.TempDir(), "child.pid")}
	t.Cleanup(func() { child.CleanUp(t) })
	helper := startSignInHelper(t, child, gcloudSignInDeadline+"=1h")
	seen := testwait.HeldBeforeGiveUp(t, func() bool {
		pid := child.Pid()
		if pid == 0 {
			return false
		}
		running, err := child.Runs(pid)
		return err == nil && running
	})
	if !seen {
		helper.stop()
		t.Fatalf("the stub gcloud's child was never seen running, %s before the test binary's deadline; the helper said %q", waitMargin(), helper.out.String())
	}
	if err := helper.cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if _, ok := testwait.Received(t, helper.waited); !ok {
		helper.stop()
		t.Fatalf("agent-secrets was still running after its interrupt, %s before the test binary's deadline; it said %q", waitMargin(), helper.out.String())
	}
	helper.requireEndedByInterrupt(t)
	child.RequireGone(t)
}

func TestGcloudEndsWhenAgentSecretsIsKilled(t *testing.T) {
	t.Parallel()
	t.Run("gcloud execs", func(t *testing.T) {
		t.Parallel()
		requireGcloudEndsWithAgentSecrets(t, gcloudExecs)
	})
	t.Run("a launcher that clears the parent-death signal", func(t *testing.T) {
		t.Parallel()
		requireGcloudEndsWithAgentSecrets(t, gcloudClearsDeathSignal)
	})
	t.Run("a launcher that moves gcloud into a process group of its own", func(t *testing.T) {
		t.Parallel()
		requireGcloudEndsWithAgentSecrets(t, gcloudSetpgid)
	})
	t.Run("a launcher that moves gcloud into a session of its own", func(t *testing.T) {
		t.Parallel()
		requireGcloudEndsWithAgentSecrets(t, gcloudSetsid)
	})
}

func TestGcloudThroughAFileCapabilityEndsWhenAgentSecretsIsKilled(t *testing.T) {
	t.Parallel()
	if os.Geteuid() != 0 {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatalf("the test runs as uid %d, not as root of its user namespace, so it cannot give a launcher a file capability: its Bazel target needs the requires-fakeroot tag, which only linux-sandbox honours", os.Geteuid())
		}
		t.Skip("the machine lacks root of a user namespace: give a launcher a file capability as root of a user namespace: run under unshare --map-root-user")
	}
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatal(err)
	}
	capability := make([]byte, 20)
	binary.LittleEndian.PutUint32(capability, vfsCapRevision2)
	binary.LittleEndian.PutUint32(capability[4:], 1<<unix.CAP_NET_BIND_SERVICE)
	dir := t.TempDir()
	launcher := filepath.Join(dir, "capability-launcher")
	prepare := func() error {
		if err := unix.Unshare(unix.CLONE_NEWNS); err != nil {
			return fmt.Errorf("unshare a mount namespace for the launcher: %w", err)
		}
		if err := unix.Mount("", "/", "", unix.MS_REC|unix.MS_PRIVATE, ""); err != nil {
			return fmt.Errorf("keep the launcher's mounts private: %w", err)
		}
		if err := unix.Mount("tmpfs", dir, "tmpfs", 0, "mode=0755"); err != nil {
			return fmt.Errorf("mount a tmpfs without nosuid on %s, since the kernel ignores a file capability on a nosuid mount and the sandbox mounts its directories nosuid: %w", dir, err)
		}
		if err := os.WriteFile(launcher, self, 0o755); err != nil {
			return err
		}
		if err := unix.Setxattr(launcher, "security.capability", capability, 0); err != nil {
			return fmt.Errorf("give %s the file capability cap_net_bind_service+p: %w", launcher, err)
		}
		return nil
	}
	requireGcloudEndsWithAgentSecretsUnder(t, gcloudThroughCapability, &syscall.SysProcAttr{
		Pdeathsig:   syscall.SIGKILL,
		Cloneflags:  syscall.CLONE_NEWUSER,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 1000, HostID: os.Geteuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 1000, HostID: os.Getegid(), Size: 1}},
	}, prepare, gcloudCapabilityLauncher+"="+launcher)
}

func requireGcloudEndsWithAgentSecrets(t *testing.T, launcher string) {
	t.Helper()
	requireGcloudEndsWithAgentSecretsUnder(t, launcher, &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}, nil)
}

func requireGcloudEndsWithAgentSecretsUnder(t *testing.T, launcher string, attr *syscall.SysProcAttr, prepare func() error, env ...string) {
	t.Helper()
	child := gcptest.GcloudChild{PidFile: filepath.Join(t.TempDir(), "child.pid")}
	gcloud := gcptest.GcloudChild{PidFile: filepath.Join(filepath.Dir(child.PidFile), gcloudPidName), EnvFile: child.PidFile}
	t.Cleanup(func() { child.CleanUp(t) })
	helper := startSignInHelperPrepared(t, child, attr, prepare, append([]string{gcloudSignInDeadline + "=1h", gcloudLauncher + "=" + launcher}, env...)...)
	var pid, childPid int
	seen := testwait.HeldBeforeGiveUp(t, func() bool {
		if pid, childPid = gcloud.Pid(), child.Pid(); pid == 0 || childPid == 0 {
			return false
		}
		running, err := gcloud.Runs(pid)
		if err != nil || !running {
			return false
		}
		running, err = child.Runs(childPid)
		return err == nil && running
	})
	if !seen {
		helper.stop()
		said, _ := os.ReadFile(gcloud.PidFile + ".err")
		t.Fatalf("the stub gcloud (%s holds %d) and its child (%s holds %d) were never both seen running, %s before the test binary's deadline; the helper said %q; the stub's launcher said %q", gcloud.PidFile, gcloud.Pid(), child.PidFile, child.Pid(), waitMargin(), helper.out.String(), said)
	}
	if err := helper.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-helper.waited
	var readErr error
	gone := testwait.HeldBeforeGiveUp(t, func() bool {
		running, err := gcloud.Runs(pid)
		readErr = err
		return err != nil || !running
	})
	if readErr != nil {
		t.Fatalf("reading the stub gcloud, pid %d: %v", pid, readErr)
	}
	if !gone {
		gcloud.Kill(t, pid)
		t.Fatalf("the stub gcloud, pid %d, still ran after agent-secrets was killed, %s before the test binary's deadline", pid, waitMargin())
	}
	child.RequireGone(t)
}

func TestGcloudSignInSignalledAtGcloudsStartOrEndKillsGcloudsChild(t *testing.T) {
	t.Parallel()
	for _, step := range []string{childStarted, childWaited} {
		t.Run(step, func(t *testing.T) {
			child := gcptest.GcloudChild{PidFile: filepath.Join(t.TempDir(), "child.pid")}
			t.Cleanup(func() { child.CleanUp(t) })
			helper := startSignInHelper(t, child, gcloudSignalAt+"="+step)
			testwait.Receive(t, "agent-secrets' end by the interrupt it sent itself once gcloud had "+step, helper.waited)
			helper.requireEndedByInterrupt(t)
			if child.Pid() == 0 {
				t.Fatalf("the stub gcloud's child never named itself, so no interrupt came from onChildStep; the helper said %q", helper.out.String())
			}
			child.RequireGone(t)
		})
	}
}
