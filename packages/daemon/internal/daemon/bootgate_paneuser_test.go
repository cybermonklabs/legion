package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/paneuser/paneusertest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// disabledPluginRefusal is what the boot gate answers where the Oh My Pi profile a pane loads
// disables pi-legion (pluginLane.notLoaded), which the boot rows hand the boot as the gate's
// answer.
const disabledPluginRefusal = "pi-legion 1.57.0 is installed but not loaded by omp (disabled or unregistered): run OMP_PROFILE=gate omp plugin list"

// A pane cannot stop a boot through the boot gate. Under a pane user the gate reads that user's
// Oh My Pi profile, which every pane loads and can write, so a profile that disables pi-legion
// makes the gate refuse: the boot logs one warning that gives the gate's reason, and goes on to
// serve.
func TestABootUnderAPaneUserGoesOnWhereItsGateRefuses(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.gate = func(context.Context) error { return errors.New(disabledPluginRefusal) }
	cfg, o.paneUser = standInPaneUser(cfg, account, &paneUserSwitch{})
	var logged syncBuffer

	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logged, nil)))

	lines := loggedLines(t, logged.String(), disabledPluginRefusal)
	if len(lines) != 1 {
		t.Fatalf("the boot logged the gate's refusal in %d lines, want one; the log reads:\n%s", len(lines), logged.String())
	}
	if lines[0]["level"] != slog.LevelWarn.String() || lines[0]["error"] != disabledPluginRefusal {
		t.Errorf("the boot's line of the gate's refusal is %v, want a warning whose error is the gate's reason %q", lines[0], disabledPluginRefusal)
	}
}

// With no pane user the boot gate reads the daemon's own Oh My Pi profile, and the same refusal
// still stops the boot, as it always has.
func TestABootWithNoPaneUserStopsWhereItsGateRefuses(t *testing.T) {
	t.Parallel()
	cfg := testConfig(t)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.gate = func(context.Context) error { return errors.New(disabledPluginRefusal) }

	err := run(context.Background(), cfg, quietLogger(), bootEnviron(cfg, o))

	if err == nil || err.Error() != disabledPluginRefusal {
		t.Fatalf("the boot with no pane user answered %v, want the gate's refusal %q", err, disabledPluginRefusal)
	}
}

