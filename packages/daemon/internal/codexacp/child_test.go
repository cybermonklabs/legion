package codexacp

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testlog"
)

type recordedChild struct {
	Updates []Update `json:"updates"`
	Thread  []string `json:"thread"`

	wakes  *Wakes
	lines  *testlog.Buffer
	thread string
}

func childOf(t *testing.T, name string) *recordedChild {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "children-0.171.0.json"))
	if err != nil {
		t.Fatal(err)
	}
	var cases map[string]*recordedChild
	if err := json.Unmarshal(data, &cases); err != nil {
		t.Fatal(err)
	}
	child := cases[name]
	var started struct {
		Update subagentCall `json:"update"`
	}
	if err := json.Unmarshal(child.Updates[0].Raw, &started); err != nil {
		t.Fatal(err)
	}
	sessions := t.TempDir()
	day := filepath.Join(sessions, "2026", "12", "27")
	if err := os.MkdirAll(day, 0o700); err != nil {
		t.Fatal(err)
	}
	child.thread = filepath.Join(day, "rollout-2026-12-27T09-09-57-"+started.Update.RawInput.AgentThreadID+".jsonl")
	child.lines = &testlog.Buffer{}
	child.wakes = New(slog.New(slog.NewJSONHandler(child.lines, &slog.HandlerOptions{Level: slog.LevelDebug})), sessions)
	return child
}

func (c *recordedChild) writes(t *testing.T, lines ...string) {
	t.Helper()
	appendTo(t, c.thread, strings.Join(lines, "\n")+"\n")
}

func (c *recordedChild) requireRunning(t *testing.T, want bool) {
	t.Helper()
	if got := slices.Contains(c.wakes.Running(), "subagent"); got != want {
		t.Fatalf("a running child is reported %v, want %v\n%s", got, want, c.lines)
	}
}

func TestAChildThatWorksAgainWakesOnceForEachAnswer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := childOf(t, "follow-up")
		c.wakes.Update(c.Updates[0])
		c.requireRunning(t, true)
		c.writes(t, c.Thread[:3]...)
		c.wakes.Update(c.Updates[1])
		requireSays(t, requireDue(t, c.wakes), "/root/one ended: completed")
		c.requireRunning(t, false)

		c.wakes.TurnStarted()
		c.wakes.Update(c.Updates[2])
		c.writes(t, c.Thread[3])
		c.wakes.TurnEnded()
		requireNothingDue(t, c.wakes)
		c.requireRunning(t, true)
		c.wakes.Update(c.Updates[3])
		c.writes(t, c.Thread[4:]...)
		requireSays(t, requireDue(t, c.wakes), "/root/one ended: completed")
		requireNothingDue(t, c.wakes)
		time.Sleep(childStartGrace)
		c.requireRunning(t, false)
	})
}

func TestAChildWhoseModelFailedWakesAlthoughCodexReportsNoEnd(t *testing.T) {
	t.Parallel()
	c := childOf(t, "model-error")
	c.wakes.Update(c.Updates[0])
	requireNothingDue(t, c.wakes)
	c.writes(t, c.Thread[0])
	requireNothingDue(t, c.wakes)
	c.requireRunning(t, true)
	c.writes(t, c.Thread[1:]...)
	requireSays(t, requireDue(t, c.wakes), "/root/one ended: no answer", "wait_agent")
	requireNothingDue(t, c.wakes)
	c.requireRunning(t, false)
}

func TestAForkedChildsCopyOfItsParentsTurnsIsNoWorkOfTheChild(t *testing.T) {
	t.Parallel()
	c := childOf(t, "forked")
	c.wakes.Update(c.Updates[0])
	own := slices.IndexFunc(c.Thread, func(line string) bool { return strings.Contains(line, "turn_aborted") }) + 1
	c.writes(t, c.Thread[:own]...)
	requireNothingDue(t, c.wakes)
	c.requireRunning(t, true)
	c.writes(t, c.Thread[own:]...)
	if text := requireDue(t, c.wakes); strings.Count(text, "/root/forked_1") != 1 {
		t.Fatalf("one turn of the child wakes Codex with %q", text)
	}
	c.wakes.Update(c.Updates[1])
	requireNothingDue(t, c.wakes)
}

