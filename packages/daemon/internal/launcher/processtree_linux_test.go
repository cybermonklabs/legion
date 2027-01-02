//go:build linux

package launcher

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/agentrun/journal"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const scratchBoot = 1700000000

type scratchProc struct {
	t    *testing.T
	root string
}

func newScratchProc(t *testing.T) scratchProc {
	t.Helper()
	p := scratchProc{t: t, root: t.TempDir()}
	p.write("stat", fmt.Sprintf("cpu  1 2 3 4\nbtime %d\nprocesses 7\n", scratchBoot))
	return p
}

func (p scratchProc) write(name, text string) {
	p.t.Helper()
	file := filepath.Join(p.root, name)
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		p.t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte(text), 0o600); err != nil {
		p.t.Fatal(err)
	}
}

func (p scratchProc) process(pid, parent int, comm, rest string, command, environment []string) {
	p.t.Helper()
	list := func(words []string) string {
		if len(words) == 0 {
			return ""
		}
		return strings.Join(words, "\x00") + "\x00"
	}
	directory := strconv.Itoa(pid)
	p.write(filepath.Join(directory, "stat"), fmt.Sprintf("%d (%s) S %d 1 1 0 -1 4194560 10 20 30 40 %s\n", pid, comm, parent, rest))
	p.write(filepath.Join(directory, "cmdline"), list(command))
	p.write(filepath.Join(directory, "environ"), list(environment))
}

func TestTheProcessTreeHasTheAgentFirstAndThenEachLevelUnderIt(t *testing.T) {
	t.Parallel()
	p := newScratchProc(t)
	p.process(1, 0, "launcher", "0 0 0 0 20 0 1 0 1", []string{"launcher"}, nil)
	p.process(40, 1, "claude", "100 50 900 900 20 0 1 0 200 5 5", []string{"claude", "--model", "opus"}, []string{"PATH=/bin"})
	p.process(52, 40, "sh", "0 0 0 0 20 0 1 0 1000", []string{"sh", "-c", "sleep 9\n  && make"}, []string{"PI_TOOL_CALL_ID=toolu_1", "PATH=/bin"})
	p.process(45, 40, "a) S 1 (b", "0 3 0 0 20 0 1 0 250", nil, nil)
	p.process(41, 52, "sleep", "0 0 0 0 20 0 1 0 1100", []string{"sleep", "9"}, []string{"PI_TOOL_CALL_ID=toolu_1"})
	p.process(60, 1, "other", "0 0 0 0 20 0 1 0 300", []string{"other"}, nil)
	p.process(61, 60, "child", "0 0 0 0 20 0 1 0 300", []string{"child"}, nil)
	p.write("70/cmdline", "gone before its stat was read\x00")
	p.write("self/stat", "no process")

	since := func(ticks int64) time.Time {
		return time.Unix(scratchBoot, 0).Add(time.Duration(ticks) * 10 * time.Millisecond).UTC()
	}
	want := journal.ProcessTree{Processes: []journal.Process{
		{PID: 40, Parent: 1, Command: "claude --model opus", Since: since(200), State: "S", CPU: 1500 * time.Millisecond},
		{PID: 45, Parent: 40, Command: "[a) S 1 (b]", Since: since(250), State: "S", CPU: 30 * time.Millisecond},
		{PID: 52, Parent: 40, Command: "sh -c sleep 9 && make", Since: since(1000), State: "S", Call: "toolu_1"},
		{PID: 41, Parent: 52, Command: "sleep 9", Since: since(1100), State: "S", Call: "toolu_1"},
	}}
	if got, err := processTree(p.root, 40); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("the tree is\n%+v (%v), want\n%+v", got, err, want)
	}
}

func TestACommandInTheProcessTreeIsShortAndHasNoCredentialsOfAURL(t *testing.T) {
	t.Parallel()
	p := newScratchProc(t)
	p.process(40, 1, "psql", "0 0 0 0 20 0 1 0 200", []string{"psql", "postgres://user:hunter2@db/legion", strings.Repeat("x", 600)}, nil)
	got, err := processTree(p.root, 40)
	if err != nil || len(got.Processes) != 1 {
		t.Fatalf("the tree is %+v (%v), want one process", got, err)
	}
	command := got.Processes[0].Command
	if strings.Contains(command, "hunter2") || !strings.HasPrefix(command, "psql postgres://") || utf8.RuneCountInString(command) != 512 {
		t.Errorf("the command is %q, want its first 512 characters without the credentials", command)
	}
}

func TestALargeProcessTreeSaysHowManyProcessesItLeavesOut(t *testing.T) {
	t.Parallel()
	p := newScratchProc(t)
	p.process(40, 1, "claude", "0 0 0 0 20 0 1 0 200", []string{"claude"}, nil)
	for pid := 100; pid < 220; pid++ {
		p.process(pid, 40, "sleep", "0 0 0 0 20 0 1 0 200", []string{"sleep"}, nil)
	}
	got, err := processTree(p.root, 40)
	if err != nil || len(got.Processes) != 100 || got.More != 21 || got.Processes[0].PID != 40 {
		t.Errorf("the tree has %d processes and %d more (%v), want the agent, 99 others and 21 more", len(got.Processes), got.More, err)
	}
}

func TestAProcessTreeWithoutTheAgentOrTheBootTimeIsAnError(t *testing.T) {
	t.Parallel()
	p := newScratchProc(t)
	p.process(41, 40, "sleep", "0 0 0 0 20 0 1 0 200", []string{"sleep"}, nil)
	if got, err := processTree(p.root, 40); err == nil || !strings.Contains(err.Error(), "40") {
		t.Errorf("without the agent the tree is %+v (%v), want an error that names 40", got, err)
	}
	p.write("stat", "cpu  1 2 3 4\n")
	if got, err := processTree(p.root, 41); err == nil || !strings.Contains(err.Error(), "btime") {
		t.Errorf("without a boot time the tree is %+v (%v), want an error that names btime", got, err)
	}
}

func TestTheProcessTreeOfAProgramThatRuns(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("/bin/sh", "-c", "sleep 300 & wait")
	cmd.Env = append(os.Environ(), "PI_TOOL_CALL_ID=toolu_1")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		_ = cmd.Wait()
	}()
	tree := testwait.Until(t, "the shell and its sleep in the tree", func() (journal.ProcessTree, bool) {
		got, err := processTree("/proc", cmd.Process.Pid)
		if err != nil {
			t.Fatal(err)
		}
		return got, len(got.Processes) == 2 && strings.HasPrefix(got.Processes[1].Command, "sleep")
	})
	for i, want := range []journal.Process{
		{PID: cmd.Process.Pid, Parent: os.Getpid(), Command: "/bin/sh -c sleep 300 & wait"},
		{PID: tree.Processes[1].PID, Parent: cmd.Process.Pid, Command: "sleep 300"},
	} {
		got := tree.Processes[i]
		if got.PID != want.PID || got.Parent != want.Parent || got.Command != want.Command || got.Call != "toolu_1" || got.State == "" {
			t.Errorf("process %d is %+v, want %+v of the call toolu_1", i, got, want)
		}
		if age := time.Since(got.Since); age < -5*time.Second || age > 5*time.Minute {
			t.Errorf("process %d started at %s, which is %s ago", i, got.Since, age)
		}
	}
}
