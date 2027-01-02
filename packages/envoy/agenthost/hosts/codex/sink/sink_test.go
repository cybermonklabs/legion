package sink

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agenthost/abi"
)

func TestIdleMessageIsQueuedOnceWithTheThreadsCommand(t *testing.T) {
	r := newRig(t)
	fake := t.TempDir()
	cfg := r.config()
	cfg.Executable = testExecutable(t)
	cfg.Run = nil
	cfg.Env = []string{fakeCodexVar + "=" + fake, "LEGION_CODEX_QUEUE_REMOTE=unix:///run/legion/codex-queue.sock", "CODEX_HOME=/elsewhere/.codex", "PATH=/usr/bin:/bin"}
	s := r.open(cfg)
	var got told
	if err := s.Deliver(t.Context(), message("m1", "hello from sender-1"), got.settled); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the message is applied", func() bool { return got.count("applied") == 1 })
	stays(t, "a single applied answer", func() bool { return slices.Equal(got.all(), []string{"applied"}) })
	calls := fakeCalls(t, fake)
	want := []string{"queue", "--remote", "unix:///run/legion/codex-queue.sock", "--thread", thread, "--message=hello from sender-1"}
	if len(calls) != 1 || !slices.Equal(calls[0].Args, want) || calls[0].Home != r.home {
		t.Fatalf("codex ran %+v, want one run of %q with CODEX_HOME=%s", calls, want, r.home)
	}
}

func TestInTurnMessageSettlesOnlyOnceItsHookContextIsInTheRollout(t *testing.T) {
	r := newRig(t)
	r.append(r.turnStarted("turn-1"))
	s := r.open(r.config())
	var got told
	if err := s.Deliver(t.Context(), message("m1", "a message during the turn"), got.settled); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the message waits in the inbox", func() bool { return len(r.files("waiting")) == 1 })
	if item := r.item("waiting", r.files("waiting")[0]); item["content"] != "a message during the turn" {
		t.Fatalf("the waiting item is %v", item)
	}
	context := r.runHook()
	if !strings.HasSuffix(context, "\n\na message during the turn") || len(r.files("taken")) != 1 {
		t.Fatalf("the hook showed %q and left taken/ with %v", context, r.files("taken"))
	}
	stays(t, "no applied answer and no queue run before the rollout holds the context", func() bool {
		return got.onlyWaiting() && r.runs() == 0
	})
	r.append(r.hookContext(context))
	waitFor(t, "the message is applied", func() bool { return got.count("applied") == 1 })
	stays(t, "one applied answer and no queue run", func() bool { return got.count("applied") == 1 && r.runs() == 0 })
}

func TestTurnEndQueuesOnlyWhatTheHookLeft(t *testing.T) {
	r := newRig(t)
	r.append(r.turnStarted("turn-1"))
	var atRun [][2][]string
	r.answer = func(int, Command) (Exit, error) {
		r.mu.Lock()
		atRun = append(atRun, [2][]string{r.files("queued"), r.files("waiting")})
		r.mu.Unlock()
		return Exit{}, nil
	}
	s := r.open(r.config())
	var a, b told
	if err := s.Deliver(t.Context(), message("a", "message A"), a.settled); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "A waits in the inbox", func() bool { return len(r.files("waiting")) == 1 })
	context := r.runHook()
	if !strings.Contains(context, "message A") {
		t.Fatalf("the hook showed %q", context)
	}
	if err := s.Deliver(t.Context(), message("b", "message B"), b.settled); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "B waits in the inbox", func() bool { return len(r.files("waiting")) == 1 })
	left := r.files("waiting")[0]
	r.append(r.turnCompleted("turn-1"))
	waitFor(t, "B is applied", func() bool { return b.count("applied") == 1 })
	stays(t, "one queue run", func() bool { return r.runs() == 1 })
	r.mu.Lock()
	seen := atRun[0]
	r.mu.Unlock()
	if got := r.messages(); !slices.Equal(got, []string{"message B"}) {
		t.Fatalf("codex queue ran with %q, want only message B", got)
	}
	if !slices.Equal(seen[0], []string{left}) || slices.Contains(seen[1], left) {
		t.Fatalf("while codex queue ran, queued/ held %v and waiting/ %v; want %s moved to queued/", seen[0], seen[1], left)
	}
	if a.count("applied") != 0 {
		t.Fatal("A was applied before the rollout held its context")
	}
	r.append(r.hookContext(context))
	waitFor(t, "A is applied", func() bool { return a.count("applied") == 1 })
	stays(t, "still one queue run", func() bool { return r.runs() == 1 })
}

