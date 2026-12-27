package daemon

import (
	"bufio"
	"bytes"
	"context"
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
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	workershim "github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func stopBound(budget time.Duration) time.Duration {
	return budget + natsCloseTimeout + stampTimeout + storeCloseTimeout + lockReleaseTimeout
}

func stopHangGuard(budget time.Duration) time.Duration {
	return stopBound(budget) + time.Minute
}

const stoppedWaiting = "legion daemon stopped waiting for its work"

type stallingRuntime struct {
	*fake.Runtime
	ignoresContext bool
	stalling       atomic.Bool
	stallsSuspend  atomic.Bool
	entered        chan claim.Token
	release        chan struct{}
}

func newStallingRuntime(t *testing.T, base *fake.Runtime, ignoresContext bool) *stallingRuntime {
	t.Helper()
	r := &stallingRuntime{
		Runtime: base, ignoresContext: ignoresContext,
		entered: make(chan claim.Token, 64), release: make(chan struct{}),
	}
	t.Cleanup(func() { close(r.release) })
	return r
}

func (r *stallingRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if r.stalling.Load() {
		if err := r.stall(ctx, "launch", spec.Claim); err != nil {
			return runtime.Locator{}, err
		}
	}
	return r.Runtime.Spawn(ctx, spec)
}

func (r *stallingRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if r.stalling.Load() {
		if err := r.stall(ctx, "launch", spec.Claim); err != nil {
			return runtime.Locator{}, err
		}
	}
	return r.Runtime.Resume(ctx, prev, spec)
}

func (r *stallingRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	if r.stallsSuspend.Load() {
		if err := r.stall(ctx, "suspend", loc.Claim); err != nil {
			return err
		}
	}
	return r.Runtime.Stop(ctx, loc)
}

func (r *stallingRuntime) stall(ctx context.Context, call string, token claim.Token) error {
	r.entered <- token
	ended := ctx.Done()
	if r.ignoresContext {
		ended = nil
	}
	select {
	case <-ended:
		return fmt.Errorf("%s %s: %w", call, token, ctx.Err())
	case <-r.release:
		return nil
	}
}

type bootReconcileStall struct {
	*stallingRuntime
	reconciling chan struct{}
}

func (r *bootReconcileStall) ReconcileOrphans(ctx context.Context, known []runtime.Known, grace time.Duration) error {
	if grace != 0 {
		return r.stallingRuntime.ReconcileOrphans(ctx, known, grace)
	}
	select {
	case r.reconciling <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return ctx.Err()
}

func superviseMany(t *testing.T, cfg config.Config, o overrides, rt *stallingRuntime, logs *syncBuffer, relaunching int) (*daemon, []claim.Token) {
	t.Helper()
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	workerRoles := []claim.Role{claim.RoleImplementer, claim.RoleReviewer}
	var all, firstWorkers []claim.Token
	for tree := 1; tree <= 14; tree++ {
		issue := fmt.Sprintf("LEGION-%d", tree)
		all = append(all, d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."}))
		workers := 1
		if tree <= 8 {
			workers = 2
		}
		for _, role := range workerRoles[:workers] {
			all = append(all, d.spawn(api.SpawnRequest{Tree: issue, Issue: issue, Role: role, OldPrompt: "Reply ready and wait."}))
		}
		firstWorkers = append(firstWorkers, all[len(all)-workers])
	}
	if len(all) != 36 {
		t.Fatalf("the daemon supervises %d claims, want 36", len(all))
	}
	for _, token := range all {
		readyClaim(t, d, rt.Runtime, token)
	}

	relaunched := firstWorkers[:relaunching]
	locators := make([]runtime.Locator, 0, relaunching)
	for _, token := range relaunched {
		locators = append(locators, *d.claim(token).Locator)
	}
	rt.stalling.Store(true)
	for i, token := range relaunched {
		rt.Emit(runtime.Observation{Locator: locators[i], Kind: runtime.Gone,
			Detail: "pod " + string(token) + " Failed: init container workspace-init terminated (Error, exit code 1)"})
	}
	waiting := map[claim.Token]bool{}
	deadline := time.After(10 * time.Second)
	for len(waiting) < relaunching {
		select {
		case token := <-rt.entered:
			waiting[token] = true
		case <-deadline:
			t.Fatalf("%d of %d relaunches reached the runtime; log:\n%s", len(waiting), relaunching, logs)
		}
	}
	return d, relaunched
}

func runLogging(t *testing.T, cfg config.Config, o overrides) (context.CancelFunc, chan error, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	_, cancel, done := runTo(t, cfg, o, logs)
	return cancel, done, logs
}

func runTo(t *testing.T, cfg config.Config, o overrides, logs *syncBuffer) (context.Context, context.CancelFunc, chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, slog.New(slog.NewJSONHandler(logs, nil)), bootEnviron(cfg, o)) }()
	return ctx, cancel, done
}

func stopRun(t *testing.T, cancel context.CancelFunc, done <-chan error, logs *syncBuffer, bound time.Duration) (time.Duration, string) {
	t.Helper()
	mark := len(logs.String())
	began := time.Now()
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(bound):
		t.Fatalf("run had not returned %s after its context was cancelled; it logged:\n%s", bound, logs.String()[mark:])
	}
	return time.Since(began), logs.String()[mark:]
}

func stopWithin(t *testing.T, d *daemon, logs *syncBuffer, bound time.Duration) (time.Duration, string) {
	t.Helper()
	d.stopped.Store(true)
	d.transport.CloseIdleConnections()
	return stopRun(t, d.cancel, d.done, logs, bound)
}

