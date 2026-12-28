package tmux

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/shellprefix"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func sandboxLocator(t *testing.T, project, issue string, role claim.Role) runtime.Locator {
	t.Helper()
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatal(err)
	}
	loc := runtime.Locator{
		Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: runtime.SandboxIncarnation("pod-uid-1", 3),
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "legion-" + strings.ToLower(issue), PodUID: "pod-uid-1", Container: runtime.IssuePodContainer, Generation: 3},
	}
	if err := loc.Validate(); err != nil {
		t.Fatal(err)
	}
	return loc
}

func takingOver(t *testing.T) *fakeServerRuntime {
	t.Helper()
	return newFakeServerRuntimeWith(t, staticCredential, nil, func(o *Options) {
		o.TakeOver = TakeOverKubernetes
		o.Environ = append(o.Environ, "HOME="+filepath.Join(o.StateDir, "home"))
	})
}

func paneSessions(f *fakeServerRuntime) string {
	return filepath.Join(f.stateDir, "home", ".omp", "agent", "sessions")
}

func opened(argvs [][]string) bool {
	return slices.ContainsFunc(argvs, func(argv []string) bool { v := verb(argv); return v == "new-window" || v == "split-window" })
}

func takeOverRefusal(loc runtime.Locator) string {
	return fmt.Sprintf(`tmux runtime cannot act on a "sandbox" locator (%s): a daemon that ran the project under runtime kubernetes recorded it; once every pod of that daemon is stopped, runtime.tmux.take_over: kubernetes lets this daemon take the claim over`, loc.Claim)
}

func TestAForeignLocatorIsGoneDisplacedAndRunsNoTmux(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := takingOver(t)
	loc := sandboxLocator(t, "omp", "LEGION-43", claim.RoleTester)

	obs, err := f.Probe(ctx, loc)
	if err != nil {
		t.Fatalf("Probe of a foreign locator: %v", err)
	}
	if obs.Kind != runtime.Gone || !obs.Displaced || obs.Locator != loc || !strings.Contains(obs.Detail, "pod legion-legion-43/roles") {
		t.Errorf("Probe of a foreign locator = %+v, want Gone, Displaced, naming its pod", obs)
	}
	if err := f.Stop(ctx, loc); err != nil {
		t.Errorf("Stop of a foreign locator: %v", err)
	}
	if err := f.Release(ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}); err != nil {
		t.Errorf("Release of a foreign locator: %v", err)
	}
	if len(f.argvs) != 0 {
		t.Errorf("a foreign locator ran tmux: %q", f.argvs)
	}
}

func TestWithoutTakeOverASandboxLocatorIsRefusedNamingTheKey(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := newFakeServerRuntime(t, staticCredential, nil)
	loc := sandboxLocator(t, "omp", "LEGION-43", claim.RoleTester)
	want := takeOverRefusal(loc)

	if _, err := f.Probe(ctx, loc); err == nil || err.Error() != want {
		t.Errorf("Probe = %v, want %q", err, want)
	}
	if err := f.Stop(ctx, loc); err == nil || err.Error() != want {
		t.Errorf("Stop = %v, want %q", err, want)
	}
	known := []runtime.Known{{Claim: loc.Claim, Locator: &loc}, {Claim: "legion-omp-legion-45-architect"}}
	if err := f.ReconcileOrphans(ctx, known, 0); err == nil || err.Error() != "reconcile orphans: "+want {
		t.Errorf("ReconcileOrphans = %v, want %q", err, "reconcile orphans: "+want)
	}
	spec := f.spec(t, claim.RoleTester)
	spec.ResumeSessionFile = filepath.Join(t.TempDir(), "--legion-workspace--", "2026-10-20T10-00-00-000Z_ses-abc.jsonl")
	writeSession(t, spec.ResumeSessionFile, time.Now())
	if _, err := f.Resume(ctx, &loc, spec); err == nil || err.Error() != "resume "+string(loc.Claim)+": "+want {
		t.Errorf("Resume over a Sandbox locator = %v, want %q", err, "resume "+string(loc.Claim)+": "+want)
	}
	if len(f.argvs) != 0 {
		t.Errorf("a refused Sandbox locator ran tmux: %q", f.argvs)
	}
}