// Under a pane user each launch runs the boot gate again as that user before its pane starts, the
// gate the boot built (prepare) through the helper of the gate op, which builds it again from the
// request and runs it (theHelpersWork, VerifyBootGate), over the pane user's own Oh My Pi profile.
// The boot's own run logs the gate's refusal as one warning and goes on. While that profile does
// not load pi-legion, a launch fails with the reason the boot's gate gave; a launch makes one
// attempt and waits out no transient failure; and once the profile loads the plugins again the
// next launch passes, with no restart and nothing of the boot's answer kept. With no pane user the
// boot builds no such gate, since the gate's refusal stops that boot.
func TestALaunchUnderAPaneUserRunsTheBootGateAgainBeforeItsPaneStarts(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process.
	t.Setenv("LEGION_TEST_PG_DSN", "postgres://legion@127.0.0.1:1/legion?sslmode=disable&connect_timeout=1")
	t.Setenv("OMP_PROFILE", "gate")
	// One step for each run of the load probe, in order: the boot's gate, then three launches.
	f := newFakeOmp(t, "no", "no", "yes-then-die", "yes-resolved")
	getenv := func(name string) string {
		if name == "LEGION_OMP_PATH" {
			return f.path
		}
		return os.Getenv(name)
	}
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
	linkPlugins(t, account.Home, `{"daemonApiVersion":`+strconv.Itoa(api.DaemonAPIVersion())+`}`)
	helper := &theHelpersWork{t: t}
	cfg, panes := standInPaneUser(testConfig(t), account, helper)
	o := bootEnviron(cfg, overrides{getenv: getenv})
	o.paneUser = panes
	var logged syncBuffer
	p, err := prepare(cfg, slog.New(slog.NewJSONHandler(&logged, nil)), o)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	ctx := context.Background()

	if err := p.gate(ctx); err != nil {
		t.Fatalf("the boot's gate under a pane user answered %v, want nil: the boot goes on past its refusal", err)
	}
	refused := loggedLines(t, logged.String(), "the boot gate as the pane user refused")
	if len(refused) != 1 {
		t.Fatalf("the boot logged its gate's refusal in %d lines, want one; the log reads:\n%s", len(refused), logged.String())
	}
	booted, _ := refused[0]["error"].(string)
	if !strings.Contains(booted, "is installed but not loaded by omp") {
		t.Fatalf("the boot's gate over a profile that does not load pi-legion logged %q, want its not-loaded refusal", booted)
	}
	if p.launchGate == nil {
		t.Fatal("a boot under a pane user built no gate for its launches")
	}
	if err := p.launchGate(ctx); err == nil || !strings.Contains(err.Error(), booted) {
		t.Fatalf("a launch while the profile does not load pi-legion = %v, want it refused with the boot gate's reason %q", err, booted)
	}
	if err := p.launchGate(ctx); err == nil {
		t.Fatal("a launch whose one attempt Oh My Pi died in passed, want it refused: a launch waits out no transient failure")
	}
	if n := f.attempts(t); n != 3 {
		t.Fatalf("Oh My Pi made %d load attempts for the boot and two launches, want one each", n)
	}
	if err := p.launchGate(ctx); err != nil {
		t.Fatalf("a launch once the profile loads the plugins again = %v, want it to pass", err)
	}
	if n := f.attempts(t); n != 4 {
		t.Errorf("Oh My Pi made %d load attempts for the boot and three launches, want one each", n)
	}
	want := append(slices.Repeat([]string{paneuser.OpGate}, 4), paneuser.OpRun)
	if took := helper.took(); !slices.Equal(took, want) {
		t.Errorf("the daemon sent %q, want %q: the gate op for the boot and each launch, then the successful launch's session-flag help read", took, want)
	}

	plain := testConfig(t)
	bare, err := prepare(plain, quietLogger(), bootEnviron(plain, overrides{getenv: getenv}))
	if err != nil {
		t.Fatalf("prepare with no pane user: %v", err)
	}
	if bare.gate == nil || bare.launchGate != nil {
		t.Errorf("a boot with no pane user built gate %t and launch gate %t, want the boot gate alone", bare.gate != nil, bare.launchGate != nil)
	}
}

// A launch's own run of the gate waits on the pane user's helper only to a bound of its own, sized
// from the one attempt it makes (launchProbeBound: the probe's budget and launchProbeSpare), and
// not to the gate op's hour, which only a probe budget of 59 minutes or more reaches: a launch
// whose helper the pane user stopped, or whose helper writes a line with no end, fails at that
// bound, naming the gate op and the bound, and its helper is gone.
func TestALaunchsRunOfTheGateEndsAtItsOwnBound(t *testing.T) {
	// Not parallel: it shortens the stop a helper is given and the launch's spare
	// (paneusertest.Bound, launchProbeSpare), which are variables of the whole test binary. Its two
	// rows run beside each other under the same bounds.
	// The gate op keeps its own hour, which no row reaches: the launch's bound ends the act.
	paneusertest.Bound(t, paneuser.OpGate, time.Hour)
	spare := launchProbeSpare
	launchProbeSpare = paneusertest.RowBound / 2
	t.Cleanup(func() { launchProbeSpare = spare })
	for _, helper := range []struct{ name, body string }{
		{"a helper that stopped itself", paneusertest.Stops()},
		{"a helper that writes an endless line", paneusertest.WritesAnEndlessLine()},
	} {
		t.Run(helper.name, func(t *testing.T) {
			t.Parallel()
			account := boundRowAccount(t)
			stood := paneusertest.StandIn(t, account, helper.body)
			pane, err := paneuser.NewDeployment(account, stood.Switch, "")
			if err != nil {
				t.Fatal(err)
			}
			gate := pluginGate{
				env: map[string]string{"PATH": "/usr/bin:/bin"}, workDir: t.TempDir(), invocation: "omp", contract: 1,
				timeout: paneusertest.RowBound / 2, retry: bootprobe.Daemon, log: quietLogger(), pane: pane,
			}
			bound := gate.launchProbeBound()
			// A run that waits on the helper past its own bound waits the gate op's hour, past the
			// end of Ended's wait (testwait.DefaultSpan, or the test binary's deadline less its
			// margin when that is sooner), which catches it.
			err = paneusertest.Ended(t, paneuser.OpGate, func() error { return gate.verifyBeforeLaunch(context.Background()) })

			var ended *paneuser.BoundError
			switch {
			case !errors.As(err, &ended) || ended.Op != paneuser.OpGate || ended.Bound != bound:
				t.Fatalf("the launch's run of the gate answered %v, want the end of its own bound of %s", err, bound)
			case !strings.Contains(err.Error(), paneuser.OpGate) || !strings.Contains(err.Error(), bound.String()):
				t.Fatalf("the launch's run of the gate answered %q, which does not name both the gate op and its bound of %s", err, bound)
			}
			stood.Gone(t)
		})
	}
}

