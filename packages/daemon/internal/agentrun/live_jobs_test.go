package agentrun_test

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
	"github.com/cybermonklabs/legion/packages/envoy/acpclient"
)

// TestBackgroundJobsOnClaudeCode shows what turn admission says of Claude Code's background jobs, with the Claude Code
// of .claude-code-pin behind the adapter of the image and a real model. A command and a subagent that the model sent
// to the background count as jobs that run once the turn that started them is over, until they end, and the gate does
// not say that the agent has nothing to do at any row of the record between such an end and Claude Code's next idle,
// when it has taken the end up. Then it kills the program while a command runs in the background: the command must
// not outlive it, since the rig's host ends all that a dead program left, as the launcher does.
//
// It writes each message of Claude Code about its tasks and turns, with what the gate said just before it, and each
// change of what the gate says, as it reads it every 20 milliseconds: a moment shorter than that between two messages
// can go unseen. For that record alone the adapter also passes on task_started and task_updated, which the launcher
// does not read. A case fails with "the model sent no task" when the model did other things than it was asked; such
// a run says nothing about the launcher.
func TestBackgroundJobsOnClaudeCode(t *testing.T) {
	install, gateway, token := liveSettings(t, "LEGION_TEST_CLAUDE_ACP")
	wantPinned(t, "LEGION_TEST_CLAUDE", ".claude-code-pin")
	wantAdapterPinned(t, install)
	said := &timeline{start: time.Now()}
	r := liveClaude(t, install, gateway, token, cmp.Or(os.Getenv("LEGION_TEST_CLAUDE_MODEL"), "anthropic/claude-haiku-5-5"), said)
	if !said.asked() {
		t.Fatalf("no request of the runner asked the adapter for Claude Code's messages (emitRawSDKMessages), so the record would have no task messages")
	}
	stop := said.watch(r)
	t.Cleanup(func() {
		stop()
		said.report(t)
	})
	subagent := "Call your subagent tool exactly once, whichever of Agent and Task this build gives you, with subagent_type " +
		"general-purpose, with run_in_background set to true, and with exactly the prompt \"Call your tool Bash once, in the " +
		"foreground, with exactly the command `sleep 45`. When it has ended, answer with the one word done.\"" + leaveIt
	t.Run("a command", func(t *testing.T) {
		r.holdsTheGate(t, said, "local_bash", inBackground("sleep 45; echo background-command-ended"))
	})
	t.Run("a subagent", func(t *testing.T) { r.holdsTheGate(t, said, "local_agent", subagent) })
	t.Run("a command when the program dies", func(t *testing.T) { r.diesWithAJob(t, said) })
}

const leaveIt = " Then answer with the one word started, and call no other tool: do not wait for it, and do not read its output."

func inBackground(command string) string {
	return "Call your tool Bash exactly once, with run_in_background set to true, and with exactly the command `" + command + "`." + leaveIt
}

