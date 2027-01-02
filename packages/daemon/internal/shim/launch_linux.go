//go:build linux

package shim

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"github.com/spf13/pflag"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/launchreport"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// launchDataFile writes the framed ordinary environment to an anonymous sealed file and returns it
// reopened read-only. It never has a name, so nothing can open it for writing.
func launchDataFile(env []string) (*os.File, error) {
	body, err := shimwire.EncodeLaunchData(env)
	if err != nil {
		return nil, err
	}
	fd, err := unix.MemfdCreate("legion-launch-data", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return nil, err
	}
	writable := os.NewFile(uintptr(fd), "launch-data")
	defer writable.Close()
	if _, err := writable.Write(body); err != nil {
		return nil, err
	}
	if _, err := unix.FcntlInt(uintptr(fd), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK|unix.F_SEAL_GROW|unix.F_SEAL_WRITE|unix.F_SEAL_SEAL); err != nil {
		return nil, fmt.Errorf("seal: %w", err)
	}
	return os.OpenFile("/proc/self/fd/"+strconv.Itoa(fd), os.O_RDONLY, 0)
}

// childUserNamespace starts a process in a fresh user namespace with the same effective IDs, so a
// descendant has no authority in its parent's user namespace.
func childUserNamespace() *syscall.SysProcAttr {
	uid, gid := os.Geteuid(), os.Getegid()
	return &syscall.SysProcAttr{
		Cloneflags:                 syscall.CLONE_NEWUSER,
		UidMappings:                []syscall.SysProcIDMap{{ContainerID: uid, HostID: uid, Size: 1}},
		GidMappings:                []syscall.SysProcIDMap{{ContainerID: gid, HostID: gid, Size: 1}},
		GidMappingsEnableSetgroups: false,
	}
}

// inheritedCloseOnExec marks every descriptor above stderr close-on-exec.
func inheritedCloseOnExec() {
	entries, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return
	}
	for _, entry := range entries {
		if fd, err := strconv.Atoi(entry.Name()); err == nil && fd > 2 {
			unix.CloseOnExec(fd)
		}
	}
}

// RunLaunchSlot is the compiled slot trampoline, the hidden worker-shim subcommand
// shimwire.LaunchSlotSubcommand: --launch-entry <entry> --launch-exec <wrapper> -- <wrapped command>.
// The worker shim starts it as its direct child in the target's process group with the report
// endpoint, the read-only launch data and the release pipe on descriptors 3, 4 and 5. It waits for
// the release. Released, it runs the start script's preparation in a child user namespace with the
// ordinary environment, then executes the verified wrapper in its startup environment with only the
// report and data descriptors. At EOF on the release pipe it closes both and executes the wrapped
// command ordinarily, with the ordinary environment and no launch variable.
func RunLaunchSlot(args []string, stderr io.Writer) int {
	inheritedCloseOnExec()
	refuse := func(format string, args ...any) int {
		_, _ = fmt.Fprintf(stderr, "legion worker-shim %s: %s\n", shimwire.LaunchSlotSubcommand, fmt.Sprintf(format, args...))
		return 127
	}
	flags := pflag.NewFlagSet(shimwire.LaunchSlotSubcommand, pflag.ContinueOnError)
	flags.SetOutput(io.Discard)
	entry := flags.String(shimwire.LaunchEntryFlag, "", "")
	wrapper := flags.String(shimwire.LaunchExecFlag, "", "")
	if err := flags.Parse(args); err != nil {
		return refuse("%v", err)
	}
	argv := flags.Args()
	if flags.ArgsLenAtDash() != 0 || len(argv) == 0 || !cleanAbsolute(*entry) || !cleanAbsolute(*wrapper) {
		return refuse("want --%s <path> --%s <path> -- <command>", shimwire.LaunchEntryFlag, shimwire.LaunchExecFlag)
	}

	release := os.NewFile(launchReleaseFD, "launch-release")
	var mark [1]byte
	n, _ := io.ReadFull(release, mark[:])
	_ = release.Close()
	released := n == 1 && mark[0] == 1

	data := os.NewFile(uintptr(shimwire.LaunchDataFD), "launch-data")
	ordinary, err := shimwire.DecodeLaunchData(io.NewSectionReader(data, 0, shimwire.MaxLaunchData+8))
	if err != nil {
		return refuse("read the launch data: %v", err)
	}
	prepare, agent, shaped := shimwire.SplitAgentStart(argv, *entry)
	var report *os.File
	if released && shaped {
		report, err = launchreport.WireSlot(shimwire.LaunchReportFD)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "legion worker-shim %s: the report endpoint: %v; starting without it\n", shimwire.LaunchSlotSubcommand, err)
		}
	}
	if report == nil {
		// Both descriptors are close-on-exec since entry, so the ordinary command holds neither.
		err := syscall.Exec(argv[0], argv, ordinary)
		return refuse("execute %s: %v", argv[0], err)
	}

	if prepare != nil {
		if code := runPreparation(prepare, ordinary, stderr); code != 0 {
			return code
		}
	}
	for _, fd := range []int{shimwire.LaunchReportFD, shimwire.LaunchDataFD} {
		if _, err := unix.FcntlInt(uintptr(fd), unix.F_SETFD, 0); err != nil {
			return refuse("pass descriptor %d to %s: %v", fd, *wrapper, err)
		}
	}
	err = syscall.Exec(*wrapper, agent, keepEnv(os.Environ(), startupNames()))
	runtime.KeepAlive(report)
	runtime.KeepAlive(data)
	return refuse("execute %s: %v", *wrapper, err)
}

