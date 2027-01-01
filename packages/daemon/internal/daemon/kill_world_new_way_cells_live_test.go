//go:build e2e && linux

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type killWorldTask struct {
	Pod, Launcher, Program, Session string
	Starts                          int
	Generation                      uint64
	Processes                       []string
}

func (w *killWorld) holdAgent(point string) {
	w.t.Helper()
	if err := os.WriteFile(filepath.Join(w.way.shared, point+".hold"), nil, 0o600); err != nil {
		w.t.Fatal(err)
	}
}

func (w *killWorld) releaseAgent(point string) {
	w.t.Helper()
	if err := os.Remove(filepath.Join(w.way.shared, point+".hold")); err != nil {
		w.t.Fatal(err)
	}
}

func (w *killWorld) comes(what string, happened func() bool) {
	w.t.Helper()
	if !testwait.Holds(5*time.Minute, 50*time.Millisecond, func() bool {
		_, _ = w.readJournal()
		return happened()
	}) {
		w.t.Fatalf("this never came: %s; the world: %s", what, w.unsettled())
	}
}

func (w *killWorld) toTheTurn(point string) killWorldTask {
	w.t.Helper()
	w.holdAgent(point)
	w.openTheTask()
	w.comes("the agent waits at "+point, func() bool {
		_, err := os.Stat(filepath.Join(w.way.shared, point+".reached"))
		return err == nil
	})
	if read, _ := w.readJournal(); read.Open == nil {
		w.t.Fatalf("the agent waits at %s and the launcher's journal has no open turn", point)
	}
	return w.seeTask()
}

