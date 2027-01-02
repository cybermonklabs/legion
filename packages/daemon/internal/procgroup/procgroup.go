package procgroup

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/programbound"
)

const WaitDelay = time.Second

var WaitDelayBound = WaitDelay

var StopGraceBound = StopGrace

func init() {
	programbound.Register(&WaitDelayBound, &StopGraceBound)
}

func WaitDelayNow() time.Duration { return programbound.Of(&WaitDelayBound) }

func StopGraceNow() time.Duration { return programbound.Of(&StopGraceBound) }

const StopGrace = time.Second

const stopPoll = 20 * time.Millisecond

func Configure(cmd *exec.Cmd) (killed func() bool) {
	return ConfigureOn(cmd, time.Now)
}

func ConfigureOn(cmd *exec.Cmd, now func() time.Time) (killed func() bool) {
	return configure(cmd, now, time.Sleep)
}

func configure(cmd *exec.Cmd, now func() time.Time, sleep func(time.Duration)) (killed func() bool) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		exited := leaderExited(cmd.Process.Pid)
		group := -cmd.Process.Pid
		err := syscall.Kill(group, syscall.SIGTERM)
		if f := fault.ProcKillError(err); f != nil && f.Class == fault.Gone {
			return os.ErrProcessDone
		}
		if groupOutlivedGrace(group, now, sleep) {
			_ = syscall.Kill(group, syscall.SIGKILL)
		}
		if exited {
			return os.ErrProcessDone
		}
		return err
	}
	cmd.WaitDelay = WaitDelayNow()
	return KilledByContext(cmd)
}

func groupOutlivedGrace(group int, now func() time.Time, sleep func(time.Duration)) bool {
	for deadline := now().Add(StopGraceNow()); ; sleep(stopPoll) {
		if f := fault.ProcKillError(syscall.Kill(group, 0)); f != nil && f.Class == fault.Gone {
			return false
		}
		if !now().Before(deadline) {
			return true
		}
	}
}

func KilledByContext(cmd *exec.Cmd) (killed func() bool) {
	var ended atomic.Bool
	cancel := cmd.Cancel
	cmd.Cancel = func() error {
		err := cancel()
		ended.Store(!errors.Is(err, os.ErrProcessDone))
		return err
	}
	return ended.Load
}

func Err(err error) error {
	if err == nil || Ended(err).Exited != nil || errors.Is(err, exec.ErrWaitDelay) {
		return nil
	}
	return err
}

type Ending struct {
	Exited *exec.ExitError
	Signal string
}

func (e Ending) String() string {
	if e.Exited != nil {
		return fmt.Sprintf("exit %d", e.Exited.ExitCode())
	}
	return e.Signal
}

func (e Ending) Ran() bool {
	return e.Exited != nil || e.Signal != ""
}

func (e Ending) ExitedWith(code int) bool {
	return e.Exited != nil && e.Exited.ExitCode() == code
}

func Ended(err error) Ending {
	var ended *exec.ExitError
	if !errors.As(err, &ended) || ended.ProcessState == nil {
		return Ending{}
	}
	if ended.Exited() {
		return Ending{Exited: ended}
	}
	return Ending{Signal: ended.String()}
}

func ExitStatus(state *os.ProcessState) int {
	if state == nil {
		return -1
	}
	if status, ok := state.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		return 128 + int(status.Signal())
	}
	return state.ExitCode()
}

func Said(err error, output string) error {
	if trimmed := strings.TrimSpace(output); trimmed != "" && Ended(err).Signal != "" {
		return fmt.Errorf("%w\n%s", err, trimmed)
	}
	return err
}

type Starter func(cmd *exec.Cmd) (done func(), err error)

func NoReaper(cmd *exec.Cmd) (func(), error) {
	return func() {}, cmd.Start()
}

func Run(cmd *exec.Cmd, start Starter) error {
	if start == nil {
		panic("procgroup.Run: no Starter for " + cmd.Path + "; pass NoReaper outside a process that reaps")
	}
	done, err := start(cmd)
	if err != nil {
		return err
	}
	defer done()
	return cmd.Wait()
}

const freshTries = 3

const groupRefusal = "EPERM starting a child with Setpgid, from its new group or from exec; gVisor returns it for the group when a nested PID namespace made a process group with the child's number in a session led from the child's PID namespace (sessions.go, createSession and CreateProcessGroup), and a fresh child has a new number"

const (
	retrySuffix     = "refused on attempt %d of %d; starting a fresh child"
	exhaustedSuffix = "refused on attempt %d of %d, each from a fresh child"
)

// StartFresh builds a command and starts it with start. On Linux, when the start fails with EPERM and
// the command's SysProcAttr is exactly {Setpgid: true}, it builds and starts a fresh command, up to 3
// attempts in all, and passes retrying each refusal that leads to another attempt. A successful
// start or a failure outside that retry rule returns that attempt's command, done callback and
// error immediately. Other platforms make one attempt. If all three attempts meet the retry rule,
// the returned error wraps the last refusal.
func StartFresh(build func() *exec.Cmd, start Starter, retrying func(error)) (*exec.Cmd, func(), error) {
	for try := 1; ; try++ {
		cmd := build()
		done, err := start(cmd)
		if err == nil || !errors.Is(err, syscall.EPERM) || !onlyGroupRefuses(cmd.SysProcAttr) {
			return cmd, done, err
		}
		if try == freshTries {
			return cmd, done, fmt.Errorf("%w: %s; "+exhaustedSuffix, err, groupRefusal, try, freshTries)
		}
		retrying(fmt.Errorf("%w: %s; "+retrySuffix, err, groupRefusal, try, freshTries))
	}
}