func lastBootStopped(t *testing.T, cfg config.Config) *time.Time {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	var stoppedAt *time.Time
	if err := st.Pool().QueryRow(ctx, "select stopped_at from daemon_boot where project = $1 order by id desc limit 1",
		cfg.Project).Scan(&stoppedAt); err != nil {
		t.Fatalf("read the newest boot of %s: %v", cfg.Project, err)
	}
	return stoppedAt
}

func logLine(log, msg string) string {
	line := ""
	for _, l := range strings.Split(log, "\n") {
		if strings.Contains(l, `"msg":"`+msg+`"`) {
			line = l
		}
	}
	return line
}

func logsStopping(t *testing.T, stopLog string) string {
	t.Helper()
	stopping := strings.Index(stopLog, `"msg":"legion daemon stopping"`)
	stopped := strings.Index(stopLog, `"msg":"legion daemon stopped"`)
	if stopping < 0 || stopped < 0 || stopping > stopped {
		t.Fatalf("the stop logged no line saying the daemon is stopping before the one saying it stopped:\n%s", stopLog)
	}
	return logLine(stopLog, "legion daemon stopping")
}

func namesDeciding(t *testing.T, line, event string, tokens ...claim.Token) {
	t.Helper()
	for _, token := range tokens {
		if want := fmt.Sprintf("%s (%s)", token, event); !strings.Contains(line, want) {
			t.Errorf("the line does not name %q among the decisions in flight:\n%s", want, line)
		}
	}
}

func neededNoBudget(t *testing.T, stopLog string) {
	t.Helper()
	if logLine(stopLog, stoppedWaiting) != "" {
		t.Errorf("the stop waited out its budget although every decision in flight answers to its cancellation:\n%s", stopLog)
	}
}

func leftDeciding(t *testing.T, stopLog, event string, tokens ...claim.Token) {
	t.Helper()
	left := logLine(stopLog, stoppedWaiting)
	if left == "" {
		t.Fatalf("the stop did not say it stopped waiting for its work:\n%s", stopLog)
	}
	namesDeciding(t, left, event, tokens...)
}

func neverStarted(t *testing.T, stopLog string) {
	t.Helper()
	if logLine(stopLog, "legion daemon started") != "" {
		t.Errorf("a daemon the stop caught mid-boot said it started:\n%s", stopLog)
	}
}

func TestRunStopsInsideAPodGraceWhileRelaunchesWaitOnTheCluster(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := newStallingRuntime(t, fake.NewRuntime(), false)
	logs := &syncBuffer{}
	d, relaunching := superviseMany(t, cfg, fakeRuntime(rt, &built{}), rt, logs, 3)

	took, stopLog := stopWithin(t, d, logs, stopHangGuard(stopBudget))

	t.Logf("stopped in %s with %d relaunches waiting in the runtime", took, len(relaunching))
	stopping := logsStopping(t, stopLog)
	for _, token := range relaunching {
		namesDeciding(t, stopping, "supervise.RuntimeObservation", token)
	}
	neededNoBudget(t, stopLog)
	if stopped := lastBootStopped(t, cfg); stopped == nil {
		t.Fatalf("the boot was not stamped stopped; the stop logged:\n%s", stopLog)
	}
}

func TestRunStampsItsBootWithoutWaitingOutALaunchThatIgnoresTheStop(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := newStallingRuntime(t, fake.NewRuntime(), true)
	logs := &syncBuffer{}
	o := fakeRuntime(rt, &built{})
	o.stopBudget = time.Second
	d, relaunching := superviseMany(t, cfg, o, rt, logs, 3)

	took, stopLog := stopWithin(t, d, logs, stopBound(o.stopBudget))

	t.Logf("stopped in %s with %d relaunches that ignore the stop", took, len(relaunching))
	logsStopping(t, stopLog)
	leftDeciding(t, stopLog, "supervise.RuntimeObservation", relaunching...)
	if stopped := lastBootStopped(t, cfg); stopped == nil {
		t.Fatalf("the boot was not stamped stopped; the stop logged:\n%s", stopLog)
	}
}

func TestTheOperatorListingAnswersWhileRelaunchesWaitOnTheCluster(t *testing.T) {
	t.Parallel()
	const listingBound = 5 * time.Second
	cfg := testConfig(t)
	rt := newStallingRuntime(t, fake.NewRuntime(), false)
	logs := &syncBuffer{}
	d, relaunching := superviseMany(t, cfg, fakeRuntime(rt, &built{}), rt, logs, 3)
	d.client.Timeout = listingBound

	began := time.Now()
	status, body := d.request(http.MethodGet, "/legion/v1/operator/claims", nil, true)
	took := time.Since(began)

	if status != http.StatusOK {
		t.Fatalf("list the claims = %d; body %s", status, body)
	}
	var list api.OperatorClaims
	if err := json.Unmarshal(body, &list); err != nil {
		t.Fatalf("decode the claims %s: %v", body, err)
	}
	t.Logf("listed %d claims in %s with %d relaunches waiting in the runtime", len(list.Claims), took, len(relaunching))
	if len(list.Claims) != 36 {
		t.Fatalf("the listing holds %d claims, want 36", len(list.Claims))
	}
	for _, token := range relaunching {
		for _, c := range list.Claims {
			if c.Token == token && (!claimHeldIn(c, supervise.StateLaunching, nil) || c.Generation != 2 || c.Locator != nil) {
				t.Errorf("%s is listed %s at generation %d with locator %+v, want starting at generation 2 with none yet",
					token, c.State, c.Generation, c.Locator)
			}
		}
	}
}