// holdsTheGate asks for a job of this kind (task_type) in the background, and checks what the gate says while it
// runs, after its end and between the two.
func (r *liveRun) holdsTheGate(t *testing.T, said *timeline, kind, ask string) {
	from := said.len()
	r.liveTurn(t, ask)
	r.quiet(t)
	task := said.backgrounded(from, kind)
	if task == "" {
		t.Fatalf("the model sent no %s task to the background, or it ended at once, so this case shows nothing:\n%s", kind, said.since(from))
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
	// Claude Code goes idle once it has taken up the end: in a turn of its own (a command that ends while it is
	// idle), or in the run that goes on (a subagent, as Claude Code does not go idle while one runs).
	eventually(t, 3*time.Minute, "Claude Code did not go idle after the end of "+task, func() bool { return said.idleAfter(end) >= 0 })
	r.quiet(t)
	idle := said.idleAfter(end)
	if got := gate.AdmissionStatus(); got != (agentrun.Admission{}) {
		t.Errorf("the task %s and Claude Code's turn for its end are over, and the gate says %s, want nothing", task, says(got))
	}
	if open := said.opened(end); open < 0 || open > idle {
		t.Logf("the gate did not say that a turn was open between the end of %s and Claude Code's idle", task)
	}
	for _, gap := range said.gaps(end, idle) {
		t.Errorf("gap (a) after the end of %s: %s", task, gap)
	}
}

// diesWithAJob kills the program while a command of it runs in the background. The command must not outlive the
// program: the launcher ends every process that a dead program left before the next start (agentProcess.End), and
// the rig's host does as it does. So the command must run just before the death, and be gone after the kill and
// before the new start, at a time when it cannot yet have ended by itself. It also writes what the gate says after
// the new start.
func (r *liveRun) diesWithAJob(t *testing.T, said *timeline) {
	const lasts = 131 * time.Second
	command := []string{"sleep", strconv.Itoa(int(lasts.Seconds()))}
	from := said.len()
	asked := time.Now() // The command starts after this, so it cannot end by itself before asked+lasts.
	r.liveTurn(t, inBackground(strings.Join(command, " ")+"; echo background-command-outlived"))
	r.quiet(t)
	task := said.backgrounded(from, "local_bash")
	if task == "" {
		t.Fatalf("the model sent no local_bash task to the background, or it ended at once, so this case shows nothing:\n%s", said.since(from))
	}
	t.Cleanup(func() {
		for _, pid := range processesOf(command) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
	})
	if got := r.daemon.orders().AdmissionStatus(); !got.JobsRunning {
		t.Fatalf("the background task %s runs, and the gate says %s", task, says(got))
	}
	before := map[int]child{}
	for _, pid := range processesOf(command) {
		if c, _, ok := statOf(pid); ok {
			before[pid] = c
		}
	}
	if len(before) == 0 {
		t.Fatalf("no process that descends from the test runs %q while the task %s runs, so this case cannot see whether it outlives the program", command, task)
	}
	died := said.len()
	var outlived []int
	var dead time.Duration
	r.dies(t, func() {
		dead = time.Since(asked)
		for pid, was := range before {
			if now, _, ok := statOf(pid); ok && now.start == was.start && now.state != "Z" {
				outlived = append(outlived, pid)
			}
		}
	})
	if len(outlived) == 0 && dead >= lasts {
		t.Fatalf("the look after the kill came %s after the command was asked for, when %q can have ended by itself, so this case cannot tell that the kill ended it", dead, command)
	}
	after := processesOf(command)
	r.quiet(t)
	got := r.daemon.orders().AdmissionStatus()
	t.Logf("FINDING (c): just before the death of the program, %d processes that descend from the test ran %q (%v); %s after it was asked for, once the host had ended the program, %d of them ran (%v); after the new start %d did (%v), and the gate says %s",
		len(before), command, slices.Sorted(maps.Keys(before)), dead.Round(time.Second), len(outlived), outlived, len(after), after, says(got))
	if len(outlived) > 0 || len(after) > 0 {
		t.Errorf("the command %q of the task %s outlived the death of Claude Code (after the kill: %v; after the new start: %v): the launcher ends all that a dead program left before the next start, and the rig's host must too", command, task, outlived, after)
	}
	t.Logf("(c) the messages after the death:\n%s", said.since(died))
}

// processesOf gives the processes that descend from the test whose arguments are exactly these: the program's, and
// those that the program left, which the kernel gives to the test as the child subreaper. So a process of another
// test, or of anything else on the machine, does not count.
func processesOf(argv []string) (pids []int) {
	entries, _ := os.ReadDir("/proc")
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || !descends(pid) {
			continue
		}
		line, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "cmdline"))
		if err == nil && slices.Equal(strings.Split(strings.TrimSuffix(string(line), "\x00"), "\x00"), argv) {
			pids = append(pids, pid)
		}
	}
	return pids
}

// descends says whether the test is a parent of the process, or a parent of one of its parents.
func descends(pid int) bool {
	self := os.Getpid()
	for pid > 1 && pid != self {
		_, parent, ok := statOf(pid)
		if !ok {
			return false
		}
		if parent == self {
			return true
		}
		pid = parent
	}
	return false
}

// timeline is the record of a live run: each message of Claude Code about its tasks and turns, each other update by
// its kind, and each change of what the gate says, in their order, each with what the gate said just before it. The
// runner reads the messages of the program one at a time, and answers a prompt between two of them, so what the gate
// says before a message holds from the one before it.
type timeline struct {
	mu    sync.Mutex
	start time.Time
	rows  []moment
	// polled is what the gate said at the last read of watch.
	polled     agentrun.Admission
	polledOnce bool
	// rewrites counts the requests of the runner that rewrite changed. It is apart from mu: poll reads the gate
	// while it holds mu, and the runner can write a request while it holds its own lock, which the gate takes.
	rewrites atomic.Int32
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
	Tasks []sdkTask `json:"tasks"`
}

type sdkTask struct {
	Task    string `json:"task_id"`
	Kind    string `json:"task_type"`
	Ambient bool   `json:"ambient"`
}

// recordOnly are the kinds of Claude Code's messages that the adapter passes on for the record alone.
const recordOnly = `{"type":"system","subtype":"task_started"},{"type":"system","subtype":"task_updated"}`