func (w *killWorld) seeTask() killWorldTask {
	w.t.Helper()
	held, _ := w.taskClaim()
	slot, _ := held.Token.Slot()
	seen := killWorldTask{Session: held.Session, Generation: held.Generation}
	self, err := os.Executable()
	if w.way.model != nil {
		self, err = exec.LookPath("node")
	}
	if err == nil {
		self, err = filepath.EvalSymlinks(self)
	}
	if err != nil {
		w.t.Fatal(err)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.running == nil || w.running.launcher == nil {
		w.t.Fatal("no launcher runs")
	}
	seen.Pod, seen.Starts = w.running.uid, w.running.starts
	seen.Launcher, seen.Processes = podProcesses(w.running.launcher.Process.Pid, claim.Role(slot))
	want, err := os.Stat(self)
	if err != nil {
		w.t.Fatal(err)
	}
	for _, process := range seen.Processes {
		pid, _, _ := strings.Cut(process, "@")
		if program, err := os.Stat("/proc/" + pid + "/exe"); err == nil && os.SameFile(program, want) && seen.Program == "" {
			seen.Program = process
		}
	}
	if seen.Program == "" {
		var programs []string
		for _, process := range seen.Processes {
			pid, _, _ := strings.Cut(process, "@")
			program, err := os.Readlink("/proc/" + pid + "/exe")
			programs = append(programs, fmt.Sprintf("%s %s (%v)", process, program, err))
		}
		w.t.Logf("none of the processes %q below the launcher %s is the agent program %s", programs, seen.Launcher, self)
		if w.way.model == nil || len(programs) == 0 {
			w.t.FailNow()
		}
	}
	w.t.Logf("%s the world holds %+v", time.Now().UTC().Format(time.TimeOnly), seen)
	return seen
}

func (w *killWorld) killInTheTurn(before killWorldTask, victim string) {
	w.t.Helper()
	w.watch(append([]string{before.Launcher}, before.Processes...))
	w.kill(victim)
	if victim == before.Launcher {
		w.way.connections++
	}
	w.t.Logf("%s the test killed %s", time.Now().UTC().Format(time.TimeOnly), victim)
}

func (w *killWorld) nothingOldLived(before killWorldTask, allowed ...string) {
	w.t.Helper()
	after := w.seeTask()
	if after.Generation <= before.Generation {
		w.t.Errorf("after the kill the claim has generation %d, before %d; want a new start", after.Generation, before.Generation)
		return
	}
	for generation := before.Generation + 1; generation <= after.Generation; generation++ {
		if old := w.oldWhenItBegan(claim.RoleImplementer, generation); !slices.Equal(old, allowed) {
			w.t.Errorf("as generation %d began, %v of %+v were alive; want %v", generation, old, before, allowed)
		}
	}
}

func (w *killWorld) sameConversation(want bool) {
	w.t.Helper()
	runs := w.agentRuns()
	if len(runs) < 2 {
		w.t.Errorf("the agent program started %d times, want a second start", len(runs))
		return
	}
	if same := runs[0].Session == runs[len(runs)-1].Session; same != want {
		w.t.Errorf("the agent's runs are %+v; the same conversation is %t, want %t", runs, same, want)
	}
}

func TestATaskInTheNewWayWhoseDaemonDiesInTheTurn(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	before := w.toTheTurn(killWorldBeforeWork)
	open, _ := w.readJournal()
	w.killDaemon()
	time.Sleep(3 * time.Second)
	w.startDaemon()
	w.way.connections++
	time.Sleep(10 * time.Second)
	after := w.seeTask()
	if !slices.Equal(after.Processes, before.Processes) || after.Launcher != before.Launcher || after.Session != before.Session {
		t.Errorf("after the daemon's death the world holds %+v, before %+v; want the same processes and conversation", after, before)
	}
	if now, _ := w.readJournal(); now.Open == nil || now.Open.ID != open.Open.ID {
		t.Errorf("after the daemon's death the launcher's journal has the open turn %+v, want %+v", now.Open, open.Open)
	}
	w.releaseAgent(killWorldBeforeWork)
	w.finish(1, 1)
}

func TestATaskInTheNewWayWhoseLauncherDiesInTheTurn(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	before := w.toTheTurn(killWorldBeforeWork)
	w.killInTheTurn(before, before.Launcher)
	w.releaseAgent(killWorldBeforeWork)
	w.finish(2, 2)
	w.sameConversation(true)
	w.nothingOldLived(before)
}

func TestATaskInTheNewWayWhoseProgramDiesInTheTurn(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	before := w.toTheTurn(killWorldBeforeWork)
	w.killInTheTurn(before, before.Program)
	w.releaseAgent(killWorldBeforeWork)
	w.finish(2, 2)
	w.sameConversation(true)
	w.nothingOldLived(before, before.Launcher)
}

func TestATaskInTheNewWayWhoseLauncherDiesWithASavedReport(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	saved := func() []string {
		body, err := os.ReadFile(filepath.Join(w.way.shared, "agents.jsonl"))
		var run killWorldAgentRun
		if err != nil || json.Unmarshal([]byte(strings.SplitN(string(body), "\n", 2)[0]), &run) != nil {
			return nil
		}
		files, _ := filepath.Glob(filepath.Join(w.outside(run.State), "agent/saved/*.json"))
		return files
	}
	hold := w.way.broker.holdLogin(func() bool { return len(saved()) > 0 })
	before := w.toTheTurn(killWorldBeforeWork)
	w.releaseAgent(killWorldBeforeWork)
	w.comes("the saved report on its way to Dispatch", func() bool {
		select {
		case <-hold.reached:
			return true
		default:
			return false
		}
	})
	if files, counted := saved(), w.countedReports(); len(files) != 1 || len(counted) != 0 {
		t.Fatalf("saved are %v and Dispatch counts %+v; want one saved report that Dispatch lacks", files, counted)
	}
	before = w.seeTaskAs(before)
	w.killInTheTurn(before, before.Launcher)
	<-hold.gone
	w.finish(2, 2)
	var told int
	for _, ran := range w.agentCommands() {
		if ran.Command == "start-task" && strings.Contains(ran.Output, killWorldEarlierReport) {
			told++
		}
	}
	if told != 1 {
		t.Errorf("the agent heard %d times of the report that came too late, want once", told)
	}
	w.sameConversation(true)
	w.nothingOldLived(before)
}

func (w *killWorld) seeTaskAs(before killWorldTask) killWorldTask {
	w.t.Helper()
	now := w.seeTask()
	if now.Launcher != before.Launcher || now.Program != before.Program {
		w.t.Fatalf("the world holds %+v, before %+v; want the same launcher and program", now, before)
	}
	return now
}

func TestATaskInTheNewWayWhoseAgentDiesBeforeItsFirstMessage(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	before := w.toTheTurn(killWorldBeforeShow)
	if at := w.firstMessageAt(before.Session); !at.IsZero() {
		t.Fatalf("the conversation has its first message from %s before the kill", at)
	}
	w.killInTheTurn(before, before.Program)
	w.releaseAgent(killWorldBeforeShow)
	w.finish(2, 1)
	w.sameConversation(false)
	w.nothingOldLived(before, before.Launcher)
}

func TestATaskInTheNewWayThatAPersonStops(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	before := w.toTheTurn(killWorldBeforeWork)
	open, _ := w.readJournal()
	stop, err := json.Marshal(launcherwire.StopRequest{ID: uuid.NewString(), Conversation: before.Session, Turn: open.Open.ID})
	asked := filepath.Join(w.way.shared, "stop.json")
	if err := errors.Join(err, os.WriteFile(asked+".new", stop, 0o600), os.Rename(asked+".new", asked)); err != nil {
		t.Fatal(err)
	}
	w.comes("the end of the stopped turn", func() bool {
		read, _ := w.readJournal()
		return read.Open == nil && slices.ContainsFunc(w.turnEnds(), func(end killWorldEnd) bool { return end.Turn == open.Open.ID })
	})
	w.releaseAgent(killWorldBeforeWork)
	ends, commands, messages := len(w.turnEnds()), len(w.agentCommands()), len(w.agentMessages())
	for until := time.Now().Add(10 * time.Second); time.Now().Before(until); time.Sleep(50 * time.Millisecond) {
		if read, _ := w.readJournal(); read.Open != nil {
			t.Fatalf("the turn %s began by itself after the person's stop", read.Open.ID)
		}
	}
	if e, c, m := len(w.turnEnds()), len(w.agentCommands()), len(w.agentMessages()); e != ends || c != commands || m != messages {
		t.Errorf("in the 10 s after the stop the world went from %d ends, %d commands and %d messages to %d, %d and %d", ends, commands, messages, e, c, m)
	}
	status, answer := w.listener.send(map[string]any{"target_session": before.Session, "message": "Go on with your task.",
		"source": "agent", "source_session": idleRigSender, "idempotency_key": "kill-world-after-the-stop-" + strconv.Itoa(ends)})
	if status/100 != 2 {
		t.Fatalf("send the next message = %d: %s", status, answer)
	}
	w.finish(1, 2)
	if all := w.turnEnds(); len(all) != ends+1 {
		t.Errorf("the turns ended as %s; want one turn after the stop", fmt.Sprint(all))
	}
}
