package app

import (
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	legionclaim "github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/clikit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/daemon/intakelimit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
)

func applyLinkedPlugins(cfg *config.Config) {
	k := cfg.Runtime.Kubernetes
	if k == nil || k.Plugins != nil || piLegionVersion == "" || piEnvoyVersion == "" {
		return
	}
	k.Plugins = &config.PluginsConfig{PiLegion: piLegionVersion, PiEnvoy: piEnvoyVersion}
	k.PluginsFromBinary = true
}

func pluginsSourceWords(source string) string {
	if source == daemon.PluginsFromBinary {
		return "the binary"
	}
	return source
}

func pluginsLine(cfg config.Config) string {
	line := "plugins: none — set runtime.kubernetes.plugins or run a release build; a daemon that knows none relaunches no process on another plugin contract"
	if pair, source := daemon.ResolvedPlugins(cfg); pair != nil {
		line = fmt.Sprintf("plugins: @sjawhar/pi-legion %s @sjawhar/pi-envoy %s (from %s)",
			api.PluginSourceOf(pair.PiLegion), api.PluginSourceOf(pair.PiEnvoy), pluginsSourceWords(source))
	}
	var claude []string
	for _, role := range legionclaim.Roles {
		if cfg.BackendFor(role) == runtime.BackendClaude {
			claude = append(claude, string(role))
		}
	}
	if len(claude) == 0 {
		return line
	}
	return line + fmt.Sprintf(". Claude Code runs %s, whose plugin is the worker image's: a plugin-contract change for such a role is answered by a new image, not by an install.",
		strings.Join(claude, ", "))
}

func checkConfig(configPath string, stdout, stderr io.Writer) int {
	cfg, err := config.LoadForConfigCheck(configPath, nil)
	if err == nil {
		applyLinkedPlugins(&cfg)
	}
	var paneLegion string
	if err == nil && cfg.Runtime.Name == "tmux" && cfg.Runtime.Tmux != nil && cfg.Runtime.Tmux.PaneUser != "" {
		paneLegion, err = clikit.Sibling("legion")
		if err != nil {
			redact.PrintRefusal(stderr, "legion config check: resolve pane executable", err)
			return 1
		}
	}
	var checked daemon.CheckedNATS
	var warnings []string
	if err == nil {
		checked, warnings, err = daemon.CheckStart(cfg, os.Environ(), paneLegion)
	}
	if err != nil {
		redact.PrintRefusal(stderr, "legion config check", err)
		return 1
	}
	ok := "Config OK: project=" + cfg.Project + " design-gate-steps=" + designGateSteps(cfg.Gates.Steps())
	if checked.PaneUser != "" {
		ok += " nats-nkey-user=" + checked.PaneUser
	}
	if checked.DaemonUser != "" {
		ok += " nats-daemon-nkey-user=" + checked.DaemonUser
	}
	if checked.DaemonServiceAccount != "" {
		ok += " nats-daemon-service-account=" + checked.DaemonServiceAccount
	}
	_, _ = fmt.Fprintln(stdout, ok)
	for _, warning := range slices.Concat(cfg.Warnings, warnings) {
		_, _ = fmt.Fprintln(stdout, warning)
	}
	for _, key := range slices.Sorted(maps.Keys(cfg.Projects)) {
		_, _ = fmt.Fprintln(stdout, productionCheckLine(key, cfg.Projects[key]))
		_, _ = fmt.Fprintln(stdout, defaultStepsLine(key, cfg.Projects[key]))
	}
	_, _ = fmt.Fprintln(stdout, modelsLine(cfg))
	if line, ok := planGuidanceLine(cfg); ok {
		_, _ = fmt.Fprintln(stdout, line)
	}
	for _, rename := range cfg.RepositoryRenames.Pairs() {
		_, _ = fmt.Fprintf(stdout, "repository rename: %s and %s are one repository wherever the daemon compares a name; keep the pair configured for as long as any record names %s\n",
			rename.From, rename.To, rename.From)
	}
	deployment := daemon.Deployment(cfg)
	for _, gap := range deployment.OpenFromConfiguration() {
		_, _ = fmt.Fprintln(stdout, gap.OpenLine())
	}
	if line, derived := intakelimit.IntakeHandlerLimitLine(cfg); derived {
		_, _ = fmt.Fprintln(stdout, line)
	}
	if cfg.Runtime.Name == "kubernetes" {
		if line := deployment.BurstableLine(); line != "" {
			_, _ = fmt.Fprintln(stdout, "resources: "+line)
		}
		if line, derived := daemon.ProbeBudgetLine(cfg); derived {
			_, _ = fmt.Fprintln(stdout, line)
		}
		if pod := cfg.Runtime.Kubernetes.Pod; pod.ControllerServiceAccount != "" {
			_, _ = fmt.Fprintln(stdout, controllerAccountLine(pod, cfg.Runtime.Kubernetes.RepositoryCache))
		}
		cache := cfg.Runtime.Kubernetes.RepositoryCache
		_, _ = fmt.Fprintf(stdout, "repository cache: a %s volume for each repository a live record names, fetched from GitHub every %d minutes, kept %d hours after no live record names it; its container reserves cpu %s, memory %s, ephemeral storage %s under %s\n",
			cache.Volume, cache.RefreshMinutes, cache.RetainHours, reservedUnder(cache.Resources.CPURequest, cache.Resources.CPU),
			reservedUnder(cache.Resources.MemoryRequest, cache.Resources.Memory), cache.Resources.EphemeralStorageRequest, cache.Resources.EphemeralStorage)
		_, _ = fmt.Fprintln(stdout, pluginsLine(cfg))
	}
	return 0
}