// rewrite adds recordOnly to the kinds of messages that the runner asks the adapter for. The runner writes its
// requests with encoding/json, which puts no space in them; asked says whether a request had the list.
func (l *timeline) rewrite(line []byte) []byte {
	const list = `"emitRawSDKMessages":[`
	at := bytes.Index(line, []byte(list))
	if at < 0 {
		return line
	}
	at += len(list)
	added := recordOnly + ","
	if bytes.HasPrefix(line[at:], []byte("]")) {
		added = recordOnly
	}
	l.rewrites.Add(1)
	return slices.Concat(line[:at], []byte(added), line[at:])
}

func (l *timeline) asked() bool { return l.rewrites.Load() > 0 }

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
		for {
			select {
			case <-done:
				return
			case <-time.After(20 * time.Millisecond):
			}
			l.poll(r.daemon.orders())
		}
	}()
	return func() {
		close(done)
		<-stopped
	}
}

// poll reads the gate and adds a row if it says something new. It reads the gate while it holds the record, so that
// the row has its place among the messages.
func (l *timeline) poll(orders agentrun.Orders) {
	l.mu.Lock()
	defer l.mu.Unlock()
	got, known := status(orders)
	if !known || l.polledOnce && got == l.polled {
		return
	}
	l.polled, l.polledOnce = got, true
	now := time.Now()
	l.rows = append(l.rows, moment{at: now, last: now, times: 1, what: "the gate says " + says(got), gate: true, before: got, known: true})
}

func (l *timeline) len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.rows)
}

// backgrounded gives a task of this kind (task_type) that is not ambient, went to the background after the row from,
// and has not ended.
func (l *timeline) backgrounded(from int, kind string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	kinds := map[string]string{}
	var sent []string
	for _, row := range l.rows[from:] {
		switch m := row.sdk; {
		case m == nil:
		case m.Subtype == "task_started":
			kinds[m.Task] = m.Kind
			if m.Backgrounded != nil && *m.Backgrounded && !m.Ambient {
				sent = append(sent, m.Task)
			}
		case m.Subtype == "task_updated" && m.Patch.Backgrounded != nil && *m.Patch.Backgrounded:
			sent = append(sent, m.Task)
		}
	}
	for _, task := range sent {
		if kinds[task] == kind && l.endedLocked(task) < 0 {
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

// ended gives the row at which the task ended, or -1: a message that ends it, or the first list of background tasks
// without it after one that named it, as the SDK lets a task leave the list with no message of its end.
func (l *timeline) ended(task string) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.endedLocked(task)
}

func (l *timeline) endedLocked(task string) int {
	listed := false
	for i, row := range l.rows {
		m := row.sdk
		switch {
		case m == nil:
		case m.Task == task && ends(m):
			return i
		case m.Subtype == "background_tasks_changed":
			named := slices.ContainsFunc(m.Tasks, func(it sdkTask) bool { return it.Task == task })
			if listed && !named {
				return i
			}
			listed = listed || named
		}
	}
	return -1
}

// idleAfter gives the first row after the row i at which Claude Code said that it is idle, or -1.
func (l *timeline) idleAfter(i int) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i < 0 {
		return -1
	}
	for j := i + 1; j < len(l.rows); j++ {
		if m := l.rows[j].sdk; m != nil && m.Subtype == "session_state_changed" && m.State == "idle" {
			return j
		}
	}
	return -1
}

// opened gives the first row after the row i at which the gate said that a turn was open, or -1.
func (l *timeline) opened(i int) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	if i < 0 {
		return -1
	}
	for j := i + 1; j < len(l.rows); j++ {
		if l.rows[j].known && l.rows[j].before.TurnOpen {
			return j
		}
	}
	return -1
}

// gaps gives each row after the row from, up to the row to, at which the gate said that the agent had nothing to
// do: just before a message, or at a read of watch. The row to is a message, so what the gate said before it is
// what held until the runner read it.
func (l *timeline) gaps(from, to int) (gaps []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if from < 0 || to < 0 {
		return []string{"the rows to look between are not there"}
	}
	for i := from + 1; i <= to; i++ {
		row := l.rows[i]
		switch {
		case !row.known || !nothing(row.before):
		case row.gate:
			gaps = append(gaps, fmt.Sprintf("at %s the gate said %s", l.when(row.at), says(row.before)))
		default:
			gaps = append(gaps, fmt.Sprintf("at %s, just before %s, the gate said %s", l.when(row.at), row.what, says(row.before)))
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