func TestSweepAndHookNeverBothTakeAMessage(t *testing.T) {
	for round := range 20 {
		r := newRig(t)
		r.append(r.turnStarted("turn-1"))
		s := r.open(r.config())
		got := make([]*told, 8)
		var texts []string
		for i := range got {
			got[i] = &told{}
			text := fmt.Sprintf("message %d of round %d", i, round)
			texts = append(texts, text)
			if err := s.Deliver(t.Context(), message(fmt.Sprint("m", i), text), got[i].settled); err != nil {
				t.Fatal(err)
			}
		}
		waitFor(t, "every message waits", func() bool { return len(r.files("waiting")) == len(texts) })
		var context string
		var hook sync.WaitGroup
		hook.Go(func() { context = r.runHook() })
		r.append(r.turnCompleted("turn-1"))
		hook.Wait()
		var hooked []string
		if context != "" {
			hooked = r.hookItems(context)
			r.append(r.hookContext(context))
		}
		waitFor(t, "every message is applied", func() bool {
			for _, each := range got {
				if each.count("applied") != 1 {
					return false
				}
			}
			return true
		})
		shown := append(slices.Clone(hooked), r.messages()...)
		slices.Sort(shown)
		want := slices.Clone(texts)
		slices.Sort(want)
		if !slices.Equal(shown, want) {
			t.Fatalf("round %d: the hook showed %q and codex queue %q; want each message once", round, hooked, r.messages())
		}
	}
}

func TestUnclearExitShownInTheRolloutIsNotQueuedAgain(t *testing.T) {
	r := newRig(t)
	r.answer = func(_ int, c Command) (Exit, error) {
		r.append(r.userInput(messageOf(c)))
		return Exit{Code: -1, Signal: "killed"}, nil
	}
	s := r.open(r.config())
	var got told
	if err := s.Deliver(t.Context(), message("m1", "a message that landed"), got.settled); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the message is applied", func() bool { return got.count("applied") == 1 })
	r.advance(time.Hour)
	stays(t, "one queue run", func() bool { return r.runs() == 1 && got.count("applied") == 1 })
}

func TestUnclearExitHeldInCodexsQueueIsNotQueuedAgain(t *testing.T) {
	for _, tc := range []struct {
		name   string
		client func(runAt time.Time) string
		held   bool
	}{
		{"an entry with no client id", func(time.Time) string { return "" }, true},
		{"an entry made by the run", func(at time.Time) string { return uuidV7At(at.Add(3 * time.Second)) }, true},
		{"an entry made before the run", func(at time.Time) string { return uuidV7At(at.Add(-time.Minute)) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.answer = func(_ int, c Command) (Exit, error) {
				r.mu.Lock()
				r.queued = append(r.queued, Queued{ID: "queued-1", ClientID: tc.client(r.now), Text: messageOf(c)})
				r.mu.Unlock()
				return Exit{Code: 2, Stderr: "Error: the connection to Codex was reset\n"}, nil
			}
			s := r.open(r.config())
			var got told
			if err := s.Deliver(t.Context(), message("m1", "a message that Codex holds"), got.settled); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "codex queue ran", func() bool { return r.runs() == 1 })
			if !tc.held {
				stays(t, "one run and no applied answer", func() bool { return r.runs() == 1 && got.onlyWaiting() })
				return
			}
			waitFor(t, "the message is applied", func() bool { return got.count("applied") == 1 })
			r.advance(time.Hour)
			stays(t, "one queue run", func() bool { return r.runs() == 1 && got.count("applied") == 1 })
		})
	}
}

func TestUnclearExitWithNoEvidenceWaitsWhileItMayStillLand(t *testing.T) {
	r := newRig(t)
	r.answer = killed
	s := r.open(r.config())
	var got told
	if err := s.Deliver(t.Context(), message("m1", "a message that lands late"), got.settled); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "codex queue ran", func() bool { return r.runs() == 1 })
	stays(t, "one run and no applied answer", func() bool { return r.runs() == 1 && got.onlyWaiting() })
	r.advance(9 * time.Second)
	stays(t, "one run and no applied answer nine seconds later", func() bool { return r.runs() == 1 && got.onlyWaiting() })
	r.append(r.userInput("a message that lands late"))
	waitFor(t, "the message is applied", func() bool { return got.count("applied") == 1 })
	r.advance(time.Hour)
	stays(t, "still one run", func() bool { return r.runs() == 1 })
}

