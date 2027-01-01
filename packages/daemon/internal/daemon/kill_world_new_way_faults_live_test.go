//go:build e2e && linux

package daemon

import (
	"bytes"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func (w *killWorld) losePod() *killWorldPod {
	w.t.Helper()
	w.mu.Lock()
	lost := w.running
	lost.lost = true
	w.mu.Unlock()
	w.t.Cleanup(func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		lost.gone = true
		_ = lost.launcher.Process.Kill()
	})
	w.kube.mu.Lock()
	w.kube.deleteLocked("pods", w.pod)
	w.kube.mu.Unlock()
	w.t.Logf("%s the cluster lost pod %s, whose launcher goes on", time.Now().UTC().Format(time.TimeOnly), lost.uid)
	return lost
}

type killWorldKept struct {
	Path, Content string
}

func (w *killWorld) keptOf(session string) []killWorldKept {
	w.t.Helper()
	return slices.DeleteFunc(killWorldRows[killWorldKept](w, w.pool, `select path, content || coalesce((select string_agg(p.content, '' order by p.start_offset)
		from omp_session_files_parts p where p.path = f.path), '') from omp_session_files f order by path`),
		func(row killWorldKept) bool { return !strings.Contains(row.Path, session) })
}

func keptHolds(rows []killWorldKept, text string) bool {
	return slices.ContainsFunc(rows, func(row killWorldKept) bool { return strings.Contains(row.Content, text) })
}

func (w *killWorld) takenOver(at string) {
	t := w.t
	t.Helper()
	dir := filepath.Join(w.way.shared, killWorldLost)
	if err := errors.Join(os.Mkdir(dir, 0o700), os.WriteFile(filepath.Join(w.way.shared, killWorldLose), []byte(at), 0o600)); err != nil {
		t.Fatal(err)
	}
	firstOf := func() (run killWorldAgentRun) {
		if runs := readKillWorldLines[killWorldAgentRun](t, filepath.Join(dir, "agents.jsonl")); len(runs) > 0 {
			run = runs[0]
		}
		return run
	}
	w.openTheTask()
	w.comes("the first program waits at "+at, func() bool {
		_, err := os.Stat(filepath.Join(dir, "reached"))
		return err == nil && (at != killWorldSaved || keptHolds(w.keptOf(firstOf().Session), killWorldEarlier))
	})
	before := w.keptOf("")
	t.Logf("before the loss the first program is %+v and the database holds %+v", firstOf(), before)
	lost := w.losePod()
	w.comes("the second program has a conversation", func() bool { return len(w.agentRuns()) > 0 })
	t.Logf("%s the second program has its conversation: %+v", time.Now().UTC().Format(time.TimeOnly), w.agentRuns())
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	w.comes("the first program writes in its conversation after the loss", func() bool {
		first := firstOf()
		if first.Session == "" {
			return false
		}
		files, err := filepath.Glob(filepath.Join(lost.outside(first.State), "claude/projects/*", first.Session+".jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		return slices.ContainsFunc(files, func(file string) bool {
			body, err := os.ReadFile(file)
			return err == nil && bytes.Contains(body, []byte(killWorldLater))
		})
	})
	t.Logf("%s the first program wrote in its conversation %s", time.Now().UTC().Format(time.TimeOnly), firstOf().Session)
	time.Sleep(10 * time.Second)
	w.mu.Lock()
	starts := lost.starts
	w.mu.Unlock()
	if starts != 1 {
		t.Errorf("the launcher of the lost pod started %d times, so it did not live through its own writes", starts)
	}
	journals := filepath.Join(w.way.shared, "records/journals")
	journal, err := os.ReadFile(filepath.Join(lost.outside(firstOf().State), "agent/journal/state.json"))
	if err := errors.Join(err, os.MkdirAll(journals, 0o700), os.WriteFile(filepath.Join(journals, "lost.json"), journal, 0o600)); err != nil {
		t.Fatal(err)
	}
	w.ends(1, 1)
	first, second := firstOf().Session, w.agentRuns()[0].Session
	kept, held := w.keptOf(first), w.keptOf(second)
	t.Logf("the database holds of the first conversation %s: %+v", first, kept)
	t.Logf("the database holds of the second conversation %s: %+v", second, held)
	if !keptHolds(held, "The task is done.") {
		t.Error("the database lacks the end of the second program's conversation")
	}
	if keptHolds(kept, killWorldLater) || at == killWorldBeforeOpen && len(kept) != 0 {
		t.Errorf("the launcher of the lost pod saved its conversation %s after the second launcher took the role", first)
	}
}

