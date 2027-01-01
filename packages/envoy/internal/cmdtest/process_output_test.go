package cmdtest

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestProcessOutputSnapshotSignalsWritesAndExit(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("sh", "-c", `read line; printf '%s' "$line"; read line || :`)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close() })
	p := Start(t, "the child waiting for input", cmd)
	output, changed := p.Output.Snapshot()
	if output != "" {
		t.Fatalf("child had output before its input: %q", output)
	}
	if _, err := input.Write([]byte("ready\n")); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the child to write its partial line", changed)
	output, changed = p.Output.Snapshot()
	if output != "ready" {
		t.Fatalf("child output = %q, want ready", output)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the silent exit to wake the output observer", changed)
	select {
	case <-p.Exited:
	default:
		t.Fatal("the output observer woke without a write or an exit")
	}
}

const refusesToExitEnv = "CMDTEST_REFUSES_TO_EXIT"

func TestAWaitForAnExitThatDoesNotComePrintsTheEndOfTheOutputAndTheStacks(t *testing.T) {
	t.Parallel()
	const run = "^TestAWaitForAnExitThatDoesNotComePrintsTheEndOfTheOutputAndTheStacks$"
	switch os.Getenv(refusesToExitEnv) {
	case "process":
		signal.Ignore(syscall.SIGTERM)
		fmt.Printf("the first line\n%s", strings.Repeat("a line between them\n", giveUpLimit/len("a line between them\n")))
		refuseToExit()
	case "wait":
		ctx, pastDeadline := context.WithCancel(context.Background())
		cmd := exec.CommandContext(ctx, os.Args[0], "-test.run="+run)
		cmd.Env = append(os.Environ(), refusesToExitEnv+"=process")
		p := Start(t, "the process", cmd)
		if cmd.Cancel != nil {
			t.Fatal("a started command is killed at its deadline, before WaitExit can read its stacks")
		}
		p.WaitForOutput(t, "the last line")
		p.Terminate(t)
		pastDeadline()
		p.WaitExit(dueNow{t}, "SIGTERM")
	default:
		stdout, stderr, err := testwait.RunChild(t, os.Args[0], time.Minute, run, "TEST_TOTAL_SHARDS=", refusesToExitEnv+"=wait")
		if err == nil {
			t.Fatalf("the wait for an exit that does not come passed:\n%s", stdout)
		}
		for _, want := range []string{"gave up waiting for the process to exit after SIGTERM", "the last line", "cmdtest.refuseToExit", "(exit status 2)"} {
			if !strings.Contains(stdout, want) {
				t.Errorf("the wait that gave up does not print %q:\n%s\nstderr:\n%s", want, stdout, stderr)
			}
		}
		if strings.Contains(stdout, "the first line") {
			t.Errorf("the wait that gave up prints the start of the output, so a longer output would lose its end:\n%s", stdout)
		}
	}
}

func refuseToExit() {
	fmt.Println("the last line")
	time.Sleep(time.Hour)
}

type dueNow struct{ *testing.T }

func (d dueNow) Deadline() (time.Time, bool) { return testwait.DeadlineGivingUpAt(time.Now()), true }
