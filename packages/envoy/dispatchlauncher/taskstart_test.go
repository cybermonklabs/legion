package dispatchlauncher

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/launcherwire"
)

func TestTaskStartOneIdentityAndOneTaskRead(t *testing.T) {
	const child = "99999999-9999-4999-8999-999999999999"
	for _, test := range []struct{ name, detected, managed, path string }{
		{"no detected session", "", startSession, startPath},
		{"child thread", child, child, "/api/internal/agents/99999999-9999-4999-8999-999999999999/task"},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved := t.TempDir()
			launcher := startAgent(t, saved, test.managed)
			d := &startDoer{t: t, launcher: launcher, path: test.path, clock: startNewClock(t), script: []startReply{{status: 200, body: startTaskBody}}}
			result, err := TaskStart(t.Context(), launcher.Socket, test.detected, startBaseURL, d, d.clock)
			launcher.startAssertAgent(t, 1)
			d.startAssert(t, 1, "")
			if err != nil || result.Text != "Build the widget.\n" {
				t.Fatalf("task start = %#v, %v, want the task text", result, err)
			}
			want := strings.Replace(startStartedJSON, startSession, test.managed, 1)
			if saved := startRead(t, saved, "task.json"); saved != want {
				t.Errorf("task.json = %q, want %q", saved, want)
			}
			if result.Task.Session != test.managed || result.Task.Launch != 1 || !result.Task.At.Equal(startTime(t, "2027-01-01T15:00:00Z")) {
				t.Errorf("task = %#v, want launcher session, launch 1 and Dispatch first read time", result.Task)
			}
		})
	}
}

func TestTaskStartIdentityConflictBeforeHTTP(t *testing.T) {
	saved := t.TempDir()
	startWrite(t, saved, "task.json", startStartedJSON)
	launcher := startAgent(t, saved, startSession)
	d := &startDoer{t: t, launcher: launcher, clock: startNewClock(t)}
	result, err := TaskStart(t.Context(), launcher.Socket, "22222222-2222-4222-8222-222222222222", startBaseURL, d, d.clock)
	launcher.startAssertAgent(t, 1)
	d.startAssert(t, 0, "")
	problem := startError(t, err, "LAUNCHER_IDENTITY_CONFLICT", 1)
	if !strings.Contains(problem.Detail, startSession) || !strings.Contains(problem.Detail, "22222222-2222-4222-8222-222222222222") || result.Text != "" {
		t.Errorf("result = %#v, problem = %#v, want both identities and no text", result, problem)
	}
	if got := startRead(t, saved, "task.json"); got != startStartedJSON {
		t.Errorf("identity conflict changed task.json: %q", got)
	}
}

func TestTaskStartLostAnswerReReadsSameLaunchTextAndTime(t *testing.T) {
	saved := t.TempDir()
	launcher := startAgent(t, saved, startSession)
	clock := startNewClock(t)
	reads := 0
	server := func(*http.Request) startReply {
		reads++
		if reads == 1 {
			return startReply{err: io.ErrUnexpectedEOF}
		}
		return startReply{status: 200, body: startTaskBody}
	}
	d := &startDoer{t: t, launcher: launcher, clock: clock, script: []startReply{{check: server}, {check: server}}}
	done := startAsync(t.Context(), d)
	startAwaitTimer(t, clock, done, 35*time.Second)
	startAwaitTimer(t, clock, done, 90*time.Second)
	startAwaitTimer(t, clock, done, time.Second)
	if _, err := os.Stat(filepath.Join(saved, "task.json")); !os.IsNotExist(err) {
		t.Errorf("lost answer created task.json before a task arrived: %v", err)
	}
	clock.startAdvance(time.Second)
	outcome := <-done
	launcher.startAssertAgent(t, 1)
	d.startAssert(t, 2, "")
	if result := outcome.result; outcome.err != nil || result.Task.Launch != 1 || result.Text != "Build the widget.\n" || !result.Task.At.Equal(startTime(t, "2027-01-01T15:00:00Z")) {
		t.Fatalf("re-read = %#v, %v, want original launch, text and time", result, outcome.err)
	}
	if data := startRead(t, saved, "task.json"); data != startStartedJSON {
		t.Errorf("task.json after lost answer = %q, want original launch and read time", data)
	}
}