func TestUnclearExitWithNoEvidenceAfterTheWindowIsQueuedOnceMoreAsAPossibleRepeat(t *testing.T) {
	r := newRig(t)
	r.answer = func(n int, c Command) (Exit, error) {
		if n == 1 {
			return Exit{Code: -1, Signal: "killed"}, nil
		}
		return Exit{}, nil
	}
	s := r.open(r.config())
	var got told
	if err := s.Deliver(t.Context(), message("m1", "a message that never landed"), got.settled); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "codex queue ran", func() bool { return r.runs() == 1 })
	r.advance(11 * time.Second)
	waitFor(t, "the message is applied", func() bool { return got.count("applied") == 1 })
	r.advance(time.Hour)
	stays(t, "two runs", func() bool { return r.runs() == 2 && got.count("applied") == 1 })
	if got := r.messages(); got[1] != "a message that never landed\n"+repeatLine {
		t.Fatalf("the second run said %q", got[1])
	}
}

func TestUnreadableQueueHoldsAnUnclearMessage(t *testing.T) {
	r := newRig(t)
	r.answer = killed
	r.queueErr = errors.New("app-server: thread/queue/list had no answer after 10000 ms")
	s := r.open(r.config())
	var got told
	if err := s.Deliver(t.Context(), message("m1", "a message nobody can place"), got.settled); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "codex queue ran", func() bool { return r.runs() == 1 })
	r.advance(time.Hour)
	stays(t, "one run and no applied answer", func() bool { return r.runs() == 1 && got.onlyWaiting() })
}

func TestQueueFullRefusalIsToldApartFromAnUnclearExit(t *testing.T) {
	for _, tc := range []struct {
		name string
		exit Exit
		runs int
	}{
		{"queue full", Exit{Code: 1, Stderr: queueFull}, 2},
		{"another failure with exit 1", Exit{Code: 1, Stderr: "Error: failed to queue session message: thread not found\n"}, 1},
		{"queue full with output", Exit{Code: 1, Stdout: "queued\n", Stderr: queueFull}, 1},
		{"queue full from a killed run", Exit{Code: -1, Signal: "killed", Stderr: queueFull}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.answer = func(n int, _ Command) (Exit, error) {
				if n == 1 {
					return tc.exit, nil
				}
				return Exit{}, nil
			}
			cfg := r.config()
			cfg.LandWithin = time.Hour
			s := r.open(cfg)
			var got told
			if err := s.Deliver(t.Context(), message("m1", "a message for a busy Codex"), got.settled); err != nil {
				t.Fatal(err)
			}
			waitFor(t, "codex queue ran", func() bool { return r.runs() == 1 })
			r.advance(time.Minute)
			if tc.runs == 2 {
				waitFor(t, "the message is applied", func() bool { return got.count("applied") == 1 })
			}
			stays(t, fmt.Sprintf("%d runs", tc.runs), func() bool { return r.runs() == tc.runs })
			if tc.runs == 1 && !got.onlyWaiting() {
				t.Fatalf("an unclear run was answered %q", got.all())
			}
		})
	}
}

func TestCrashAfterSavingTheAttemptDoesNotDeliverTwice(t *testing.T) {
	for _, tc := range []struct {
		name     string
		cliRan   bool
		status   string
		runsLate int
	}{
		{"the queue run landed", true, "already-applied", 0},
		{"the queue never ran", false, "applied", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			crashed := make(chan struct{})
			first := r.config()
			first.Run = func(context.Context, Command) (Exit, error) {
				close(crashed)
				runtime.Goexit()
				return Exit{}, nil
			}
			if err := r.open(first).Deliver(t.Context(), message("m1", "a message across a crash"), func(abi.Evidence) {}); err != nil {
				t.Fatal(err)
			}
			select {
			case <-crashed:
			case <-time.After(5 * time.Second):
				t.Fatal("the first sink never reached codex queue")
			}
			if tc.cliRan {
				r.append(r.userInput("a message across a crash"))
			}
			s := r.open(r.config())
			var got told
			if err := s.Deliver(t.Context(), message("m1", "a message across a crash"), got.settled); err != nil {
				t.Fatal(err)
			}
			if tc.cliRan {
				waitFor(t, "the message is answered", func() bool { return got.count(tc.status) == 1 })
				r.advance(time.Hour)
				stays(t, "no queue run", func() bool { return r.runs() == 0 })
				return
			}
			stays(t, "no queue run while the first may still land", func() bool { return r.runs() == 0 && got.onlyWaiting() })
			r.advance(2 * time.Minute)
			waitFor(t, "the message is answered", func() bool { return got.count(tc.status) == 1 })
			r.advance(time.Hour)
			stays(t, "one queue run", func() bool { return r.runs() == tc.runsLate })
			if got := r.messages(); got[0] != "a message across a crash\n"+repeatLine {
				t.Fatalf("the run after the crash said %q", got[0])
			}
		})
	}
}