func planGuidanceLine(cfg config.Config) (string, bool) {
	if cfg.PlanGuidancePath == "" {
		return "", false
	}
	return "plan_guidance: " + cfg.PlanGuidancePath + " — each owner's system prompt carries this guidance after its addressing; Legion requires none of it", true
}

func designGateSteps(steps []record.DesignStep) string {
	if len(steps) == 0 {
		return "none"
	}
	return strings.Join(record.StepNames(steps), ",")
}

func productionCheckLine(key string, project config.Project) string {
	effect := "names no production check role in the plans it sends Dispatch, so Dispatch generates no production task"
	if role := project.ProductionCheck; role != "" {
		effect = fmt.Sprintf("names the %s as the production check role of the plans it sends Dispatch: where an issue's Verification configures work after the merge (an after_merge or default_branch check without ci_check), Dispatch's generated production task of each merged task needs its own report on that merge, whatever the Verification's checks report", role)
	}
	return fmt.Sprintf("projects.%s.production_check: %s — Legion opens no production check, and %s",
		key, project.ProductionCheckWord(), effect)
}

func modelsLine(cfg config.Config) string {
	models := cfg.ModelsShown()
	if len(models) == 0 {
		return "models: none"
	}
	return "models: " + strings.Join(models, ", ")
}

func controllerAccountLine(pod config.PodConfig, cache config.RepositoryCacheConfig) string {
	others := pod.ServiceAccount + " (runtime.kubernetes.pod.service_account)"
	if pod.ServiceAccount == "" {
		others = "the namespace's default (runtime.kubernetes.pod.service_account is unset)"
	}
	line := "controller service account: the controller's pod runs as " + pod.ControllerServiceAccount +
		" (runtime.kubernetes.pod.controller_service_account); "
	if cache.Bucket == "" {
		return line + "every other pod runs as " + others
	}
	return line + "every other pod but a repository cache's runs as " + others +
		"; a repository cache's pod runs as " + cache.ServiceAccount + " (runtime.kubernetes.repository_cache.service_account)"
}

func defaultStepsLine(key string, project config.Project) string {
	return fmt.Sprintf("projects.%s.default_steps: [%s] — a task whose plan block names neither steps nor a sub-owner runs these steps, and the plan Legion selects itself for an admitted issue that holds no plan runs them as one task each, then Legion's merge, with its retro beside it; that plan leaves out the planning and implementation steps for an issue opened from a pull request, and an issue whose experiment's group is owner-alone, if it was not opened from a pull request, runs its owner's implementer and acceptance tasks instead, and one opened from a pull request gets only its owner's acceptance, which merges that pull request",
		key, strings.Join(plan.Written(project.RunsByDefault()), ", "))
}

func reservedUnder(request, limit string) string {
	if request == limit {
		return limit
	}
	return request + " under " + limit
}