func TestAnInterruptedChildLeavesNothingToCollect(t *testing.T) {
	t.Parallel()
	c := childOf(t, "model-error")
	c.wakes.Update(c.Updates[0])
	c.writes(t, c.Thread[0], strings.Replace(c.Thread[1], `"task_complete"`, `"turn_aborted"`, 1))
	requireNothingDue(t, c.wakes)
	c.requireRunning(t, false)
}

func TestAMessageToAnIdleChildCountsAsWorkOnlyUntilAStartWouldShow(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := childOf(t, "follow-up")
		c.wakes.Update(c.Updates[0])
		c.writes(t, c.Thread[:3]...)
		requireDue(t, c.wakes)
		c.wakes.Update(c.Updates[2])
		c.requireRunning(t, true)
		time.Sleep(childStartGrace)
		c.requireRunning(t, false)
		requireNothingDue(t, c.wakes)
	})
}

func TestANewTaskKeepsAChildRunningAlthoughItsLastTurnIsReadLater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := childOf(t, "follow-up")
		c.wakes.Update(c.Updates[0])
		c.wakes.TurnStarted()
		c.wakes.Update(c.Updates[2])
		c.writes(t, c.Thread[:3]...)
		c.requireRunning(t, true)
		c.writes(t, c.Thread[3])
		time.Sleep(childStartGrace)
		c.requireRunning(t, true)
		c.writes(t, c.Thread[4:]...)
		c.requireRunning(t, false)
	})
}

func TestTheEndThatTheModelWasGivenIsDroppedOnceForEachAnswer(t *testing.T) {
	t.Parallel()
	c := childOf(t, "follow-up")
	c.wakes.Update(c.Updates[0])
	c.wakes.TurnStarted()
	c.writes(t, c.Thread...)
	c.wakes.Given("/root/one")
	c.wakes.TurnEnded()
	if text := requireDue(t, c.wakes); strings.Count(text, "/root/one") != 1 {
		t.Fatalf("one of two answers was given, and the wake says %q", text)
	}
	requireNothingDue(t, c.wakes)
}

func TestAnUnreadableChildThreadIsReportedOnceAndItsUpdatesStillCount(t *testing.T) {
	t.Parallel()
	c := childOf(t, "follow-up")
	if err := os.Mkdir(c.thread, 0o700); err != nil {
		t.Fatal(err)
	}
	c.wakes.Update(c.Updates[0])
	requireNothingDue(t, c.wakes)
	requireNothingDue(t, c.wakes)
	if found := wakeLogLines(t, c.lines, "WARN", "/root/one"); len(found) != 1 {
		t.Errorf("the unreadable thread is reported %d times:\n%s", len(found), c.lines)
	}
	c.wakes.Update(c.Updates[1])
	requireSays(t, requireDue(t, c.wakes), "/root/one ended: completed")
	c.requireRunning(t, false)
	if err := os.Remove(c.thread); err != nil {
		t.Fatal(err)
	}
	c.writes(t, c.Thread...)
	requireSays(t, requireDue(t, c.wakes), "/root/one ended: completed")
}

func TestUptakeTakesOrdinaryMailOfAChildForNoAnswer(t *testing.T) {
	t.Parallel()
	given, transcript, _ := uptakeFixture(t)
	answers := recorded(t, "rollout-0.171.0-child-given.jsonl")
	appendTo(t, transcript, strings.ReplaceAll(answers, "Message Type: FINAL_ANSWER", "Message Type: MESSAGE"))
	wantGiven(t, given)
	appendTo(t, transcript, answers)
	wantGiven(t, given, "/root/child_a", "/root/child_b")
}

func TestAChildOfAnEarlierLaunchWakesAtItsNextEnd(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		time.Sleep(time.Until(time.Date(2026, 12, 27, 9, 58, 43, 0, time.UTC)))
		c := childOf(t, "restart")
		c.writes(t, c.Thread[:2]...)
		c.wakes.Update(c.Updates[0])
		c.requireRunning(t, true)
		requireNothingDue(t, c.wakes)
		c.writes(t, c.Thread[2])
		time.Sleep(childStartGrace)
		c.requireRunning(t, true)
		c.writes(t, c.Thread[3])
		requireSays(t, requireDue(t, c.wakes), "/root/one ended: completed")
		c.requireRunning(t, false)
		c.wakes.Update(c.Updates[1])
		requireNothingDue(t, c.wakes)
	})
}