// Under a pane user the boot's own run of the gate waits on that user's helper no longer than a
// launch's run does: it makes the one attempt of the load probe a launch makes, under the same
// bound (launchProbeBound), and not the boot's retries of a transient failure under the gate op's
// hour. So a boot whose gate helper the pane user stopped has its gate end at that bound, logs
// that end as the gate's one warning, naming the gate op and the bound, and serves. The row reads
// the gate as the boot runs it: the daemon it boots runs the gate prepare built, once, before it
// serves.
func TestABootUnderAPaneUserEndsItsGateAtTheOneAttemptsBound(t *testing.T) {
	// Not parallel: it shortens the stop a helper is given and the launch's spare (paneusertest.Bound, launchProbeSpare), which are variables of the whole test binary.
	// The gate op keeps its own hour, which the row does not reach: the one attempt's bound ends the act.
	paneusertest.Bound(t, paneuser.OpGate, time.Hour)
	spare := launchProbeSpare
	launchProbeSpare = paneusertest.RowBound / 2
	t.Cleanup(func() { launchProbeSpare = spare })
	f := newFakeOmp(t, "yes")
	getenv := func(name string) string {
		if name == "LEGION_OMP_PATH" {
			return f.path
		}
		return os.Getenv(name)
	}
	account := boundRowAccount(t)
	stood := paneusertest.StandIn(t, account, paneusertest.Stops())
	cfg := testConfig(t)
	cfg.SlowCommandTimeout = paneusertest.RowBound / 2
	cfg, panes := standInPaneUser(cfg, account, stood.Switch)
	o := bootEnviron(cfg, overrides{getenv: getenv})
	o.paneUser = panes
	var logged syncBuffer
	p, err := prepare(cfg, slog.New(slog.NewJSONHandler(&logged, nil)), o)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	bound := pluginGate{timeout: cfg.SlowCommandTimeout}.launchProbeBound()

	// The gate as the boot runs it, whose answer the row reads once the daemon serves: what the
	// gate answered, or, where it had not answered by half the test binary's remaining time, that
	// wait, which the boot is handed as the gate's refusal and goes on past. Half, so the daemon
	// still has time to serve and the row names the gate, not the daemon's start, which waits to
	// the deadline itself. A gate that waits on the helper past the one attempt's bound waits the
	// gate op's hour.
	giveUp := time.Now().Add(testwait.Remaining(t) / 2)
	gated := make(chan error, 1)
	booted := fakeRuntime(fake.NewRuntime(), &built{})
	booted.gate = func(ctx context.Context) error {
		ran := make(chan error, 1)
		go func() { ran <- p.gate(ctx) }()
		var err error
		select {
		case err = <-ran:
		case <-time.After(time.Until(giveUp)):
			err = fmt.Errorf("it had not answered by %s, half the test binary's remaining time: it waits on a helper of the pane user's past the bound of the one attempt it makes, %s",
				giveUp.UTC().Format(time.RFC3339), bound)
		}
		gated <- err
		return err
	}
	_, booted.paneUser = standInPaneUser(cfg, account, &paneUserSwitch{})
	startDaemon(t, cfg, booted)

	select {
	case err = <-gated:
	default:
		t.Fatal("the daemon served without running the boot's gate")
	}
	if err != nil {
		t.Fatalf("the boot's gate under a pane user answered %v, want nil: the boot goes on past the end of its one attempt", err)
	}
	stood.Gone(t)
	lines := loggedLines(t, logged.String(), "the boot gate as the pane user refused")
	if len(lines) != 1 {
		t.Fatalf("the boot logged the end of its gate in %d lines, want one; the log reads:\n%s", len(lines), logged.String())
	}
	if why, _ := lines[0]["error"].(string); lines[0]["level"] != slog.LevelWarn.String() || !strings.Contains(why, paneuser.OpGate) || !strings.Contains(why, bound.String()) {
		t.Errorf("the boot's line of its gate's end is %v, want a warning whose error names the gate op and the bound of %s", lines[0], bound)
	}
}

