package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type syncBuffer = testlog.Buffer

const notRegisteredLine = "controller not registered; run legion controller start"

const noHolderLine = "controller liveness: the controller role has no live holder; the controller is gone"

func loggedLines(t *testing.T, logs, text string) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.SplitSeq(logs, "\n") {
		if !strings.Contains(line, text) {
			continue
		}
		var fields map[string]any
		if err := json.Unmarshal([]byte(line), &fields); err != nil {
			t.Fatalf("decode the log line %q: %v", line, err)
		}
		lines = append(lines, fields)
	}
	return lines
}

func passBeganSince(t *testing.T, logs string, since time.Time) bool {
	t.Helper()
	return slices.ContainsFunc(loggedLines(t, logs, "admission: pass"), func(line map[string]any) bool {
		began, err := time.Parse(time.RFC3339Nano, fmt.Sprint(line["began"]))
		return err == nil && !began.Before(since)
	})
}

func loggedMessages(t *testing.T, logs, msg string) []map[string]any {
	t.Helper()
	return slices.DeleteFunc(loggedLines(t, logs, msg), func(entry map[string]any) bool {
		text, _ := entry["msg"].(string)
		return !strings.HasPrefix(text, msg)
	})
}

func envoyRoleRegistry(t *testing.T, session string, alive bool) (*httptest.Server, *atomic.Int64) {
	t.Helper()
	var lookups atomic.Int64
	envoy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		code, body := http.StatusNotFound, any(map[string]any{"error": "no holder for role " + strings.TrimPrefix(r.URL.Path, "/v1/roles/"), "reason": "unclaimed"})
		if alive {
			code, body = http.StatusOK, map[string]any{"holder": session, "last_seen": time.Now().UnixMilli()}
		}
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(body)
		lookups.Add(1)
	}))
	t.Cleanup(envoy.Close)
	return envoy, &lookups
}

type controllerSweeps struct{ passes atomic.Int64 }

func (s *controllerSweeps) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from controllers where project") && slices.ContainsFunc(claimsCallers(), func(frame string) bool {
		return strings.HasSuffix(frame, ".watchController")
	}) {
		s.passes.Add(1)
	}
	return ctx
}

func (*controllerSweeps) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *controllerSweeps) await(t *testing.T, n int64) {
	t.Helper()
	seen := s.passes.Load()
	testwait.Eventually(t, fmt.Sprintf("%d more passes of the liveness sweep", n), func() bool { return s.passes.Load() >= seen+n })
}

func TestTheDaemonSaysWhenNoControllerIsRegistered(t *testing.T) {
	t.Parallel()
	const session = "ses_controller"
	for _, tc := range []struct {
		name     string
		register bool
		alive    bool
		want     int
	}{
		{"no controller has registered", false, false, 1},
		{"the registered session holds the role", true, true, 0},
		{"the role has no live holder", true, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			envoy, lookups := envoyRoleRegistry(t, session, tc.alive)
			cfg.EnvoyURL = envoy.URL
			project, err := claim.ProjectToken(cfg.Project)
			if err != nil {
				t.Fatal(err)
			}
			if tc.register {
				registerProjectControllerAs(t, cfg.PostgresDSN, project, session)
			}
			logs := &syncBuffer{}
			sweeps := &controllerSweeps{}
			o := fakeRuntime(fake.NewRuntime(), &built{})
			o.orphanSweep, o.storeTracer = 20*time.Millisecond, sweeps
			d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
			if tc.want > 0 {
				testwait.Eventually(t, "the not-registered line", func() bool { return strings.Contains(logs.String(), notRegisteredLine) })
			}
			if tc.register {
				seen := lookups.Load()
				testwait.Eventually(t, "three more sweeps", func() bool { return lookups.Load() >= seen+3 })
			} else {
				sweeps.await(t, 11)
				if testwait.Holds(10*o.orphanSweep, testwait.Poll, func() bool {
					return len(loggedLines(t, logs.String(), notRegisteredLine)) != tc.want
				}) {
					t.Fatalf("%q was logged %d times over many sweeps, want %d\n%s", notRegisteredLine,
						len(loggedLines(t, logs.String(), notRegisteredLine)), tc.want, logs.String())
				}
			}
			d.stop()
			lines := loggedLines(t, logs.String(), notRegisteredLine)
			if len(lines) != tc.want {
				t.Fatalf("%q was logged %d times over many sweeps, want %d\n%s", notRegisteredLine, len(lines), tc.want, logs.String())
			}
			for _, line := range lines {
				if line["msg"] != notRegisteredLine || line["mode"] != string(config.ControllerLaunchOperator) {
					t.Errorf("the not-registered line = %v, want exactly %q with mode operator", line, notRegisteredLine)
				}
			}
		})
	}
}

func checkDaemonModeLine(t *testing.T, line map[string]any) {
	t.Helper()
	msg, _ := line["msg"].(string)
	state, isString := line["claimState"].(string)
	live := state == string(supervise.StateReady) || state == string(supervise.StateWorking) || state == string(supervise.StateIdle)
	if !strings.HasPrefix(msg, notRegisteredLine) || !strings.Contains(msg, "controller: operator") ||
		line["mode"] != string(config.ControllerLaunchDaemon) || !isString || live {
		t.Errorf("the not-registered line = %v, want %q leading a remedy naming controller: operator, mode daemon, and the state of a claim that is not live",
			line, notRegisteredLine)
	}
}