func TestATaskInTheNewWayWhosePodIsLostBeforeItsConversation(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	w.takenOver(killWorldBeforeOpen)
}

func TestATaskInTheNewWayWhosePodIsLostBeforeItsFirstSave(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	w.takenOver(killWorldOpened)
}

func TestATaskInTheNewWayWhosePodIsLostAfterItsFirstSave(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	w.takenOver(killWorldSaved)
}

const killWorldTwoTasks = ":::plan_task{#line role=\"implementer\" agent=\"writer\" merges=\"false\"}\nWrite one line of work.\n:::\n\n" +
	":::plan_task{#next role=\"implementer\" agent=\"writer\" needs=\"dispatch://ISSUE/artifact/plan-md#b-line\" merges=\"false\"}\nWrite the next line of work.\n:::\n"

type killWorldTry struct {
	At    time.Time
	Path  string
	Taken int
	Said  string
}

func withoutAFinalAnswer(w *killWorld) {
	t := w.t
	t.Helper()
	target, err := url.Parse(w.baseURL)
	if err != nil {
		t.Fatal(err)
	}
	through := httputil.NewSingleHostReverseProxy(target)
	through.FlushInterval = -1
	front := httptest.NewUnstartedServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || !strings.HasSuffix(r.URL.Path, "/reports") {
			through.ServeHTTP(rw, r)
			return
		}
		try := killWorldTry{At: time.Now().UTC(), Path: r.URL.Path}
		w.mu.Lock()
		number := len(w.way.tries)
		w.way.tries = append(w.way.tries, try)
		w.mu.Unlock()
		said := "503 without a look at it"
		taken := httptest.NewRecorder()
		if number != 0 && number != 2 {
			through.ServeHTTP(taken, r)
			said = "the connection broke after Dispatch had answered"
		}
		if number > 2 {
			said = "Dispatch's own answer"
		}
		w.mu.Lock()
		w.way.tries[number].Taken, w.way.tries[number].Said = taken.Code, said
		if number == 0 || number == 2 {
			w.way.tries[number].Taken = 0
		}
		w.mu.Unlock()
		switch number {
		case 0, 2:
			http.Error(rw, "Dispatch is not available", http.StatusServiceUnavailable)
		case 1:
			panic(http.ErrAbortHandler)
		default:
			for name, values := range taken.Header() {
				rw.Header()[name] = values
			}
			rw.WriteHeader(taken.Code)
			_, _ = rw.Write(taken.Body.Bytes())
		}
	}))
	_ = front.Listener.Close()
	front.Listener = w.front
	front.Start()
	t.Cleanup(front.Close)
	w.cfg.DispatchURL = front.URL
}

func TestATaskInTheNewWayWhoseReportGetsNoFinalAnswer(t *testing.T) {
	t.Parallel()
	w := newKillWorld(t, inTheNewWay, withoutAFinalAnswer)
	t.Cleanup(w.tell)
	t.Cleanup(w.tellTheTask)
	w.way.plan, w.way.tasks = strings.ReplaceAll(killWorldTwoTasks, "ISSUE", w.key), 2
	w.openTheTask()
	w.finish(1, 2)
	w.mu.Lock()
	tries := slices.Clone(w.way.tries)
	w.mu.Unlock()
	for _, try := range tries {
		t.Logf("%s a report went to %s: Dispatch said %d; %s", try.At.Format("15:04:05.000"), try.Path, try.Taken, try.Said)
	}
	launches, counted := w.taskLaunches(), w.countedReports()
	t.Logf("the launches are %+v and the counted reports %+v", launches, counted)
	if len(tries) != 5 {
		t.Fatalf("the reports went out %d times, want four times for the first and once for the second", len(tries))
	}
	for number, try := range tries {
		if same := try.Path == tries[0].Path; same != (number < 4) {
			t.Errorf("try %d went to %s, the first to %s", number+1, try.Path, tries[0].Path)
		}
	}
	if len(counted) != 2 || counted[0].Attempt == counted[1].Attempt {
		t.Errorf("Dispatch counts %+v; want one report for each task", counted)
	}
	if !slices.ContainsFunc(w.agentCommands(), func(c killWorldCommand) bool {
		return c.Command == "report" && strings.Contains(c.Output, `"saved":true`) && !strings.Contains(c.Output, `"status"`)
	}) {
		t.Error("no report command said that its report is saved without a final answer")
	}
}
