//go:build legion_stagefault

package launcher

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stagefault"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Not parallel: the staging daemon has one active fault file.
func TestBacklogShutdownControlsLeaveExactlyOneOriginalProcess(t *testing.T) {
	const issue = "STAGE-41"
	for _, tc := range []struct {
		name    string
		omitted string
	}{
		{name: "both_originals"},
		{name: "omit_implementer", omitted: "implementer"},
		{name: "omit_reviewer", omitted: "reviewer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			log := &testlog.Buffer{}
			logger := slog.New(slog.NewJSONHandler(log, nil))
			path := filepath.Join(t.TempDir(), "faults.json")
			traffic := launcherconn.New(nil, nil, logger)
			ctx := testwait.Context(t)
			type original struct {
				claim claim.Token
				pod   string
				gen   uint64
				pid   int
			}
			var originals []original
			fault := ""
			for i, role := range []string{"implementer", "reviewer"} {
				token, err := claim.AgentToken("stage", issue, claim.Agent(role))
				if err != nil {
					t.Fatal(err)
				}
				pod := "pod-" + role
				session := connectBacklogLauncher(t, traffic, role, token, issue, pod)
				gen := uint64(11 + i)
				if err := traffic.Start(ctx, token, session, shimwire.LauncherStart{ID: "original-" + role, Generation: gen,
					Argv: []string{"/bin/sleep", "90"}}); err != nil {
					t.Fatalf("start original %s: %v", role, err)
				}
				var pid int
				testwait.Eventually(t, "the original launcher's running process", func() bool {
					state, _ := traffic.State(token, pod)
					if state.Child == nil || state.Child.Generation != gen || state.Child.PID <= 0 {
						return false
					}
					pid = state.Child.PID
					return syscall.Kill(pid, 0) == nil
				})
				originals = append(originals, original{token, pod, gen, pid})
				if tc.omitted == role {
					fault = fmt.Sprintf(`,"omit_shutdown":{"claim":%q,"generation":%d}`, token, gen)
				}
			}
			if err := os.WriteFile(path, []byte(`{"backlog_freeze":{"issue":"STAGE-41"`+fault+`}}`), 0o600); err != nil {
				t.Fatal(err)
			}
			seam := stagefault.New(path, logger)
			stagefault.SetActive(seam)
			seam.ObserveBacklog(issue, 8, 27, 8, time.Now(), "issue_queue")
			cause := seam.WithBacklogStop(ctx, issue, 8, 27)
			t.Cleanup(func() { stagefault.SetActive(nil) })
			var failures int
			var surviving claim.Token
			for _, process := range originals {
				id := fmt.Sprintf("test-stop-%d", process.gen)
				row := int64(process.gen) + 100
				stagefault.BindBacklogStop(cause, issue, row)
				unrelated := stagefault.WithBacklogStopRow(ctx, issue, process.claim, row+100)
				unrelatedID := fmt.Sprintf("unrelated-stop-%d", process.gen)
				if err := traffic.Stop(unrelated, process.claim, process.pod, shimwire.LauncherStop{ID: unrelatedID, Generation: process.gen - 1, GraceMs: 1000}); err != nil {
					t.Fatalf("send unrelated stop to the same launcher: %v", err)
				}
				stopCtx := stagefault.WithBacklogStopRow(ctx, issue, process.claim, row)
				err := traffic.Stop(stopCtx, process.claim, process.pod, shimwire.LauncherStop{ID: id, Generation: process.gen, GraceMs: 1000})
				wantMessage := "stagefault: backlog shutdown request"
				if err != nil {
					wantMessage = "stagefault: backlog shutdown omitted"
				}
				trace := log.String()
				if strings.Contains(trace, unrelatedID) {
					t.Fatalf("unrelated shutdown acquired a Backlog identity: %s", trace)
				}
				var matched bool
				for _, line := range strings.Split(trace, "\n") {
					if strings.Contains(line, fmt.Sprintf(`"msg":%q`, wantMessage)) &&
						strings.Contains(line, fmt.Sprintf(`"request_id":%q`, id)) &&
						strings.Contains(line, fmt.Sprintf(`"pid":%d,`, process.pid)) &&
						strings.Contains(line, fmt.Sprintf(`"generation":%d,`, process.gen)) &&
						strings.Contains(line, fmt.Sprintf(`"outbox_row":%d,`, row)) &&
						strings.Contains(line, `"dispatch_seq":8,"dispatch_event":27,`) {
						matched = true
						break
					}
				}
				if !matched {
					t.Fatalf("missing exact Backlog shutdown %s: %s", id, trace)
				}
				if err != nil && !strings.Contains(err.Error(), "omitted the selected launcher shutdown") {
					t.Fatalf("shutdown %s: %v", process.claim, err)
				}
				if err == nil && !gone(t, process.pid) {
					t.Fatalf("the launcher answered %s's stop but its original PID %d still runs", process.claim, process.pid)
				}
				if syscall.Kill(process.pid, 0) == nil && !zombie(process.pid) {
					failures++
					surviving = process.claim
				}
			}
			wantFailures := 0
			if tc.omitted != "" {
				wantFailures = 1
				name, _ := claim.AgentToken("stage", issue, claim.Agent(tc.omitted))
				if surviving != name {
					t.Fatalf("surviving original = %s, want %s", surviving, name)
				}
				t.Logf("original shutdown assertion rejected live process of %s", surviving)
			}
			if failures != wantFailures || strings.Count(log.String(), `"msg":"stagefault: backlog shutdown result"`) != 2-wantFailures {
				t.Fatalf("original shutdown assertion found %d survivors, want %d; trace:\n%s", failures, wantFailures, log.String())
			}
		})
	}
}

func connectBacklogLauncher(t *testing.T, traffic *launcherconn.Launchers, role string, token claim.Token, issue, pod string) *launcherconn.Session {
	t.Helper()
	const own = "fixture-launcher-hello"
	endpoint := listenForLauncher(t, own)
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the isolated launcher to shut down", stopped)
	})
	cfg := launcherFor(t, Config{Connect: "tcp://" + endpoint.Addr().String(), Token: own, Sandbox: "fixture-sandbox",
		Role: role, PodUID: pod, PrivateDir: shortTempDir(t), StopGrace: time.Second})
	go func() {
		err := Run(ctx, cfg)
		endpoint.codeReturned(err)
		stopped <- err
	}()
	connection := acceptRole(t, endpoint)
	session := traffic.Accept(token, issue, time.Time{}, connection.hello)
	connection.send(shimwire.LauncherHelloAck{})
	go session.ServeLauncher(connection.conn, connection.reader, connection.writer)
	ready, err := traffic.Await(testwait.Context(t), token, pod)
	if err != nil || ready != session {
		t.Fatalf("await actual launcher %s: %v", role, err)
	}
	return session
}
