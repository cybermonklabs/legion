//go:build linux && (amd64 || arm64)

// packages/envoy/cmd/cipher/secret_gcp_linux_test.go
//
// A gcloud sign-in ended by an interrupt, or by a SIGKILL of agent-secrets, kills every process
// left in gcloud's process group (runChild, procgroup), a child that holds gcloud's output among
// them. These tests read /proc to see a stub gcloud's child running while the call runs and gone
// once the call has ended (gcptest.GcloudChild), so they build where it does: Linux on amd64 or
// arm64.
package main

import (
	"bytes"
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

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testwait"
)

// gcloudSignalAt is the variable that makes TestGcloudSignInSignalHelper interrupt itself at one
// moment of its gcloud call (onChildStep): childStarted or childWaited.
const gcloudSignalAt = "AGENT_SECRETS_GCLOUD_SIGNAL_AT"

// gcloudSignInDeadline is the variable that sets TestGcloudSignInSignalHelper's deadline on each
// store call (testStores.callDeadline), 60s where it is unset.
const gcloudSignInDeadline = "AGENT_SECRETS_GCLOUD_DEADLINE"

// gcloudLauncher is the variable that picks how TestGcloudSignInSignalHelper's stub gcloud, once
// it has started its child, goes on: it writes its own pid beside the child's (gcloudPidName),
// then replaces itself with a process that never answers, as gcloud's own script replaces itself
// with its Python, so nothing of that stub process watches anything and only its group's end or its
// own parent-death signal ends it (the rows of TestGcloudEndsWhenAgentSecretsIsKilled). Its values:
//   - gcloudExecs: the stub execs that process at once;
//   - gcloudClearsDeathSignal: through a launcher that clears its parent-death signal first, as the
//     exec of a setuid or file-capability launcher does (gcloudLauncherInit);
//   - gcloudThroughCapability: through the launcher gcloudCapabilityLauncher names, a copy of
//     /bin/sh that carries a file capability, whose exec the kernel clears the signal at;
//   - gcloudThroughSnap: through snap's own launcher, `snap run` (snap-confine), where a snap
//     install of gcloud is there to run it;
//   - gcloudSetpgid and gcloudSetsid: through a launcher that moves it into a process group or a
//     session of its own, without a fork, before it execs (gcloudLauncherInit).
const gcloudLauncher = "AGENT_SECRETS_GCLOUD_LAUNCHER"

const (
	gcloudExecs             = "exec"
	gcloudClearsDeathSignal = "clears-death-signal"
	gcloudThroughCapability = "capability"
	gcloudThroughSnap       = "snap"
	gcloudSetpgid           = "setpgid"
	gcloudSetsid            = "setsid"
)

// gcloudPidName is the file, beside the child's pid file, the stub of gcloudLauncher writes its
// own pid to.
const gcloudPidName = "gcloud.pid"

// gcloudSnapLauncher is snap's gcloud launcher; gcloudThroughSnap runs `snap run` for its snap.
const gcloudSnapLauncher = "/snap/bin/gcloud"

// gcloudCapabilityLauncher is the variable that names a copy of /bin/sh carrying a file
// capability that this test process does not hold, for gcloudThroughCapability. Giving a file a
// capability needs CAP_SETFCAP, which these tests do not have, so only a run whose root made one
// sets it (INFRA-8088's build Job, as root, before it runs the tests as another user); the row is
// skipped where it is unset.
const gcloudCapabilityLauncher = "AGENT_SECRETS_TEST_CAPABILITY_LAUNCHER"

// gcloudStubPidFile is the variable that names the file a launcher of gcloudLauncherInit writes the
// stub's pid to.
const gcloudStubPidFile = "AGENT_SECRETS_GCLOUD_PID_FILE"

// gcloudStubLast is the last of the stub gcloud's lines for launcher (gcloudLauncher), its own pid
// written to pidFile.
func gcloudStubLast(t *testing.T, launcher, pidFile string) string {
	t.Helper()
	switch launcher {
	case gcloudExecs:
		return "echo $$ >" + shellword.Word(pidFile) + "\nexec sleep 3600"
	case gcloudThroughCapability:
		return "echo $$ >" + shellword.Word(pidFile) + "\nexec " + shellword.Word(os.Getenv(gcloudCapabilityLauncher)) + " -c 'exec sleep 3600'"
	case gcloudThroughSnap:
		return "exec snap run --shell google-cloud-cli.gcloud -c " + shellword.Word("echo $$ >"+shellword.Word(pidFile)+"; exec sleep 3600")
	case gcloudClearsDeathSignal, gcloudSetpgid, gcloudSetsid:
		return gcloudLauncherInit + "=" + launcher + " " + gcloudStubPidFile + "=" + shellword.Word(pidFile) + " exec " + shellword.Word(os.Args[0]) + " -test.run='^$'"
	}
	t.Fatalf("%s names no launcher: %q", gcloudLauncher, launcher)
	return ""
}

