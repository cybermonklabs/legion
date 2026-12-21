package daemon

import (
	"context"
	wirebinary "encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/answer"
	"github.com/sjawhar/legion/daemon/internal/answerloop"
	"github.com/sjawhar/legion/daemon/internal/answerrunner"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRunnerCancellationPostgres(t *testing.T) {
	for _, tc := range []struct {
		name     string
		dropExit bool
	}{
		{name: "live child blocks launch until its wait frame"},
		{name: "30 seconds without a frame passes the original once and fences later launch", dropExit: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 70*time.Second)
			defer cancel()
			st := testpg.CloneStore(t, "legion_runner_exit")
			socket := testtmp.Socket(t, "runner.sock")
			runnerFixture(t, socket)
			proxy := testtmp.Socket(t, "exit-proxy.sock")
			stopSeen, allowStop := proxyRunnerExit(t, proxy, socket, tc.dropExit)
			childPath := filepath.Join(t.TempDir(), "pid")
			omp := writeAnswerExecutable(t, t.TempDir(), "omp", fmt.Sprintf(`
				trap 'exit 42' TERM
				printf '%%s\n' "$$" > %s
				while :; do /bin/sleep .1; done`, shellprefix.Literal(childPath)))
			var logs testlog.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil))
			cfg := *answersConfig(filepath.Join(t.TempDir(), "provider-used"), "")
			cfg.RunnerSocket, cfg.RoutesFile = proxy, answerRoutesFile(t)
			cfg.Bounds = config.AnswerBounds{Answer: time.Minute, ModelCalls: 1, OutputTokens: 100, Concurrent: 1, DailyUSD: 50}
			engine, err := answer.New(answer.Config{OMP: answer.HostOMP{Invocation: shellprefix.Literal(omp), Release: fixtureOMPVersion},
				Dir: filepath.Join(filepath.Dir(socket), "engine"), Answers: cfg, Start: answerrunner.Starter(relayExecutable(t), proxy), Log: logger})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(engine.Close)
			gate, inner, views := newTestGate(t)
			gate.engine, gate.exits, gate.remoteAnswers = engine, st, true
			path := filepath.Join(t.TempDir(), "ses_tester.jsonl")
			if err := os.WriteFile(path, []byte("session owned by Oh My Pi"), 0o600); err != nil {
				t.Fatal(err)
			}
			now := time.Now()
			if _, err := st.RegisterConversation(ctx, store.AgentConversation{
				Session: "ses_tester", Project: "legion", Issue: "LEGION-9", Role: claim.RoleTester, Token: gateToken,
				Harness: runtime.BackendOmp, Location: path, StartedAt: now, RecordedAt: now,
			}); err != nil {
				t.Fatal(err)
			}
			var posts atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				posts.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			t.Cleanup(server.Close)
			records := record.NewStore()
			loop, err := answerloop.New(answerloop.Config{
				Project: "legion", Answers: cfg, Store: st, Envoy: notify.New(server.URL, "t"), Gate: gate,
				Dispatch: dispatch.New(server.URL, dispatch.BearerTransport("t", nil)),
				Issues:   issueFacts{Repository: ghrepo.MustParse("acme/widgets")}, Tools: noTool{},
				PassOn:    controllerPassOn{pool: st.Pool(), records: records, now: time.Now, log: logger},
				Decisions: routedDecisions{}, Answer: engine.Answer, Now: time.Now, Log: logger, Sweep: testwait.Poll,
			})
			if err != nil {
				t.Fatal(err)
			}
			const question = "Did the runner stop the process?"
			handoff := intake.Handoff{OriginalTopic: "notifications.agent.ses_tester", TargetSession: "ses_tester", RoleToken: string(gateToken), Project: "legion",
				Envelope: intake.HandoffEnvelope{EventID: "runner-exit-event", Source: "agent", SourceEventID: "runner-exit-event", SourceSession: "ses_asker",
					Topic: "notifications.agent.ses_tester", DedupeKey: "agent.ses_tester.0123456789abcdef0123456789abcdef", PayloadSummary: question, TraceID: "t"},
			}
			raw, err := json.Marshal(handoff)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := loop.Receive(ctx, handoff, raw); err != nil {
				t.Fatal(err)
			}
			stopLoop := runAnswerLoop(t, ctx, loop)
			pid := testwait.Until(t, "the live runner child PID", func() (int, bool) {
				b, err := os.ReadFile(childPath)
				if err != nil {
					return 0, false
				}
				p, err := strconv.Atoi(strings.TrimSpace(string(b)))
				return p, err == nil && p > 1
			})
			proc := fmt.Sprintf("/proc/%d/stat", pid)
			if _, err := os.ReadFile(proc); err != nil {
				t.Fatalf("the exact child is not present before resume: %v", err)
			}
			c := views.view.Claim
			launch := make(chan error, 1)
			go func() { launch <- gate.CheckLaunch(ctx, c) }()
			attempt := testwait.Receive(t, "explicit stop request from the relay", stopSeen)
			if _, err := os.ReadFile(proc); err != nil {
				t.Fatalf("control did not hold the child through attempted launch: %v", err)
			}
			select {
			case err := <-launch:
				t.Fatalf("launch check returned while the old child lived: %v", err)
			case <-time.After(100 * time.Millisecond):
			}
			close(allowStop)
			if err := testwait.Receive(t, "launch result after runner stop", launch); tc.dropExit {
				if !errors.Is(err, answer.ErrRunnerExitUnknown) || time.Since(attempt) < 29*time.Second {
					t.Fatalf("launch wait = %v after %s; want unknown remote exit after the 30-second bound", err, time.Since(attempt))
				}
			} else {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := os.ReadFile(proc); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("launch passed without the old child reaped: %v", err)
				}
				lines := loggedMessages(t, logs.String(), "answers: RPC child exited")
				if len(lines) != 1 || lines[0]["child_kind"] != "omp" || lines[0]["pid"] != float64(pid) ||
					lines[0]["process_start_ticks"] == "" || lines[0]["exit_status"] != float64(42) {
					t.Fatalf("exit evidence = %v; want one real child %d exit with status 42", lines, pid)
				}
				return
			}
			for _, guard := range []*answerGate{gate, newAnswerGate(inner, views.get)} {
				guard.exits, guard.remoteAnswers = st, true
				if err := guard.CheckLaunch(ctx, c); !errors.Is(err, answer.ErrRunnerExitUnknown) {
					t.Fatalf("later launch after losing the relay = %v; want a persisted refusal", err)
				}
				if ran, err := guard.Write(c.Token, c.Session, func() error {
					t.Error("a second answer reached the fenced conversation")
					return nil
				}); ran || !errors.Is(err, answer.ErrRunnerExitUnknown) {
					t.Fatalf("later answer = %t, %v; want persisted refusal", ran, err)
				}
			}
			if len(inner.checked) != 0 || !views.view.RunsNothing() {
				t.Fatalf("the worker did not stay stopped: %v, store checked %v", views.view, inner.checked)
			}
			testwait.Eventually(t, "the original question marked passed on", func() bool {
				var count int
				err := st.Pool().QueryRow(ctx, `SELECT count(*) FROM answer_questions WHERE state = 'passed_on' AND pass_reason = 'runner_exit_unknown'`).Scan(&count)
				return err == nil && count == 1
			})
			stopLoop()
			publisher := &outboxPublisher{}
			holdAnswerController(t, st.Pool(), &publisher.fakeRoleListener)
			out := &outbox{pool: st.Pool(), project: "legion", dispatchProject: "LEGION", records: records, notices: publisher, now: time.Now, log: logger}
			for range 2 {
				if err := out.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			notices := publisher.publishes()
			if len(notices) != 1 || notices[0].topic != controllerRoleTopic || posts.Load() != 0 {
				t.Fatalf("controller notices=%+v, other sends=%d; want one controller notice and no other sends", notices, posts.Load())
			}
			notice, err := json.Marshal(notices[0].payload)
			if err != nil || !strings.Contains(string(notice), `"text":"`+question+`"`) ||
				!strings.Contains(string(notice), "runner-exit-event") || !strings.Contains(string(notice), `"claim":"`+string(gateToken)+`"`) {
				t.Fatalf("controller notice = %s, %v; want the original question, claim and reference", notice, err)
			}
			other := c
			other.Token = claim.Token("legion-legion-legion-10-tester")
			if err := gate.CheckLaunch(ctx, other); err != nil {
				t.Fatalf("the fence stopped an unrelated claim: %v", err)
			}
			if err := gate.ClearRunnerWriteForControllerResume(ctx, c.Token); err != nil {
				t.Fatal(err)
			}
			if err := gate.CheckLaunch(ctx, c); err != nil {
				t.Fatalf("the explicit controller clearance left the claim fenced: %v", err)
			}
		})
	}
}

