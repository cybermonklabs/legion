package cmdtest

import (
	"os/exec"
	"testing"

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