func TestEachAnswerTheModelGotDropsItsOwnEnd(t *testing.T) {
	t.Parallel()
	c := childOf(t, "follow-up")
	c.wakes.Update(c.Updates[0])
	c.writes(t, c.Thread[:3]...)
	requireSays(t, requireDue(t, c.wakes), "/root/one ended: completed")
	c.wakes.TurnStarted()
	c.wakes.Update(c.Updates[2])
	c.writes(t, c.Thread[3:]...)
	c.wakes.Given("/root/one")
	c.wakes.TurnEnded()
	requireSays(t, requireDue(t, c.wakes), "/root/one ended: completed")
	requireNothingDue(t, c.wakes)
}

//nolint:paralleltest // It starts a process, which while it is being started shares each launch lock that a test beside it has open.
func TestAChildOfADeadCodexEndsWithIt(t *testing.T) {
	c := childOf(t, "follow-up")
	adapter := exec.CommandContext(t.Context(), "/bin/sh", "-c", "sleep 60 & echo $!; read -r line")
	hold, err := adapter.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	said, err := adapter.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := adapter.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = hold.Close(), adapter.Wait() })
	var codex int
	if _, err := fmt.Fscan(said, &codex); err != nil {
		t.Fatal(err)
	}
	c.wakes.Watch(adapter.Process.Pid)
	c.wakes.Update(c.Updates[0])
	c.wakes.Update(recordedUpdate(t, "command-spawned"))
	c.writes(t, c.Thread[0])
	done := childOf(t, "model-error")
	done.wakes = c.wakes
	c.wakes.sessions = filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(c.thread))))
	done.thread = filepath.Join(filepath.Dir(c.thread), filepath.Base(done.thread))
	done.wakes.Update(editedUpdate(t, done.Updates[0], func(update map[string]any) { rawInputOf(t, update)["agentPath"] = "/root/done" }))
	done.writes(t, done.Thread...)
	requireSays(t, requireDue(t, c.wakes), "/root/done ended: no answer")
	c.requireRunning(t, true)
	if err := syscall.Kill(codex, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); slices.Contains(c.wakes.Running(), "subagent"); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("a subagent of a Codex that is gone runs for ever")
		}
	}
	c.wakes.Update(editedUpdate(t, recordedUpdate(t, "command-completed"), func(update map[string]any) { update["state"] = "failed" }))
	text := requireDue(t, c.wakes)
	requireSays(t, text, "/root/one ended: "+lostWithCodex, "echo finished-6\" ended: "+lostWithCodex)
	requireSaysNothingOf(t, text, "wait_agent", "write_stdin", "/root/done")
	requireNothingDue(t, c.wakes)
}

func TestASubagentWithoutAFileIsReportedOnceAndFoundLater(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		c := childOf(t, "model-error")
		c.wakes.Update(c.Updates[0])
		requireNothingDue(t, c.wakes)
		if found := wakeLogLines(t, c.lines, "WARN"); len(found) != 0 {
			t.Errorf("a subagent that just started is reported: %q", found)
		}
		time.Sleep(childFileGrace + time.Second)
		requireNothingDue(t, c.wakes)
		requireNothingDue(t, c.wakes)
		if found := wakeLogLines(t, c.lines, "WARN", "/root/one"); len(found) != 1 {
			t.Errorf("the missing file is reported %d times", len(found))
		}
		c.writes(t, c.Thread...)
		requireSays(t, requireDue(t, c.wakes), "/root/one ended: no answer")
	})
}

func TestAChildIsNotLostWhereItsCodexCannotBeRead(t *testing.T) {
	t.Parallel()
	for name, adapter := range map[string]int{"no adapter is watched": 0, "the adapter is gone": 1 << 30} {
		c := childOf(t, "follow-up")
		c.wakes.Watch(adapter)
		c.wakes.Update(c.Updates[0])
		c.wakes.children[0].codex = []int{1 << 30}
		c.requireRunning(t, true)
		if text, due := c.wakes.Due(); due {
			t.Errorf("%s: a child was lost: %q", name, text)
		}
	}
}
