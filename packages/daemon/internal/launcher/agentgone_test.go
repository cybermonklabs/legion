package launcher

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestNothingOfAKilledLaunchersAgentIsAliveWhenTheNextRunnerRecovers(t *testing.T) {
	t.Parallel()
	t.Logf("%s", runAsPIDOne(t, "TestAKilledLauncherLeavesNoAgentPIDOneHelper"))
}

//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestAKilledLauncherLeavesNoAgentPIDOneHelper(t *testing.T) {
	if os.Getenv(pidOneHelperEnv) != "1" {
		return
	}
	if os.Getpid() != 1 {
		t.Fatal("the helper is not PID 1 of a namespace of its own")
	}
	dir := t.TempDir()
	conversation := filepath.Join(dir, "conversation.jsonl")
	if err := os.WriteFile(conversation, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "agent.pid")
	// A launcher of its own PID namespace, with the agent program below it. The program holds the
	// conversation open, as Claude Code does while a turn runs.
	launcher := exec.Command("/bin/sh", "-c",
		`(sh -c 'echo $$ > "$1"; exec 3>>"$2"; exec sleep 600' sh "$1" "$2" &) ; exec sleep 600`, "sh", marker, conversation)
	launcher.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWPID, Setpgid: true}
	if err := launcher.Start(); err != nil {
		t.Fatal(err)
	}
	var agent int
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		body, err := os.ReadFile(marker)
		if err != nil {
			return false
		}
		agent, err = strconv.Atoi(strings.TrimSpace(string(body)))
		return err == nil && agent > 0
	}) {
		t.Fatal("the agent program of the launcher never said which process it is")
	}
	if err := launcher.Process.Signal(syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	_ = launcher.Wait()
	// The next launcher's runner reads the conversation here. Nothing of the old agent may write
	// into it any longer, so no process of the old run may be alive at this moment.
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool { return !aProcessHolds(conversation) }) {
		t.Fatalf("a process still holds %s open after the launcher of its run was killed: the next runner would recover a conversation that is still being written", conversation)
	}
	if _, err := reapNamespace(); err != nil {
		t.Error(err)
	}
}

// aProcessHolds says whether any process of this PID namespace holds the file open.
func aProcessHolds(path string) bool {
	pids, err := procPIDs("/proc")
	if err != nil {
		return true
	}
	for _, pid := range pids {
		if pid == os.Getpid() {
			continue
		}
		entries, err := os.ReadDir(filepath.Join("/proc", strconv.Itoa(pid), "fd"))
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if held, err := os.Readlink(filepath.Join("/proc", strconv.Itoa(pid), "fd", entry.Name())); err == nil && held == path {
				return true
			}
		}
	}
	return false
}