// heldGates is the pane user's helper as a switch whose every gate op waits until the row
// answers it (answer), so a row reads which runs of the gate the daemon started, and when.
// Capability reads go to run, which executes the request as the helper does (theHelpersWork).
type heldGates struct {
	mu  sync.Mutex
	run paneuser.Switch
	// runs is each gate op the daemon sent, in order, by the refusal it answers ("" for none),
	// and ended how many of them ended unanswered, their context done.
	runs  []chan string
	ended int
}

func (h *heldGates) Host(ctx context.Context, op string, request any, answer func(line []byte) error) error {
	if op == paneuser.OpRun {
		return h.run.Host(ctx, op, request, answer)
	}
	if op != paneuser.OpGate {
		return fmt.Errorf("this stand-in helper makes the %s and %s ops alone, and was sent %s", paneuser.OpGate, paneuser.OpRun, op)
	}
	answered := make(chan string, 1)
	h.mu.Lock()
	h.runs = append(h.runs, answered)
	h.mu.Unlock()
	select {
	case refusal := <-answered:
		raw, err := json.Marshal(paneuser.ActLine{Kind: paneuser.LineDone, Error: refusal})
		if err != nil {
			return err
		}
		return answer(raw)
	case <-ctx.Done():
		h.mu.Lock()
		h.ended++
		h.mu.Unlock()
		return context.Cause(ctx)
	}
}

// started is how many gate ops the daemon has sent, and unanswered how many of them ended with
// no answer.
func (h *heldGates) started() (started, unanswered int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.runs), h.ended
}

// answer has the run'th gate op the daemon sent answer refusal.
func (h *heldGates) answer(run int, refusal string) {
	h.mu.Lock()
	answered := h.runs[run]
	h.mu.Unlock()
	answered <- refusal
}

// launchGateOver is the gate each launch of a boot under a pane user runs, as prepare builds it,
// over helper.
func launchGateOver(t *testing.T, helper paneuser.Switch) func(context.Context) error {
	t.Helper()
	f := newFakeOmp(t, "yes")
	getenv := func(name string) string {
		if name == "LEGION_OMP_PATH" {
			return f.path
		}
		return os.Getenv(name)
	}
	account := paneuser.Account{Name: "legion-pane", UID: os.Getuid() + 1, GID: os.Getgid(), Home: t.TempDir()}
	cfg, panes := standInPaneUser(testConfig(t), account, helper)
	o := bootEnviron(cfg, overrides{getenv: getenv})
	o.paneUser = panes
	p, err := prepare(cfg, quietLogger(), o)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	if p.launchGate == nil {
		t.Fatal("a boot under a pane user built no gate for its launches")
	}
	return p.launchGate
}