func TestTaskStartNotReadyPreservesState(t *testing.T) {
	for _, test := range []struct{ name, before string }{
		{"no task", ""},
		{"open launch with inputs still pending", " \n" + startStartedJSON},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved := t.TempDir()
			if test.before != "" {
				startWrite(t, saved, "task.json", test.before)
			}
			launcher := startAgent(t, saved, startSession)
			d := &startDoer{t: t, launcher: launcher, clock: startNewClock(t), script: []startReply{{status: 404, body: startNotReady}}}
			result, err := TaskStart(t.Context(), launcher.Socket, "", startBaseURL, d, d.clock)
			problem := startError(t, err, "NO_TASK_READY", 1)
			if !strings.Contains(strings.ToLower(problem.Detail), "no task is ready") || result != (TaskStartResult{}) {
				t.Errorf("result = %#v, problem = %#v, want only the no task ready message", result, problem)
			}
			d.startAssert(t, 1, "")
			launcher.startAssertAgent(t, 1)
			if test.before == "" {
				if _, err := os.Stat(filepath.Join(saved, "task.json")); !os.IsNotExist(err) {
					t.Errorf("404 created task.json: %v", err)
				}
			} else if got := startRead(t, saved, "task.json"); got != test.before {
				t.Errorf("404 changed task.json from %q to %q", test.before, got)
			}
		})
	}
}

func TestTaskStartConflictReplacesOnlyTheSameLaunch(t *testing.T) {
	for _, test := range []struct {
		name, before, attempt string
		launch                int
		write                 bool
	}{
		{"no task file", "", startAttemptA, 1, true},
		{"same launch keeps its fields", startStartedJSON, startAttemptA, 1, true},
		{"different attempt preserves bytes", " \n" + startStartedJSON, startAttemptB, 1, false},
		{"same attempt with later launch preserves bytes", " \n" + startStartedJSON, startAttemptA, 2, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			saved := t.TempDir()
			if test.before != "" {
				startWrite(t, saved, "task.json", test.before)
			}
			const savedKey = "11111111-1111-4111-8111-111111111111"
			startSavedReport(t, saved, savedKey, startSession, startAttemptA, 1, 1)
			startSavedAnswer(t, saved, savedKey, 200, `{"status":"accepted"}`)
			originalReport := startRead(t, saved, savedKey+".json")
			launcher := startAgent(t, saved, startSession)
			body := fmt.Sprintf(`{"code":"TASK_LAUNCH_TAKEN","error":"Legion ended this launch.","attempt":%q,"launch":%d}`, test.attempt, test.launch)
			d := &startDoer{t: t, launcher: launcher, clock: startNewClock(t), script: []startReply{{status: 409, body: body}}}
			result, err := TaskStart(t.Context(), launcher.Socket, "", startBaseURL, d, d.clock)
			problem := startError(t, err, "TASK_LAUNCH_TAKEN", 1)
			if result.Text != "" || problem.Detail != "Legion ended this launch." {
				t.Errorf("result = %#v, problem = %#v, want only the reason Dispatch sent", result, problem)
			}
			d.startAssert(t, 1, "")
			launcher.startAssertAgent(t, 1)
			data := startRead(t, saved, "task.json")
			if !test.write {
				if data != test.before {
					t.Errorf("409 for %s:%d changed task.json from %q to %q", test.attempt, test.launch, test.before, data)
				}
			} else {
				want := launcherwire.TaskFailed{Reason: "Legion ended this launch.", Session: startSession, At: startTime(t, "2027-01-01T16:00:00Z")}
				if test.before != "" {
					want.Issue, want.TaskKey, want.Attempt, want.Launch = "TASK-12", "build", startAttemptA, 1
					want.BindingID, want.TeamRun = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb", "cccccccc-cccc-4ccc-8ccc-cccccccccccc"
				}
				startAssertFailed(t, data, want)
			}
			if got := startRead(t, saved, savedKey+".json"); got != originalReport {
				t.Errorf("409 changed saved report from %q to %q", originalReport, got)
			}
		})
	}
}

func TestTaskStartWritesOlderOpenLaunch(t *testing.T) {
	saved := t.TempDir()
	startWrite(t, saved, "task.json", strings.Replace(startStartedJSON, `"launch":1`, `"launch":2`, 1))
	launcher := startAgent(t, saved, startSession)
	d := &startDoer{t: t, launcher: launcher, clock: startNewClock(t), script: []startReply{{status: 200, body: startTaskBody}}}
	result, err := TaskStart(t.Context(), launcher.Socket, "", startBaseURL, d, d.clock)
	if err != nil || result.Text != "Build the widget.\n" || result.Task.Launch != 1 {
		t.Errorf("older open task = %#v, %v, want launch 1 and its text", result, err)
	}
	if got := startRead(t, saved, "task.json"); got != startStartedJSON {
		t.Errorf("task.json = %q, want older launch 1", got)
	}
	d.startAssert(t, 1, "")
	launcher.startAssertAgent(t, 1)
}
