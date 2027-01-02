package daemon

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
)

// The actor runtime the daemon builds probes each template's image with the arguments the Sandbox's
// probe pod passes (the daemon's contract, the plugin roots, the pod baseline, the command's
// budget, the role references and each role's overlays), the block's env and the boot run's mark,
// within the Sandbox probe's budget. The control is the plan the same daemon makes with a runtime
// override, which builds no factory and so no probe.
func TestTheActorRuntimeProbesEachTemplatesImageAsTheProbePodDoes(t *testing.T) {
	t.Parallel()
	cfg := config.Config{
		Project: "LEGION", Bind: "127.0.0.1", WorkerStreamPort: 13371, WorkerBootTimeout: 2 * time.Minute, SlowCommandTimeout: time.Minute,
		WorkerStopTimeout: 45 * time.Second,
		Runtime:           config.Runtime{Name: config.RuntimeActors, Actors: testActorsBlock()},
		RoleConfigFiles:   map[claim.Role][]string{claim.RoleReviewer: {"/etc/legion/reviewer.json"}},
	}
	reads, err := readActors(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := &plan{project: "legion"}
	factory := prepareActors(cfg, overrides{}, reads, quietLogger(), p)
	if p.actorImages == nil {
		t.Fatal("the plan carries no holder of the actor image probe's reports")
	}
	probe := factory.options(substrate.New(nil), nil, nil).ImageProbe
	if probe == nil {
		t.Fatal("the actor runtime's options carry no image probe")
	}
	budget, _ := ProbeBudget(cfg)
	want := []string{"--daemon-api-version", strconv.Itoa(api.DaemonAPIVersion()), "--plugin-root", launcher.PiLegionRoot,
		"--envoy-plugin-root", "/opt/legion/pi-envoy", "--pod-safety", "--probe-budget", (budget - time.Minute).String()}
	if len(probe.Args) < len(want) || !slices.Equal(probe.Args[:len(want)], want) {
		t.Errorf("the probe's arguments start %q, want %q", probe.Args, want)
	}
	if i := slices.Index(probe.Args, "--role-references"); i < 0 || i+1 == len(probe.Args) || probe.Args[i+1] == "" {
		t.Errorf("the probe's arguments %q name no role references", probe.Args)
	}
	if i := slices.Index(probe.Args, bootprobe.RoleConfigFilesFlag); i < 0 || probe.Args[i+1] != "reviewer=/etc/legion/reviewer.json" {
		t.Errorf("the probe's arguments %q do not name the reviewer's overlay", probe.Args)
	}
	if !slices.Equal(probe.Env, []string{"LEGION_MODEL_ROUTE=gateway", "PI_CONFIG_FILES=/etc/legion/operator.json", "LEGION_IMAGE_PROBE_RUN=boot"}) {
		t.Errorf("the probe's env is %q, want the block's env by name and the boot run's mark", probe.Env)
	}
	if probe.Budget != budget || probe.Contract != api.DaemonAPIVersion() || !probe.RequireResumeInCWD || probe.Passed == nil {
		t.Errorf("the probe is %+v, want the Sandbox probe's budget %s, the daemon's contract, --resume-in-cwd for Oh My Pi roles, and a pass read", probe, budget)
	}
	overridden := &plan{project: "legion"}
	prepareActors(cfg, overrides{runtime: p.newRuntime}, reads, quietLogger(), overridden)
	if overridden.actorImages != nil {
		t.Error("control: a plan whose runtime is an override carries an image probe's holder")
	}
}

// A template's pass reaches the daemon's model-fallback capability: one before the capability read
// opens waits for it, and one after goes straight to it; the last pass wins.
func TestAnActorTemplatesPassSetsTheModelFallbackCapability(t *testing.T) {
	t.Parallel()
	holder := &actorImageReports{}
	holder.passed("legion-issue", bootprobe.ImageReport{ModelFallback: bootprobe.ModelFallbackOff})
	s := &supervision{cfg: config.Config{Project: "LEGION"}, log: quietLogger()}
	if d := s.deployment(); d.Probed {
		t.Fatal("control: a deployment with no image verdict reads as probed")
	}
	holder.bind(s.actorImagePassed)
	if d := s.deployment(); !d.Probed || d.ModelFallback != bootprobe.ModelFallbackOff {
		t.Fatalf("after bind the deployment reads probed %t, model-fallback %q; want the held pass's", d.Probed, d.ModelFallback)
	}
	holder.passed("legion-controller", bootprobe.ImageReport{ModelFallback: bootprobe.ModelFallbackOn})
	if d := s.deployment(); d.ModelFallback != bootprobe.ModelFallbackOn {
		t.Fatalf("after a second pass the deployment reads model-fallback %q, want the last pass's", d.ModelFallback)
	}
}
