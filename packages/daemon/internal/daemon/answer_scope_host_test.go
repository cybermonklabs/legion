//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

const answerScopeBinary = "answer-scope.test"

// The hosted proof uses the test binary as a driver and as its memory-hungry child. Its
// subcommands run before TestMain, so they do not get the tests' process or database fixtures.
func init() {
	if filepath.Base(os.Args[0]) != answerScopeBinary || len(os.Args) < 2 {
		return
	}
	var err error
	switch os.Args[1] {
	case "scope-leg2", "scope-leg3":
		err = runAnswerScopeLeg(os.Args[1])
	case "touch-memory":
		err = touchAnswerScopeMemory()
	default:
		return
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", os.Args[1], err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runAnswerScopeLeg(leg string) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	start, why := probeAnswerMemory(ctx, os.LookupEnv)
	if why != "" {
		return fmt.Errorf("probe: %s", why)
	}
	if leg == "scope-leg2" {
		return checkAnswerScopeIO(ctx, start)
	}
	return checkAnswerScopeOOM(ctx, start)
}

// As in readOwnMemoryMax, the shell uses builtins so /proc/self is the process in the scope.
const answerScopeIO = `while IFS=: read -r id controllers group <&3; do
    if [ "$id" = 0 ] && [ -z "$controllers" ]; then
        for key in memory.max memory.swap.max; do
            IFS= read -r limit < "/sys/fs/cgroup${group%/}/$key" || exit 1
            printf '%s=%s\n' "$key" "$limit"
        done
        IFS= read -r line || exit 1
        printf 'stdin=%s\n' "$line"
        exit 7
    fi
done 3< /proc/self/cgroup
printf '%s\n' 'no unified cgroup in /proc/self/cgroup' >&2
exit 1`

func checkAnswerScopeIO(ctx context.Context, start procgroup.Starter) error {
	const line = "answer scope stdin"
	cmd := exec.CommandContext(ctx, "/bin/sh", "-c", answerScopeIO)
	procgroup.Configure(cmd)
	var out bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(line+"\n"), &out, os.Stderr
	err := procgroup.Run(cmd, start)
	for value := range strings.SplitSeq(strings.TrimSuffix(out.String(), "\n"), "\n") {
		fmt.Printf("scope-leg2: %s\n", value)
	}
	status := cmd.ProcessState.ExitCode()
	fmt.Printf("scope-leg2: exit status %d\n", status)
	var exit *exec.ExitError
	if !errors.As(err, &exit) || status != 7 {
		return fmt.Errorf("stand-in = %v; want exit status 7", err)
	}
	const want = "memory.max=2147483648\nmemory.swap.max=0\nstdin=" + line + "\n"
	if out.String() != want {
		return fmt.Errorf("stand-in stdout = %q; want %q", out.String(), want)
	}
	return nil
}

const answerScopeStepMiB = 256

func checkAnswerScopeOOM(ctx context.Context, start procgroup.Starter) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	cmd := exec.CommandContext(ctx, executable, "touch-memory")
	killedByContext := procgroup.Configure(cmd)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, os.Stderr
	err = procgroup.Run(cmd, start)
	lastMiB := 0
	if out.Len() != 0 {
		for progress := range strings.SplitSeq(strings.TrimSuffix(out.String(), "\n"), "\n") {
			fmt.Printf("scope-leg3: %s\n", progress)
			lastMiB += answerScopeStepMiB
			if progress != fmt.Sprintf("touched %d MiB", lastMiB) {
				return fmt.Errorf("unexpected memory progress at %d MiB: %q", lastMiB, progress)
			}
		}
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return fmt.Errorf("memory stand-in = %v; want SIGKILL", err)
	}
	status := exit.Sys().(syscall.WaitStatus)
	fmt.Printf("scope-leg3: signal %d\n", status.Signal())
	if !status.Signaled() || status.Signal() != syscall.SIGKILL || killedByContext() {
		return fmt.Errorf("memory stand-in = %v; want SIGKILL not sent by the driver's timeout", err)
	}
	if lastMiB == 0 || lastMiB >= 2048 {
		return fmt.Errorf("last completed step = %d MiB; want progress below 2048 MiB", lastMiB)
	}
	fmt.Println("scope-leg3: driver survived")
	next := exec.CommandContext(ctx, "/bin/sh", "-c", "exit 0")
	procgroup.Configure(next)
	next.Stderr = os.Stderr
	if err := procgroup.Run(next, start); err != nil {
		return fmt.Errorf("recovery stand-in: %w", err)
	}
	fmt.Println("scope-leg3: recovery exit status 0")
	return nil
}

func touchAnswerScopeMemory() error {
	page := os.Getpagesize()
	for mib := answerScopeStepMiB; mib <= 3*1024; mib += answerScopeStepMiB {
		// Leave each anonymous mapping in place until the process exits, so each step adds
		// resident memory instead of recycling the previous step's pages.
		chunk, err := syscall.Mmap(-1, 0, answerScopeStepMiB<<20, syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_PRIVATE|syscall.MAP_ANON)
		if err != nil {
			return fmt.Errorf("map memory for step %d MiB: %w", mib, err)
		}
		for offset := 0; offset < len(chunk); offset += page {
			chunk[offset] = 1
		}
		if _, err := fmt.Printf("touched %d MiB\n", mib); err != nil {
			return err
		}
		// The write is unbuffered; pipes have no file data to sync.
		if err := os.Stdout.Sync(); err != nil && !errors.Is(err, syscall.EINVAL) {
			return err
		}
	}
	return nil
}
