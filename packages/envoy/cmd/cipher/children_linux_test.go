package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

const childSignalHelper = "AGENT_SECRETS_CHILD_SIGNAL_HELPER"

func init() {
	if pidFile := os.Getenv(childSignalHelper); pidFile != "" {
		os.Exit(runChildSignalHelper(pidFile))
	}
}

func runChildSignalHelper(pidFile string) int {
	op := filepath.Join(filepath.Dir(pidFile), "op")
	script := "#!/bin/sh\n" +
		`/bin/sh -c 'echo $$ >"` + pidFile + `"; exec sleep 3600' &` + "\n" +
		"wait\n"
	if err := testexec.WriteFile(op, []byte(script), 0o755); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	err := runChild(exec.CommandContext(context.Background(), op))
	fmt.Println("RETURNED", err)
	return 0
}

// TestASignalKillsAnyRunningChildsGroup: an interrupt that ends agent-secrets while a store's
// child runs - here an `op` stand-in, not gcloud - ends it by SIGINT and kills the child's whole
// group, the grandchild that held its output among them.
func TestASignalKillsAnyRunningChildsGroup(t *testing.T) {
	t.Parallel()
	child := gcptest.GcloudChild{PidFile: filepath.Join(t.TempDir(), "child.pid")}
	t.Cleanup(func() { child.CleanUp(t) })
	cmd := exec.Command("env", "--default-signal=INT", os.Args[0])
	cmd.Env = append(os.Environ(), childSignalHelper+"="+child.PidFile)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-waited })
	testwait.Until(t, "the stand-in's child to name its pid and run (the pid it named, 0 for none)", func() (int, bool) {
		select {
		case <-waited:
			t.Fatalf("agent-secrets ended before the stand-in's child was seen running; the helper said %q", out.String())
		default:
		}
		pid := child.Pid()
		if pid == 0 {
			return 0, false
		}
		running, err := child.Runs(pid)
		return pid, err == nil && running
	})
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "agent-secrets' end by the interrupt while the stand-in ran", waited)
	h := &signInHelper{cmd: cmd, out: &out, waited: waited}
	h.requireEndedByInterrupt(t)
	child.RequireGone(t)
}