func TestTheDaemonSaysWhenItsOwnControllerIsNotRegistered(t *testing.T) {
	t.Parallel()
	const session = "ses_controller"
	for _, tc := range []struct {
		name         string
		recorded     bool
		alive        bool
		register     bool
		wantWarn     int
		wantNoHolder bool
	}{
		{name: "its launch has not registered", wantWarn: 1},
		{name: "the session it registered has no live holder", recorded: true, wantWarn: 1, wantNoHolder: true},
		{name: "its launch registered and holds the role", recorded: true, alive: true, register: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			cfg.ControllerLaunch = config.ControllerLaunchDaemon
			envoy, lookups := envoyRoleRegistry(t, session, tc.alive)
			cfg.EnvoyURL = envoy.URL
			project, err := claim.ProjectToken(cfg.Project)
			if err != nil {
				t.Fatal(err)
			}
			if tc.recorded {
				registerProjectControllerAs(t, cfg.PostgresDSN, project, session)
			}
			logs := &syncBuffer{}
			sweeps := &controllerSweeps{}
			rt := fake.NewRuntime()
			var record built
			o := fakeRuntime(rt, &record)
			o.orphanSweep, o.storeTracer = 20*time.Millisecond, sweeps
			d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
			launch := controllerLaunched(t, rt, claim.ControllerToken(project))
			if tc.register {
				testwait.Eventually(t, "three sweeps before the launch registers", func() bool { return lookups.Load() >= 3 })
				if got := strings.Count(logs.String(), notRegisteredLine); got != 0 {
					t.Fatalf("%q was logged %d times while the recorded session held the role, want 0\n%s", notRegisteredLine, got, logs.String())
				}
				registeredLaunch(t, d, &record, launch, session)
				seen := lookups.Load()
				testwait.Eventually(t, "a whole sweep after the registration", func() bool { return lookups.Load() >= seen+2 })
				logs.Reset()
			}
			if tc.wantWarn > 0 {
				testwait.Eventually(t, "the not-registered line", func() bool { return strings.Contains(logs.String(), notRegisteredLine) })
			}
			if tc.recorded {
				seen := lookups.Load()
				testwait.Eventually(t, "three more sweeps", func() bool { return lookups.Load() >= seen+3 })
			} else {
				sweeps.await(t, 11)
				if testwait.Holds(10*o.orphanSweep, testwait.Poll, func() bool {
					return len(loggedLines(t, logs.String(), notRegisteredLine)) != tc.wantWarn
				}) {
					t.Fatalf("%q was logged %d times over many sweeps, want %d\n%s", notRegisteredLine,
						len(loggedLines(t, logs.String(), notRegisteredLine)), tc.wantWarn, logs.String())
				}
			}
			d.stop()
			warns := loggedLines(t, logs.String(), notRegisteredLine)
			if len(warns) != tc.wantWarn {
				t.Fatalf("%q was logged %d times over many sweeps, want %d\n%s", notRegisteredLine, len(warns), tc.wantWarn, logs.String())
			}
			for _, line := range warns {
				checkDaemonModeLine(t, line)
			}
			noHolder := loggedLines(t, logs.String(), noHolderLine)
			if tc.wantNoHolder != (len(noHolder) >= 3) || !tc.wantNoHolder && len(noHolder) > 0 {
				t.Fatalf("%q was logged %d times over many sweeps; want it on every sweep: %t\n%s", noHolderLine, len(noHolder), tc.wantNoHolder, logs.String())
			}
			for _, line := range noHolder {
				if line["mode"] != string(config.ControllerLaunchDaemon) {
					t.Errorf("the no-holder line = %v, want mode daemon", line)
				}
			}
		})
	}
}

type stalledLaunches struct {
	*fake.Runtime
	started *atomic.Bool
	release chan struct{}
}

func (r stalledLaunches) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.Role == claim.RoleController {
		r.started.Store(true)
		select {
		case <-r.release:
		case <-ctx.Done():
			return runtime.Locator{}, ctx.Err()
		}
	}
	return r.Runtime.Spawn(ctx, spec)
}

func TestTheDaemonSaysItsControllerIsNotRegisteredWhileItsLaunchHangs(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	cfg.ControllerLaunch = config.ControllerLaunchDaemon
	cfg.WorkerBootTimeout = 100 * time.Millisecond
	envoy, _ := envoyRoleRegistry(t, "ses_controller", false)
	cfg.EnvoyURL = envoy.URL
	stalled := stalledLaunches{Runtime: fake.NewRuntime(), started: &atomic.Bool{}, release: make(chan struct{})}
	o := fakeRuntime(stalled, &built{})
	o.orphanSweep = 20 * time.Millisecond
	logs := &syncBuffer{}
	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	t.Cleanup(func() { close(stalled.release) })
	testwait.Eventually(t, "the controller's launch to begin", stalled.started.Load)
	mark := len(logs.String())
	testwait.Eventually(t, "a not-registered line after the launch began", func() bool {
		return strings.Contains(logs.String()[mark:], notRegisteredLine)
	})
	for _, line := range loggedLines(t, logs.String(), notRegisteredLine) {
		checkDaemonModeLine(t, line)
	}
}
