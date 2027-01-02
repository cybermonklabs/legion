package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/daemon/internal/codexbridge"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

const lifecycleFixtureEvent = `{"event":"turn-started"}` + "\n"

func codexLifecycleFixture(t *testing.T, script string, stderr io.Writer) (io.WriteCloser, string, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	return codexLifecycleFixtureWithin(t, ctx, script, stderr)
}

func codexLifecycleFixtureWithin(t *testing.T, ctx context.Context, script string, stderr io.Writer) (io.WriteCloser, string, error) {
	t.Helper()
	dir := t.TempDir()
	entry := filepath.Join(dir, "lifecycle.sh")
	if err := os.WriteFile(entry, []byte(script), 0o600); err != nil {
		t.Fatal(err)
	}
	bun := filepath.Join(dir, "bun")
	if err := os.WriteFile(bun, []byte(`#!/bin/sh
[ "$1" = "--no-env-file" ] && [ "$2" = "--config=/dev/null" ] || exit 2
shift 2
exec /bin/sh "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	seen := filepath.Join(dir, "consumed")
	cfg, err := codexBridgeConfig([]string{seen, "app-server"}, []string{
		"LEGION_CODEX_ROLE_ENTRY=" + entry, "LEGION_CODEX_BUN=" + bun,
	}, stderr)
	if err != nil {
		t.Fatal(err)
	}
	input, err := cfg.Lifecycle(ctx, nil)
	if input != nil {
		t.Cleanup(func() { _ = input.Close() })
	}
	return input, seen, err
}

func TestCodexLifecycleRefusesStartupWithoutReadiness(t *testing.T) {
	input, _, err := codexLifecycleFixture(t, "exit 0\n", io.Discard)
	if input != nil || !errors.Is(err, io.EOF) {
		t.Fatalf("lifecycle startup = %v, %v, want EOF after a clean exit before readiness", input, err)
	}
}

func TestCodexLifecycleRequiresAckForOneConsumedEvent(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	t.Cleanup(cancel)
	input, seen, err := codexLifecycleFixtureWithin(t, ctx, `printf 'ready\n'
IFS= read -r event || exit 1
printf '%s\n' "$event" > "$2"
while IFS= read -r event; do :; done
`, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	role, ok := input.(*codexRoleInput)
	if !ok {
		t.Fatalf("the lifecycle input is a %T, want the Codex role input", input)
	}
	want, _ := ctx.Deadline()
	if got, set := role.ctx.Deadline(); !set || !got.Equal(want) {
		t.Fatalf("the lifecycle gives its child a context that ends at %s (deadline set: %t), want the deadline of the context it was given, %s",
			got.Format(time.RFC3339Nano), set, want.Format(time.RFC3339Nano))
	}
	pipe, output := &pipeCalls{deadlinePipe: role.pipe}, &receiptDeadlines{deadlinePipe: role.output}
	role.pipe, role.output = pipe, output
	start := time.Now()
	if n, err := io.WriteString(input, lifecycleFixtureEvent); n != len(lifecycleFixtureEvent) || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("unacknowledged lifecycle event wrote %d bytes and returned %v, want a receipt deadline", n, err)
	}
	if len(output.set) != 1 {
		t.Fatalf("the lifecycle write set its receipt read deadline %d times (%v), want once", len(output.set), output.set)
	}
	began := pipe.writeDue.Add(-codexLifecycleWriteTimeout)
	if began.Before(start) || began.After(pipe.first) {
		t.Fatalf("the lifecycle write set its pipe write deadline %s after the test began the write and %s after Write first used the pipe, want %s after Write began",
			pipe.writeDue.Sub(start), pipe.writeDue.Sub(pipe.first), codexLifecycleWriteTimeout)
	}
	if due := output.set[0]; !due.Equal(began.Add(30 * time.Second)) {
		t.Fatalf("the lifecycle write set its receipt read deadline %s after Write began, want 30s", due.Sub(began))
	}
	if got, err := os.ReadFile(seen); string(got) != lifecycleFixtureEvent || err != nil {
		t.Fatalf("the child consumed %q, %v, want the event before it missed the receipt deadline", got, err)
	}
}

type pipeCalls struct {
	deadlinePipe
	first    time.Time
	writeDue time.Time
}

func (p *pipeCalls) called() {
	if p.first.IsZero() {
		p.first = time.Now()
	}
}

func (p *pipeCalls) SetWriteDeadline(due time.Time) error {
	p.called()
	if p.writeDue.IsZero() {
		p.writeDue = due
	}
	return p.deadlinePipe.SetWriteDeadline(due)
}

func (p *pipeCalls) Write(data []byte) (int, error) {
	p.called()
	return p.deadlinePipe.Write(data)
}

type receiptDeadlines struct {
	deadlinePipe
	set []time.Time
}

func (r *receiptDeadlines) SetReadDeadline(due time.Time) error {
	r.set = append(r.set, due)
	return r.deadlinePipe.SetReadDeadline(due)
}

func TestCodexLifecycleAcceptsAckAndObservesExit(t *testing.T) {
	input, seen, err := codexLifecycleFixture(t, `printf 'ready\n'
IFS= read -r event || exit 1
printf '%s\n' "$event" > "$2"
printf 'handled\n'
`, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := io.WriteString(input, lifecycleFixtureEvent); n != len(lifecycleFixtureEvent) || err != nil {
		t.Fatalf("acknowledged lifecycle event wrote %d bytes and returned %v", n, err)
	}
	if got, err := os.ReadFile(seen); string(got) != lifecycleFixtureEvent || err != nil {
		t.Fatalf("the child consumed %q, %v, want the event before it sent its receipt", got, err)
	}
	process, ok := input.(interface{ Done() <-chan struct{} })
	if !ok {
		t.Fatal("the lifecycle input cannot report process exit")
	}
	select {
	case <-process.Done():
	case <-time.After(3 * time.Second):
		t.Fatal("the recording lifecycle fixture failed to exit")
	}
}

func TestCodexLifecycleErrorOutputReachesTheBridges(t *testing.T) {
	const cause = "legion: the role program stopped: a fixture cause\n"
	var stderr syncBuffer
	input, _, err := codexLifecycleFixture(t, `printf 'ready\n'
IFS= read -r event || exit 1
printf '`+strings.TrimSuffix(cause, "\n")+`\n' >&2
exit 1
`, &stderr)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(input, lifecycleFixtureEvent); !errors.Is(err, io.EOF) {
		t.Fatalf("the event that ended the role program returned %v, want EOF", err)
	}
	if err := input.Close(); err != nil && !errors.Is(err, os.ErrClosed) {
		t.Fatal(err)
	}
	if got := stderr.String(); got != cause {
		t.Fatalf("the bridge's error output holds %q, want %q", got, cause)
	}
}

func TestCodexBridgeReportsItsOwnStopWhenCodexEndsFirst(t *testing.T) {
	// Not parallel: each case changes the working directory, and signal.Notify the signals, of the whole process.
	interrupts := make(chan os.Signal, 1)
	signal.Notify(interrupts, os.Interrupt)
	defer signal.Stop(interrupts)
	for _, tc := range []struct {
		name, status string
		stopped      bool
	}{
		{name: "stopped", stopped: true, status: "exit status 143"},
		{name: "not stopped", status: "exit status 1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Chdir(t.TempDir())
			const codex = `trap 'echo interrupted > said; read -r _ < release; exit 0' INT
echo "$2" > said
ticks=0
while [ "$ticks" -lt 3000 ]; do sleep 0.01; ticks=$((ticks+1)); done
`
			if err := os.WriteFile("app-server", []byte(codex), 0o600); err != nil {
				t.Fatal(err)
			}
			pipes := map[string]*os.File{}
			for _, name := range []string{"said", "release"} {
				if err := syscall.Mkfifo(name, 0o600); err != nil {
					t.Fatal(err)
				}
				pipe, err := os.OpenFile(name, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = pipe.Close() })
				if err := pipe.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
					t.Fatal(err)
				}
				pipes[name] = pipe
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			var diagnostic bytes.Buffer
			cmd := newCodexBridgeCommand(io.Discard, &diagnostic)
			cmd.SetArgs([]string{"--", "/bin/sh", "app-server"})
			done := make(chan error, 1)
			go func() { done <- cmd.ExecuteContext(ctx) }()

			said := bufio.NewReader(pipes["said"])
			remote, err := said.ReadString('\n')
			if err != nil {
				t.Fatalf("the stand-in for Codex did not start: %v", err)
			}
			listener, err := net.Listen("unix", strings.TrimPrefix(strings.TrimSpace(remote), "unix://"))
			if err != nil {
				t.Fatal(err)
			}
			refusing := &http.Server{Handler: http.NotFoundHandler()}
			t.Cleanup(func() { _ = refusing.Close() })
			go func() { _ = refusing.Serve(listener) }()

			asked := time.Now()
			if got, err := said.ReadString('\n'); got != "interrupted\n" || err != nil {
				t.Fatalf("the bridge did not end Codex after the refused connection: %q, %v", got, err)
			}
			if tc.stopped {
				stop()
			}
			held := time.Since(asked)
			if _, err := io.WriteString(pipes["release"], "\n"); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err == nil || err.Error() != tc.status {
				t.Fatalf("the bridge returned %v, want %s; it kills the stand-in 3s after its interrupt, and the test let it go after at most %v: %s",
					err, tc.status, held, &diagnostic)
			}
			if reported := strings.Contains(diagnostic.String(), "refused the Unix socket handshake"); reported == tc.stopped {
				t.Fatalf("the bridge reported a failure of Codex: %v, want %v: %s", reported, !tc.stopped, &diagnostic)
			}
		})
	}
}

func TestCodexBridgeStartupRefusalReachesStderrWithoutItsCredentials(t *testing.T) {
	// Not parallel: refusedCodexStartup changes the working directory and the environment of the whole process.
	const secret = "fixture-planted-secret"
	got := refusedCodexStartup(t, "clone https://agent:"+secret+"@github.com/o/r.git failed")
	want := `legion codex-bridge: Codex initialize refused with error code -32603: "clone https://` + redact.URLWithCredentials + `/o/r.git failed"` + "\n"
	if !strings.Contains(got, want) || strings.Contains(got, secret) {
		t.Fatalf("the bridge's error output holds %q, want the line %q and not the planted credential", got, want)
	}
}

func TestCodexBridgeCutsALongStartupRefusalAndKeepsItRedacted(t *testing.T) {
	// Not parallel: refusedCodexStartup changes the working directory and the environment of the whole process.
	credential := strings.Repeat("planted-credential-", codexbridge.MaxRefusalMessageBytes/16)
	head := "clone https://" + redact.URLWithCredentials + "/o/r.git failed, then"
	tail := "and clone https://" + redact.URLWithCredentials + "/o/s.git failed at the end"
	message := "clone https://agent:" + credential + "@github.com/o/r.git failed, then" +
		strings.Repeat(" the retry failed,", codexbridge.MaxRefusalMessageBytes/8) +
		" and clone https://agent:" + credential + "@github.com/o/s.git failed at the end"
	got := refusedCodexStartup(t, message)
	if strings.Contains(got, "planted") || strings.Contains(got, "agent:") {
		t.Fatalf("the bridge's error output holds a part of a planted credential: %q", got)
	}
	const prefix = "legion codex-bridge: Codex initialize refused with error code -32603: "
	var shown string
	for line := range strings.Lines(got) {
		if quoted, ok := strings.CutPrefix(line, prefix); ok {
			var err error
			if shown, err = strconv.Unquote(strings.TrimSuffix(quoted, "\n")); err != nil {
				t.Fatalf("the refusal's message is not one quoted string: %q: %v", line, err)
			}
		}
	}
	if len(shown) > codexbridge.MaxRefusalMessageBytes || !strings.HasPrefix(shown, head) || !strings.HasSuffix(shown, tail) {
		t.Fatalf("the refusal shows %d bytes of Codex's message, want at most %d that start %q and end %q: %q",
			len(shown), codexbridge.MaxRefusalMessageBytes, head, tail, got)
	}
}

func refusedCodexStartup(t *testing.T, message string) string {
	t.Helper()
	t.Chdir(t.TempDir())
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	t.Setenv("LEGION_CODEX_THREAD_FILE", filepath.Join(home, "thread.json"))
	for _, name := range []string{"LEGION_CODEX_RESUME_MARKER", "LEGION_CODEX_RESUME_THREAD_ID", "LEGION_CODEX_RESUME_TRANSCRIPT", "LEGION_CODEX_MARKETPLACE"} {
		t.Setenv(name, "")
	}
	refusal, err := json.Marshal(message)
	if err != nil {
		t.Fatal(err)
	}
	const codex = `echo "$2" > said
ticks=0
while [ "$ticks" -lt 3000 ]; do sleep 0.01; ticks=$((ticks+1)); done
`
	if err := os.WriteFile("app-server", []byte(codex), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo("said", 0o600); err != nil {
		t.Fatal(err)
	}
	pipe, err := os.OpenFile("said", os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pipe.Close() })
	if err := pipe.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
		t.Fatal(err)
	}
	ctx, stop := context.WithTimeout(t.Context(), 30*time.Second)
	defer stop()
	var diagnostic syncBuffer
	cmd := newCodexBridgeCommand(io.Discard, &diagnostic)
	cmd.SetIn(strings.NewReader(""))
	cmd.SetArgs([]string{"--", "/bin/sh", "app-server"})
	done := make(chan error, 1)
	go func() { done <- cmd.ExecuteContext(ctx) }()

	remote, err := bufio.NewReader(pipe).ReadString('\n')
	if err != nil {
		t.Fatalf("the stand-in for Codex did not start: %v", err)
	}
	listener, err := net.Listen("unix", strings.TrimPrefix(strings.TrimSpace(remote), "unix://"))
	if err != nil {
		t.Fatal(err)
	}
	methods := make(chan string, 1)
	var upgrader websocket.Upgrader
	refusing := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := upgrader.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		var request struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		if err := conn.ReadJSON(&request); err != nil {
			return
		}
		methods <- request.Method
		_ = conn.WriteMessage(websocket.TextMessage, []byte(`{"id":`+string(request.ID)+
			`,"error":{"code":-32603,"message":`+string(refusal)+`}}`))
		_, _, _ = conn.ReadMessage()
	})}
	t.Cleanup(func() { _ = refusing.Close() })
	go func() { _ = refusing.Serve(listener) }()

	if err := <-done; err == nil || err.Error() != "exit status 1" {
		t.Fatalf("the bridge returned %v, want exit status 1: %s", err, &diagnostic)
	}
	select {
	case method := <-methods:
		if method != "initialize" {
			t.Fatalf("the bridge's first call to Codex was %q, want initialize", method)
		}
	default:
		t.Fatalf("the bridge made no call to Codex: %s", &diagnostic)
	}
	return diagnostic.String()
}
