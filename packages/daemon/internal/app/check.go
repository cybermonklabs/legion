package app

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clikit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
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
	cfg, err := config.LoadForValidation(configPath, nil)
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
		if line := watchedWorkflowsLine(key, cfg.Projects[key]); line != "" {
			_, _ = fmt.Fprintln(stdout, line)
		}
	}
	_, _ = fmt.Fprintln(stdout, modelsLine(cfg))
	answerStatus := daemon.CheckAnswerStatus(context.Background(), cfg, os.LookupEnv)
	for _, format := range []func() (string, bool){answerStatus.AnswersOMPLine, answerStatus.AnswersMemoryLine, answerStatus.AnswersToolsLine} {
		if line, ok := format(); ok {
			_, _ = fmt.Fprintln(stdout, line)
		}
	}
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
	if setting, unavailable := pause.Unavailable(cfg); unavailable {
		_, _ = fmt.Fprintln(stdout, "pause unavailable: "+string(setting))
	}
	if line, derived := daemon.IntakeHandlerLimitLine(cfg); derived {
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
	effect := "no production check"
	if role := project.ProductionCheck; role != "" {
		effect = fmt.Sprintf("a production check the %s works", role)
	}
	return fmt.Sprintf("projects.%s.production_check: %s — a merge that closes one of its issues opens %s",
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
	return fmt.Sprintf("projects.%s.default_steps: [%s] — a task whose plan block names neither steps nor a sub-owner, and the one task of an issue whose owner gives no plan or whose experiment's group takes none, runs these steps, then Legion's merge, with its retro beside it",
		key, strings.Join(plan.Written(project.RunsByDefault()), ", "))
}

func watchedWorkflowsLine(key string, project config.Project) string {
	if len(project.WatchedWorkflows) == 0 {
		return ""
	}
	entries := make([]string, len(project.WatchedWorkflows))
	for i, workflow := range project.WatchedWorkflows {
		entries[i] = fmt.Sprintf("%q", workflow.String())
	}
	return fmt.Sprintf("projects.%s.watched_workflows: [%s] — each workflow's runs on its repository's default branch, of the events after its @, and no run a pull request names: "+
		"the daemon alerts on each failed one where its %s names a topic, and where it names none logs each such alert as having no recipient",
		key, strings.Join(entries, ", "), alertline.TopicVariable)
}

func reservedUnder(request, limit string) string {
	if request == limit {
		return limit
	}
	return request + " under " + limit
}