func TestNewRefusesATakeOverOfAnotherRuntime(t *testing.T) {
	t.Parallel()
	_, err := New(Options{
		Project: "omp", StateDir: t.TempDir(), StreamAddress: "unix:///s", DaemonURL: "http://127.0.0.1:1",
		EnvoyURL: "http://127.0.0.1:2", Launchers: ompOnly("omp"), StopGrace: time.Second, ProbeInterval: time.Second,
		Conns: fake.NewConns(), Environ: []string{"PATH=/usr/bin:/bin"}, TakeOver: "sandbox",
		Executable: func() (string, error) { return "/opt/legion", nil },
	})
	if err == nil || err.Error() != `tmux runtime: take_over "sandbox" is not a runtime it takes claims over from (kubernetes)` {
		t.Errorf("New with take_over sandbox = %v", err)
	}
}

func TestReconcileOrphansDisplacesForeignLocatorsAndTheSweepReportsEachOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := takingOver(t)
	tester := sandboxLocator(t, "omp", "LEGION-43", claim.RoleTester)
	planner := sandboxLocator(t, "omp", "LEGION-43", claim.RolePlanner)
	if tester.Incarnation != planner.Incarnation {
		t.Fatalf("the two roles' incarnations %s and %s differ; the test needs one pod and one generation", tester.Incarnation, planner.Incarnation)
	}
	known := []runtime.Known{{Claim: tester.Claim, Locator: &tester}, {Claim: planner.Claim, Locator: &planner}, {Claim: "legion-omp-legion-45-architect"}}

	if err := f.ReconcileOrphans(ctx, known, 0); err != nil {
		t.Fatalf("ReconcileOrphans with foreign locators: %v", err)
	}
	if tracked := f.trackedProcesses(); len(tracked) != 0 {
		t.Errorf("foreign locators joined the watch: %+v", tracked)
	}

	sweep := func() []runtime.Observation {
		out := make(chan runtime.Observation, 8)
		if !f.sweep(ctx, out) {
			t.Fatal("the sweep ended early")
		}
		close(out)
		var seen []runtime.Observation
		for obs := range out {
			seen = append(seen, obs)
		}
		return seen
	}
	first := sweep()
	var displaced []claim.Token
	for _, obs := range first {
		if obs.Kind != runtime.Gone || !obs.Displaced {
			t.Errorf("the first sweep reported %+v, want only Gone and Displaced", obs)
		}
		displaced = append(displaced, obs.Locator.Claim)
	}
	if want := []claim.Token{planner.Claim, tester.Claim}; !slices.Equal(displaced, want) {
		t.Errorf("the first sweep displaced %v, want %v", displaced, want)
	}
	if again := sweep(); len(again) != 0 {
		t.Errorf("the next sweep reported %+v, want nothing: each foreign locator is reported once", again)
	}
}

func TestAForeignLocatorStoppedBeforeTheSweepIsNotReported(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := takingOver(t)
	tester := sandboxLocator(t, "omp", "LEGION-43", claim.RoleTester)
	planner := sandboxLocator(t, "omp", "LEGION-43", claim.RolePlanner)
	if err := f.ReconcileOrphans(ctx, []runtime.Known{{Claim: tester.Claim, Locator: &tester}, {Claim: planner.Claim, Locator: &planner}}, 0); err != nil {
		t.Fatal(err)
	}
	if err := f.Stop(ctx, tester); err != nil {
		t.Fatal(err)
	}
	out := make(chan runtime.Observation, 4)
	f.sweep(ctx, out)
	close(out)
	var reported []claim.Token
	for obs := range out {
		reported = append(reported, obs.Locator.Claim)
	}
	if !slices.Equal(reported, []claim.Token{planner.Claim}) {
		t.Errorf("the sweep reported %v, want the planner alone: the tester's foreign locator was already stopped", reported)
	}
}

func TestAResumeOverAForeignIncarnationOpensThePaneOnTheCarriedSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := takingOver(t)
	f.stopGrace = 100 * 365 * 24 * time.Hour
	spec := f.spec(t, claim.RoleTester)
	prev := sandboxLocator(t, spec.Project, spec.Issue, claim.RoleTester)
	spec.ResumeSessionFile = podSession
	carried := filepath.Join(paneSessions(f), filepath.Base(filepath.Dir(podSession)), filepath.Base(podSession))
	writeSession(t, carried, time.Now())

	done := make(chan error, 1)
	go func() {
		_, err := f.Resume(ctx, &prev, spec)
		done <- err
	}()
	if err := testwait.Receive(t, "the resume over a foreign incarnation, which waits for no process this runtime cannot see", done); err != nil {
		t.Fatalf("Resume over a foreign incarnation: %v", err)
	}
	var command string
	for _, argv := range f.argvs {
		if verb(argv) == "new-window" {
			command = argv[len(argv)-1]
		}
	}
	if !strings.Contains(command, "--resume="+shellprefix.Word(carried)) {
		t.Errorf("the pane's command = %q, want it to resume %s", command, carried)
	}
}

