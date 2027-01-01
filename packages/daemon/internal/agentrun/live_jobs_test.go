package agentrun_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/acpclient"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
)

// TestBackgroundJobsOnClaudeCode shows what turn admission says of Claude Code's background jobs, with the Claude Code
// of .claude-code-pin behind the adapter of the image and a real model. A command and a subagent that the model sent
// to the background count as jobs that run once the turn that started them is over, until they end, and the gate says
// at no moment between such an end and Claude Code's own turn for it that the agent has nothing to do. Then it kills
// the program while a command runs in the background, and writes what became of the command and what the gate says.
//
// It writes each message of Claude Code about its tasks and turns, with what the gate said just before it. For that
// record alone the adapter also passes on task_started, task_updated and task_notification, which the launcher does
// not read. A case fails with "the model sent no task" when the model did other things than it was asked; such a run
// says nothing about the launcher.
func TestBackgroundJobsOnClaudeCode(t *testing.T) {
	install, gateway, token := liveSettings(t, "LEGION_TEST_CLAUDE_ACP")
	wantPinned(t, "LEGION_TEST_CLAUDE", ".claude-code-pin")
	wantAdapterPinned(t, install)
	said := &timeline{start: time.Now()}
	r := liveClaude(t, install, gateway, token, cmp.Or(os.Getenv("LEGION_TEST_CLAUDE_MODEL"), "anthropic/claude-haiku-5-5"), said)
	stop := said.watch(r)
	t.Cleanup(func() {
		stop()
		said.report(t)
	})
	subagent := "Call your subagent tool exactly once, whichever of Agent and Task this build gives you, with subagent_type " +
		"general-purpose, with run_in_background set to true, and with exactly the prompt \"Call your tool Bash once, in the " +
		"foreground, with exactly the command `sleep 45`. When it has ended, answer with the one word done.\"" + leaveIt
	t.Run("a command", func(t *testing.T) { r.holdsTheGate(t, said, inBackground("sleep 45; echo background-command-ended")) })
	t.Run("a subagent", func(t *testing.T) { r.holdsTheGate(t, said, subagent) })
	t.Run("a command when the program dies", func(t *testing.T) { r.diesWithAJob(t, said) })
}

const leaveIt = " Then answer with the one word started, and call no other tool: do not wait for it, and do not read its output."

func inBackground(command string) string {
	return "Call your tool Bash exactly once, with run_in_background set to true, and with exactly the command `" + command + "`." + leaveIt
}

// holdsTheGate asks for a job in the background, and checks what the gate says while it runs, after its end and
// between the two.
func (r *liveRun) holdsTheGate(t *testing.T, said *timeline, ask string) {
	from := said.len()
	r.liveTurn(t, ask)
	r.quiet(t)
	task := said.backgrounded(from)
	if task == "" {
		t.Fatalf("the model sent no task to the background, or it ended at once, so this case shows nothing:\n%s", said.since(from))
	}
	gate := r.daemon.orders()
	if got := gate.AdmissionStatus(); got.TurnOpen || !got.JobsRunning {
		t.Fatalf("the background task %s runs and no turn is open, and the gate says %s: a daemon would suspend the actor with a job in hand", task, says(got))
	}
	closed := gate.CloseAdmission()
	gate.OpenAdmission()
	if !closed.JobsRunning {
		t.Fatalf("the background task %s runs, and the close was answered %s", task, says(closed))
	}
	eventually(t, 5*time.Minute, "the background task "+task+" did not end", func() bool { return said.ended(task) >= 0 })
	end := said.ended(task)
	eventually(t, 3*time.Minute, "Claude Code started no turn of its own after the end of "+task, func() bool { return said.turnAfter(end) >= 0 })
	r.quiet(t)
	if got := gate.AdmissionStatus(); got != (agentrun.Admission{}) {
		t.Errorf("the task %s and Claude Code's turn for its end are over, and the gate says %s, want nothing", task, says(got))
	}
	for _, gap := range said.gaps(end, said.turnAfter(end)) {
		t.Errorf("gap (a) after the end of %s: %s", task, gap)
	}
}