func TestRunStopsInsideAPodGraceWhileItRelaunchesAnUnfinishedLaunch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		ignoresContext bool
	}{
		{name: "a relaunch that ends with the stop"},
		{name: "a relaunch that ignores the stop", ignoresContext: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := testConfig(t)
			project, _ := claim.ProjectToken(cfg.Project)
			token, _ := claim.NewToken(project, "LEGION-4", claim.RoleReviewer)
			putClaim(t, cfg, supervise.Claim{
				Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-4", Role: claim.RoleReviewer,
				Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(t)),
			})
			writePrompt(t, cfg, token)
			rt := newStallingRuntime(t, fake.NewRuntime(), tc.ignoresContext)
			rt.stalling.Store(true)
			o := fakeRuntime(rt, &built{})
			o.stopBudget = time.Second
			cancel, done, logs := runLogging(t, cfg, o)
			select {
			case <-rt.entered:
			case err := <-done:
				t.Fatalf("run returned %v before it relaunched the unfinished launch; log:\n%s", err, logs)
			case <-time.After(30 * time.Second):
				t.Fatalf("the daemon never relaunched the unfinished launch; log:\n%s", logs)
			}
			testwait.Eventually(t, "the daemon to say it started while its relaunch waits in the runtime", func() bool {
				return logLine(logs.String(), "legion daemon started") != ""
			})

			bound := stopHangGuard(o.stopBudget)
			if tc.ignoresContext {
				bound = stopBound(o.stopBudget)
			}
			took, stopLog := stopRun(t, cancel, done, logs, bound)

			t.Logf("stopped in %s while it relaunched %s", took, token)
			namesDeciding(t, logsStopping(t, stopLog), "supervise.RequestSpawn", token)
			if tc.ignoresContext {
				leftDeciding(t, stopLog, "supervise.RequestSpawn", token)
			} else {
				neededNoBudget(t, stopLog)
			}
			if stopped := lastBootStopped(t, cfg); stopped == nil {
				t.Fatalf("the boot was not stamped stopped; the stop logged:\n%s", stopLog)
			}
		})
	}
}

func TestRunStopsInsideAPodGraceWhileItsBootReconcilesOrphans(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := &bootReconcileStall{stallingRuntime: newStallingRuntime(t, fake.NewRuntime(), false), reconciling: make(chan struct{}, 1)}
	o := fakeRuntime(rt, &built{})
	o.stopBudget = time.Second
	cancel, done, logs := runLogging(t, cfg, o)
	select {
	case <-rt.reconciling:
	case err := <-done:
		t.Fatalf("run returned %v before its boot reconciled orphans; log:\n%s", err, logs)
	case <-time.After(30 * time.Second):
		t.Fatalf("the boot never reconciled orphans; log:\n%s", logs)
	}

	took, stopLog := stopRun(t, cancel, done, logs, stopHangGuard(o.stopBudget))

	t.Logf("stopped in %s while its boot reconciled orphans", took)
	logsStopping(t, stopLog)
	neverStarted(t, stopLog)
	neededNoBudget(t, stopLog)
	if stopped := lastBootStopped(t, cfg); stopped == nil {
		t.Fatalf("the boot was not stamped stopped; the stop logged:\n%s", stopLog)
	}
}

func quietStop(t *testing.T, stopLog string) {
	t.Helper()
	for _, line := range strings.Split(stopLog, "\n") {
		if strings.Contains(line, `"level":"ERROR"`) || strings.Contains(line, `"level":"WARN"`) {
			t.Errorf("the stop logged: %s", line)
		}
	}
}

func drainListener(t *testing.T, cfg *config.Config, holdRead bool) *listenerRecorder {
	t.Helper()
	envoy := &listenerRecorder{
		held:    storedRegistration{clientInstanceID: "inst_suspended", lastSeen: time.Now().Add(-time.Second)},
		settled: make(chan struct{}),
	}
	if holdRead {
		envoy.heldRead, envoy.arrived = make(chan struct{}), make(chan struct{})
	}
	cfg.EnvoyURL = envoy.server(t).URL
	return envoy
}

func emptyListener(t *testing.T, cfg *config.Config) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"no live session"}`)
	}))
	t.Cleanup(server.Close)
	cfg.EnvoyURL = server.URL
}

func stoppedSessionOf(t *testing.T, envoy *listenerRecorder, token claim.Token, stopLog string) {
	t.Helper()
	select {
	case <-envoy.settled:
	default:
		t.Errorf("run returned before the listener answered a delete of %s's session; the stop logged:\n%s", token, stopLog)
		return
	}
	recorded := envoy.snapshot()
	if want := "/v1/sessions/ses_" + string(token); recorded.delete.path != want || !recorded.entryRemoved {
		t.Errorf("the listener was asked to delete %s and removed the registration: %t; want %s removed",
			recorded.delete.path, recorded.entryRemoved, want)
	}
}

func bootSwept(t *testing.T, logs *syncBuffer) {
	t.Helper()
	testwait.Eventually(t, "the liveness sweep's first verdict", func() bool {
		return strings.Contains(logs.String(), `"msg":"`+controllerNotRegistered)
	})
}

