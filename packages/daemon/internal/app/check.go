package app

import (
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/clikit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// applyLinkedPlugins fills cfg.Runtime.Kubernetes.Plugins from this binary's linked pair
// (piLegionVersion, piEnvoyVersion) when the file names none: the file's
// runtime.kubernetes.plugins wins when it is set, the binary's linked pair otherwise, and neither
// leaves the daemon knowing no plugin pair at all (LEGION-164). PluginsFromBinary records which,
// for the boot log and `legion config check` to name. A no-op under tmux, or once the
// file already named a pair.
func applyLinkedPlugins(cfg *config.Config) {
	k := cfg.Runtime.Kubernetes
	if k == nil || k.Plugins != nil || piLegionVersion == "" || piEnvoyVersion == "" {
		return
	}
	k.Plugins = &config.PluginsConfig{PiLegion: piLegionVersion, PiEnvoy: piEnvoyVersion}
	k.PluginsFromBinary = true
}

// pluginsSourceWords is ResolvedPlugins' source (daemon.PluginsFromFile or daemon.PluginsFromBinary)
// as the `legion config check` line's parenthetical names it.
func pluginsSourceWords(source string) string {
	if source == daemon.PluginsFromBinary {
		return "the binary"
	}
	return source
}

// pluginsLine is `legion config check`'s plugins line: the pair this daemon would install for a
// stale-plugin relaunch and where it came from (pluginsSourceWords), or the gap when it knows
// none. A source in URL form is printed as the state shows it (api.PluginSourceOf), without its
// userinfo, query or fragment, where a private or pre-signed tarball URL carries its credential.
// When worker_backends runs any role on Claude Code, the line gains one sentence naming
// those roles: their plugin is the worker image's claude-envoy, which no relaunch installs (the
// daemon package's stalePluginInstall refuses such a claim), so a plugin-contract change for one
// of them is answered by a new image.
func pluginsLine(cfg config.Config) string {
	line := "plugins: none — set runtime.kubernetes.plugins or run a release build; a daemon that knows none relaunches no process on another plugin contract"
	if pair, source := daemon.ResolvedPlugins(cfg); pair != nil {
		line = fmt.Sprintf("plugins: @sjawhar/pi-legion %s @sjawhar/pi-envoy %s (from %s)",
			api.PluginSourceOf(pair.PiLegion), api.PluginSourceOf(pair.PiEnvoy), pluginsSourceWords(source))
	}
	// The roles Claude Code runs here: each issue role worker_backends puts on it, Legion's in
	// claim.Roles' order (the default steps' order), then each role of the deployment, in the
	// file's order (config.Config.IssueRoles); the loader refuses any other.
	var claude []string
	for _, role := range cfg.IssueRoles() {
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

// checkConfig is `legion config check`: every refusal the configuration's read at
// boot makes, through the loader that runs neither GitHub App's private_key_command nor any
// secretsd read, then every refusal boot makes from the configuration, the environment and the
// files they name before it writes anything (daemon.CheckStart, the reads boot's own prepare
// starts with, the daemon's own NATS credential among them, then the store's refusals of a
// postgres_dsn, which daemon.CheckStart lists), and nothing else: no store connection, no team, no
// file written, and no process but `mise where <tool>` when a tmux configuration's omp_invocation
// names a mise tool. Under dispatch_token_broker it reads the transition token's file where the
// file names one, and no identity variable: the trade at the secrets broker is boot's alone
// (dispatch://INFRA-4425 R1). Each refusal is written to stderr through redact.PrintRefusal, as `legion
// start` writes its own, so a URL a refusal quotes loses its query and its userinfo in both
// commands. The OK line names the design-gate steps the file resolved to, in the order it named
// them (`design-gate-steps=`, `none` for a deployment that gates none), each NATS nkey seed's
// public key when there is one, never the seed, and the account the daemon's service token names
// (`nats-daemon-service-account=`) when nats_daemon_service_token_file, or
// NATS_DAEMON_SERVICE_TOKEN_FILE in its place, is set, never the token.
// Right after it comes one line per loader warning (config.Config.Warnings) — a key the file
// still sets that this daemon no longer reads, whether a project sets it or the file does at its
// top level, and a project's `default_steps` that leave the work of its task with no step that
// attests it — in the words boot logs it with: what the key or the steps would have been refused
// for, and what to change. A deprecation is the first thing an operator reads that way, and the
// exit stays 0, since such a key is ignored and such steps taken, never refused. Then one line per
// warning boot logs of what the file configures that the daemon takes and warns of
// (daemon.CheckStart): under kubernetes, an operator pod volume named as the slot volume of an
// agent an issue's plan can name beside its role's own, such as `state-implementer-2`
// (sandbox.PodVolumeWarnings), so the exit stays 0 there too.
// Then per project, in key order: one line naming its `production_check` and what the word
// decides (productionCheckLine), so an operator reads back which projects open a production
// check at a merge, one naming its `default_steps` (defaultStepsLine), so an operator reads back
// the steps an issue runs when its owner gives no plan, and, for a project whose
// `watched_workflows` names entries, one naming each entry with the events it resolved to
// (watchedWorkflowsLine); a project that names none prints no such line. After them, one line
// naming the models a role an owner's plan defines may name (modelsLine of
// config.Config.ListedModels): the file's `models`, then each model a role of `roles` names, the
// list the owner is told and register_plan judges a plan by. Then, where the file sets
// `plan_guidance`, one line naming the path boot reads the owners' guidance from and who carries
// it (planGuidanceLine); a file that sets none prints no such line. Then one line per role the
// deployment defines in `roles`, in the file's order (roleLine): its type, its model, the GitHub
// App it names and its prompt file, which the check reads as boot does (config.ReadRolePrompt,
// through daemon.CheckStart). After them, one line per configured repository rename
// (`repository_renames`), so an operator reads back what the daemon will treat as one repository
// before a transfer moves the events onto the new name; a file that configures none prints no
// such line. Then one line per deployment capability the file alone leaves open, in the words
// boot logs it with
// (capabilities.Deployment.OpenFromConfiguration): a report, so the exit stays 0.
// Then, when the file sets what turns the project's pause off (pause.Unavailable: runtime: tmux,
// an idle release of 0 minutes, or a wake pacing of 0), one line `pause unavailable: <setting>`,
// and the exit stays 0: such a daemon answers every pause PAUSE_UNAVAILABLE naming that setting,
// and this is where an operator reads it before a pause is needed (decision 21 of
// dispatch://INFRA-3759). It is a line rather than a capability row, which every controller tick
// of every tmux daemon would report open.
// Then, under either runtime, the intake handler limit's line, but only when
// worker_rpc_timeout_seconds derived a limit above intake's ten-minute floor
// (daemon.IntakeHandlerLimitLine): a check of a file that leaves the floor in place says nothing
// an operator cannot read in the daemon's own default, while the boot log names the limit either
// way.
// Under kubernetes, when a pod's reservation requests less cpu or memory than its limit, one plain
// `resources:` line names those pods as Burstable (capabilities.Deployment.BurstableLine);
// a file that sets no lower request prints none, its pods all Guaranteed. Then, when the image
// probe's attempt budget is derived above slow_command_timeout_seconds (daemon.ProbeBudget), one
// plain line names the derived bound and why; then, when the file names
// runtime.kubernetes.pod.controller_service_account, one names the ServiceAccount the controller's
// pod runs as beside the one every other pod runs as, and, while the repository cache's bucket is
// set, the one a repository cache's pod runs as (controllerAccountLine); a file that names no
// controller account prints no such line, its controller running as
// runtime.kubernetes.pod.service_account; then one names the repository cache each repository a
// live record names gets, as the file settles it;
// then a last plain line names the plugin pair this daemon would install for a stale-plugin
// relaunch — the file's or the binary's — or, with neither, the gap, and, when worker_backends
// runs any role on Claude Code, one sentence more saying that such a role's plugin is the image's
// (pluginsLine); it is its own line rather than a capability row, since it would otherwise be
// open on every unreleased build. All of them run only under kubernetes, since the probe and the
// caches run only there.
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
	if line, ok := planGuidanceLine(cfg); ok {
		_, _ = fmt.Fprintln(stdout, line)
	}
	for _, role := range cfg.Roles {
		_, _ = fmt.Fprintln(stdout, roleLine(role))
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

// planGuidanceLine is the line `legion config check` prints for the owners' plan guidance:
// the path boot reads it from, resolved against the file's directory, and that it reaches each
// owner's system prompt and binds no plan. ok is false, and there is no line, while the file sets
// no `plan_guidance`.
func planGuidanceLine(cfg config.Config) (string, bool) {
	if cfg.PlanGuidancePath == "" {
		return "", false
	}
	return "plan_guidance: " + cfg.PlanGuidancePath + " — each owner's system prompt carries this guidance after its addressing; Legion requires none of it", true
}

// designGateSteps is the deployment's design-gate steps as the OK line names them: the step
// names in the order the file resolved them to, comma-separated, and `none` where the
// deployment gates no step.
func designGateSteps(steps []record.DesignStep) string {
	if len(steps) == 0 {
		return "none"
	}
	return strings.Join(record.StepNames(steps), ",")
}

// productionCheckLine is `legion config check`'s line for one project's `production_check`: the word
// the file writes (`tester` or `off`, config.Project.ProductionCheckWord) and what it decides.
// The role the key names works the check, and `off` opens none; either way the key decides only
// the checks opened after the load, never one already open, which keeps the role it opened with.
func productionCheckLine(key string, project config.Project) string {
	effect := "no production check"
	if role := project.ProductionCheck; role != "" {
		effect = fmt.Sprintf("a production check the %s works", role)
	}
	return fmt.Sprintf("projects.%s.production_check: %s — a merge that closes one of its issues opens %s",
		key, project.ProductionCheckWord(), effect)
}

// modelsLine is `legion config check`'s line for the models a role an owner's plan defines may
// name (config.Config.ListedModels), in their order, or `none` where there is no such model. Each
// is shown as the state's settings show it (config.Config.ModelsShown), so a token pasted where a
// model goes is named by its key here too, as on the role's own line (roleLine).
func modelsLine(cfg config.Config) string {
	models := cfg.ModelsShown()
	if len(models) == 0 {
		return "models: none"
	}
	return "models: " + strings.Join(models, ", ")
}

// roleLine is `legion config check`'s line for one role of `roles`: its type, its model (the
// overlay's default where the file names none, and its key where it holds a token's run,
// config.Role.ModelShown), the GitHub App it names and its prompt file as the loader resolved it.
func roleLine(role config.Role) string {
	model := role.ModelShown()
	if model == "" {
		model = "the overlay's default"
	}
	return fmt.Sprintf("roles.%s: type %s, model %s, App %s, prompt %s", role.Name, role.Type, model, role.GitHubApp, role.PromptFile)
}

// controllerAccountLine is `legion config check`'s line for runtime.kubernetes.pod.controller_service_account,
// printed only when the file names one (which only `controller: daemon` may): the ServiceAccount the
// controller's pod runs as, and the one every other pod runs as, the namespace's default when
// service_account is unset, but a repository cache's pod while the cache's bucket is set, which runs as
// the cache's own account (runtime.kubernetes.repository_cache.service_account) and is named last.
// The accounts are named together because each is an identity of its own: a secrets broker that
// grants the legion-daemon service's secrets by account grants them to the controller only when it
// names the controller's account for that service too.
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

// defaultStepsLine is `legion config check`'s line for one project's `default_steps`: the steps
// the project runs by default (config.Project.RunsByDefault, today's serial line up to the owner's
// acceptance for a project that names none), as the file would write the list (plan.Written), and
// what they decide. Public default_steps entries that join steps are refused by the loader.
func defaultStepsLine(key string, project config.Project) string {
	return fmt.Sprintf("projects.%s.default_steps: [%s] — a task whose plan block names neither steps nor a sub-owner, and the one task of an issue whose owner gives no plan or whose experiment's group takes none, runs these steps, then Legion's merge, with its retro beside it",
		key, strings.Join(plan.Written(project.RunsByDefault()), ", "))
}

// watchedWorkflowsLine is `legion config check`'s line for one project's `watched_workflows`:
// each entry with the events it resolved to (`schedule` for an entry that named none), quoted so
// its commas stay inside it, and who hears the runs: the daemon alerts on each failed one through
// its alert route, which reaches a person only where the daemon's LEGION_ALERT_TOPIC names a
// topic, which the check does not read. A project that names none gets no line, so every
// configuration without the key prints what it printed before.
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

// reservedUnder is a cpu or memory reservation as `legion config check` names it: the one quantity when
// the request is the limit, as at the defaults, and `<request> under <limit>` when the file set a
// lower request.
func reservedUnder(request, limit string) string {
	if request == limit {
		return limit
	}
	return request + " under " + limit
}
