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
	"sync/atomic"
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
		queue.enqueue(dir, false, "a change to", dir)
		time.Sleep(300 * time.Millisecond)
		queue.enqueue(dir, false, "a change to", dir)
		time.Sleep(499 * time.Millisecond)
		check()
		time.Sleep(time.Millisecond)
		check(800 * time.Millisecond)
		for range 20 {
			queue.enqueue(dir, false, "a change to", dir)
			time.Sleep(250 * time.Millisecond)
		}
		check(800*time.Millisecond, 5800*time.Millisecond)
		for range 20 {
			queue.enqueue(dir, false, "a change to", dir)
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

// An operator's runtime.kubernetes.pod.env may set LEGION_LATTICE_SERVER in a pod whose workspace
// uses no Lattice, and the daemon then sends it in each start too. The role gets it as before
// Lattice, and no LEGION_LATTICE_WORKSPACE or save socket, not even when the container or the start
// carries a LEGION_LATTICE_WORKSPACE. A role of a Lattice issue workspace gets the launcher's own
// LEGION_LATTICE_WORKSPACE, whatever the start carried.
func TestAnOperatorLatticeServerInAGitWorkspaceReachesNoRole(t *testing.T) {
	// Not parallel: t.Setenv sets the roles container's environment the launcher reads.
	const operator = "https://lattice.operator.example"
	const spoofed = "/legion/workspaces/spoofed"
	// The name, not workspace.LatticeWorkspaceEnv, so that the test also builds where the fix is absent.
	const latticeWorkspace = "LEGION_LATTICE_WORKSPACE"
	const expansion = "${" + workspace.LatticeServerEnv + "-unset} ${" + latticeWorkspace + "-unset} ${" + latticeSaveSocketVariable + "-unset}"
	start := []string{workspace.LatticeServerEnv + "=" + operator, latticeWorkspace + "=" + spoofed}
	t.Run("a Git workspace", func(t *testing.T) {
		t.Setenv(workspace.LatticeServerEnv, operator)
		t.Setenv(latticeWorkspace, spoofed)
		g := newRig(t)
		if got, want := g.told(1, expansion, start, ""), operator+" unset unset"; got != want {
			t.Errorf("a role of a Git workspace is told %q, want %q: the operator's server as before Lattice, no Lattice workspace and no save socket", got, want)
		}
		if got := os.Getenv(latticeWorkspace); got != "" {
			t.Errorf("the launcher of a Git workspace keeps %s=%q for the commands it starts, want it unset", latticeWorkspace, got)
		}
	})
	t.Run("a Lattice issue workspace", func(t *testing.T) {
		t.Setenv(workspace.LatticeServerEnv, operator)
		dir, _ := latticeTestWorkspaces(t)
		g := newSessionRig(t, Config{Workspace: dir})
		if got, want := g.told(1, expansion, start, ""), operator+" "+dir+" unset"; got != want {
			t.Errorf("a role of a Lattice issue workspace is told %q, want %q", got, want)
		}
	})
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

// A save receipt names the working copy it reports. With two task copies, a later recorded save of
// copy B does not cover copy A, whose own save stayed local, and a tool that wrote a path in copy A
// from copy B gets copy A's receipt.
func TestALatticeSaveReceiptNamesTheWorkingCopyItReports(t *testing.T) {
	t.Parallel()
	dir, _ := latticeTestWorkspaces(t)
	copyA, copyB := dir+".a", dir+".b"
	for _, task := range []string{copyA, copyB} {
		if err := os.MkdirAll(filepath.Join(task, ".jj"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(task, ".jj/repo"), []byte(filepath.Join(dir, ".jj/repo")), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	socketRoot := testtmp.Dir(t, "lattice-save-0123456789/sock")
	run := latticeLoopRunner(func(c workspace.Command) workspace.Result {
		if c.Dir == copyA {
			return workspace.Result{ExitCode: 1, Stderr: "UNAVAILABLE: save unavailable"}
		}
		return workspace.Result{Stdout: `{"state":"RECORDED"}`}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	socket, done := serveLattice(ctx, Config{Workspace: dir, WatchmanDir: socketRoot, containerInit: func() bool { return true }}, "https://lattice.example.test", run, t.Logf)
	defer func() { cancel(); <-done }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	client := &http.Client{Transport: transport}
	type receipt struct {
		WorkingCopy string   `json:"workingCopy"`
		State       string   `json:"state"`
		NotCovered  []string `json:"notCovered"`
	}
	ask := func(request map[string]string) receipt {
		t.Helper()
		payload, _ := json.Marshal(request)
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/save", strings.NewReader(string(payload)))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("save request %v had HTTP status %d, want 200", request, resp.StatusCode)
		}
		var answer receipt
		if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
			t.Fatal(err)
		}
		return answer
	}
	if a := ask(map[string]string{"cwd": copyA}); a.WorkingCopy != copyA || a.State != "local" {
		t.Errorf("the receipt of a tool in copy A = %+v, want copy A (%s) and local", a, copyA)
	}
	if b := ask(map[string]string{"cwd": filepath.Join(copyB, "src")}); b.WorkingCopy != copyB || b.State != "recorded" {
		t.Errorf("the later receipt of a tool in copy B = %+v, want copy B (%s) and recorded: it covers copy B alone", b, copyB)
	}
	written := filepath.Join(copyA, "notes.txt")
	if cross := ask(map[string]string{"cwd": copyB, "path": written}); cross.WorkingCopy != copyA || cross.State != "local" {
		t.Errorf("the receipt of a tool in copy B that wrote %s = %+v, want copy A (%s) and local", written, cross, copyA)
	}
	outside := filepath.Join(t.TempDir(), "notes.txt")
	if other := ask(map[string]string{"cwd": copyB, "path": outside}); other.WorkingCopy != copyB || other.State != "recorded" {
		t.Errorf("the receipt of a tool in copy B that wrote %s outside the working copies = %+v, want copy B (%s)", outside, other, copyB)
	}
}

// TestALatticeSaveAnswerNamesARoleWhoseOwnRepositoryConfigChanged: the contained save loads the
// provisioned Jujutsu repository config, so a role's change to its own copy is not in the save. The
// answer names that role's config and no role whose copy matches, and the launcher copies no config.
func TestALatticeSaveAnswerNamesARoleWhoseOwnRepositoryConfigChanged(t *testing.T) {
	t.Parallel()
	dir, task := latticeTestWorkspaces(t)
	const id = "4f1c0de"
	if err := os.WriteFile(filepath.Join(dir, ".jj/repo/config-id"), []byte(id+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	rolesDir, homeMounts := t.TempDir(), t.TempDir()
	repoConfig := func(configHome string) string { return filepath.Join(configHome, "jj", "repos", id, "config.toml") }
	own := func(role string) string {
		return repoConfig(filepath.Join(rolesDir, RoleHomesDir, role, RoleConfigHomeDir))
	}
	write := func(path, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	provisioned, changed := "[user]\nname = \"Legion\"\n", "[user]\nname = \"Legion\"\n[aliases]\nmine = [\"log\"]\n"
	write(repoConfig(filepath.Join(homeMounts, ConfigHomeDir)), provisioned)
	write(own("implementer"), changed)
	write(own("tester"), provisioned)
	if err := os.MkdirAll(filepath.Dir(own("planner")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(own("tester"), own("planner")); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var logs []string
	run := latticeLoopRunner(func(workspace.Command) workspace.Result { return workspace.Result{Stdout: `{"state":"RECORDED"}`} })
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cfg := Config{
		Workspace: dir, WatchmanDir: testtmp.Dir(t, "lattice-roles/sock"), RolesDir: rolesDir,
		Roles: []string{"implementer", "planner", "reviewer", "tester"}, roleHomeMounts: homeMounts, containerInit: func() bool { return true },
	}
	socket, done := serveLattice(ctx, cfg, "https://lattice.example.test", run, func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(format, args...))
		t.Logf(format, args...)
	})
	defer func() { cancel(); <-done }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	uncovered := func(cwd string) []string {
		t.Helper()
		payload, _ := json.Marshal(map[string]string{"cwd": cwd})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/save", strings.NewReader(string(payload)))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := (&http.Client{Transport: transport}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var answer struct {
			State      string
			NotCovered []string
		}
		if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil || answer.State != "recorded" {
			t.Fatalf("the save from %s answered %+v, %v; want recorded", cwd, answer, err)
		}
		return answer.NotCovered
	}
	named := func(role string) string { return role + " role's jj repository config" }
	got := uncovered(filepath.Join(task, "subdir"))
	for _, role := range []string{"implementer", "planner"} {
		if !slices.Contains(got, named(role)) {
			t.Errorf("the task's answer names %q as not covered; want %s's config, which differs or cannot be read", got, role)
		}
	}
	for _, role := range []string{"reviewer", "tester"} {
		if slices.Contains(got, named(role)) {
			t.Errorf("the task's answer names %s's config as not covered (%q); its copy matches or does not exist", role, got)
		}
	}
	for path, want := range map[string]string{repoConfig(filepath.Join(homeMounts, ConfigHomeDir)): provisioned, own("implementer"): changed, own("tester"): provisioned} {
		if body, err := os.ReadFile(path); err != nil || string(body) != want {
			t.Errorf("the save changed %s to %q, %v; want %q", path, body, err, want)
		}
	}
	mu.Lock()
	planner := slices.ContainsFunc(logs, func(line string) bool { return strings.Contains(line, "planner") && strings.Contains(line, "symlink") })
	mu.Unlock()
	if !planner {
		t.Errorf("the launcher logged %q; want the reason it cannot read the planner's config", logs)
	}
	write(own("implementer"), provisioned)
	if got := uncovered(dir); slices.Contains(got, named("implementer")) || !slices.Contains(got, named("planner")) {
		t.Errorf("after the implementer's config matched again, the answer names %q; want the planner's config only", got)
	}
}

// TestASupersededTaskCopysAnswerStillCarriesTheIssueSaveAndTheRoleConfigs: a newer pod superseded
// only the task copy. A later ask from the task runs no task save, but the pod still owns the issue
// workspace, so the issue save runs and covers scratch, and the answer names a role's changed config.
func TestASupersededTaskCopysAnswerStillCarriesTheIssueSaveAndTheRoleConfigs(t *testing.T) {
	t.Parallel()
	dir, task := latticeTestWorkspaces(t)
	const id = "5e2d1f0"
	if err := os.WriteFile(filepath.Join(dir, ".jj/repo/config-id"), []byte(id), 0o600); err != nil {
		t.Fatal(err)
	}
	rolesDir, homeMounts := t.TempDir(), t.TempDir()
	write := func(home, body string) {
		t.Helper()
		path := filepath.Join(home, "jj", "repos", id, "config.toml")
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	implementer := filepath.Join(rolesDir, RoleHomesDir, "implementer", RoleConfigHomeDir)
	write(filepath.Join(homeMounts, ConfigHomeDir), "[user]\n")
	write(implementer, "[user]\n")
	var mu sync.Mutex
	saves := map[string]int{}
	run := latticeLoopRunner(func(c workspace.Command) workspace.Result {
		mu.Lock()
		defer mu.Unlock()
		saves[c.Dir]++
		if c.Dir == task {
			return workspace.Result{ExitCode: 1, Stdout: `{"state":"SUPERSEDED"}`}
		}
		return workspace.Result{Stdout: `{"state":"RECORDED"}`}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	cfg := Config{
		Workspace: dir, WatchmanDir: testtmp.Dir(t, "lattice-superseded-roles/sock"), RolesDir: rolesDir,
		Roles: []string{"implementer"}, roleHomeMounts: homeMounts, containerInit: func() bool { return true },
	}
	socket, done := serveLattice(ctx, cfg, "https://lattice.example.test", run, t.Logf)
	defer func() { cancel(); <-done }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	ask := func() (string, []string) {
		t.Helper()
		payload, _ := json.Marshal(map[string]string{"cwd": task})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/save", strings.NewReader(string(payload)))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := (&http.Client{Transport: transport}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var answer struct {
			State      string
			NotCovered []string
		}
		if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
			t.Fatal(err)
		}
		return answer.State, answer.NotCovered
	}
	if state, _ := ask(); state != "local" {
		t.Fatalf("the superseded task's first answer = %s, want local", state)
	}
	write(implementer, "[user]\nname = \"changed after the newer pod\"\n")
	state, uncovered := ask()
	mu.Lock()
	taskSaves, issueSaves := saves[task], saves[dir]
	mu.Unlock()
	if state != "local" || !slices.Contains(uncovered, "implementer role's jj repository config") {
		t.Errorf("the superseded task's later answer = %s, not covered %q; want local, naming the implementer's changed config", state, uncovered)
	}
	if slices.Contains(uncovered, latticeScratchPath) {
		t.Errorf("the later answer names %s as not covered (%q); the issue save the pod still owns recorded it", latticeScratchPath, uncovered)
	}
	if taskSaves != 1 || issueSaves != 2 {
		t.Errorf("saves of the task = %d and of the issue = %d; want 1 task save and an issue save for each ask", taskSaves, issueSaves)
	}
}

// latticeRigSave is one save the rig's command started. Its snapshot reads the workspace when the
// test closes capture, and the command returns when the test closes finish.
type latticeRigSave struct{ capture, finish chan struct{} }

// latticeCapture is what a save's snapshot read: the test file's bytes and the workspace's entries.
type latticeCapture struct {
	body    string
	entries []string
}

// latticeRig runs the launcher's Lattice maintenance over a test workspace. The save command's
// snapshot boundary is the test's to set, and the save queue's steps are visible to the test: the
// watcher holds the first event it reads for the test file until release closes.
type latticeRig struct {
	t             *testing.T
	ctx           context.Context
	dir, file     string
	socketRoot    string
	socket        string
	starts        chan latticeRigSave
	captures      chan latticeCapture
	queued        chan string
	idle          chan struct{}
	held, release chan struct{}
}

func newLatticeRig(t *testing.T) *latticeRig {
	t.Helper()
	dir, _ := latticeTestWorkspaces(t)
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	rig := &latticeRig{
		t: t, ctx: ctx, dir: dir, file: filepath.Join(dir, "one-write.txt"),
		socketRoot: testtmp.Dir(t, "lattice-save-0123456789/sock"),
		starts:     make(chan latticeRigSave, 8), captures: make(chan latticeCapture, 8),
		queued: make(chan string, 256), idle: make(chan struct{}, 1),
		held: make(chan struct{}), release: make(chan struct{}),
	}
	run := latticeLoopRunner(func(workspace.Command) workspace.Result {
		save := latticeRigSave{capture: make(chan struct{}), finish: make(chan struct{})}
		rig.starts <- save
		select {
		case <-save.capture:
		case <-ctx.Done():
			return workspace.Result{ExitCode: 1}
		}
		body, _ := os.ReadFile(rig.file)
		var names []string
		entries, _ := os.ReadDir(dir)
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		rig.captures <- latticeCapture{body: string(body), entries: names}
		select {
		case <-save.finish:
		case <-ctx.Done():
		}
		return workspace.Result{Stdout: `{"state":"RECORDED"}`}
	})
	var holding atomic.Bool
	trace := func(step latticeStep, path string) {
		switch step {
		case latticeHeard:
			if path == rig.file && holding.CompareAndSwap(false, true) {
				close(rig.held)
				select {
				case <-rig.release:
				case <-ctx.Done():
				}
			}
		case latticeQueued:
			select {
			case rig.queued <- path:
			default:
			}
		case latticeIdle:
			select {
			case rig.idle <- struct{}{}:
			default:
			}
		}
	}
	socket, done := serveLattice(ctx, Config{Workspace: dir, WatchmanDir: rig.socketRoot, containerInit: func() bool { return true }, latticeTrace: trace},
		"https://lattice.example.test", run, t.Logf)
	t.Cleanup(func() { cancel(); <-done })
	if socket == "" {
		t.Fatal("the launcher served no save socket")
	}
	rig.socket = socket
	return rig
}

// write replaces the test file's bytes. A later queuedFile waits for this write's change, not an
// earlier one.
func (r *latticeRig) write(body string) {
	r.t.Helper()
	for len(r.queued) > 0 {
		<-r.queued
	}
	if err := os.WriteFile(r.file, []byte(body), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// ask sends the tool hook's save request and delivers its answer, or the error, on the channel.
func (r *latticeRig) ask() <-chan map[string]any {
	answer := make(chan map[string]any, 1)
	go func() {
		transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", r.socket)
		}}
		defer transport.CloseIdleConnections()
		payload, _ := json.Marshal(map[string]string{"cwd": r.dir})
		req, err := http.NewRequestWithContext(r.ctx, http.MethodPost, "http://localhost/save", strings.NewReader(string(payload)))
		if err != nil {
			answer <- map[string]any{"error": err.Error()}
			return
		}
		began := time.Now()
		resp, err := (&http.Client{Transport: transport}).Do(req)
		if err != nil {
			answer <- map[string]any{"error": err.Error()}
			return
		}
		defer resp.Body.Close()
		got := map[string]any{}
		if err := json.NewDecoder(resp.Body).Decode(&got); err != nil {
			got["error"] = err.Error()
		}
		got["http"], got["seconds"] = resp.StatusCode, time.Since(began).Seconds()
		answer <- got
	}()
	return answer
}

func (r *latticeRig) answer(asked <-chan map[string]any, what string) map[string]any {
	r.t.Helper()
	select {
	case got := <-asked:
		return got
	case <-r.ctx.Done():
		r.t.Fatalf("%s: no answer", what)
		return nil
	}
}

func (r *latticeRig) nextSave(what string) latticeRigSave {
	r.t.Helper()
	select {
	case save := <-r.starts:
		return save
	case <-r.ctx.Done():
		r.t.Fatalf("%s: no save started", what)
		return latticeRigSave{}
	}
}

func (r *latticeRig) capture(save latticeRigSave, what string) latticeCapture {
	r.t.Helper()
	close(save.capture)
	select {
	case got := <-r.captures:
		return got
	case <-r.ctx.Done():
		r.t.Fatalf("%s: the snapshot read nothing", what)
		return latticeCapture{}
	}
}

// queuedFile waits until a change to the test file has been added to a pending save.
func (r *latticeRig) queuedFile(what string) {
	r.t.Helper()
	for {
		select {
		case path := <-r.queued:
			if path == r.file {
				return
			}
		case <-r.ctx.Done():
			r.t.Fatalf("%s: no save was queued for %s", what, r.file)
		}
	}
}

// finish lets save return, then reports whether the save loop next went idle (true) or started
// another save (false, with that save).
func (r *latticeRig) finish(save latticeRigSave, what string) (bool, latticeRigSave) {
	r.t.Helper()
	select {
	case <-r.idle:
	default:
	}
	close(save.finish)
	select {
	case <-r.idle:
		return true, latticeRigSave{}
	case next := <-r.starts:
		return false, next
	case <-r.ctx.Done():
		r.t.Fatalf("%s: the save loop neither went idle nor started a save", what)
		return false, latticeRigSave{}
	}
}

// cookieFiles lists what the ask's watcher sync left under the launcher's socket directory.
func (r *latticeRig) cookieFiles() []string {
	names, _ := filepath.Glob(filepath.Join(r.socketRoot, "lattice-watch-*", "*"))
	return names
}

// TestALatticeAskAfterAWriteSavesOnceAndALaterWriteSavesAgain is the duplicate start seen on central
// gVisor (rate-3: a write, an immediate ask, and a second save after the first had covered the
// write). The watcher's event for the write is held until the ask has had its chance to start a
// save, then released while that save can still capture the file.
func TestALatticeAskAfterAWriteSavesOnceAndALaterWriteSavesAgain(t *testing.T) {
	t.Parallel()
	rig := newLatticeRig(t)
	rig.write("first")
	select {
	case <-rig.held:
	case <-rig.ctx.Done():
		t.Fatal("the watcher read no event for the write")
	}
	asked := rig.ask()
	cookie := make(chan struct{})
	go func() {
		for rig.ctx.Err() == nil {
			if len(rig.cookieFiles()) > 0 {
				close(cookie)
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	var first latticeRigSave
	select {
	case first = <-rig.starts:
		t.Log("a save started while the write's event waited in the watcher")
	case <-cookie:
		t.Log("the ask waits until the watcher has handled the changes made before it")
	case <-rig.ctx.Done():
		t.Fatal("the ask neither started a save nor waited for the watcher")
	}
	close(rig.release)
	rig.queuedFile("the write's released event")
	if first.capture == nil {
		first = rig.nextSave("the ask")
	}
	if got := rig.capture(first, "the first save"); got.body != "first" || !slices.Equal(got.entries, []string{".jj", "one-write.txt"}) {
		t.Fatalf("the first save's snapshot read %q among %q, want the write and only the workspace's own entries", got.body, got.entries)
	}
	idle, extra := rig.finish(first, "the first save")
	if got := rig.answer(asked, "the ask"); got["state"] != "recorded" {
		t.Fatalf("the ask's answer = %v, want recorded", got)
	}
	if !idle {
		got := rig.capture(extra, "the extra save")
		close(extra.finish)
		t.Fatalf("one write and one ask started a second save (its snapshot read %q) after the first save had captured the write", got.body)
	}

	asked = rig.ask()
	second := rig.nextSave("the second ask")
	if got := rig.capture(second, "the second save"); got.body != "first" {
		t.Fatalf("the second save's snapshot read %q, want %q", got.body, "first")
	}
	rig.write("second")
	rig.queuedFile("the write after the second save's snapshot")
	idle, third := rig.finish(second, "the second save")
	if got := rig.answer(asked, "the second ask"); got["state"] != "recorded" {
		t.Fatalf("the second ask's answer = %v, want recorded", got)
	}
	if idle {
		t.Fatal("bytes written after the second save's snapshot started no save")
	}
	if got := rig.capture(third, "the third save"); got.body != "second" {
		t.Fatalf("the save after the late write read %q, want %q", got.body, "second")
	}
	if idle, extra := rig.finish(third, "the third save"); !idle {
		close(extra.capture)
		close(extra.finish)
		t.Fatal("the late write started a fourth save")
	}
	if left := rig.cookieFiles(); len(left) != 0 {
		t.Errorf("the asks left %q", left)
	}
}

// TestALatticeAskThatTheWatcherCannotReachAnswersInTwoSecondsAndStillSaves holds the watcher on the
// write's event for the whole ask. The ask's wait for the watcher shares the 2 s limit, so the
// tool gets a local answer in time and the save still starts.
func TestALatticeAskThatTheWatcherCannotReachAnswersInTwoSecondsAndStillSaves(t *testing.T) {
	t.Parallel()
	rig := newLatticeRig(t)
	defer close(rig.release)
	rig.write("first")
	select {
	case <-rig.held:
	case <-rig.ctx.Done():
		t.Fatal("the watcher read no event for the write")
	}
	asked := rig.ask()
	select {
	case got := <-asked:
		if got["state"] != "local" || got["reason"] != "2 s wait expired" {
			t.Fatalf("the ask's answer while the watcher was held = %v, want local because the 2 s wait expired", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the ask got no answer within 3 s while the watcher was held")
	}
	save := rig.nextSave("the ask whose wait expired")
	if got := rig.capture(save, "the save after the expired wait"); got.body != "first" {
		t.Fatalf("the save after the expired wait read %q, want %q", got.body, "first")
	}
	close(save.finish)
}

// TestALatticeSaveThatANewerPodSupersededStopsAndNamesLaterChanges: an unchanged save can answer
// SUPERSEDED with exit 1. After that answer the launcher runs no more saves for that working copy,
// and each later request answers local with the paths changed since. A task copy that a newer pod
// did not take over still saves.
func TestALatticeSaveThatANewerPodSupersededStopsAndNamesLaterChanges(t *testing.T) {
	t.Parallel()
	dir, task := latticeTestWorkspaces(t)
	socketRoot := testtmp.Dir(t, "lattice-save-0123456789/sock")
	var mu sync.Mutex
	saves := map[string]int{}
	var logs []string
	run := latticeLoopRunner(func(c workspace.Command) workspace.Result {
		mu.Lock()
		defer mu.Unlock()
		saves[c.Dir]++
		if c.Dir == dir {
			return workspace.Result{ExitCode: 1, Stdout: `{"state":"SUPERSEDED"}`}
		}
		return workspace.Result{Stdout: `{"state":"RECORDED"}`}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	socket, done := serveLattice(ctx, Config{Workspace: dir, WatchmanDir: socketRoot, containerInit: func() bool { return true }}, "https://lattice.example.test", run, func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		logs = append(logs, fmt.Sprintf(format, args...))
		t.Logf(format, args...)
	})
	defer func() { cancel(); <-done }()
	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "unix", socket)
	}}
	defer transport.CloseIdleConnections()
	ask := func(cwd string) (state, reason, uncovered string) {
		t.Helper()
		payload, _ := json.Marshal(map[string]string{"cwd": cwd})
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://localhost/save", strings.NewReader(string(payload)))
		if err != nil {
			t.Fatal(err)
		}
		resp, err := (&http.Client{Transport: transport}).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		var answer struct {
			State, Reason string
			NotCovered    []string
		}
		if err := json.NewDecoder(resp.Body).Decode(&answer); err != nil {
			t.Fatal(err)
		}
		return answer.State, answer.Reason, strings.Join(answer.NotCovered, "\n")
	}
	savesOf := func(dir string) int {
		mu.Lock()
		defer mu.Unlock()
		return saves[dir]
	}
	if state, reason, uncovered := ask(dir); state != "local" || !strings.Contains(reason, "superseded") ||
		!strings.Contains(uncovered, "demo-1 workspace changes since the last confirmed save") || !strings.Contains(uncovered, "/legion/scratch") {
		t.Fatalf("the superseded save's answer = %s (%s), not covered %q", state, reason, uncovered)
	}
	if err := os.WriteFile(filepath.Join(dir, "after-the-newer-pod.txt"), []byte("later"), 0o600); err != nil {
		t.Fatal(err)
	}
	if state, reason, uncovered := ask(dir); state != "local" || !strings.Contains(reason, "superseded") ||
		!strings.Contains(uncovered, `"demo-1/after-the-newer-pod.txt"`) {
		t.Fatalf("the answer after a later write = %s (%s), not covered %q; want local, superseded and the written path", state, reason, uncovered)
	}
	if got := savesOf(dir); got != 1 {
		t.Fatalf("the superseded working copy ran %d save commands, want only the first", got)
	}
	if state, reason, uncovered := ask(task); savesOf(task) != 1 || state != "local" ||
		!strings.Contains(reason, "issue workspace") || !strings.Contains(uncovered, `"demo-1/after-the-newer-pod.txt"`) {
		t.Fatalf("the task copy's answer = %s (%s), not covered %q after %d task saves; want its own save and the issue workspace's superseded state", state, reason, uncovered, savesOf(task))
	}
	if got := savesOf(dir); got != 1 {
		t.Fatalf("the task copy's save ran %d issue saves in all, want no new one", got)
	}
	mu.Lock()
	defer mu.Unlock()
	stopped := 0
	for _, line := range logs {
		if strings.Contains(line, "stopped") && strings.Contains(line, dir) && strings.Contains(line, "SUPERSEDED") {
			stopped++
		}
	}
	if stopped != 1 {
		t.Fatalf("the launcher logged the stop %d times, want once with the workspace and the answer: %q", stopped, logs)
	}
}

type latticeLoopRunner func(workspace.Command) workspace.Result

func (r latticeLoopRunner) Run(_ context.Context, c workspace.Command) (workspace.Result, error) {
	return r(c), nil
}
func (latticeLoopRunner) Timeout() time.Duration { return time.Minute }