// proxyRunnerExit holds the stop request until the test independently observes the living child.
// In the no-frame case it drops only the real runner's exit frame and then disconnects the relay.
func proxyRunnerExit(t *testing.T, path, upstream string, dropExit bool) (<-chan time.Time, chan struct{}) {
	t.Helper()
	listener := holdAnswerSocket(t, path)
	stop, allow := make(chan time.Time, 1), make(chan struct{})
	go func() {
		relay, err := listener.AcceptUnix()
		if err != nil {
			return
		}
		defer relay.Close()
		runner, err := (&net.Dialer{}).DialContext(t.Context(), "unix", upstream)
		if err != nil {
			return
		}
		defer runner.Close()
		go func() {
			defer runner.(*net.UnixConn).CloseWrite()
			copyRunnerFixtureFrames(runner, relay, func(kind byte) bool {
				if kind == 10 { // frameStop
					stop <- time.Now()
					select {
					case <-allow:
					case <-t.Context().Done():
						return false
					}
				}
				return true
			})
		}()
		copyRunnerFixtureFrames(relay, runner, func(kind byte) bool { return !dropExit || kind != 5 }) // frameExit
	}()
	return stop, allow
}

func copyRunnerFixtureFrames(dst io.Writer, src io.Reader, allow func(byte) bool) {
	var header [5]byte
	for {
		if _, err := io.ReadFull(src, header[:]); err != nil || !allow(header[0]) {
			return
		}
		if _, err := dst.Write(header[:]); err != nil {
			return
		}
		if _, err := io.CopyN(dst, src, int64(wirebinary.BigEndian.Uint32(header[1:]))); err != nil {
			return
		}
	}
}
