package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

func TestLatticeMaintenanceSavesAndFetches(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir, _ := latticeTestWorkspaces(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var saves int
		var fetched [][]string
		run := latticeLoopRunner(func(c workspace.Command) workspace.Result {
			fetched = append(fetched, c.Argv)
			return workspace.Result{}
		})
		queue := newLatticeSaveQueue(dir)
		go queue.serve(ctx, func(string) latticeSaveReport {
			saves++
			return latticeSaveReport{State: "recorded"}
		})
		go followLattice(ctx, run, dir, t.Logf)
		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		want := [][]string{{"jj", "lattice", "fetch", "-R", dir}}
		if saves != 0 || !slices.EqualFunc(fetched, want, slices.Equal) {
			t.Errorf("an idle workspace made %d saves and ran %v, want 0 saves and %q", saves, fetched, want)
		}
	})
}

func TestLatticeSaveScheduleDebouncesAndCapsContinuousWrites(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir := "/legion/workspaces/acme/widgets/demo-1"
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		queue := newLatticeSaveQueue(dir)
		began := time.Now()
		var saves []time.Duration
		go queue.serve(ctx, func(string) latticeSaveReport {
			saves = append(saves, time.Since(began))
			return latticeSaveReport{State: "recorded"}
		})
		check := func(want ...time.Duration) {
			t.Helper()
			synctest.Wait()
			if !slices.Equal(saves, want) {
				t.Fatalf("save start times = %v, want %v", saves, want)
			}
		}
		queue.enqueue(dir, false)
		time.Sleep(300 * time.Millisecond)
		queue.enqueue(dir, false)
		time.Sleep(499 * time.Millisecond)
		check()
		time.Sleep(time.Millisecond)
		check(800 * time.Millisecond)
		for range 20 {
			queue.enqueue(dir, false)
			time.Sleep(250 * time.Millisecond)
		}
		check(800*time.Millisecond, 5800*time.Millisecond)
		for range 20 {
			queue.enqueue(dir, false)
			time.Sleep(250 * time.Millisecond)
		}
		check(800*time.Millisecond, 5800*time.Millisecond, 10800*time.Millisecond)
		time.Sleep(20 * time.Second)
		check(800*time.Millisecond, 5800*time.Millisecond, 10800*time.Millisecond)
		t.Logf("save start times on the fake clock: %v", saves)
	})
}

func TestLatticeSaveCoalescesRequestsAndOutlivesTheToolWait(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		dir, _ := latticeTestWorkspaces(t)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		queue := newLatticeSaveQueue(dir)
		first, second := make(chan struct{}), make(chan struct{})
		starts, completions := 0, 0
		go queue.serve(ctx, func(string) latticeSaveReport {
			starts++
			var release <-chan struct{}
			switch starts {
			case 1:
				release = first
			case 2:
				release = second
			}
			if release != nil {
				select {
				case <-release:
				case <-ctx.Done():
				}
			}
			completions++
			return latticeSaveReport{State: "recorded"}
		})
		request := func() *httptest.ResponseRecorder {
			res := httptest.NewRecorder()
			body, _ := json.Marshal(map[string]string{"cwd": dir})
			req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/save", strings.NewReader(string(body)))
			go queue.serveRequest(res, req)
			return res
		}
		old := request()
		synctest.Wait()
		if starts != 1 || completions != 0 {
			t.Fatalf("first request started %d saves and completed %d", starts, completions)
		}
		later, latest := request(), request()
		synctest.Wait()
		time.Sleep(2 * time.Second)
		synctest.Wait()
		for _, result := range []*httptest.ResponseRecorder{old, later, latest} {
			if !strings.Contains(result.Body.String(), `"state":"local"`) ||
				!strings.Contains(result.Body.String(), "2 s wait expired") ||
				!strings.Contains(result.Body.String(), "workspace changes since the last confirmed save") ||
				!strings.Contains(result.Body.String(), "/legion/scratch") {
				t.Errorf("timed out result = %s", result.Body)
			}
		}
		if starts != 1 || completions != 0 {
			t.Errorf("before releasing the first save, %d started and %d completed", starts, completions)
		}
		close(first)
		synctest.Wait()
		if starts != 2 || completions != 1 {
			t.Errorf("after releasing the first save, %d started and %d completed", starts, completions)
		}
		close(second)
		synctest.Wait()
		if starts != 2 || completions != 2 {
			t.Errorf("the three timed-out requests left %d starts and %d completions, want 2 of each", starts, completions)
		}
	})
}

