//go:build linux && (amd64 || arm64)

package launcher

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"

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
					skipOutsideCI(t, "test runner does not permit a private PID namespace: %v", err)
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
			for n := 1; n <= 2; n++ {
				sent := cmd.Process.Signal(syscall.SIGTERM)
				if outside := got(); sent != nil || outside != "outside acted" {
					cancel()
					_ = cmd.Wait()
					t.Fatalf("host SIGTERM %d not reported: send=%v line=%q", n, sent, outside)
				}
			}
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestActorDrainWatchConsumesEveryEvent(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(testwait.Context(t), os.Args[0], reentry(t, "TestDrainSignalHelper")...)
	cmd.Env = append(os.Environ(), drainSignalHelperEnv+"=eventfd")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("drain watcher: %v\n%s", err, output)
	}
}

func TestDrainSignalHelper(t *testing.T) {
	mode := os.Getenv(drainSignalHelperEnv)
	if mode == "" {
		return
	}
	signals := make(chan os.Signal, 1)
	notice := make(chan uint64, 1)
	if mode == "unfiltered" {
		signal.Notify(signals, syscall.SIGTERM)
		defer signal.Stop(signals)
		go func() { <-signals; notice <- 1 }()
	} else {
		stop, err := watchActorDrain(func(count uint64) { notice <- count })
		if err != nil {
			t.Fatal(err)
		}
		defer stop()
	}
	if mode == "eventfd" {
		var word [8]byte
		binary.NativeEndian.PutUint64(word[:], 1)
		for n := 1; n <= 2; n++ {
			if _, err := unix.Write(int(drainEventFD), word[:]); err != nil {
				t.Fatal(err)
			}
			select {
			case count := <-notice:
				if count != 1 {
					t.Fatalf("drain notification %d counted %d events, want 1", n, count)
				}
			case <-time.After(3 * time.Second):
				t.Fatalf("drain notification %d was not reported", n)
			}
		}
		return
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
	for range 2 {
		<-notice
		fmt.Println("outside acted")
	}
}