func TestAResumeOverAForeignIncarnationWithItsSessionNowhereIsTheMissingSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	f := takingOver(t)
	spec := f.spec(t, claim.RoleTester)
	prev := sandboxLocator(t, spec.Project, spec.Issue, claim.RoleTester)
	spec.ResumeSessionFile = podSession

	_, err := f.Resume(ctx, &prev, spec)
	want := "resume " + string(spec.Claim) + ": the recorded session file is missing: no OMP session at " + podSession +
		", and no other folder of " + filepath.Dir(filepath.Dir(podSession)) + " or of the pane's sessions directory " + paneSessions(f) + " holds that session"
	if !errors.Is(err, runtime.ErrSessionFileMissing) || err.Error() != want {
		t.Fatalf("Resume = %v, want runtime.ErrSessionFileMissing: %q", err, want)
	}
	if opened(f.argvs) {
		t.Errorf("a resume of a missing session opened a pane: %q", f.argvs)
	}
}

func TestUnderTakeOverEverySessionFoundNowhereStartsFresh(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		prev    func(spec runtime.SpawnSpec) *runtime.Locator
		session func(f *fakeServerRuntime) string
	}{
		"a pod's session with no previous incarnation": {
			prev:    func(runtime.SpawnSpec) *runtime.Locator { return nil },
			session: func(*fakeServerRuntime) string { return podSession },
		},
		"this host's own session over a previous pane": {
			prev: func(spec runtime.SpawnSpec) *runtime.Locator {
				return &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: spec.Claim, Incarnation: "4242:77", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}
			},
			session: func(f *fakeServerRuntime) string {
				return filepath.Join(paneSessions(f), "--legion-workspace--", "2026-10-20T10-00-00-000Z_ses-gone.jsonl")
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := takingOver(t)
			spec := f.spec(t, claim.RoleTester)
			spec.ResumeSessionFile = tc.session(f)
			_, err := f.Resume(ctx, tc.prev(spec), spec)
			if !errors.Is(err, runtime.ErrSessionFileMissing) || !strings.HasPrefix(err.Error(), "resume "+string(spec.Claim)+": the recorded session file is missing: no OMP session at "+spec.ResumeSessionFile) {
				t.Fatalf("Resume = %v, want runtime.ErrSessionFileMissing naming %s", err, spec.ResumeSessionFile)
			}
			if opened(f.argvs) {
				t.Errorf("a resume of a missing session opened a pane: %q", f.argvs)
			}
		})
	}
}

func TestWithoutTakeOverAMissingSessionIsStillTheMissingSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, session := range map[string]func(f *fakeServerRuntime) string{
		"a pod's session": func(*fakeServerRuntime) string { return podSession },
		"this host's own session": func(f *fakeServerRuntime) string {
			return filepath.Join(paneSessions(f), "--legion-workspace--", "2026-10-20T10-00-00-000Z_ses-gone.jsonl")
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := takingOver(t)
			f.takeOver = ""
			spec := f.spec(t, claim.RoleTester)
			spec.ResumeSessionFile = session(f)
			_, err := f.Resume(ctx, nil, spec)
			if !errors.Is(err, runtime.ErrSessionFileMissing) || !strings.HasPrefix(err.Error(), "resume "+string(spec.Claim)+": the recorded session file is missing: no OMP session at "+spec.ResumeSessionFile) {
				t.Fatalf("Resume without take_over = %v, want runtime.ErrSessionFileMissing naming %s", err, spec.ResumeSessionFile)
			}
			if opened(f.argvs) {
				t.Errorf("a resume of a missing session opened a pane: %q", f.argvs)
			}
		})
	}
}

func TestTheBootWarnsWhileTakeOverIsSet(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		takeOver string
		want     int
	}{"set": {TakeOverKubernetes, 1}, "unset": {"", 0}} {
		t.Run(name, func(t *testing.T) {
			logs := &strings.Builder{}
			log := slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn}))
			newFakeServerRuntimeWith(t, staticCredential, log, func(o *Options) { o.TakeOver = tc.takeOver })
			lines := 0
			for _, line := range strings.Split(logs.String(), "\n") {
				if strings.Contains(line, "runtime.tmux.take_over is set") && strings.Contains(line, "step 5") {
					lines++
				}
			}
			if lines != tc.want {
				t.Fatalf("the boot's warning with take_over %q = %d lines, want %d; log: %s", tc.takeOver, lines, tc.want, logs.String())
			}
		})
	}
}