func TestLatticeMaintenanceOffCreatesNoSocketOrSave(t *testing.T) {
	t.Parallel()
	dir, _ := latticeTestWorkspaces(t)
	socketRoot := t.TempDir()
	run := latticeLoopRunner(func(c workspace.Command) workspace.Result {
		t.Errorf("flag-off launcher ran %q", c.Argv)
		return workspace.Result{}
	})
	socket, done := serveLattice(t.Context(), Config{Workspace: dir, WatchmanDir: socketRoot, containerInit: func() bool { return true }}, "", run, t.Logf)
	select {
	case <-done:
	default:
		t.Fatal("flag-off launcher started maintenance")
	}
	entries, err := os.ReadDir(socketRoot)
	if err != nil || len(entries) != 0 || socket != "" {
		t.Fatalf("flag-off launcher returned socket %q and left %v: %v", socket, entries, err)
	}
}

func latticeTestWorkspaces(t *testing.T) (string, string) {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "workspaces/acme/widgets/demo-1")
	store := filepath.Join(dir, ".jj/repo/store")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "lattice.toml"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	task := dir + ".part"
	if err := os.MkdirAll(filepath.Join(task, ".jj"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(task, ".jj/repo"), []byte(filepath.Join(dir, ".jj/repo")), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir, task
}

func TestLatticeSavesObserveToolWrites(t *testing.T) {
	t.Parallel()
	dir, task := latticeTestWorkspaces(t)
	socketRoot := testtmp.Dir(t, "lattice-save-0123456789/sock")
	calls := make(chan workspace.Command, 8)
	run := latticeLoopRunner(func(c workspace.Command) workspace.Result {
		calls <- c
		return workspace.Result{Stdout: `{"state":"RECORDED","scratchNotSaved":true}`}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	_, done := serveLattice(ctx, Config{Workspace: dir, WatchmanDir: socketRoot, containerInit: func() bool { return true }}, "https://lattice.example.test", run, t.Logf)
	defer func() { cancel(); <-done }()
	for _, script := range []string{"mkdir newdir && printf changed > newdir/tool-output", "printf more >> newdir/tool-output"} {
		command := exec.CommandContext(ctx, "sh", "-c", script)
		command.Dir = task
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("writing tool: %v: %s", err, output)
		}
		for _, want := range []string{task, dir} {
			select {
			case call := <-calls:
				if call.Dir != want || len(call.Argv) < 2 || call.Argv[1] != "save" {
					t.Fatalf("save after tool write = %v in %s, want save in %s", call.Argv, call.Dir, want)
				}
			case <-ctx.Done():
				t.Fatalf("no save after tool write in %s (%s)", want, runtime.GOOS)
			}
		}
	}
	kernel, err := os.ReadFile("/proc/sys/kernel/osrelease")
	if err == nil {
		t.Logf("observed tool subprocess write on kernel %s", strings.TrimSpace(string(kernel)))
	}
}

func TestLatticeSavesObserveScratchSubprocessWrites(t *testing.T) {
	t.Parallel()
	dir, _ := latticeTestWorkspaces(t)
	root := filepath.Join(dir, "../../../..")
	socketRoot := testtmp.Dir(t, "lattice-scratch/socket")
	calls := make(chan workspace.Command, 8)
	run := latticeLoopRunner(func(c workspace.Command) workspace.Result {
		calls <- c
		return workspace.Result{Stdout: `{"state":"RECORDED"}`}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, done := serveLattice(ctx, Config{Workspace: dir, WatchmanDir: socketRoot, containerInit: func() bool { return true }}, "https://lattice.example.test", run, t.Logf)
	defer func() { cancel(); <-done }()
	for _, script := range []string{
		"mkdir -p scratch/nested && printf first > scratch/nested/tool-output",
		"printf second >> scratch/nested/tool-output",
	} {
		command := exec.CommandContext(ctx, "sh", "-ec", script)
		command.Dir = root
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("writing to scratch: %v: %s", err, output)
		}
		select {
		case call := <-calls:
			if call.Dir != dir || call.Argv[1] != "save" {
				t.Fatalf("scratch-only write started %q in %s, want issue save in %s", call.Argv, call.Dir, dir)
			}
			t.Logf("scratch-only subprocess write started a save in %s", call.Dir)
		case <-ctx.Done():
			t.Fatalf("no issue save after scratch-only subprocess write %q", script)
		}
	}
}

func TestLatticeSocketReportsDurability(t *testing.T) {
	t.Parallel()
	dir, task := latticeTestWorkspaces(t)
	socketRoot := testtmp.Dir(t, "lattice-save-0123456789/sock")
	var calls []workspace.Command
	var logs []string
	var mu sync.Mutex
	run := latticeLoopRunner(func(c workspace.Command) workspace.Result {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, c)
		if c.Dir == task {
			return workspace.Result{ExitCode: 1, Stdout: `{"state":"STORED","scratchNotSaved":true,"notCaptured":["bWlzc2luZy50eHQ="]}`}
		}
		if len(calls) == 3 {
			return workspace.Result{ExitCode: 1, Stderr: "UNAVAILABLE: save unavailable"}
		}
		if len(calls) == 4 {
			return workspace.Result{Stdout: `{"state":"RECORDED","scratchNotSaved":true}`}
		}
		return workspace.Result{Stdout: `{"state":"RECORDED"}`}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	socket, done := serveLattice(ctx, Config{Workspace: dir, WatchmanDir: socketRoot, containerInit: func() bool { return true }}, "https://lattice.example.test", run, func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(format, args...))
		t.Logf(format, args...)
	})
	defer func() { cancel(); <-done }()
	info, err := os.Stat(filepath.Dir(socket))
	if socket == "" || err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("the launcher exposed no save socket in a private directory: %q: %v", socket, err)
	}
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	post := func(cwd string, want int) map[string]any {
		t.Helper()
		payload, _ := json.Marshal(map[string]string{"cwd": cwd})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/save", strings.NewReader(string(payload)))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != want {
			t.Fatalf("save from %s had HTTP status %d, want %d", cwd, resp.StatusCode, want)
		}
		if want != http.StatusOK {
			return nil
		}
		var answer map[string]any
		if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
			t.Fatal(err)
		}
		return answer
	}
	post(filepath.Dir(dir), http.StatusBadRequest)
	answer := post(filepath.Join(task, "subdir"), http.StatusOK)
	if answer["state"] != "stored" || !strings.Contains(fmt.Sprint(answer["notCovered"]), "missing.txt") ||
		strings.Contains(fmt.Sprint(answer["notCovered"]), "/legion/scratch") {
		t.Errorf("task tool save response with scratch carried by issue save = %v", answer)
	}
	failed := post(dir, http.StatusOK)
	if failed["state"] != "local" || failed["reason"] != "save command failed" ||
		!strings.Contains(fmt.Sprint(failed["notCovered"]), "demo-1 workspace changes") ||
		!strings.Contains(fmt.Sprint(failed["notCovered"]), "/legion/scratch") {
		t.Fatalf("failed save response = %v", failed)
	}
	if skipped := post(dir, http.StatusOK); skipped["state"] != "recorded" ||
		!strings.Contains(fmt.Sprint(skipped["notCovered"]), "/legion/scratch") {
		t.Errorf("recorded save with scratch skipped = %v", skipped)
	}
	again := post(dir, http.StatusOK)
	if paths, ok := again["notCovered"].([]any); again["state"] != "recorded" || !ok || len(paths) != 0 {
		t.Errorf("recorded save with scratch carried = %v, want an empty notCovered array", again)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != 5 || calls[0].Dir != task || calls[1].Dir != dir || calls[2].Dir != dir || calls[3].Dir != dir || calls[4].Dir != dir {
		t.Fatalf("save calls = %v, want the task, the standalone issue workspace, and three further issue saves", calls)
	}
	if !slices.ContainsFunc(logs, func(line string) bool {
		return strings.Contains(line, dir) && strings.Contains(line, "UNAVAILABLE")
	}) {
		t.Fatalf("launcher omitted the failed issue save diagnostic: %q", logs)
	}
	want := []string{"/opt/lattice/bin/vwsd", "save", "--repo", "acme/widgets", "--workspace", "demo-1.part", "--workspace-path", task, "--lattice-server", "https://lattice.example.test", "--lattice-ca-file", "/etc/lattice/ca.crt", "--lattice-token-file", "/var/run/secrets/lattice/token", "--scratch-dir", "", "--state-dir", filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(dir)))), "lattice-saves/acme/widgets/demo-1.part"), "--wait", "30s"}
	if !slices.Equal(calls[0].Argv, want) {
		t.Fatalf("task save command = %q, want %q", calls[0].Argv, want)
	}
	root := filepath.Join(dir, "../../../..")
	want = []string{"/opt/lattice/bin/vwsd", "save", "--repo", "acme/widgets", "--workspace", "demo-1", "--workspace-path", dir, "--lattice-server", "https://lattice.example.test", "--lattice-ca-file", "/etc/lattice/ca.crt", "--lattice-token-file", "/var/run/secrets/lattice/token", "--scratch-dir", filepath.Join(root, "scratch"), "--state-dir", filepath.Join(root, "lattice-saves/acme/widgets/demo-1"), "--wait", "30s"}
	if !slices.Equal(calls[1].Argv, want) {
		t.Errorf("issue save command = %q, want %q", calls[1].Argv, want)
	}
}

type latticeLoopRunner func(workspace.Command) workspace.Result

func (r latticeLoopRunner) Run(_ context.Context, c workspace.Command) (workspace.Result, error) {
	return r(c), nil
}
func (latticeLoopRunner) Timeout() time.Duration { return time.Minute }