// gcloudLauncherInit is the variable that makes a run of this test binary the launcher of
// gcloudClearsDeathSignal, gcloudSetpgid or gcloudSetsid, its value one of the three. Before any
// test, the process clears its parent-death signal (as the exec of a setuid or file-capability
// launcher does, which takes a capability these tests do not have to make), or moves into a process
// group (setpgid) or a session (setsid) of its own, out of reach of a kill of the group it was
// started in. Only then does it write its pid to gcloudStubPidFile, and it then replaces itself
// with a process that never answers and ignores SIGTERM, as a gcloud may, the ignore lasting across
// the exec. All of it runs in init, on the process's main thread, the one thread that holds the
// parent-death signal the process was started with; every other thread starts without one. So a
// stub that clears the signal holds none from the moment its pid is written; one that moves out of
// the group keeps the signal through the exec, which neither call nor the exec of a plain binary
// clears, so only the SIGKILL the supervisor gives gcloud as that signal ends it.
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
	fmt.Fprintf(os.Stderr, "the stub gcloud's %s launcher: %v\n", how, err)
	os.Exit(1)
}

// gcloudTestBinaryPid is the variable that names, to TestGcloudSignInSignalHelper, the pid of the
// test binary that started it (startSignInHelper), which its stub gcloud's child runs for as long
// as (gcptest.GcloudStubWatchingIn): a child that watched the helper would end by itself once a row
// killed the helper, and so show nothing of the kill of gcloud's group.
const gcloudTestBinaryPid = "AGENT_SECRETS_GCLOUD_TEST_BINARY_PID"

// gcloudOutputWait is TestGcloudSignInSignalHelper's own wait for the output a leftover child of
// its stub gcloud holds once gcloud has exited (exec.Cmd.WaitDelay): at childWaited the stub exits
// leaving its child, which holds gcloud's output until it is killed. It is short, so the
// childWaited row does not wait runChild's childWaitDelay of a second for that output; the child
// is killed after the wait in any case.
const gcloudOutputWait = 20 * time.Millisecond