func TestWithdrawDropsAMessageStillWaiting(t *testing.T) {
	r := newRig(t)
	r.append(r.turnStarted("turn-1"))
	s := r.open(r.config())
	var got told
	if err := s.Deliver(t.Context(), message("m1", "a message that is taken back"), got.settled); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the message waits", func() bool { return len(r.files("waiting")) == 1 })
	s.Withdraw("m1", "the person stopped it")
	if left := r.files("waiting"); len(left) != 0 {
		t.Fatalf("waiting/ still holds %v", left)
	}
	r.append(r.turnCompleted("turn-1"))
	stays(t, "no queue run and no answer", func() bool { return r.runs() == 0 && len(got.all()) == 0 })
}

func TestWithdrawKeepsAMessageTheHookTook(t *testing.T) {
	r := newRig(t)
	r.append(r.turnStarted("turn-1"))
	s := r.open(r.config())
	var got told
	if err := s.Deliver(t.Context(), message("m1", "a message the hook showed"), got.settled); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the message waits", func() bool { return len(r.files("waiting")) == 1 })
	context := r.runHook()
	s.Withdraw("m1", "the person stopped it")
	if len(r.files("taken")) != 1 {
		t.Fatalf("taken/ holds %v after the withdrawal", r.files("taken"))
	}
	r.append(r.hookContext(context))
	waitFor(t, "the message is applied", func() bool { return got.count("applied") == 1 })
}

func TestHookTakeWhoseHookEndedWithoutShowingItIsGivenAgainAsAPossibleRepeat(t *testing.T) {
	r := newRig(t)
	r.append(r.turnStarted("turn-1"))
	s := r.open(r.config())
	var got told
	if err := s.Deliver(t.Context(), message("m1", "a message the hook lost"), got.settled); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the message waits", func() bool { return len(r.files("waiting")) == 1 })
	name := r.files("waiting")[0]
	if context := r.runHook(); context == "" {
		t.Fatal("the hook took nothing")
	}
	ended := exec.Command(testExecutable(t))
	ended.Env = []string{fakeCodexVar + "=" + t.TempDir()}
	_ = ended.Run()
	notes, err := filepath.Glob(filepath.Join(r.data, "codex-inbox", thread, "takes", name, "*.json"))
	if err != nil || len(notes) != 1 {
		t.Fatalf("the hook left take notes %v (%v)", notes, err)
	}
	var note map[string]any
	data, err := os.ReadFile(notes[0])
	if err != nil || json.Unmarshal(data, &note) != nil {
		t.Fatalf("the take note reads %q (%v)", data, err)
	}
	hook, ok := note["hook"].(map[string]any)
	if !ok {
		t.Fatalf("the take note names no hook process: %q", data)
	}
	hook["pid"] = ended.Process.Pid
	writeJSON(t, notes[0], note)
	if err := os.RemoveAll(filepath.Join(r.data, "codex-inbox", thread, "finished")); err != nil {
		t.Fatal(err)
	}
	r.append(r.turnCompleted("turn-1"))
	waitFor(t, "the message is applied", func() bool { return got.count("applied") == 1 })
	stays(t, "one queue run", func() bool { return r.runs() == 1 })
	if got := r.messages(); got[0] != "a message the hook lost\n"+repeatLine {
		t.Fatalf("codex queue got %q", got[0])
	}
}

func TestLongMessageGoesToCodexAsItsHeadAndAFile(t *testing.T) {
	r := newRig(t)
	s := r.open(r.config())
	text := strings.Repeat("x", 100*1024)
	var got told
	if err := s.Deliver(t.Context(), message("m1", text), got.settled); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the message is applied", func() bool { return got.count("applied") == 1 })
	spilled, err := filepath.Glob(filepath.Join(r.data, "codex-long-messages", "*.txt"))
	if err != nil || len(spilled) != 1 {
		t.Fatalf("codex-long-messages holds %v (%v)", spilled, err)
	}
	want := strings.Repeat("x", 8000) + "\n\n[This message is 102400 bytes long; the whole of it is in " + spilled[0] + ".]"
	if got := r.messages(); len(got) != 1 || got[0] != want {
		t.Fatalf("codex queue got %d runs, the first %d bytes long", len(got), len(got[0]))
	}
	whole, err := os.ReadFile(spilled[0])
	if err != nil || string(whole) != text {
		t.Fatalf("the spilled file holds %d bytes (%v)", len(whole), err)
	}
}
