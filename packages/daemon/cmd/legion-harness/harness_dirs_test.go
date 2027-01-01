package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
	"github.com/jackc/pgx/v5"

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
	unused, err := net.Dial("tcp", p.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer unused.Close()
	if err := os.Remove(filepath.Join(records, ".identity")); err != nil {
		t.Fatal(err)
	}
	_, err = executor.NewClient("http://"+p.addr, clientToken, nil).Reconcile(testwait.Context(t), executor.Reconcile{Session: uuid.New(), Epoch: 1})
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

func TestHarnessExecutorRegistration(t *testing.T) {
	r := newHarnessDirsRig(t)
	ctx := testwait.Context(t)
	dsn, err := os.ReadFile(r.dsnFile)
	if err != nil {
		t.Fatal(err)
	}
	db, err := pgx.Connect(ctx, strings.TrimSpace(string(dsn)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(ctx) })
	lease := func(t *testing.T, id string) (uuid.UUID, time.Time) {
		t.Helper()
		var inc uuid.UUID
		var expiry time.Time
		if err := db.QueryRow(ctx, `select incarnation, expires_at from executors where id = $1`, id).Scan(&inc, &expiry); err != nil {
			t.Fatalf("read executor %q lease: %v", id, err)
		}
		return inc, expiry
	}
	start := func(t *testing.T, work, id string) *harnessDirsProcess {
		t.Helper()
		return r.start(t, work, "executor", "--executor-listen", "--executor-id", id, "--executor-token-file", r.tokenFile)
	}
	t.Run("renew-and-fence", func(t *testing.T) {
		const id = "renew-and-fence"
		p := start(t, "", id)
		inc, expiry := lease(t, id)
		testwait.WithinPolling(t, 7*time.Second, testwait.Poll, "the running executor to advance its database lease", func() bool {
			current, renewed := lease(t, id)
			if current != inc {
				t.Fatalf("renewal changed incarnation from %v to %v", inc, current)
			}
			return renewed.After(expiry)
		})

		// Another executor process takes the same id: the running one must see its registration
		// gone and exit.
		replacement, err := r.log.RegisterExecutor(ctx, sessionlog.Registration{
			Executor: sessionlog.Executor{ID: id, URL: "http://127.0.0.1:1", Token: clientToken, Incarnation: uuid.New()},
			HostRef:  "host:test:replacement", Evidence: "fence_only", RecordDirID: uuid.New(),
		})
		if err != nil {
			t.Fatal(err)
		}
		if replacement == inc {
			t.Fatal("replacement reused the running executor's incarnation")
		}
		select {
		case <-p.done:
		case <-time.After(7 * time.Second):
			t.Fatalf("executor did not exit after its registration was replaced\n%s", p.stderr())
		}
		const want = "executor renew-and-fence lost its registration: sessionlog: no such executor"
		if p.cmd.ProcessState.ExitCode() != 1 || !strings.Contains(p.stderr(), want) {
			t.Fatalf("exit %v, stderr %q; want exit 1 with %q", p.err, p.stderr(), want)
		}
		if current, _ := lease(t, id); current != replacement {
			t.Fatalf("replacement incarnation = %v, want %v", current, replacement)
		}
	})
	// The executor registers only what it read itself: the record directory's own id, this
	// machine and boot, and the evidence it can produce. A restart on the same record directory
	// is a new incarnation of the same directory.
	t.Run("registers-what-it-read", func(t *testing.T) {
		const id = "registers-what-it-read"
		records := t.TempDir()
		facts := func(t *testing.T) (uuid.UUID, string, string, []string, uuid.UUID) {
			t.Helper()
			inc, _ := lease(t, id)
			var hostRef, evidence string
			var reasons []string
			var recordDir uuid.UUID
			if err := db.QueryRow(ctx, `select host_ref, evidence, evidence_reasons, record_dir_id
				from executor_incarnations where incarnation = $1`, inc).Scan(&hostRef, &evidence, &reasons, &recordDir); err != nil {
				t.Fatalf("read incarnation %s: %v", inc, err)
			}
			return inc, hostRef, evidence, reasons, recordDir
		}
		machine, err := os.ReadFile("/etc/machine-id")
		if err != nil {
			t.Fatal(err)
		}
		boot, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
		if err != nil {
			t.Fatal(err)
		}
		wantHost := "host:" + strings.TrimSpace(string(machine)) + ":" + strings.TrimSpace(string(boot))
		p := r.start(t, "", "executor", "--executor-listen", "--executor-id", id, "--executor-token-file", r.tokenFile, "--record-dir", records)
		first, hostRef, evidence, reasons, recordDir := facts(t)
		written, err := os.ReadFile(filepath.Join(records, "id"))
		if err != nil {
			t.Fatalf("the executor wrote no record directory id: %v", err)
		}
		if recordDir == uuid.Nil || recordDir.String() != strings.TrimSpace(string(written)) {
			t.Fatalf("registered record_dir_id %s; the directory's id file says %q", recordDir, written)
		}
		if hostRef != wantHost {
			t.Fatalf("registered host_ref %q; want %q", hostRef, wantHost)
		}
		// A standalone executor has no delegated cgroup, so it can give no evidence of its own
		// processes' end: it registers fence_only, and says why (plan D10, D25).
		if evidence != "fence_only" || len(reasons) == 0 {
			t.Fatalf("registered evidence %q with reasons %q; want fence_only with a reason", evidence, reasons)
		}
		_ = p.cmd.Process.Signal(syscall.SIGTERM)
		<-p.done
		r.start(t, "", "executor", "--executor-listen", "--executor-id", id, "--executor-token-file", r.tokenFile, "--record-dir", records)
		testwait.WithinPolling(t, 7*time.Second, testwait.Poll, "the restarted executor to register", func() bool {
			inc, _ := lease(t, id)
			return inc != first
		})
		second, hostAgain, _, _, recordAgain := facts(t)
		if second == first || recordAgain != recordDir || hostAgain != hostRef {
			t.Fatalf("after a restart: incarnation %s (was %s), record dir %s (was %s), host %q (was %q)",
				second, first, recordAgain, recordDir, hostAgain, hostRef)
		}
	})
	t.Run("graceful-restart", func(t *testing.T) {
		const id, call = "graceful-restart", "held"
		work := canonicalHarnessTestDir(t)
		p := start(t, work, id)
		old, err := r.log.ResolveExecutor(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		sid, err := r.log.Create(ctx, event.Person("test@example.com"), sessionlog.SessionSpec{
			Workspace: &event.WorkspaceRef{ExecutorID: id, Dir: work},
		})
		if err != nil {
			t.Fatal(err)
		}
		epoch, err := r.log.Acquire(ctx, sid, "external-driver")
		if err != nil {
			t.Fatal(err)
		}
		const args = `{"command":"for i in $(seq 1200); do if [ -e go ]; then printf recovered; exit 0; fi; sleep 0.05; done; exit 1"}`
		plan, err := event.New(event.KindToolPlanned, event.AuthorDriver, event.ToolPlanned{
			Turn: 1, CallID: call, Name: "bash", Args: json.RawMessage(args), Placement: event.PlacementExecutor,
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.log.Write(ctx, sid, epoch, plan); err != nil {
			t.Fatal(err)
		}
		client := executor.NewClient(old.URL, old.Token, nil)
		if err := client.Run(ctx, executor.Run{Session: sid, Epoch: epoch, Call: call, Name: "bash",
			Dir: work, Args: json.RawMessage(args), Env: map[string]string{"PATH": "/usr/bin:/bin"}}); err != nil {
			t.Fatal(err)
		}
		gate := filepath.Join(work, "go")
		t.Cleanup(func() { _ = os.WriteFile(gate, nil, 0o600) })
		request := executor.Reconcile{Session: sid, Epoch: epoch, Calls: []string{call}}
		p.stop(t)
		if p.err != nil {
			t.Fatalf("first executor did not stop gracefully: %v\n%s", p.err, p.stderr())
		}
		if _, err := client.Reconcile(ctx, request); !errors.Is(err, executor.ErrUnreachable) {
			t.Fatalf("stopped endpoint answered %v, want unreachable", err)
		}
		stopped, err := r.log.ResolveExecutor(ctx, id)
		if err != nil || stopped != old {
			t.Fatalf("registration after graceful shutdown: incarnation %v, error %v; want %v", stopped.Incarnation, err, old.Incarnation)
		}
		_, expiry := lease(t, id)
		restarted := start(t, work, id)
		t.Cleanup(func() {
			if t.Failed() {
				t.Logf("first executor:\n%s\nrestarted executor:\n%s", p.stderr(), restarted.stderr())
			}
		})
		current, err := r.log.ResolveExecutor(ctx, id)
		if err != nil || current.Incarnation == old.Incarnation {
			t.Fatalf("registration after restart: incarnation %v, error %v; want a new incarnation", current.Incarnation, err)
		}
		got, err := executor.NewClient(current.URL, current.Token, nil).Reconcile(ctx, request)
		if err != nil || len(got.Live) != 1 || got.Live[0] != call || len(got.Exited)+len(got.Missing) != 0 {
			t.Fatalf("restarted executor reconciled %+v, %v; want %s live", got, err, call)
		}
		if err := os.WriteFile(gate, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		testwait.WithinPolling(t, 7*time.Second, testwait.Poll, "the restarted executor to append the held call's result", func() bool {
			events, err := r.log.Range(ctx, sid, 1, 20)
			if err != nil {
				t.Fatal(err)
			}
			for _, ev := range events {
				if ev.Kind != event.KindToolResult {
					continue
				}
				result, err := event.Decode[event.ToolResult](ev.Body)
				content := result.Result.Content
				if err != nil || ev.Author != event.AuthorExecutor || result.CallID != call || result.Status != event.StatusOK ||
					len(content) == 0 || content[0].Type != "text" || content[0].Text != "recovered" {
					t.Fatalf("wrong recovered result: %+v, %v (author %s)", result, err, ev.Author)
				}
				const groupOnly = "Only process-group cleanup is available on this executor:"
				const groupOnlyEnd = " Tools that leave the group can survive a stop."
				if _, logged, ok := strings.Cut(restarted.stderr(), groupOnly); ok {
					reason, _, _ := strings.Cut(logged, groupOnlyEnd)
					notice := groupOnly + reason + groupOnlyEnd
					if len(content) != 2 || content[1].Type != "text" || content[1].Text != event.HarnessNotice(notice) {
						t.Fatalf("group-only executor did not attach its startup warning %q to the recovered result: %+v", notice, content)
					}
				} else if len(content) != 1 {
					t.Fatalf("recovered result has unexpected additional content: %+v", content)
				}
				return true
			}
			return false
		})
		var inTime bool
		if err := db.QueryRow(ctx, `select clock_timestamp() < $1::timestamptz`, expiry).Scan(&inTime); err != nil || !inTime {
			t.Fatalf("recovered result was not collected within the old lease: %v", err)
		}
	})
}

func TestAnExecutorThatLosesItsRecordDirAnswersARequestInProgress(t *testing.T) {
	t.Parallel()
	r := newHarnessDirsRig(t)
	records := t.TempDir()
	p := r.start(t, "", "executor", "--executor-listen", "--executor-id", "lost-in-progress", "--executor-token-file", r.tokenFile, "--record-dir", records)
	command := executor.Reconcile{Session: uuid.New(), Epoch: 1}
	body, err := json.Marshal(command)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := net.Dial("tcp", p.addr)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetDeadline(time.Now().Add(testwait.Remaining(t))); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "POST /reconcile HTTP/1.1\r\nHost: %s\r\nAuthorization: Bearer %s\r\nExpect: 100-continue\r\nContent-Length: %d\r\n\r\n", p.addr, clientToken, len(body)); err != nil {
		t.Fatal(err)
	}
	answers := bufio.NewReader(conn)
	started, err := http.ReadResponse(answers, nil)
	if err != nil || started.StatusCode != http.StatusContinue {
		t.Fatalf("the request answered %+v, %v before its body; want 100 Continue", started, err)
	}
	if err := os.Remove(filepath.Join(records, ".identity")); err != nil {
		t.Fatal(err)
	}
	if _, err := executor.NewClient("http://"+p.addr, clientToken, nil).Reconcile(testwait.Context(t), command); !errors.Is(err, executor.ErrRecordDirLost) {
		t.Fatalf("Reconcile answered %v, want ErrRecordDirLost", err)
	}
	if _, err := conn.Write(body); err != nil {
		t.Fatal(err)
	}
	answer, err := http.ReadResponse(answers, nil)
	if err != nil {
		t.Fatalf("the request in progress got no answer: %v", err)
	}
	defer answer.Body.Close()
	if text, err := io.ReadAll(answer.Body); err != nil || !strings.Contains(string(text), "record_dir_lost") {
		t.Fatalf("the request in progress was answered %d %s, %v; want record_dir_lost", answer.StatusCode, text, err)
	}
	testwait.Receive(t, "the executor's exit after it answered the request in progress", p.done)
	if p.cmd.ProcessState.ExitCode() != 1 {
		t.Fatalf("exit %v, stderr %q; want exit 1", p.err, p.stderr())
	}
}

func harnessDirsExpectedID(work string) string {
	return fmt.Sprintf("local-%x", sha256.Sum256([]byte(work)))[:18]
}

type harnessDirsRig struct {
	cache, dsnFile, tokenFile, toolwrap, toolreap string
	log                                           *sessionlog.PG
	runFlags                                      []string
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
	toolwrap := testHelperBinary(t, "LEGION_TEST_TOOLWRAP", "legion-toolwrap")
	toolreap := testHelperBinary(t, "LEGION_TEST_TOOLREAP", "legion-toolreap")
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
		cache: t.TempDir(), dsnFile: writeFile(t, "dirs-dsn", dsn+"\n"), tokenFile: tokenFile, toolwrap: toolwrap, toolreap: toolreap, log: log,
		runFlags: []string{"--agents-dir", t.TempDir(), "--models-file", models, "--agent", "test", "--caller", "person:test@example.com=" + tokenFile},
	}
}

// testHelperBinary is a binary this package's tests hand the harness: Bazel's, when env names it,
// else one built from the package beside this one.
func testHelperBinary(t *testing.T, env, name string) string {
	t.Helper()
	path := os.Getenv(env)
	if path == "" {
		path = filepath.Join(t.TempDir(), name)
		if out, err := exec.CommandContext(testwait.Context(t), "go", "build", "-o", path, "../"+name).CombinedOutput(); err != nil {
			t.Fatalf("build %s: %v\n%s", name, err, out)
		}
	} else if !filepath.IsAbs(path) {
		path = filepath.Join(os.Getenv("TEST_SRCDIR"), path)
	}
	return path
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
	args := []string{command, listener, addr, "--postgres-dsn-file", r.dsnFile, "--toolwrap", r.toolwrap, "--toolreap", r.toolreap}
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
