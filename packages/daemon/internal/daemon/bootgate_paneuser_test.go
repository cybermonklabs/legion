package daemon

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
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
// While that profile does not load pi-legion, a launch fails with the reason the boot's gate gave;
// a launch makes one attempt and waits out no transient failure; and once the profile loads the
// plugins again the next launch passes, with no restart and nothing of the boot's answer kept.
// With no pane user the boot builds no such gate, since the gate's refusal stops that boot.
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
	p, err := prepare(cfg, quietLogger(), o)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	ctx := context.Background()

	booted := p.gate(ctx)
	if booted == nil || !strings.Contains(booted.Error(), "is installed but not loaded by omp") {
		t.Fatalf("the boot's gate over a profile that does not load pi-legion = %v, want its not-loaded refusal", booted)
	}
	if p.launchGate == nil {
		t.Fatal("a boot under a pane user built no gate for its launches")
	}
	if err := p.launchGate(ctx); err == nil || !strings.Contains(err.Error(), booted.Error()) {
		t.Fatalf("a launch while the profile does not load pi-legion = %v, want it refused with the boot gate's reason %q", err, booted)
	}
	if err := p.launchGate(ctx); err == nil {
		t.Fatal("a launch whose one attempt Oh My Pi died in passed, want it refused: a launch waits out no transient failure")
	}
	if n := f.attempts(t); n != 3 {
		t.Fatalf("Oh My Pi ran %d times for the boot and two launches, want one run each", n)
	}
	if err := p.launchGate(ctx); err != nil {
		t.Fatalf("a launch once the profile loads the plugins again = %v, want it to pass", err)
	}
	if n := f.attempts(t); n != 4 {
		t.Errorf("Oh My Pi ran %d times for the boot and three launches, want one run each", n)
	}
	if took := helper.took(); !slices.Equal(took, slices.Repeat([]string{paneuser.OpGate}, 4)) {
		t.Errorf("the daemon sent %q, want the gate op for the boot and for each launch", took)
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
// not to the gate op's hour, which is sized for the boot's retries: a launch whose helper the pane
// user stopped, or whose helper writes a line with no end, fails at that bound, naming the gate op
// and the bound, and its helper is gone.
func TestALaunchsRunOfTheGateEndsAtItsOwnBound(t *testing.T) {
	// Not parallel: each row shortens the stop a helper is given and the launch's spare
	// (paneusertest.Bound, launchProbeSpare), which are variables of the whole test binary.
	for _, helper := range []struct{ name, body string }{
		{"a helper that stopped itself", paneusertest.Stops()},
		{"a helper that writes an endless line", paneusertest.WritesAnEndlessLine()},
	} {
		t.Run(helper.name, func(t *testing.T) {
			// The gate op keeps its own hour, which no row reaches: the launch's bound ends the act.
			paneusertest.Bound(t, paneuser.OpGate, time.Hour)
			spare := launchProbeSpare
			launchProbeSpare = paneusertest.RowBound / 2
			t.Cleanup(func() { launchProbeSpare = spare })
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
			done := make(chan error, 1)
			go func() { done <- gate.verifyBeforeLaunch(context.Background()) }()

			err = testwait.ReceiveWithin(t, bound+paneusertest.Past, "the launch's run of the gate", "it waits on a helper of the pane user's past its own bound", done)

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