// Under a pane user every launch runs the whole gate as that user before its pane starts, and
// takes its answer from a run that began after it asked, since the profile the gate reads is one a
// pane writes. Launches that ask while a run is in flight share the one run that starts once it
// ends, rather than each start its own: several that ask at once start one more run between
// them, and each gets that run's answer; none takes the answer of the run that was in flight when
// it asked, and one that asks while that next run is in flight waits for a run of its own. A
// launch that gives up ends no run another waits on, and a run every launch gave up on ends.
func TestLaunchesThatAskWhileTheGateRunsShareTheNextRun(t *testing.T) {
	t.Parallel()

	t.Run("launches share the run after the one in flight", func(t *testing.T) {
		t.Parallel()
		helper := &heldGates{run: &theHelpersWork{t: t}}
		launchGate := launchGateOver(t, helper)
		synctest.Test(t, func(t *testing.T) {
			// Every launch asks on the test's own context, which ends as the test does, so a row
			// that fails leaves no launch waiting in the bubble.
			ctx := t.Context()
			first := make(chan error, 1)
			go func() { first <- launchGate(ctx) }()
			synctest.Wait()
			if started, _ := helper.started(); started != 1 {
				t.Fatalf("one launch started %d runs of the gate, want one", started)
			}
			const asking = 4
			answers := make(chan error, asking)
			for range asking - 1 {
				go func() { answers <- launchGate(ctx) }()
			}
			gaveUp, giveUp := context.WithCancel(ctx)
			quitter := make(chan error, 1)
			go func() { quitter <- launchGate(gaveUp) }()
			synctest.Wait()
			if started, _ := helper.started(); started != 1 {
				t.Fatalf("%d launches asked while the gate ran, and the daemon started %d more runs of it, want none until the run in flight ends", asking, started-1)
			}

			helper.answer(0, "the first run's refusal")
			if err := <-first; err == nil || !strings.Contains(err.Error(), "the first run's refusal") {
				t.Fatalf("the launch that started the first run answered %v, want that run's refusal", err)
			}
			synctest.Wait()
			if started, _ := helper.started(); started != 2 {
				t.Fatalf("the daemon started %d runs of the gate once the first ended, want one more, which the %d launches that asked during the first share", started-1, asking)
			}
			giveUp()
			if err := <-quitter; !errors.Is(err, context.Canceled) {
				t.Errorf("the launch that gave up answered %v, want its own end", err)
			}
			late := make(chan error, 1)
			go func() { late <- launchGate(ctx) }()
			synctest.Wait()
			if started, unanswered := helper.started(); started != 2 || unanswered != 0 {
				t.Fatalf("with the second run in flight, a launch that gave up and one that asked late, the daemon has started %d runs and %d ended unanswered, want two and none: a launch that gives up ends no run others wait on, and one that asks late waits for the run after", started, unanswered)
			}

			helper.answer(1, "the second run's refusal")
			for range asking - 1 {
				if err := <-answers; err == nil || !strings.Contains(err.Error(), "the second run's refusal") {
					t.Errorf("a launch that asked while the first run was in flight answered %v, want the second run's refusal", err)
				}
			}
			synctest.Wait()
			if started, _ := helper.started(); started != 3 {
				t.Fatalf("the daemon started %d runs of the gate, want three: the launch that asked while the second ran takes no answer of it", started)
			}
			helper.answer(2, "")
			if err := <-late; err != nil {
				t.Errorf("the launch that asked while the second run was in flight answered %v, want the third run's pass", err)
			}
		})
	})

	t.Run("a run every launch gave up on ends", func(t *testing.T) {
		t.Parallel()
		helper := &heldGates{run: &theHelpersWork{t: t}}
		launchGate := launchGateOver(t, helper)
		synctest.Test(t, func(t *testing.T) {
			ctx, giveUp := context.WithCancel(t.Context())
			gave := make(chan error, 1)
			go func() { gave <- launchGate(ctx) }()
			synctest.Wait()
			giveUp()
			if err := <-gave; !errors.Is(err, context.Canceled) {
				t.Errorf("the launch that gave up answered %v, want its own end", err)
			}
			synctest.Wait()
			if started, unanswered := helper.started(); started != 1 || unanswered != 1 {
				t.Errorf("the daemon started %d runs of the gate and %d ended unanswered, want the one run, ended once no launch waits on it", started, unanswered)
			}
		})
	})
}

// runOnlySwitch sends the boot's host model-fallback read (`config get retry.modelFallback`) to
// read and every other run op to rest, and answers the gate and configure-credential ops done: the
// boot's own gate — its gate op, and its run of `--help`, which reads that the pane user's Oh My Pi
// takes --resume-in-cwd (checkPaneResumeInCWD) — and its credential fix-up pass, and its
// model-fallback read alone hits read.
type runOnlySwitch struct{ read, rest paneuser.Switch }

