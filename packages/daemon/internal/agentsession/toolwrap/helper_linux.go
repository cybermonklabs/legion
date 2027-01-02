//go:build linux

package toolwrap

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"strconv"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

// RunHelper supervises one synchronous VCS operation and its descendants.
func RunHelper(args []string) (int, bool) {
	if len(args) == 0 || (args[0] != ModeHelper && args[0] != ModeHelperSupervisor && args[0] != ModeHelperNamespace) {
		return 0, false
	}
	if len(args) < 3 {
		return 125, true
	}
	count, err := strconv.Atoi(args[1])
	if err != nil || count < 1 || count > 2 {
		return 125, true
	}
	if args[0] != ModeHelper {
		return superviseHelper(args, count), true
	}

	// This thread becomes the helper. Never set this process attribute on the executor.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if err := unix.Prctl(unix.PR_SET_NO_NEW_PRIVS, 1, 0, 0, 0); err != nil {
		fmt.Fprintln(os.Stderr, "toolwrap: set no_new_privs:", err)
		return 126, true
	}
	if err := RequireNoCapabilities(); err != nil {
		fmt.Fprintln(os.Stderr, "toolwrap:", err)
		return 126, true
	}
	path, err := lookPath(args[2])
	if err == nil {
		err = syscall.Exec(path, args[2:], os.Environ())
	}
	fmt.Fprintln(os.Stderr, "toolwrap: exec helper:", err)
	return 127, true
}

func superviseHelper(args []string, count int) int {
	namespace := args[0] == ModeHelperNamespace
	var user *Identity
	if len(args) < 4 || json.Unmarshal([]byte(args[2]), &user) != nil || (namespace && user != nil) {
		return 125
	}
	if user != nil && user.UID != uint32(os.Geteuid()) {
		// The executor must be able to stop the selected UID. Check before launch.
		header := unix.CapUserHeader{Version: unix.LINUX_CAPABILITY_VERSION_3}
		var caps [2]unix.CapUserData
		if err := unix.Capget(&header, &caps[0]); err != nil || caps[0].Effective&(1<<unix.CAP_KILL) == 0 {
			fmt.Fprintln(os.Stderr, "toolwrap: cannot supervise a different Unix tool user without CAP_KILL")
			return 125
		}
	}
	lifetimeFD := 3 + count
	lifetime := os.NewFile(uintptr(lifetimeFD), "executor lifetime")
	defer lifetime.Close()
	var st unix.Stat_t
	if err := unix.Fstat(lifetimeFD, &st); err != nil || st.Mode&unix.S_IFMT != unix.S_IFIFO {
		fmt.Fprintln(os.Stderr, "toolwrap: missing helper lifetime pipe")
		return 125
	}
	unix.CloseOnExec(lifetimeFD)
	poll := []unix.PollFd{{Fd: int32(lifetimeFD), Events: unix.POLLIN}}
	if n, err := unix.Poll(poll, 0); err != nil || n != 0 {
		// There is no payload: a readable or hung-up pipe means the launch is cancelled.
		return 125
	}
	setup := adoptToolChildren
	if namespace {
		setup = PrepareNamespace
	}
	if err := setup(); err != nil {
		fmt.Fprintln(os.Stderr, "toolwrap:", err)
		return 125
	}
	cmd := exec.Command("/proc/self/exe", append([]string{ModeHelper, args[1]}, args[3:]...)...)
	if user != nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{
			Credential: &syscall.Credential{Uid: user.UID, Gid: user.GID, Groups: user.Groups},
		}
	}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	for i := range count {
		fd := os.NewFile(uintptr(3+i), "helper directory")
		defer fd.Close()
		cmd.ExtraFiles = append(cmd.ExtraFiles, fd)
	}
	// Namespace setup may take time. Recheck without depending on goroutine scheduling.
	if n, err := unix.Poll(poll, 0); err != nil || n != 0 {
		return 125
	}
	ownerGone := make(chan struct{})
	go func() {
		var b [1]byte
		_, _ = lifetime.Read(b[:])
		close(ownerGone)
	}()
	select {
	case <-ownerGone:
		return 125
	default:
	}
	if err := startDroppingAmbient(cmd); err != nil {
		fmt.Fprintln(os.Stderr, "toolwrap:", err)
		return 125
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	select {
	case err = <-done:
	case <-ownerGone:
		if namespace {
			// The kernel sends SIGKILL to every descendant when namespace PID 1 exits.
			return 125
		}
		_ = cmd.Process.Kill()
		<-done
		err = errors.New("executor disappeared before the helper finished")
	}
	if !namespace {
		if cleanup := reapHelperDescendants(); cleanup != nil {
			fmt.Fprintln(os.Stderr, "toolwrap:", cleanup)
			return 125
		}
	}
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() >= 0 {
		return exit.ExitCode()
	}
	fmt.Fprintln(os.Stderr, "toolwrap:", err)
	return 125
}

func reapHelperDescendants() error {
	parent := strconv.Itoa(os.Getpid())
	until := time.Now().Add(KillBound)
	for {
		if empty, err := reapedNamespace(); empty || err != nil {
			return err
		}
		// Reparenting takes place before a dying parent can be reaped. Repeat for
		// grandchildren, including processes that created a new session with setsid.
		proc, err := os.Open("/proc")
		if err != nil {
			return err
		}
		entries, err := proc.Readdirnames(-1)
		_ = proc.Close()
		if err != nil {
			return err
		}
		for _, name := range entries {
			pid, err := strconv.Atoi(name)
			if err != nil {
				continue
			}
			fields := liveProcessFields(pid)
			if fields == nil || string(fields[1]) != parent {
				continue
			}
			// Only this supervisor reaps its adopted children, so a direct child's
			// PID cannot be reused between this read and the signal.
			if err := unix.Kill(pid, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
				return err
			}
		}
		if time.Now().After(until) {
			return errors.New("helper descendant exit was not confirmed")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
