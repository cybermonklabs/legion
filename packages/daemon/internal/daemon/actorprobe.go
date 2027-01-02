package daemon

import (
	"maps"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/actorstart"
)

const actorProbeCommandReserve = time.Minute

func actorImageProbe(cfg config.Config, block *config.Actors, passed func(string, bootprobe.ImageReport)) *actors.ImageProbe {
	budget, _ := ProbeBudget(cfg)
	args := []string{"--daemon-api-version", strconv.Itoa(api.DaemonAPIVersion()), "--plugin-root", launcher.PiLegionRoot,
		"--envoy-plugin-root", actorstart.EnvoyPluginRoot, "--pod-safety"}
	if command := budget - actorProbeCommandReserve; command > 0 {
		args = append(args, "--probe-budget", command.String())
	}
	args = append(args, "--role-references", prompts.RoleReferences().Encode())
	variants := experiment.DeclaredVariants(cfg.ExperimentsDeclared())
	for _, role := range append(slices.Clone(claim.Roles), claim.RoleController) {
		for _, value := range runtime.RoleOverlayValues(role, cfg.RoleConfigFiles[role], variants) {
			args = append(args, bootprobe.RoleConfigFilesFlag, bootprobe.RoleConfigFilesValue(string(role), value.Files))
		}
	}
	env := make([]string, 0, len(block.Env)+1)
	for _, name := range slices.Sorted(maps.Keys(block.Env)) {
		env = append(env, name+"="+block.Env[name])
	}
	env = append(env, bootprobe.ImageProbeRunVariable+"="+bootprobe.ImageProbeRunBoot)
	return &actors.ImageProbe{Args: args, Env: env, Budget: budget, Contract: api.DaemonAPIVersion(),
		RequireResumeInCWD: slices.Contains(cfg.Backends(), runtime.BackendOmp), Passed: passed}
}

type actorImageReports struct {
	mu   sync.Mutex
	take func(bootprobe.ImageReport)
	held *bootprobe.ImageReport
}

func (a *actorImageReports) passed(_ string, report bootprobe.ImageReport) {
	a.mu.Lock()
	take := a.take
	if take == nil {
		a.held = &report
	}
	a.mu.Unlock()
	if take != nil {
		take(report)
	}
}

func (a *actorImageReports) bind(take func(bootprobe.ImageReport)) {
	a.mu.Lock()
	a.take = take
	held := a.held
	a.held = nil
	a.mu.Unlock()
	if held != nil {
		take(*held)
	}
}

func (s *supervision) actorImagePassed(report bootprobe.ImageReport) {
	s.reportMu.Lock()
	s.imageReport, s.probed = report, true
	s.reportMu.Unlock()
	s.reportCapabilities()
}