// runPreparation runs the start script without its final exec, in a child user namespace, with the
// ordinary environment and the trampoline's working directory, standard streams and process group.
// It returns the script's exit status, 128 plus the signal for a signalled script.
func runPreparation(prepare, ordinary []string, stderr io.Writer) int {
	cmd := exec.Command(prepare[0], prepare[1:]...)
	cmd.Env = ordinary
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = childUserNamespace()
	err := cmd.Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exitStatus(exit.ProcessState)
	}
	_, _ = fmt.Fprintf(stderr, "legion worker-shim %s: start the preparation: %v\n", shimwire.LaunchSlotSubcommand, err)
	return 127
}

// keepEnv returns the entries of env whose names are in names.
func keepEnv(env, names []string) []string {
	return slices.DeleteFunc(slices.Clone(env), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return !slices.Contains(names, name)
	})
}

// RunLaunchHelper is the hidden worker-shim subcommand shimwire.LaunchHelperSubcommand:
// -- <absolute program> [args…]. The installed wrapper starts each of its helper programs through it
// after it closes the report descriptor. It marks every inherited descriptor above stderr
// close-on-exec, restores the ordinary environment from the launch data that LEGION_LAUNCH_DATA_FD
// names with the wrapper's own non-startup values on top and every reserved name removed, and runs
// the program in a child user namespace. It forwards termination signals and returns the program's
// exit status, 128 plus the signal for a signalled program.
func RunLaunchHelper(args []string, stderr io.Writer) int {
	refuse := func(format string, args ...any) int {
		_, _ = fmt.Fprintf(stderr, "legion worker-shim %s: %s\n", shimwire.LaunchHelperSubcommand, fmt.Sprintf(format, args...))
		return 127
	}
	if len(args) < 2 || args[0] != "--" || !filepath.IsAbs(args[1]) {
		return refuse("want -- <absolute program> [args…]")
	}
	env, err := helperEnv(os.Environ())
	if err != nil {
		return refuse("%v", err)
	}
	inheritedCloseOnExec()
	cmd := exec.Command(args[1], args[2:]...)
	cmd.Env = env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.SysProcAttr = childUserNamespace()
	signals := make(chan os.Signal, 4)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP, syscall.SIGQUIT)
	defer signal.Stop(signals)
	if err := cmd.Start(); err != nil {
		return refuse("start %s: %v", args[1], err)
	}
	waited := make(chan error, 1)
	go func() { waited <- cmd.Wait() }()
	for {
		select {
		case sig := <-signals:
			_ = cmd.Process.Signal(sig)
		case err := <-waited:
			var exit *exec.ExitError
			if err == nil {
				return 0
			}
			if errors.As(err, &exit) {
				return exitStatus(exit.ProcessState)
			}
			return refuse("wait for %s: %v", args[1], err)
		}
	}
}

// helperEnv is a helper program's environment: the ordinary environment from the launch data when
// own names it, with own's values of other names on top, and without any reserved name.
func helperEnv(own []string) ([]string, error) {
	text, ok := lookupEnv(own, shimwire.LaunchDataVariable)
	if !ok {
		return shimwire.WithoutReserved(own), nil
	}
	fd, err := strconv.Atoi(text)
	if err != nil || fd < 3 || strconv.Itoa(fd) != text {
		return nil, fmt.Errorf("%s=%q is not a descriptor", shimwire.LaunchDataVariable, text)
	}
	data := os.NewFile(uintptr(fd), "launch-data")
	ordinary, err := shimwire.DecodeLaunchData(io.NewSectionReader(data, 0, shimwire.MaxLaunchData+8))
	runtime.KeepAlive(data)
	if err != nil {
		return nil, fmt.Errorf("read the launch data: %w", err)
	}
	startup := startupNames()
	for _, entry := range own {
		if name, _, _ := strings.Cut(entry, "="); !slices.Contains(startup, name) {
			ordinary = append(shimwire.WithoutEnv(ordinary, name), entry)
		}
	}
	return shimwire.WithoutReserved(ordinary), nil
}