// TestGcloudSignInSignalHelper is the process the gcloud sign-in signal rows signal: `secret list`
// against a fake broker serving the GCP store, with no other source of a Google credential, so
// its sign-in runs `gcloud auth list` through the stub gcloud of gcptest.GcloudStubWatchingIn,
// written beside the pid file AGENT_SECRETS_GCLOUD_SIGNAL_HELPER names, whose child runs for as
// long as the test binary that started this helper (gcloudTestBinaryPid), not this helper. It
// prints RETURNED <exit code> should the form return. Without gcloudSignalAt the stub never
// answers, so the call ends only at the deadline on each store call (gcloudSignInDeadline) or by
// a signal, and TestGcloudSignInEndedByASignalKillsGcloudsChild's signal comes while the call
// runs. With gcloudSignalAt set, it sends SIGINT to the thread that runs onChildStep at that
// step, once the stub's child has named itself, so the signal is handled on that thread before
// runChild goes on; at childWaited the stub exits at once, leaving its child holding its
// output, which the helper waits for no more than gcloudOutputWait
// (TestGcloudSignInSignalledAtGcloudsStartOrEndKillsGcloudsChild).
func TestGcloudSignInSignalHelper(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process (t.Setenv of PATH and CLOUDSDK_CORE_ACCOUNT); it signals the test process or changes its signal handling (main.runSecretIn, main.runChild, main.watchSignalsWhileChildRuns' signal.Notify); it sets a package variable the package's other tests read (onChildStep).
	pidFile := os.Getenv("AGENT_SECRETS_GCLOUD_SIGNAL_HELPER")
	if pidFile == "" {
		t.Skip("subprocess helper")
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

// signInHelper is a run of TestGcloudSignInSignalHelper (startSignInHelper): its process, what it
// printed, and a channel closed once it has been waited for.
type signInHelper struct {
	cmd    *exec.Cmd
	out    *bytes.Buffer
	waited chan struct{}
}

// startSignInHelper starts TestGcloudSignInSignalHelper, its stub gcloud's child naming itself in
// child's pid file, with env added to its environment. It runs under `env --default-signal`, so
// it does not inherit a SIGINT this test process ignores (as a job run in the background of a
// script does), at which agent-secrets rightly goes on running. A helper still running when t
// ends is stopped (stop). Where this test process is itself killed and runs no cleanup, the
// helper is killed with it (its parent-death signal), and its gcloud with the helper
// (procgroup), so nothing the row started outlives the test binary. The signal follows the
// thread that started the helper, so one goroutine holds that thread from Start until the helper
// has been waited for.
func startSignInHelper(t *testing.T, child gcptest.GcloudChild, env ...string) *signInHelper {
	t.Helper()
	cmd := exec.Command("env", "--default-signal=INT", os.Args[0], "-test.run=^TestGcloudSignInSignalHelper$", "-test.count=1")
	cmd.Env = append(append(os.Environ(), "AGENT_SECRETS_GCLOUD_SIGNAL_HELPER="+child.PidFile, gcloudTestBinaryPid+"="+strconv.Itoa(os.Getpid())), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Pdeathsig: syscall.SIGKILL}
	h := &signInHelper{cmd: cmd, out: &bytes.Buffer{}, waited: make(chan struct{})}
	cmd.Stdout, cmd.Stderr = h.out, h.out
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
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

// ended reports whether the helper has been waited for within within.
func (h *signInHelper) ended(within time.Duration) bool {
	select {
	case <-h.waited:
		return true
	case <-time.After(within):
		return false
	}
}

// stop ends a helper still running as an interrupt ends it, so that on its way out it kills
// gcloud's group (exitBySignal, killRunningChildren), which a SIGKILL would leave running in a group
// of its own, its call held for up to an hour; it is killed only where it has not ended within
// testwait.CleanupShare.
func (h *signInHelper) stop() {
	select {
	case <-h.waited:
		return
	default:
	}
	_ = h.cmd.Process.Signal(syscall.SIGINT)
	if !h.ended(testwait.CleanupShare) {
		_ = h.cmd.Process.Kill()
		<-h.waited
	}
}

// requireEndedByInterrupt fails t unless the helper, waited for already, ended as an interrupt
// ends it: by SIGINT, a shell's status 130.
func (h *signInHelper) requireEndedByInterrupt(t *testing.T) {
	t.Helper()
	status := h.cmd.ProcessState.Sys().(syscall.WaitStatus)
	if !(status.Signaled() && status.Signal() == syscall.SIGINT) && status.ExitStatus() != 130 {
		t.Fatalf("agent-secrets ended %v, saying %q; want it ended by its interrupt (SIGINT, a shell's 130)", h.cmd.ProcessState, h.out.String())
	}
}

// TestGcloudSignInEndedByASignalKillsGcloudsChild: a sign-in whose gcloud never answers, ended by
// an interrupt sent to agent-secrets alone (gcloud, in a group of its own, gets no signal sent to
// agent-secrets' group, a terminal's Ctrl-C included), ends as the interrupt ends it - by SIGINT,
// a shell's status 130 - at once, and the child that held gcloud's output is gone with it. The
// call's deadline is an hour (gcloudSignInDeadline), so only the interrupt can end it while the
// test waits: a signal path that waited behind the call would never end. The end is timed from the
// interrupt against no deadline of its own (requireCommandOnTime), so a path that waits for
// anything first fails at once.
func TestGcloudSignInEndedByASignalKillsGcloudsChild(t *testing.T) {
	// Not parallel: it holds code to an upper bound on a measured time, which the load of the package's parallel tests could push past (main.requireCommandOnTime, onTimeWithin at waits_test.go:70).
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
		t.Fatalf("the stub gcloud's child was never seen running, %s before the test binary's deadline; the helper said %q", waitMargin, helper.out.String())
	}
	meter := testwait.StartStallMeter(t)
	sent := time.Now()
	if err := helper.cmd.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatal(err)
	}
	if _, ok := testwait.Received(t, helper.waited); !ok {
		helper.stop()
		t.Fatalf("agent-secrets was still running after its interrupt, %s before the test binary's deadline; it said %q", waitMargin, helper.out.String())
	}
	requireCommandOnTime(t, meter, "agent-secrets after its interrupt, which ends it at once", sent, 0)
	helper.requireEndedByInterrupt(t)
	child.RequireGone(t)
}

// TestGcloudEndsWhenAgentSecretsIsKilled: a gcloud still running when agent-secrets ends by a
// SIGKILL, which runs none of agent-secrets' code, ends with it, and so does the child it started
// in its process group, neither left running until it ends by itself: gcloud's supervisor kills
// the group when agent-secrets is gone, and its own end sends gcloud the parent-death signal it
// started gcloud with (procgroup). Each row's stub gcloud replaces itself with a process that never
// answers (gcloudLauncher), so nothing of it watches agent-secrets, and its child runs for as long
// as the test binary (gcloudTestBinaryPid). The second and third rows' gcloud loses its
// parent-death signal at a launcher's exec, which a gcloud carrying that signal itself would
// survive: one clears it as a setuid or file-capability launcher's exec does, the other runs
// through a launcher that carries a file capability, where a run gives one (gcloudThroughCapability),
// and is skipped where it does not; the fourth runs through snap's own launcher where a snap
// install of gcloud is there, and is skipped where it is not; the fifth and sixth move into a
// process group and a session of their own, which a kill of the group alone does not reach.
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
	t.Run("a launcher with a file capability", func(t *testing.T) {
		t.Parallel()
		launcher := os.Getenv(gcloudCapabilityLauncher)
		if launcher == "" {
			t.Skipf("%s names no launcher with a file capability here", gcloudCapabilityLauncher)
		}
		if n, err := unix.Getxattr(launcher, "security.capability", make([]byte, 64)); err != nil || n == 0 {
			t.Fatalf("%s names %s, which carries no file capability (%d bytes, %v)", gcloudCapabilityLauncher, launcher, n, err)
		}
		requireGcloudEndsWithAgentSecrets(t, gcloudThroughCapability)
	})
	t.Run("snap's launcher", func(t *testing.T) {
		t.Parallel()
		if _, err := os.Stat(gcloudSnapLauncher); err != nil {
			t.Skipf("no snap install of gcloud here (%v)", err)
		}
		requireGcloudEndsWithAgentSecrets(t, gcloudThroughSnap)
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

// requireGcloudEndsWithAgentSecrets starts the sign-in helper with its stub gcloud going on through
// launcher (gcloudLauncher), waits until that stub and its child have both named themselves and
// run, SIGKILLs the helper, and fails t unless each is gone by the moment the waits of these tests
// give up, killing it then. The kill waits for the child too: a group kill that came before the
// child had named itself would leave nothing to look for.
func requireGcloudEndsWithAgentSecrets(t *testing.T, launcher string) {
	t.Helper()
	child := gcptest.GcloudChild{PidFile: filepath.Join(t.TempDir(), "child.pid")}
	gcloud := gcptest.GcloudChild{PidFile: filepath.Join(filepath.Dir(child.PidFile), gcloudPidName), EnvFile: child.PidFile}
	t.Cleanup(func() { child.CleanUp(t) })
	helper := startSignInHelper(t, child, gcloudSignInDeadline+"=1h", gcloudLauncher+"="+launcher)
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
		t.Fatalf("the stub gcloud (%s holds %d) and its child (%s holds %d) were never both seen running, %s before the test binary's deadline; the helper said %q", gcloud.PidFile, gcloud.Pid(), child.PidFile, child.Pid(), waitMargin, helper.out.String())
	}
	if err := helper.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	<-helper.waited
	// Where one still runs at the give-up, the stub is killed here and the child by its cleanup
	// (CleanUp), once each: a second kill would find a process still exiting from the first, whose
	// environment it may not read.
	for _, p := range []struct {
		c       gcptest.GcloudChild
		pid     int
		what    string
		killNow bool
	}{
		{gcloud, pid, "the stub gcloud", true},
		{child, childPid, "the stub gcloud's child (in gcloud's process group)", false},
	} {
		var readErr error
		gone := testwait.HeldBeforeGiveUp(t, func() bool {
			running, err := p.c.Runs(p.pid)
			readErr = err
			return err != nil || !running
		})
		if readErr != nil {
			t.Fatalf("reading %s, pid %d: %v", p.what, p.pid, readErr)
		}
		if !gone {
			if p.killNow {
				p.c.Kill(t, p.pid)
			}
			t.Fatalf("%s, pid %d, still ran after agent-secrets was killed, %s before the test binary's deadline", p.what, p.pid, waitMargin)
		}
	}
}

// TestGcloudSignInSignalledAtGcloudsStartOrEndKillsGcloudsChild: an interrupt that comes at
// either edge of a gcloud call still ends agent-secrets by SIGINT and kills gcloud's group, the
// child that holds gcloud's output among them: the moment gcloud has started, before
// agent-secrets has recorded it (childStarted), and the moment a gcloud that exited leaving that
// child has been waited for, before the child is killed (childWaited). The helper sends the
// interrupt to itself from onChildStep once the stub's child has named itself, so it lands in
// that moment on every run, whatever the machine's load.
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