func storedClaim(t *testing.T, cfg config.Config, token claim.Token) supervise.Claim {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	defer st.Close()
	c, found, err := st.ReadClaim(ctx, token)
	if err != nil {
		t.Fatalf("read claim %s: %v", token, err)
	}
	if !found {
		t.Fatalf("the store holds no claim %s", token)
	}
	return c
}

func operatorRequest(d *daemon, method, path string, body []byte) <-chan int {
	answered := make(chan int, 1)
	replies, cancel := replyContext(d.t)
	d.t.Cleanup(cancel)
	go func() {
		defer cancel()
		req, err := http.NewRequestWithContext(replies, method, d.base+path, bytes.NewReader(body))
		if err != nil {
			answered <- -1
			return
		}
		req.Header.Set("Authorization", "Bearer "+testOperatorToken)
		resp, err := d.client.Do(req)
		if err != nil {
			answered <- -1
			return
		}
		resp.Body.Close()
		answered <- resp.StatusCode
	}()
	return answered
}

func TestRunEndsAnOperatorSpawnInFlightWithTheDrainAndNamesIt(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	rt := newStallingRuntime(t, fake.NewRuntime(), false)
	logs := &syncBuffer{}
	o := fakeRuntime(rt, &built{})
	o.stopBudget = 3 * time.Second
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	rt.stalling.Store(true)
	body, err := json.Marshal(api.SpawnRequest{Tree: "LEGION-9", Issue: "LEGION-9", Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."})
	if err != nil {
		t.Fatal(err)
	}
	answered := operatorRequest(d, http.MethodPost, "/legion/v1/operator/claims", body)
	var spawning claim.Token
	select {
	case spawning = <-rt.entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("the operator's spawn never reached the runtime; log:\n%s", logs)
	}

	bootSwept(t, logs)
	took, stopLog := stopWithin(t, d, logs, stopHangGuard(o.stopBudget))

	t.Logf("stopped in %s with the operator's spawn of %s waiting in the runtime; it was answered %d", took, spawning,
		testwait.Receive(t, "the operator's spawn to be answered", answered))
	namesDeciding(t, logsStopping(t, stopLog), "supervise.RequestSpawn", spawning)
	neededNoBudget(t, stopLog)
	quietStop(t, stopLog)
	if stopped := lastBootStopped(t, cfg); stopped == nil {
		t.Fatalf("the boot was not stamped stopped; the stop logged:\n%s", stopLog)
	}
}

type exitingRelease struct {
	*fake.Runtime
	stopping chan claim.Token
	exit     chan struct{}
	cut      atomic.Bool
}

func (r *exitingRelease) Release(ctx context.Context, known runtime.Known) error {
	r.stopping <- known.Claim
	select {
	case <-ctx.Done():
		r.cut.Store(true)
		return fmt.Errorf("release %s: %w", known.Claim, ctx.Err())
	case <-r.exit:
	}
	return r.Runtime.Release(ctx, known)
}

func machinesContext(o *overrides) <-chan context.Context {
	machines := make(chan context.Context, 1)
	build := o.runtime
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, tokens appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		machines <- ctx
		return build(ctx, listener, address, tokens, roleApps, repository, st, cached, held)
	}
	return machines
}

func TestRunRecordsAnOperatorStopWhoseProcessExitsWithinTheDrain(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	envoy := drainListener(t, &cfg, false)
	rt := &exitingRelease{Runtime: fake.NewRuntime(), stopping: make(chan claim.Token, 4), exit: make(chan struct{})}
	logs := &syncBuffer{}
	o := fakeRuntime(rt, &built{})
	machines := machinesContext(&o)
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	supervising := testwait.Receive(t, "the runtime's machines context", machines)
	d.spawn(api.SpawnRequest{Tree: "LEGION-9", Issue: "LEGION-9", Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."})
	token := d.spawn(api.SpawnRequest{Tree: "LEGION-9", Issue: "LEGION-11", Role: claim.RoleImplementer, OldPrompt: "Reply ready and wait."})
	readyClaim(t, d, rt.Runtime, token)
	answered := operatorRequest(d, http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/stop", nil)
	select {
	case <-rt.stopping:
	case <-time.After(10 * time.Second):
		t.Fatalf("the operator's stop never reached the runtime; log:\n%s", logs)
	}

	bootSwept(t, logs)
	d.stopped.Store(true)
	d.transport.CloseIdleConnections()
	mark := len(logs.String())
	d.cancel()
	testwait.Eventually(t, "the daemon to say it is stopping", func() bool {
		return strings.Contains(logs.String()[mark:], `"msg":"legion daemon stopping"`)
	})
	testwait.Receive(t, "the halt to end the machines' context", supervising.Done())
	if testwait.Holds(100*time.Millisecond, testwait.Poll, func() bool { return rt.cut.Load() || len(answered) != 0 || len(d.done) != 0 }) {
		t.Errorf("before the process exited, the drain cut the operator's stop off (%t), answered it (%t) or ended the run (%t), want it to wait; it logged:\n%s",
			rt.cut.Load(), len(answered) != 0, len(d.done) != 0, logs.String()[mark:])
	}
	close(rt.exit)
	select {
	case err := <-d.done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(stopHangGuard(stopBudget)):
		t.Fatalf("run had not returned %s after its context was cancelled; it logged:\n%s", stopHangGuard(stopBudget), logs.String()[mark:])
	}
	stopLog := logs.String()[mark:]

	if status := testwait.Receive(t, "the operator's stop to be answered", answered); status != http.StatusOK {
		t.Errorf("the operator's stop was answered %d, want 200; the stop logged:\n%s", status, stopLog)
	}
	if c := storedClaim(t, cfg, token); c.State != supervise.StateQueued || c.Locator != nil {
		t.Errorf("the store holds %s with locator %+v, want retired with none; the stop logged:\n%s", c.State, c.Locator, stopLog)
	}
	neededNoBudget(t, stopLog)
	quietStop(t, stopLog)
	stoppedSessionOf(t, envoy, token, stopLog)
}

func TestRunWaitsForTheCleanStopOfASuspensionDecidedBeforeTheHalt(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	envoy := drainListener(t, &cfg, true)
	rt := fake.NewRuntime()
	o := fakeRuntime(rt, &built{})
	machines := make(chan context.Context, 1)
	build := o.runtime
	o.runtime = func(ctx context.Context, listener *stream.Listener, address string, tokens appauth.Source, roleApps appauth.RoleApps,
		repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store, cached func() []ghrepo.Repository,
		held func() bool) (runtime.Runtime, error) {
		machines <- ctx
		return build(ctx, listener, address, tokens, roleApps, repository, st, cached, held)
	}
	logs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	supervising := <-machines
	token := d.spawn(api.SpawnRequest{Tree: "LEGION-9", Issue: "LEGION-9", Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."})
	readyClaim(t, d, rt, token)

	asked := time.Now()
	if status, body := d.request(http.MethodPost, "/legion/v1/operator/claims/"+string(token)+"/retry", api.RetryRequest{FreshSession: true}, true); status/100 != 2 {
		t.Fatalf("the operator's fresh session = %d; body %s", status, body)
	}
	suspended := time.Now()
	select {
	case <-envoy.arrived:
	case <-time.After(10 * time.Second):
		t.Fatalf("the suspension's clean stop of the session never reached the listener; log:\n%s", logs)
	}

	d.stopped.Store(true)
	d.transport.CloseIdleConnections()
	mark := len(logs.String())
	d.cancel()
	select {
	case <-supervising.Done():
	case <-time.After(10 * time.Second):
		t.Fatalf("the halt never ended the machines' context; log:\n%s", logs.String()[mark:])
	}
	returnedEarly := false
	select {
	case err := <-d.done:
		returnedEarly = true
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(500 * time.Millisecond):
	}
	close(envoy.heldRead)
	if !returnedEarly {
		select {
		case err := <-d.done:
			if err != nil {
				t.Fatalf("run: %v", err)
			}
		case <-time.After(stopHangGuard(stopBudget)):
			t.Fatalf("run had not returned %s after its context was cancelled; it logged:\n%s", stopHangGuard(stopBudget), logs.String()[mark:])
		}
	}
	stopLog := logs.String()[mark:]
	if returnedEarly {
		t.Fatalf("run returned while the listener still held the read of %s's clean stop: the stop was cut short at the halt or not waited for; the stop logged:\n%s",
			token, stopLog)
	}
	recorded := envoy.snapshot()
	if recorded.delete.requests != 1 {
		t.Fatalf("the listener was asked %d deletes of %s's session, want one; the stop logged:\n%s", recorded.delete.requests, token, stopLog)
	}
	conditions := recorded.deleteConditions(t)
	if got := conditions.Get("client_instance_id"); got != "inst_suspended" {
		t.Errorf("the delete named client instance %q, want the one the registry answered, inst_suspended", got)
	}
	if moment, err := strconv.ParseInt(conditions.Get("if_not_registered_after"), 10, 64); err != nil ||
		moment < asked.UnixMilli() || moment > suspended.UnixMilli() {
		t.Errorf("the delete named the moment %q, want the moment the suspension's stop returned, between %d and %d",
			conditions.Get("if_not_registered_after"), asked.UnixMilli(), suspended.UnixMilli())
	}
	stoppedSessionOf(t, envoy, token, stopLog)
}

func runShim(t *testing.T, address, bootToken, say string) *syncBuffer {
	t.Helper()
	network, path, err := workershim.ParseAddress(address)
	if err != nil {
		t.Fatalf("parse the worker stream address %s: %v", address, err)
	}
	log := &syncBuffer{}
	ctx, cancel := context.WithCancel(context.Background())
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		_, _ = workershim.Run(ctx, workershim.Config{
			Network: network, Address: path, BootToken: bootToken,
			Argv: []string{"/bin/sh", "-c", `while [ ! -e "$LEGION_TEST_SAY" ]; do sleep 0.02; done
printf '{"type":"agent_start"}\n'
exec sleep 600`},
			Env: append(os.Environ(), "LEGION_TEST_SAY="+say),
			Log: log,
		})
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the worker shim to return after its cancel", ended)
	})
	return log
}

func awaitLog(t *testing.T, log *syncBuffer, want string, bound time.Duration, why string) {
	t.Helper()
	if !testwait.Holds(bound, testwait.Poll, func() bool { return strings.Contains(log.String(), want) }) {
		t.Fatalf("%s: no %q within %s; the log holds:\n%s", why, want, bound, log)
	}
}

func TestAFrameAShimWritesDuringTheDrainWaitsInItsBacklogForTheNextDaemon(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	emptyListener(t, &cfg)
	rt := &exitingRelease{Runtime: fake.NewRuntime(), stopping: make(chan claim.Token, 4), exit: make(chan struct{})}
	rec := &built{}
	logs := &syncBuffer{}
	d := startDaemonLogging(t, cfg, fakeRuntime(rt, rec), slog.New(slog.NewJSONHandler(logs, nil)))
	d.spawn(api.SpawnRequest{Tree: "LEGION-9", Issue: "LEGION-9", Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."})
	stopped := d.spawn(api.SpawnRequest{Tree: "LEGION-9", Issue: "LEGION-11", Role: claim.RoleImplementer, OldPrompt: "Reply ready and wait."})
	readyClaim(t, d, rt.Runtime, stopped)
	decided := dialShim(t, rec.address, lastLaunch(t, rt.Runtime, stopped).BootToken)
	other := d.spawn(api.SpawnRequest{Tree: "LEGION-10", Issue: "LEGION-10", Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."})
	otherToken := lastLaunch(t, rt.Runtime, other).BootToken
	say := filepath.Join(t.TempDir(), "say")
	shimLog := runShim(t, rec.address, otherToken, say)
	awaitLog(t, shimLog, "[worker-shim] spawned", 10*time.Second, "the shim never spawned its agent")
	testwait.Eventually(t, "the other claim's shim to connect", func() bool {
		return claimHeldIn(d.claim(other), supervise.StateShimConnected, d.stored(other))
	})
	answered := operatorRequest(d, http.MethodPost, "/legion/v1/operator/claims/"+string(stopped)+"/stop", nil)
	select {
	case <-rt.stopping:
	case <-time.After(10 * time.Second):
		t.Fatalf("the operator's stop never reached the runtime; log:\n%s", logs)
	}

	bootSwept(t, logs)
	d.stopped.Store(true)
	d.transport.CloseIdleConnections()
	mark := len(logs.String())
	d.cancel()
	testwait.Eventually(t, "the daemon to say it is stopping", func() bool {
		return strings.Contains(logs.String()[mark:], `"msg":"legion daemon stopping"`)
	})
	awaitLog(t, shimLog, "closed (", drainOf(stopBudget)/2, "the daemon kept the connection of a claim no route is deciding open through the drain")
	if err := decided.conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	if _, err := decided.lines.ReadBytes('\n'); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("the connection of the claim a route is stopping ended in the drain (%v); its shutdown frame goes over it", err)
	}
	if err := os.WriteFile(say, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	awaitLog(t, shimLog, "\nagent_start\n", 5*time.Second, "the agent's frame never reached the shim")
	close(rt.exit)
	select {
	case err := <-d.done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(stopBound(stopBudget)):
		t.Fatalf("run had not returned %s after its context was cancelled; it logged:\n%s", stopBound(stopBudget), logs.String()[mark:])
	}
	if status := testwait.Receive(t, "the operator's stop to be answered", answered); status != http.StatusOK {
		t.Errorf("the operator's stop was answered %d, want 200", status)
	}
	quietStop(t, logs.String()[mark:])

	next, err := net.Listen("unix", strings.TrimPrefix(rec.address, "unix://"))
	if err != nil {
		t.Fatalf("listen where the next daemon would: %v", err)
	}
	t.Cleanup(func() { next.Close() })
	accepted := make(chan net.Conn, 1)
	go func() {
		if conn, err := next.Accept(); err == nil {
			accepted <- conn
		}
	}()
	var conn net.Conn
	select {
	case conn = <-accepted:
	case <-time.After(15 * time.Second):
		t.Fatalf("the shim never redialled the next daemon; its log:\n%s", shimLog)
	}
	t.Cleanup(func() { conn.Close() })
	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewReader(conn)
	line, err := lines.ReadBytes('\n')
	if err != nil {
		t.Fatalf("read the shim's hello: %v", err)
	}
	if frame, err := shimwire.Decode(line); err != nil || frame.(shimwire.Hello2).BootToken != otherToken {
		t.Fatalf("the shim said %q to the next daemon, want its hello", line)
	}
	if err := shimwire.NewWriter(conn).WriteFrame(shimwire.HelloAck{}); err != nil {
		t.Fatal(err)
	}
	line, err = lines.ReadBytes('\n')
	if err != nil {
		t.Fatalf("the shim sent the next daemon nothing after its ack (%v): the frame its agent wrote in the drain was not kept; its log:\n%s", err, shimLog)
	}
	if frame, err := shimwire.Decode(line); err != nil || frame.FrameType() != shimwire.TypeAgentStart {
		t.Fatalf("the shim's first frame to the next daemon is %q, want the agent_start its agent wrote in the drain", line)
	}
}

type closingRelease struct {
	*fake.Runtime
	rec     *built
	root    claim.Token
	entered chan struct{}
	exit    chan struct{}
	cut     atomic.Bool
	mu      sync.Mutex
	hadConn map[claim.Token]bool
}

func (r *closingRelease) Release(ctx context.Context, k runtime.Known) error {
	switch {
	case k.Locator == nil:
	case k.Claim == r.root:
		r.entered <- struct{}{}
		select {
		case <-ctx.Done():
			r.cut.Store(true)
			return fmt.Errorf("release %s: %w", k.Claim, ctx.Err())
		case <-r.exit:
		}
	default:
		r.rec.mu.Lock()
		conns := r.rec.conns
		r.rec.mu.Unlock()
		_, ok := conns.Conn(k.Claim)
		r.mu.Lock()
		r.hadConn[k.Claim] = ok
		r.mu.Unlock()
	}
	return r.Runtime.Release(ctx, k)
}

func TestAnOperatorsTreeCloseInFlightAtTheStopStopsTheTreesClaimsOverTheirConnections(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	emptyListener(t, &cfg)
	project, _ := claim.ProjectToken(cfg.Project)
	root, _ := claim.NewToken(project, "LEGION-9", claim.RoleArchitect)
	rec := &built{}
	rt := &closingRelease{Runtime: fake.NewRuntime(), rec: rec, root: root, entered: make(chan struct{}, 1), exit: make(chan struct{}),
		hadConn: map[claim.Token]bool{}}
	logs := &syncBuffer{}
	o := fakeRuntime(rt, rec)
	machines := machinesContext(&o)
	d := startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(logs, nil)))
	supervising := testwait.Receive(t, "the runtime's machines context", machines)
	d.spawn(api.SpawnRequest{Tree: "LEGION-9", Issue: "LEGION-9", Role: claim.RoleArchitect, OldPrompt: "Reply ready and wait."})
	worker := d.spawn(api.SpawnRequest{Tree: "LEGION-9", Issue: "LEGION-10", Role: claim.RoleImplementer, OldPrompt: "Reply ready and wait."})
	for _, token := range []claim.Token{root, worker} {
		readyClaim(t, d, rt.Runtime, token)
		dialShim(t, rec.address, lastLaunch(t, rt.Runtime, token).BootToken)
	}
	answered := operatorRequest(d, http.MethodPost, "/legion/v1/operator/claims/"+string(root)+"/close", nil)
	select {
	case <-rt.entered:
	case <-time.After(10 * time.Second):
		t.Fatalf("the root's release never reached the runtime; log:\n%s", logs)
	}

	bootSwept(t, logs)
	d.stopped.Store(true)
	d.transport.CloseIdleConnections()
	mark := len(logs.String())
	d.cancel()
	testwait.Eventually(t, "the daemon to say it is stopping", func() bool {
		return strings.Contains(logs.String()[mark:], `"msg":"legion daemon stopping"`)
	})
	testwait.Receive(t, "the halt to end the machines' context", supervising.Done())
	if testwait.Holds(100*time.Millisecond, testwait.Poll, func() bool {
		return rt.cut.Load() || !rec.connected(worker) || len(answered) != 0 || len(d.done) != 0
	}) {
		t.Errorf("before the root's process exited, the drain cut the operator's close off (%t), left the worker connected (%t), answered the close (%t) or ended the run (%t), want it to wait with the worker connected; it logged:\n%s",
			rt.cut.Load(), rec.connected(worker), len(answered) != 0, len(d.done) != 0, logs.String()[mark:])
	}
	close(rt.exit)
	select {
	case err := <-d.done:
		if err != nil {
			t.Fatalf("run: %v", err)
		}
	case <-time.After(stopBound(stopBudget)):
		t.Fatalf("run had not returned %s after its context was cancelled; it logged:\n%s", stopBound(stopBudget), logs.String()[mark:])
	}
	stopLog := logs.String()[mark:]

	if status := testwait.Receive(t, "the operator's close to be answered", answered); status != http.StatusOK {
		t.Errorf("the operator's close was answered %d, want 200; the stop logged:\n%s", status, stopLog)
	}
	rt.mu.Lock()
	had, stopped := rt.hadConn[worker]
	rt.mu.Unlock()
	if !stopped {
		t.Fatalf("the worker's stop never reached the runtime; the stop logged:\n%s", stopLog)
	}
	if !had {
		t.Errorf("the worker's stop reached the runtime with no worker stream connection, which under tmux kill-panes its agent without its shutdown frame")
	}
	if c := storedClaim(t, cfg, worker); c.State != supervise.StateQueued {
		t.Errorf("the worker is stored %s, want retired", c.State)
	}
	quietStop(t, stopLog)
}

type bootTokenRead struct {
	hash      []byte
	committed chan struct{}
	once      sync.Once
	mu        sync.Mutex
	reading   map[*pgx.Conn]context.Context
}

type bootTokenStatement struct{}

func (r *bootTokenRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	matching := strings.Contains(data.SQL, "boot_token_hash") && slices.ContainsFunc(data.Args, func(arg any) bool {
		hash, ok := arg.([]byte)
		return ok && bytes.Equal(hash, r.hash)
	})
	return context.WithValue(ctx, bootTokenStatement{}, matching)
}

func (r *bootTokenRead) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if data.Err != nil || ctx.Err() != nil {
		delete(r.reading, conn)
		return
	}
	switch data.CommandTag.String() {
	case "BEGIN", "ROLLBACK":
		delete(r.reading, conn)
	case "COMMIT":
		lookup := r.reading[conn]
		delete(r.reading, conn)
		if lookup != nil && lookup.Err() == nil {
			r.once.Do(func() { close(r.committed) })
		}
	default:
		matching, _ := ctx.Value(bootTokenStatement{}).(bool)
		if matching && data.CommandTag.Select() && data.CommandTag.RowsAffected() == 1 && conn.PgConn().TxStatus() == 'T' {
			if r.reading == nil {
				r.reading = make(map[*pgx.Conn]context.Context)
			}
			r.reading[conn] = ctx
		}
	}
}

func TestBootTokenReadRequiresTheSuccessfulLookupsOwnCommit(t *testing.T) {
	t.Parallel()
	dsn := testpg.Clone(t, "legion_boot_token_read_test")
	for _, outcome := range []string{"commit", "rollback", "query_error", "cancel_before_commit", "no_rows", "aborted_commit", "other_token"} {
		t.Run(outcome, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			hash := supervise.HashBootToken("held-hello")
			read := &bootTokenRead{hash: hash, committed: make(chan struct{})}
			parsed, err := pgxpool.ParseConfig(dsn)
			if err != nil {
				t.Fatal(err)
			}
			cfg := parsed.ConnConfig.Copy()
			cfg.Tracer = read
			conn, err := pgx.ConnectConfig(ctx, cfg)
			if err != nil {
				t.Fatalf("open the hello lookup's connection: %v", err)
			}
			defer conn.Close(context.Background())
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			lookup, cancel := context.WithCancel(ctx)
			defer cancel()
			query := "select $1::bytea as boot_token_hash"
			if outcome == "query_error" {
				query += ", 1 / 0"
			}
			if outcome == "no_rows" {
				query += " where false"
			}
			queryHash := hash
			if outcome == "other_token" {
				queryHash = supervise.HashBootToken("another-hello")
			}
			var got []byte
			err = tx.QueryRow(lookup, query, queryHash).Scan(&got)
			switch outcome {
			case "query_error":
				if err == nil {
					t.Fatal("the failed lookup returned no error")
				}
			case "no_rows":
				if !errors.Is(err, pgx.ErrNoRows) {
					t.Fatalf("the missing token's lookup = %v, want pgx.ErrNoRows", err)
				}
			default:
				if err != nil {
					t.Fatalf("read the hello's token: %v", err)
				}
			}
			select {
			case <-read.committed:
				t.Fatal("the lookup was reported committed before its transaction ended")
			default:
			}
			switch outcome {
			case "rollback", "query_error":
				err = tx.Rollback(ctx)
			case "cancel_before_commit":
				cancel()
				err = tx.Commit(ctx)
			case "aborted_commit":
				if _, err := tx.Exec(ctx, "select 1 / 0"); err == nil {
					t.Fatal("the transaction's failed query returned no error")
				}
				if err := tx.Commit(ctx); !errors.Is(err, pgx.ErrTxCommitRollback) {
					t.Fatalf("commit the aborted lookup = %v, want pgx.ErrTxCommitRollback", err)
				}
			default:
				err = tx.Commit(ctx)
			}
			if err != nil {
				t.Fatalf("end the hello's lookup transaction: %v", err)
			}
			select {
			case <-read.committed:
				if outcome != "commit" {
					t.Fatalf("%s reported the hello lookup committed", outcome)
				}
			default:
				if outcome == "commit" {
					t.Fatal("the successful hello lookup's own commit was not reported")
				}
			}
			unrelated, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := unrelated.Exec(ctx, "select 1"); err != nil {
				t.Fatal(err)
			}
			if err := unrelated.Commit(ctx); err != nil {
				t.Fatalf("commit the unrelated transaction on the same connection: %v", err)
			}
			select {
			case <-read.committed:
				if outcome != "commit" {
					t.Fatalf("%s followed by an unrelated commit reported the hello lookup committed", outcome)
				}
			default:
				if outcome == "commit" {
					t.Fatal("the successful hello lookup's own commit was not reported")
				}
			}
		})
	}
}

func TestAHelloTheBootHoldsWhenTheStopComesClosesUnrefused(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	project, _ := claim.ProjectToken(cfg.Project)
	token, _ := claim.NewToken(project, "LEGION-3", claim.RolePlanner)
	bootToken := "held-" + randomSuffix(t)
	putClaim(t, cfg, supervise.Claim{
		Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-3", Role: claim.RolePlanner,
		State: supervise.StateQueued, BootTokenHash: supervise.HashBootToken(bootToken),
	})
	writePrompt(t, cfg, token)
	rt := &bootReconcileStall{stallingRuntime: newStallingRuntime(t, fake.NewRuntime(), false), reconciling: make(chan struct{}, 1)}
	rec := &built{}
	o := fakeRuntime(rt, rec)
	o.stopBudget = time.Second
	read := &bootTokenRead{hash: supervise.HashBootToken(bootToken), committed: make(chan struct{})}
	o.storeTracer = read
	cancel, done, logs := runLogging(t, cfg, o)
	select {
	case <-rt.reconciling:
	case err := <-done:
		t.Fatalf("run returned %v before its boot reconciled orphans; log:\n%s", err, logs)
	case <-time.After(30 * time.Second):
		t.Fatalf("the boot never reconciled orphans; log:\n%s", logs)
	}
	rec.mu.Lock()
	address := rec.address
	rec.mu.Unlock()
	conn, err := net.Dial("unix", strings.TrimPrefix(address, "unix://"))
	if err != nil {
		t.Fatalf("dial the worker stream: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := shimwire.NewWriter(conn).WriteFrame(shimwire.Hello2{BootToken: bootToken}); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the resolver's first read of the hello's boot token to commit", read.committed)
	if err := conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond)); err != nil {
		t.Fatal(err)
	}
	var early [1]byte
	if n, err := conn.Read(early[:]); n != 0 || !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Fatalf("the boot answered or closed the held hello before the stop: %q, %v", early[:n], err)
	}

	_, stopLog := stopRun(t, cancel, done, logs, stopBound(o.stopBudget))

	if err := conn.SetReadDeadline(time.Now().Add(5 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(conn).ReadBytes('\n'); err == nil {
		t.Errorf("the stopping daemon answered the held hello with %q, want the connection closed unanswered", line)
	}
	quietStop(t, stopLog)
}
