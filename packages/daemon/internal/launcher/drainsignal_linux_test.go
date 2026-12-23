//go:build linux && (amd64 || arm64)

package launcher

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const drainSignalHelperEnv = "LEGION_DRAIN_SIGNAL_HELPER"

func init() {
	helperChildVariables = append(helperChildVariables, drainSignalHelperEnv)
}

func TestActorDrainIgnoresSIGTERMFromInside(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"unfiltered", "actor"} {
		t.Run(mode, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(testwait.Context(t), 10*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, os.Args[0], reentry(t, "TestDrainSignalHelper")...)
			cmd.Env = append(os.Environ(), drainSignalHelperEnv+"="+mode)
			cmd.SysProcAttr = &syscall.SysProcAttr{
				Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID,
				UidMappings: []syscall.SysProcIDMap{{HostID: os.Getuid(), Size: 1}},
				GidMappings: []syscall.SysProcIDMap{{HostID: os.Getgid(), Size: 1}},
			}
			cmd.Stderr = os.Stderr
			out, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				if errors.Is(err, syscall.EPERM) && os.Getenv("LEGION_TEST_FREEZER_CGROUP") == "" {
					t.Skipf("test runner does not permit a private PID namespace: %v", err)
				}
				t.Fatal(err)
			}
			lines := bufio.NewScanner(out)
			got := func() string {
				if lines.Scan() {
					return lines.Text()
				}
				return ""
			}
			if first := got(); first != "ready" {
				cancel()
				_ = cmd.Wait()
				t.Fatalf("helper did not arm the handler: %q", first)
			}
			inside := got()
			if mode == "unfiltered" {
				err := cmd.Wait()
				if inside != "inside acted" || err == nil || cmd.ProcessState.ExitCode() != 3 {
					t.Fatalf("unfiltered control did not exit on its own SIGTERM: line=%q exit=%v", inside, err)
				}
				return
			}
			if inside != "inside ignored" {
				cancel()
				_ = cmd.Wait()
				t.Fatalf("actor did not ignore internal SIGTERM: %q", inside)
			}
			sent := cmd.Process.Signal(syscall.SIGTERM)
			outside := got()
			if err := cmd.Wait(); sent != nil || err != nil || outside != "outside acted" {
				t.Fatalf("host SIGTERM not reported: send=%v line=%q exit=%v", sent, outside, err)
			}
		})
	}
}

func TestDrainSignalHelper(t *testing.T) {
	mode := os.Getenv(drainSignalHelperEnv)
	if mode == "" {
		return
	}
	signals := make(chan os.Signal, 1)
	notice := make(chan struct{}, 1)
	if mode == "unfiltered" {
		signal.Notify(signals, syscall.SIGTERM)
		defer signal.Stop(signals)
		go func() { <-signals; notice <- struct{}{} }()
	} else {
		stop, err := watchActorDrain(func() { notice <- struct{}{} })
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
	}
	fmt.Println("ready")
	if err := exec.Command("sh", "-c", "kill -TERM 1").Run(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-notice:
		fmt.Println("inside acted")
		os.Exit(3)
	case <-time.After(250 * time.Millisecond):
		fmt.Println("inside ignored")
	}
	<-notice
	fmt.Println("outside acted")
}