func (s runOnlySwitch) Host(ctx context.Context, op string, request any, answer func(line []byte) error) error {
	switch op {
	case paneuser.OpRun:
		asked, ok := request.(paneuser.RunRequest)
		if !ok {
			return fmt.Errorf("runOnlySwitch was sent a run op whose request is a %T", request)
		}
		if strings.Contains(strings.Join(asked.Argv, " "), "retry.modelFallback") {
			return s.read.Host(ctx, op, request, answer)
		}
		return s.rest.Host(ctx, op, request, answer)
	case paneuser.OpGate, paneuser.OpConfigureCredential:
		line, err := json.Marshal(paneuser.ActLine{Kind: paneuser.LineDone})
		if err != nil {
			return err
		}
		return answer(line)
	}
	return fmt.Errorf("runOnlySwitch was sent the unexpected op %q", op)
}

// Under a pane user with no workflow (no dispatch_url), the boot reads retry.modelFallback from
// the pane user's Oh My Pi through the run op after supervision opens and before it records its
// boot and starts supervision. A pane can stop that helper with SIGSTOP, or an Oh My Pi profile
// can hang the read, past the boot's budget (bootTimeout): the read ends at its own bound, logs
// one warning naming the error and returns unread, the boot makes a fresh budget once it returns,
// and the daemon serves.
//
// The row gives the boot's budget (bootTimeout) less time than the run op's bound, boots through
// run with no dispatch_url and a model-fallback helper that stops itself, and reads that the
// daemon serves and logged the warning naming the run op and its bound. Without a fresh budget
// after the read returns, RecordBoot fails with context deadline exceeded and the boot stops. The
// gate's own run, its read of Oh My Pi's `--help`, goes to a helper that runs it
// (theHelpersWork), so the gate passes and the boot waits out the run op's bound once, for the
// model-fallback read.
func TestABootServesWhereItsModelFallbackReadAsThePaneUserNeverAnswers(t *testing.T) {
	// Not parallel: it shortens the boot's budget (bootTimeout) and the run op's bound (paneusertest.Bound), variables of the whole test binary.
	budget := bootTimeout
	t.Cleanup(func() { bootTimeout = budget })
	// The budget holds the boot's steps on a loaded machine; the run op's bound outlasts it.
	bootTimeout = 5 * paneusertest.RowBound
	bound := bootTimeout + paneusertest.RowBound
	paneusertest.Bound(t, paneuser.OpRun, bound)
	f := newFakeOmp(t, "yes")
	getenv := func(name string) string {
		if name == "LEGION_OMP_PATH" {
			return f.path
		}
		return os.Getenv(name)
	}
	cfg := testConfig(t)
	if cfg.DispatchURL != "" {
		t.Fatalf("test setup: DispatchURL is %q, want empty so the boot runs with no workflow", cfg.DispatchURL)
	}
	account := boundRowAccount(t)
	stood := paneusertest.StandIn(t, account, paneusertest.Stops())
	cfg, panes := standInPaneUser(cfg, account, runOnlySwitch{read: stood.Switch, rest: &theHelpersWork{t: t}})
	o := overrides{listen: heldListen, getenv: getenv, paneUser: panes}
	var logged syncBuffer

	startDaemonLogging(t, cfg, o, slog.New(slog.NewJSONHandler(&logged, nil)))

	stood.Gone(t)
	lines := loggedLines(t, logged.String(), "the daemon could not read whether the host's Oh My Pi falls back to another model")
	if len(lines) != 1 {
		t.Fatalf("the boot logged its model-fallback read's end in %d lines, want one; the log reads:\n%s", len(lines), logged.String())
	}
	ended := (&paneuser.BoundError{Op: paneuser.OpRun, Bound: bound}).Error()
	if why, _ := lines[0]["error"].(string); lines[0]["level"] != slog.LevelWarn.String() || !strings.Contains(why, ended) {
		t.Errorf("the boot's line of its model-fallback read's end is %v, want a warning whose error says %q", lines[0], ended)
	}
}
