package actors

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const testProbeContract = 7

func probeOKLine(capabilities, resumeInCWD string) string {
	return bootprobe.OKLine("/opt/omp/bin/omp", testProbeContract, bootprobe.SessionStorageSkipped, bootprobe.AgentModelsResolved, capabilities,
		bootprobe.ModelFallbackOn, "omp/x", bootprobe.OmpFlagTaken, resumeInCWD) + "\n"
}

type passedImages struct {
	mu     sync.Mutex
	passed []string
}

func (p *passedImages) take(template string, report bootprobe.ImageReport) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.passed = append(p.passed, template+" model-fallback="+report.ModelFallback)
}

func (p *passedImages) all() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.passed...)
}

func probingRig(t *testing.T, output string) (*rig, *passedImages) {
	t.Helper()
	passed := &passedImages{}
	g := newRig(t, func(o *Options) {
		o.ImageProbe = &ImageProbe{Args: []string{"--daemon-api-version", "7", "--pod-safety"}, Env: []string{"LEGION_IMAGE_PROBE_RUN=boot"},
			Budget: time.Minute, Contract: testProbeContract, RequireResumeInCWD: true, Passed: passed.take}
	})
	g.mu.Lock()
	g.probeOutput = output
	g.mu.Unlock()
	return g, passed
}

func (g *rig) probeCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := 0
	for _, n := range g.probes {
		total += n
	}
	return total
}

func (g *rig) adoptionCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	total := 0
	for _, adoptions := range g.adoptions {
		total += len(adoptions)
	}
	return total
}

// v-cutover's fourth negative control: an actor whose launcher answers an incompatible probe of its
// template's image gets no role started and no adoption. The refusal names the judge's reason, the
// runtime raises its alert once, and every later start in an actor of the template is refused with
// the same reason and no second probe. The control is a runtime that starts roles without judging
// the image: its first spawn succeeds.
func TestAnActorWhoseImageFailsItsProbeStartsNoRole(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, output, want string
	}{
		{"an Oh My Pi without --resume-in-cwd", probeOKLine(bootprobe.CapabilitiesAll, bootprobe.OmpFlagAbsent), "does not take --resume-in-cwd (omp-resume-in-cwd=absent"},
		{"a partial capability list", probeOKLine(bootprobe.CapabilitiesBrowserSkipped, bootprobe.OmpFlagTaken), "without checking the whole capability list (its OK line's capabilities mark: browser-skipped"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g, passed := probingRig(t, tc.output)
			first := g.spec(testIssue, claim.RoleTester, 1)
			_, err := g.r.Spawn(g.ctx, first)
			if err == nil {
				t.Fatal("the spawn into an actor whose image failed its probe succeeded")
			}
			wantRefusal := "worker image of actor template " + issueTemplate + " failed its probe: the probe in actor "
			if !strings.Contains(err.Error(), wantRefusal) || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("the spawn = %v; want a refusal holding %q and %q", err, wantRefusal, tc.want)
			}
			if !errors.Is(err, runtime.ErrNoProcessStarted) {
				t.Errorf("the refusal %v does not say that no process started", err)
			}
			if _, started := g.launcherStart(first.Claim, 1); started {
				t.Error("the role was sent a start")
			}
			if n := g.adoptionCount(); n != 0 {
				t.Errorf("the actor was sent %d adoptions, want none", n)
			}
			alerts := g.alerts.all()
			if len(alerts) != 1 || !strings.HasPrefix(alerts[0], ImageRefusedAlert+" "+testIssue+": ") || !strings.Contains(alerts[0], tc.want) {
				t.Fatalf("the alerts are %q, want one %s alert naming the reason", alerts, ImageRefusedAlert)
			}
			for generation, spec := range []runtime.SpawnSpec{g.spec(testIssue, claim.RoleTester, 2), g.spec(otherIssue, claim.RoleImplementer, 1)} {
				if _, err := g.r.Spawn(g.ctx, spec); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Errorf("later spawn %d = %v, want it refused with the same reason", generation, err)
				}
				if _, started := g.launcherStart(spec.Claim, spec.Generation); started {
					t.Errorf("later spawn %d: the role was sent a start", generation)
				}
			}
			if n := g.probeCount(); n != 1 {
				t.Errorf("the template's image was probed %d times, want once for the daemon's life", n)
			}
			if n := len(g.alerts.all()); n != 1 {
				t.Errorf("the runtime raised %d alerts, want one", n)
			}
			if got := passed.all(); len(got) != 0 {
				t.Errorf("Passed was given %q for a refused image", got)
			}
		})
	}
}

// An actor whose launcher answers a compatible probe starts its role; the daemon's model-fallback
// read gets the verdict's report, and the next start in an actor of the same template probes no
// more.
func TestAnActorWhoseImagePassesItsProbeStartsItsRole(t *testing.T) {
	t.Parallel()
	g, passed := probingRig(t, probeOKLine(bootprobe.CapabilitiesAll, bootprobe.OmpFlagTaken))
	first := g.spec(testIssue, claim.RoleTester, 1)
	if _, err := g.r.Spawn(g.ctx, first); err != nil {
		t.Fatalf("the spawn into an actor whose image passed its probe = %v", err)
	}
	if _, started := g.launcherStart(first.Claim, 1); !started {
		t.Fatal("the role was sent no start")
	}
	other := g.spec(otherIssue, claim.RoleTester, 1)
	if _, err := g.r.Spawn(g.ctx, other); err != nil {
		t.Fatalf("the spawn into a second actor of the template = %v", err)
	}
	if n := g.probeCount(); n != 1 {
		t.Errorf("the template's image was probed %d times, want once", n)
	}
	if got := passed.all(); len(got) != 1 || got[0] != issueTemplate+" model-fallback="+bootprobe.ModelFallbackOn {
		t.Errorf("Passed was given %q, want the template's one report", got)
	}
	if alerts := g.alerts.all(); len(alerts) != 0 {
		t.Errorf("the runtime raised %q for an image that passed", alerts)
	}
}

// An actor whose launcher did not say probesImage in its hello gets no role started: its image
// cannot be judged, and the probe frame would end its connection.
func TestAnActorWhoseLauncherPredatesTheProbeStartsNoRole(t *testing.T) {
	t.Parallel()
	g, _ := probingRig(t, probeOKLine(bootprobe.CapabilitiesAll, bootprobe.OmpFlagTaken))
	g.mu.Lock()
	g.oldLauncher = true
	g.mu.Unlock()
	spec := g.spec(testIssue, claim.RoleTester, 1)
	if _, err := g.r.Spawn(g.ctx, spec); !errors.Is(err, ErrImageUnprobed) {
		t.Fatalf("the spawn = %v, want ErrImageUnprobed", err)
	}
	if _, started := g.launcherStart(spec.Claim, 1); started {
		t.Error("the role was sent a start")
	}
	if n := g.probeCount(); n != 0 {
		t.Errorf("the launcher was sent %d probes, want none", n)
	}
}