// diesWithAJob kills the program while a command of it runs in the background, and writes whether the command outlives
// it and what the gate says after the new start.
func (r *liveRun) diesWithAJob(t *testing.T, said *timeline) {
	const command = "sleep 131"
	from := said.len()
	r.liveTurn(t, inBackground(command+"; echo background-command-outlived"))
	r.quiet(t)
	task := said.backgrounded(from)
	if task == "" {
		t.Fatalf("the model sent no task to the background, or it ended at once, so this case shows nothing:\n%s", said.since(from))
	}
	if got := r.daemon.orders().AdmissionStatus(); !got.JobsRunning {
		t.Fatalf("the background task %s runs, and the gate says %s", task, says(got))
	}
	before := processesOf(command)
	died := said.len()
	r.dies(t)
	after := processesOf(command)
	t.Cleanup(func() {
		for _, pid := range after {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	r.quiet(t)
	got := r.daemon.orders().AdmissionStatus()
	t.Logf("FINDING (c): before the death of the program, %d processes ran `%s` (%v); after its new start %d did (%v), and the gate says %s",
		len(before), command, before, len(after), after, says(got))
	if len(after) > 0 && !got.JobsRunning {
		t.Logf("FINDING (c): the command outlives the death of Claude Code, and the new Claude Code does not count it")
	}
	t.Logf("(c) the messages after the death:\n%s", said.since(died))
}

// processesOf gives the processes whose command line holds this text.
func processesOf(text string) (pids []int) {
	entries, _ := os.ReadDir("/proc")
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid == os.Getpid() {
			continue
		}
		line, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err == nil && strings.Contains(strings.ReplaceAll(string(line), "\x00", " "), text) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// timeline is the record of a live run: each message of Claude Code about its tasks and turns, each other update by
// its kind, and each change of what the gate says, in their order, each with what the gate said just before it. The
// runner reads the messages of the program one at a time, and answers a prompt between two of them, so what the gate
// says before a message holds from the one before it.
type timeline struct {
	mu    sync.Mutex
	start time.Time
	rows  []moment
}

type moment struct {
	at, last time.Time
	what     string
	sdk      *sdkMessage
	gate     bool
	before   agentrun.Admission
	known    bool
	times    int
}

type sdkMessage struct {
	Type         string `json:"type"`
	Subtype      string `json:"subtype"`
	State        string `json:"state"`
	Task         string `json:"task_id"`
	Kind         string `json:"task_type"`
	Backgrounded *bool  `json:"is_backgrounded"`
	Status       string `json:"status"`
	Reason       string `json:"reason"`
	Ambient      bool   `json:"ambient"`
	Patch        struct {
		Backgrounded *bool  `json:"is_backgrounded"`
		Status       string `json:"status"`
	} `json:"patch"`
	Tasks []struct {
		Task    string `json:"task_id"`
		Kind    string `json:"task_type"`
		Ambient bool   `json:"ambient"`
	} `json:"tasks"`
}

// recordOnly are the kinds of Claude Code's messages that the adapter passes on for the record alone.
const recordOnly = `{"type":"system","subtype":"task_started"},{"type":"system","subtype":"task_updated"},{"type":"system","subtype":"task_notification"},`

// rewrite adds recordOnly to the kinds of messages that the runner asks the adapter for.
func (l *timeline) rewrite(line []byte) []byte {
	return bytes.Replace(line, []byte(`"emitRawSDKMessages":[`), []byte(`"emitRawSDKMessages":[`+recordOnly), 1)
}

func status(orders agentrun.Orders) (agentrun.Admission, bool) {
	if orders == nil {
		return agentrun.Admission{}, false
	}
	return orders.AdmissionStatus(), true
}

func (l *timeline) heard(orders agentrun.Orders, method string, params json.RawMessage) {
	before, known := status(orders)
	var raw struct {
		Message json.RawMessage `json:"message"`
	}
	message := &sdkMessage{}
	if json.Unmarshal(params, &raw) != nil || json.Unmarshal(raw.Message, message) != nil {
		l.add(moment{what: method, before: before, known: known})
		return
	}
	l.add(moment{what: message.text(), sdk: message, before: before, known: known})
}

func (l *timeline) updated(orders agentrun.Orders, update acpclient.Update) {
	before, known := status(orders)
	l.add(moment{what: "update " + update.Kind, before: before, known: known})
}

func (l *timeline) add(m moment) {
	l.mu.Lock()
	defer l.mu.Unlock()
	m.at, m.last, m.times = time.Now(), time.Now(), 1
	if n := len(l.rows); n > 0 && m.sdk == nil && !m.gate && l.rows[n-1].what == m.what && l.rows[n-1].before == m.before {
		l.rows[n-1].times++
		l.rows[n-1].last = m.at
		return
	}
	l.rows = append(l.rows, m)
}

// watch adds a row each time what the gate says changes, as it reads it every 20 milliseconds.
func (l *timeline) watch(r *liveRun) (stop func()) {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		var last agentrun.Admission
		seen := false
		for {
			select {
			case <-done:
				return
			case <-time.After(20 * time.Millisecond):
			}
			if got, known := status(r.daemon.orders()); known && (!seen || got != last) {
				l.add(moment{what: "the gate says " + says(got), gate: true, before: got, known: true})
				last, seen = got, true
			}
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

func (l *timeline) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.rows)
}

// backgrounded gives a task that is not ambient, went to the background after the row from and has not ended.
func (l *timeline) backgrounded(from int) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var sent, over []string
	for _, row := range l.rows[from:] {
		switch m := row.sdk; {
		case m == nil:
		case m.Subtype == "task_started" && m.Backgrounded != nil && *m.Backgrounded && !m.Ambient,
			m.Subtype == "task_updated" && m.Patch.Backgrounded != nil && *m.Patch.Backgrounded:
			sent = append(sent, m.Task)
		case ends(m):
			over = append(over, m.Task)
		}
	}
	for _, task := range sent {
		if !slices.Contains(over, task) {
			return task
		}
	}
	return ""
}

func ends(m *sdkMessage) bool {
	return m.Subtype == "task_notification" ||
		m.Subtype == "task_updated" && slices.Contains([]string{"completed", "failed", "killed", "stopped"}, m.Patch.Status)
}

// text gives the message in one line: its kind, and what it says of the tasks and turns.
func (m *sdkMessage) text() string {
	flag := func(on *bool) string {
		if on == nil {
			return "-"
		}
		return strconv.FormatBool(*on)
	}
	switch m.Subtype {
	case "background_tasks_changed":
		tasks := []string{}
		for _, task := range m.Tasks {
			name := task.Task + ":" + task.Kind
			if task.Ambient {
				name += ":ambient"
			}
			tasks = append(tasks, name)
		}
		return "system/background_tasks_changed [" + strings.Join(tasks, " ") + "]"
	case "task_started":
		return fmt.Sprintf("system/task_started %s %s backgrounded=%s ambient=%t", m.Task, m.Kind, flag(m.Backgrounded), m.Ambient)
	case "task_updated":
		return fmt.Sprintf("system/task_updated %s status=%q backgrounded=%s", m.Task, m.Patch.Status, flag(m.Patch.Backgrounded))
	case "task_notification":
		return fmt.Sprintf("system/task_notification %s %s reason=%q ambient=%t", m.Task, m.Status, m.Reason, m.Ambient)
	}
	return strings.TrimSpace(strings.Trim(m.Type+"/"+m.Subtype, "/") + " " + m.State)
}

// ended gives the row at which the task ended, or -1.
func (l *timeline) ended(task string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i, row := range l.rows {
		if row.sdk != nil && row.sdk.Task == task && ends(row.sdk) {
			return i
		}
	}
	return -1
}

// turnAfter gives the first row after the row i at which Claude Code began to work, or -1.
func (l *timeline) turnAfter(i int) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i < 0 {
		return -1
	}
	for j := i + 1; j < len(l.rows); j++ {
		if m := l.rows[j].sdk; m != nil && m.Subtype == "session_state_changed" && m.State == "running" {
			return j
		}
	}
	return -1
}

// gaps gives each time after the row from, up to the row to, at which the gate said that the agent had nothing to do.
func (l *timeline) gaps(from, to int) (gaps []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if from < 0 || to < 0 {
		return []string{"the rows to look between are not there"}
	}
	for i := from + 1; i <= to; i++ {
		if row := l.rows[i]; row.known && nothing(row.before) {
			gaps = append(gaps, fmt.Sprintf("from %s to %s the gate said %s", l.when(l.rows[i-1].last), l.when(row.at), says(row.before)))
		}
	}
	return gaps
}

func nothing(a agentrun.Admission) bool {
	return !a.TurnOpen && !a.JobsRunning && !a.ResultWaiting && !a.WorkOwed
}

func says(a agentrun.Admission) string {
	var parts []string
	for _, flag := range []struct {
		on   bool
		name string
	}{{a.Closed, "closed"}, {a.TurnOpen, "turnOpen"}, {a.JobsRunning, "jobsRunning"}, {a.ResultWaiting, "resultWaiting"},
		{a.WorkOwed, "workOwed"}, {a.InputSinceClose, "inputSinceClose"}} {
		if flag.on {
			parts = append(parts, flag.name)
		}
	}
	if len(parts) == 0 {
		return "nothing"
	}
	return strings.Join(parts, "+")
}

func (l *timeline) when(at time.Time) string {
	return fmt.Sprintf("+%.3fs", at.Sub(l.start).Seconds())
}

func (l *timeline) since(from int) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var lines []string
	for _, row := range l.rows[min(from, len(l.rows)):] {
		what, before := row.what, "before: ?"
		if row.times > 1 {
			what += fmt.Sprintf(" (x%d, to %s)", row.times, l.when(row.last))
		}
		switch {
		case row.gate:
			before = ""
		case row.known:
			before = "before: " + says(row.before)
		}
		lines = append(lines, fmt.Sprintf("%10s  %-90s %s", l.when(row.at), what, before))
	}
	return strings.Join(lines, "\n")
}

// report writes the whole record, and what it shows of the ambient tasks and of the lists that the launcher reads.
func (l *timeline) report(t *testing.T) {
	t.Logf("the record: each row is the time since the start, the message, and what the gate said just before it\n%s", l.since(0))
	l.mu.Lock()
	defer l.mu.Unlock()
	var lists, named int
	var ambient []string
	for _, row := range l.rows {
		m := row.sdk
		switch {
		case m == nil:
		case m.Subtype == "background_tasks_changed":
			lists++
			for _, task := range m.Tasks {
				if named++; task.Ambient && !slices.Contains(ambient, task.Task+":"+task.Kind) {
					ambient = append(ambient, task.Task+":"+task.Kind)
				}
			}
		case m.Ambient && !slices.Contains(ambient, m.Task+":"+m.Kind):
			ambient = append(ambient, m.Task+":"+m.Kind)
		}
	}
	t.Logf("FINDING (b): the ambient tasks that Claude Code named: %q", ambient)
	t.Logf("FINDING (d): the runner got %d lists of background tasks (background_tasks_changed), which named %d tasks in all", lists, named)
}
