package main

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTwoHarnessRunsStartOnOneHost(t *testing.T) {
	t.Parallel()
	r := newHarnessDirsRig(t)
	start := func(t *testing.T, work string, extra ...string) *harnessDirsProcess {
		t.Helper()
		return r.start(t, work, "run", "--listen", append(r.runFlags, extra...)...)
	}
	t.Run("default-directories", func(t *testing.T) {
		work, elsewhere := canonicalHarnessTestDir(t), canonicalHarnessTestDir(t)
		id := harnessDirsExpectedID(work)
		first, second := start(t, work), start(t, work)
		for _, want := range []string{id, id + "-1"} {
			r.requireDirs(t, "run", want, "records", "output")
		}
		r.requireWorkspace(t, second, work, id+"-1")
		// Act as a third driver. The second run's tools must be reachable with
		// only the information in the registry, not with its in-process pointer.
		r.runThroughRegistry(t, id+"-1", elsewhere)
		first.stop(t)
		restarted := start(t, work)
		r.requireWorkspace(t, restarted, work, id)

		third := start(t, elsewhere)
		otherID := harnessDirsExpectedID(elsewhere)
		r.requireDirs(t, "run", otherID, "records", "output")
		r.requireWorkspace(t, third, elsewhere, otherID)
	})
	t.Run("explicit-directories", func(t *testing.T) {
		work := canonicalHarnessTestDir(t)
		id := harnessDirsExpectedID(work)
		for _, want := range []string{id, id + "-1"} {
			records, output := t.TempDir(), t.TempDir()
			p := start(t, work, "--record-dir", records, "--output-dir", output)
			r.requireWorkspace(t, p, work, want)
			for _, path := range []string{filepath.Join(records, ".identity"), filepath.Join(output, ".lock")} {
				if _, err := os.Stat(path); err != nil {
					t.Fatal(err)
				}
			}
		}
	})
}
func (r *harnessDirsRig) runThroughRegistry(t *testing.T, executorID, work string) {
	t.Helper()
	ctx := testwait.Context(t)
	row, err := r.log.ResolveExecutor(ctx, executorID)
	if err != nil {
		t.Fatal(err)
	}
	sid, err := r.log.Create(ctx, event.Person("test@example.com"), sessionlog.SessionSpec{
		Workspace: &event.WorkspaceRef{ExecutorID: executorID, Dir: work},
	})
	if err != nil {
		t.Fatal(err)
	}
	epoch, err := r.log.Acquire(ctx, sid, "external-driver")
	if err != nil {
		t.Fatal(err)
	}
	const call = "external"
	const command = `{"command":"printf external > routed"}`
	plan, err := event.New(event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
		Turn: 1, CallID: call, Name: "bash", Args: json.RawMessage(command), Placement: event.PlacementExecutor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.log.Write(ctx, sid, epoch, plan); err != nil {
		t.Fatal(err)
	}
	client := executor.NewClient(row.URL, row.Token, nil)
	if err := client.Run(ctx, executor.Run{Session: sid, Epoch: epoch, Call: call, Name: "bash",
		Dir: work, Args: json.RawMessage(command), Env: map[string]string{"PATH": "/usr/bin:/bin"}}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the second run to append the outcome", func() bool {
		events, err := r.log.Range(ctx, sid, 1, 10)
		if err != nil {
			t.Fatal(err)
		}
		for _, ev := range events {
			if ev.Kind == event.KindToolResult {
				result, err := event.Decode[event.ToolResult](ev.Body)
				if err != nil || ev.Author != event.AuthorExecutor || result.Status != event.StatusOK {
					t.Fatalf("wrong result from the second run: %+v, %v (author %s)", result, err, ev.Author)
				}
				return true
			}
		}
		return false
	})
	if got, err := os.ReadFile(filepath.Join(work, "routed")); err != nil || string(got) != "external" {
		t.Fatalf("remote tool wrote %q, %v, want external in the session directory", got, err)
	}
	other := canonicalHarnessTestDir(t)
	const staleCall = "stale-workspace"
	stale, err := event.New(event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
		Turn: 1, CallID: staleCall, Name: "bash", Args: json.RawMessage(command), Placement: event.PlacementExecutor,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.log.Write(ctx, sid, epoch, stale); err != nil {
		t.Fatal(err)
	}
	err = client.Run(ctx, executor.Run{Session: sid, Epoch: epoch, Call: staleCall, Name: "bash",
		Dir: other, Args: json.RawMessage(command), Env: map[string]string{"PATH": "/usr/bin:/bin"}})
	if !errors.Is(err, executor.ErrNotStarted) || !strings.Contains(err.Error(), "workspace changed") {
		t.Fatalf("Run in an unclaimed directory: %v; want a refusal from the tool_started fence", err)
	}
	if _, err := os.Stat(filepath.Join(other, "routed")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a refused Run wrote in the unclaimed directory: %v", err)
	}
}

func canonicalHarnessTestDir(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestTheDefaultDirectoriesNameTheExecutor(t *testing.T) {
	t.Parallel()
	r := newHarnessDirsRig(t)
	ids := []string{"claim-a/1", "claim-b/1"}
	for _, id := range ids {
		r.start(t, "", "executor", "--executor-listen", "--executor-id", id, "--executor-token-file", r.tokenFile)
	}
	for _, id := range ids {
		r.requireDirs(t, "executor", strings.ReplaceAll(id, "/", "%2F"), "records", "output")
	}
	records, err := os.MkdirTemp("/dev/shm", "legion-harness-dirs-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(records) })
	r.start(t, "", "executor", "--executor-listen", "--executor-id", "claim-c/1", "--executor-token-file", r.tokenFile, "--record-dir", records)
	if _, err := os.Stat(filepath.Join(records, ".identity")); err != nil {
		t.Fatal(err)
	}
	r.requireDirs(t, "executor", "claim-c%2F1", "output")
	if _, err := os.Stat(filepath.Join(records, "output")); !os.IsNotExist(err) {
		t.Fatalf("output under tmpfs records: stat answered %v, want missing", err)
	}
}

func TestAnExecutorThatLosesItsRecordDirExits(t *testing.T) {
	t.Parallel()
	r := newHarnessDirsRig(t)
	records := t.TempDir()
	p := r.start(t, "", "executor", "--executor-listen", "--executor-id", "lost", "--executor-token-file", r.tokenFile, "--record-dir", records)
	if err := os.Remove(filepath.Join(records, ".identity")); err != nil {
		t.Fatal(err)
	}
	_, err := executor.NewClient("http://"+p.addr, clientToken, nil).Reconcile(testwait.Context(t), executor.Reconcile{Session: uuid.New(), Epoch: 1})
	if !errors.Is(err, executor.ErrRecordDirLost) {
		t.Errorf("Reconcile answered %v, want ErrRecordDirLost", err)
	}
	select {
	case <-p.done:
	case <-time.After(5 * time.Second):
		t.Fatal("executor did not exit after losing its record directory")
	}
	if p.cmd.ProcessState.ExitCode() != 1 || !strings.Contains(p.stderr(), records) || !strings.Contains(p.stderr(), "start it again") {
		t.Fatalf("exit %v, stderr %q; want exit 1 naming the record directory and restart", p.err, p.stderr())
	}
}

func harnessDirsExpectedID(work string) string {
	return fmt.Sprintf("local-%x", sha256.Sum256([]byte(work)))[:18]
}

type harnessDirsRig struct {
	cache, dsnFile, tokenFile, toolwrap string
	log                                 *sessionlog.PG
	runFlags                            []string
}

func newHarnessDirsRig(t *testing.T) *harnessDirsRig {
	t.Helper()
	ctx := testwait.Context(t)
	dsn := testdb.PlainDatabase(t, "harness_dirs")
	log, err := sessionlog.Open(ctx, dsn, sessionlog.Config{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(log.Close)
	if _, err := log.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	toolwrap := os.Getenv("LEGION_TEST_TOOLWRAP")
	if toolwrap == "" {
		toolwrap = filepath.Join(t.TempDir(), "legion-toolwrap")
		if out, err := exec.CommandContext(ctx, "go", "build", "-o", toolwrap, "../legion-toolwrap").CombinedOutput(); err != nil {
			t.Fatalf("build legion-toolwrap: %v\n%s", err, out)
		}
	} else if !filepath.IsAbs(toolwrap) {
		toolwrap = filepath.Join(os.Getenv("TEST_SRCDIR"), toolwrap)
	}
	tokenFile := writeFile(t, "dirs-token", clientToken+"\n")
	models := writeFile(t, "models.yaml", fmt.Sprintf(`providers:
  mock:
    api: anthropic-messages
    base_url: http://127.0.0.1:1
    token_file: %s
    account: test
    api_version: "2023-06-01"
roles:
  default: [mock/mock-model]
`, tokenFile))
	return &harnessDirsRig{
		cache: t.TempDir(), dsnFile: writeFile(t, "dirs-dsn", dsn+"\n"), tokenFile: tokenFile, toolwrap: toolwrap, log: log,
		runFlags: []string{"--agents-dir", t.TempDir(), "--models-file", models, "--agent", "test", "--caller", "person:test@example.com=" + tokenFile},
	}
}

type harnessDirsProcess struct {
	addr, logPath string
	cmd           *exec.Cmd
	done          chan struct{}
	err           error
}

func (p *harnessDirsProcess) stderr() string {
	b, _ := os.ReadFile(p.logPath)
	return string(b)
}

func (p *harnessDirsProcess) stop(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
		return
	default:
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
		if p.err != nil {
			t.Errorf("stop harness: %v\n%s", p.err, p.stderr())
		}
	case <-time.After(10 * time.Second):
		_ = p.cmd.Process.Kill()
		<-p.done
		t.Errorf("harness did not shut down\n%s", p.stderr())
	}
}

func (r *harnessDirsRig) start(t *testing.T, work, command, listener string, extra ...string) *harnessDirsProcess {
	t.Helper()
	ln, err := testport.ListenLoopback()
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	file, err := os.CreateTemp(t.TempDir(), "stderr-")
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	args := []string{command, listener, addr, "--postgres-dsn-file", r.dsnFile, "--toolwrap", r.toolwrap}
	cmd := exec.Command(harnessExecutable(t), append(args, extra...)...)
	cmd.Dir = work
	cmd.Env = append(os.Environ(), testMainEnv+"=1", "XDG_CACHE_HOME="+r.cache)
	cmd.Stderr = file
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	p := &harnessDirsProcess{addr: addr, logPath: file.Name(), cmd: cmd, done: make(chan struct{})}
	go func() { p.err = cmd.Wait(); close(p.done) }()
	t.Cleanup(func() { p.stop(t) })
	hc := &http.Client{Timeout: time.Second}
	testwait.Eventually(t, "harness to listen at "+addr, func() bool {
		select {
		case <-p.done:
			t.Fatalf("harness %s exited before serving: %v\n%s", command, p.err, p.stderr())
		default:
		}
		// An executor has a listening socket before its registration commits.
		if command == "executor" {
			resp, err := hc.Get("http://" + addr)
			if err != nil {
				return false
			}
			_ = resp.Body.Close()
			return resp.StatusCode == http.StatusUnauthorized
		}
		conn, err := net.DialTimeout("tcp", addr, 100*time.Millisecond)
		if err != nil {
			return false
		}
		_ = conn.Close()
		return true
	})
	return p
}

func (r *harnessDirsRig) requireDirs(t *testing.T, kind, id string, dirs ...string) {
	t.Helper()
	for _, dir := range dirs {
		path := filepath.Join(r.cache, "legion", "harness", kind, id, dir)
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			t.Fatalf("%s is not a directory: %v", path, err)
		}
	}
}

func (r *harnessDirsRig) requireWorkspace(t *testing.T, p *harnessDirsProcess, work, id string) {
	t.Helper()
	cwd, err := json.Marshal(work)
	if err != nil {
		t.Fatal(err)
	}
	code, out, stderr := harnessRun(t, "client", "--connect", p.addr, "--token-file", r.tokenFile,
		`session/new {"cwd":`+string(cwd)+`,"mcpServers":[]}`)
	if code != 0 {
		t.Fatalf("session/new: exit %d\n%s\n%s", code, stderr, out)
	}
	for _, msg := range clientMessages(t, out) {
		var answer struct {
			SessionID uuid.UUID `json:"sessionId"`
		}
		if len(msg.Result) == 0 || json.Unmarshal(msg.Result, &answer) != nil || answer.SessionID == uuid.Nil {
			continue
		}
		snap, err := r.log.Load(testwait.Context(t), answer.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		if ws := snap.Head.Spec.Workspace; ws == nil || ws.ExecutorID != id || ws.Dir != work {
			t.Fatalf("session workspace %+v, want executor %s and directory %s", ws, id, work)
		}
		return
	}
	t.Fatalf("session/new did not answer a session id: %s", out)
}
