package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/spf13/cobra"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/listenfd"
	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/api"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/daemon"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/registry"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	defaultConfigPath = "./legion.yaml"
	stopTimeout       = 30 * time.Second
	aliveInterval     = 20 * time.Millisecond
)

var requestTimeout = 60 * time.Second

func init() {
	programbound.Register(&requestTimeout)
}

var revision string

var release string

var piLegionVersion, piEnvoyVersion string

func dispatchRelease() string {
	if release != "" {
		return release
	}
	return revision
}

func helpRequested(arg string) bool {
	return arg == "-h" || arg == "-help" || arg == "--help"
}

func newVersionCommand(stdout io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "version",
		Short: "print the version and the commit the binary was built from",
		Args:  noArguments,
	}
	contracts := cmd.Flags().Bool("contracts", false, "print this build's daemon API contract, whether its entries are numbered in the order a stamp gives or by id, and each entry's id, number and slug")
	cmd.RunE = runs(func(context.Context, []string) int {
		if *contracts {
			printContracts(stdout)
			return 0
		}
		version := "(devel)"
		if release != "" {
			version = release
		} else if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
			version = info.Main.Version
		}
		if revision != "" {
			fmt.Fprintf(stdout, "legion %s commit %s\n", version, revision)
		} else {
			fmt.Fprintf(stdout, "legion %s\n", version)
		}
		if piLegionVersion != "" && piEnvoyVersion != "" {
			fmt.Fprintf(stdout, "plugins @sjawhar/pi-legion %s @sjawhar/pi-envoy %s\n", piLegionVersion, piEnvoyVersion)
		}
		return 0
	})
	return cmd
}

func printContracts(stdout io.Writer) {
	fmt.Fprintf(stdout, "contract %d\n", api.DaemonAPIVersion())
	order := "id"
	if api.ContractOrderStamped() {
		order = "stamped"
	}
	fmt.Fprintf(stdout, "order %s\n", order)
	for _, entry := range api.NumberedEntries() {
		fmt.Fprintf(stdout, "%d %d %s\n", entry.ID, entry.Number, entry.Slug)
	}
}

func configOnly(_ *cobra.Command, args []string) error {
	if len(args) > 0 {
		return usageError{fmt.Errorf("unexpected argument %q; name the configuration with --config <file>", args[0])}
	}
	return nil
}

func newStartCommand(stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "start",
		Short: "run the Legion daemon from legion.yaml in the foreground",
		Args:  configOnly,
	}
	configPath := cmd.Flags().String("config", defaultConfigPath, "path to legion.yaml")
	cmd.RunE = runs(func(ctx context.Context, _ []string) int { return start(ctx, *configPath, stderr) })
	return cmd
}

func newConfigCheckCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "check",
		Short: "check legion.yaml as `legion start` reads it, running none of its key commands, and exit without starting",
		Args:  configOnly,
	}
	configPath := cmd.Flags().String("config", defaultConfigPath, "path to legion.yaml")
	cmd.RunE = runs(func(context.Context, []string) int { return checkConfig(*configPath, stdout, stderr) })
	return cmd
}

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
	var checked daemon.CheckedNATS
	var warnings []string
	if err == nil {
		checked, warnings, err = daemon.CheckStart(cfg, os.Environ())
	}
	if err != nil {
		printRefusal(stderr, "legion config check", err)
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
	fmt.Fprintln(stdout, ok)
	for _, warning := range slices.Concat(cfg.Warnings, warnings) {
		fmt.Fprintln(stdout, warning)
	}
	for _, key := range slices.Sorted(maps.Keys(cfg.Projects)) {
		fmt.Fprintln(stdout, productionCheckLine(key, cfg.Projects[key]))
		fmt.Fprintln(stdout, defaultStepsLine(key, cfg.Projects[key]))
		if line := watchedWorkflowsLine(key, cfg.Projects[key]); line != "" {
			fmt.Fprintln(stdout, line)
		}
	}
	fmt.Fprintln(stdout, modelsLine(cfg))
	if line, ok := planGuidanceLine(cfg); ok {
		fmt.Fprintln(stdout, line)
	}
	for _, rename := range cfg.RepositoryRenames.Pairs() {
		fmt.Fprintf(stdout, "repository rename: %s and %s are one repository wherever the daemon compares a name; keep the pair configured for as long as any record names %s\n",
			rename.From, rename.To, rename.From)
	}
	deployment := daemon.Deployment(cfg)
	for _, gap := range deployment.OpenFromConfiguration() {
		fmt.Fprintln(stdout, gap.OpenLine())
	}
	if setting, unavailable := pause.Unavailable(cfg); unavailable {
		fmt.Fprintln(stdout, "pause unavailable: "+string(setting))
	}
	if line, derived := daemon.IntakeHandlerLimitLine(cfg); derived {
		fmt.Fprintln(stdout, line)
	}
	if cfg.Runtime.Name == "kubernetes" {
		if line := deployment.BurstableLine(); line != "" {
			fmt.Fprintln(stdout, "resources: "+line)
		}
		if line, derived := daemon.ProbeBudgetLine(cfg); derived {
			fmt.Fprintln(stdout, line)
		}
		if pod := cfg.Runtime.Kubernetes.Pod; pod.ControllerServiceAccount != "" {
			fmt.Fprintln(stdout, controllerAccountLine(pod, cfg.Runtime.Kubernetes.RepositoryCache))
		}
		cache := cfg.Runtime.Kubernetes.RepositoryCache
		fmt.Fprintf(stdout, "repository cache: a %s volume for each repository a live record names, fetched from GitHub every %d minutes, kept %d hours after no live record names it; its container reserves cpu %s, memory %s, ephemeral storage %s under %s\n",
			cache.Volume, cache.RefreshMinutes, cache.RetainHours, reservedUnder(cache.Resources.CPURequest, cache.Resources.CPU),
			reservedUnder(cache.Resources.MemoryRequest, cache.Resources.Memory), cache.Resources.EphemeralStorageRequest, cache.Resources.EphemeralStorage)
		fmt.Fprintln(stdout, pluginsLine(cfg))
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

func start(ctx context.Context, configPath string, stderr io.Writer) int {
	log := slog.New(slog.NewJSONHandler(stderr, redact.HandlerOptions(nil)))
	slog.SetDefault(log)

	inherited, socket, err := adoptListenFD()
	if err != nil {
		printRefusal(stderr, "legion start", err)
		return 1
	}
	if inherited != nil {
		defer inherited.Close()
	}
	cfg, err := config.Load(configPath, nil)
	if err != nil {
		printRefusal(stderr, "legion start", err)
		return 1
	}
	for _, warning := range cfg.Warnings {
		log.Warn(warning)
	}
	if inherited != nil {
		bind := listenfd.Setting{Name: "bind", Value: cfg.Bind, Set: true}
		port := listenfd.Setting{Name: "port", Value: strconv.Itoa(cfg.Port), Set: true}
		if err := socket.CheckAgainst(bind, port); err != nil {
			printRefusal(stderr, "legion start: "+configPath, err)
			return 1
		}
	}
	applyLinkedPlugins(&cfg)
	cfg.Revision = revision
	absoluteConfig, err := filepath.Abs(configPath)
	if err != nil {
		printRefusal(stderr, "legion start: resolve "+configPath, err)
		return 1
	}
	legions, err := registryPath()
	if err != nil {
		printRefusal(stderr, "legion start", err)
		return 1
	}

	held, claimed, err := registry.Claim(legions, registry.Entry{
		Team:       cfg.Project,
		ConfigPath: absoluteConfig,
		PID:        os.Getpid(),
		Port:       cfg.Port,
		Bind:       cfg.Bind,
		StateDir:   cfg.StateDir,
		StartedAt:  time.Now().UTC(),
	})
	if err != nil {
		printRefusal(stderr, "legion start", err)
		return 1
	}
	if !claimed {
		fmt.Fprintf(stderr, "legion start: %s is already running (pid %d)\n", cfg.Project, held.PID)
		return 1
	}
	defer func() {
		if err := registry.RemoveIf(legions, cfg.Project, os.Getpid()); err != nil {
			printRefusal(stderr, "legion start", err)
		}
	}()

	// Here, not in main or at the top of start: main serves the CLI and the shim too, a start
	// refused before the team's claim returns, as main_test's in-process starts do, and a second
	// Start in one process panics. The replica is the project, which every line the daemon logs
	// about itself names, since one daemon serves a project.
	eventline.Start(eventline.Daemon, cfg.Project)
	err = runDaemon(ctx, cfg, log, inherited, dispatchRelease(), func() { stopBegan(ctx) })
	// The Log's write of what it holds queued ends by the start's stop window: before the kill a
	// SIGTERM stamped, or five seconds after a stop it did not begin.
	startLines.StopLog()
	if err != nil {
		printRefusal(stderr, "legion start", err)
		return 1
	}
	return 0
}

var (
	runDaemon  = daemon.Run
	startLines eventline.StopWindow
)

func killAfterSIGTERM(ctx context.Context, grace time.Duration) func(arrived time.Time) time.Time {
	return func(arrived time.Time) time.Time {
		if status, ok := signalled(ctx); ok && status == 128+int(syscall.SIGTERM) {
			return arrived.Add(grace)
		}
		return time.Time{}
	}
}

func stopBegan(ctx context.Context) {
	if status, ok := signalled(ctx); !ok || status != 128+int(syscall.SIGTERM) {
		startLines.Begin()
	}
}

func printRefusal(stderr io.Writer, prefix string, err error) {
	fmt.Fprintf(stderr, "%s: %s\n", prefix, redact.URLCredentials(err.Error()))
}

const listenFDVariable = "LEGION_LISTEN_FD"

func adoptListenFD() (net.Listener, listenfd.Socket, error) {
	value, set := os.LookupEnv(listenFDVariable)
	if !set {
		return nil, listenfd.Socket{}, nil
	}
	socket, err := listenfd.Inspect(listenFDVariable, value)
	if err != nil {
		return nil, listenfd.Socket{}, err
	}
	listener, err := listenfd.Adopt(socket)
	if err != nil {
		return nil, listenfd.Socket{}, err
	}
	if err := os.Unsetenv(listenFDVariable); err != nil {
		_ = listener.Close()
		return nil, listenfd.Socket{}, fmt.Errorf("unset %s once its socket is adopted: %w", listenFDVariable, err)
	}
	return listener, socket, nil
}

func newStopCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "stop",
		Short: "stop the daemon registered for legion.yaml's project",
		Args:  configOnly,
	}
	configPath := cmd.Flags().String("config", defaultConfigPath, "path to legion.yaml")
	cmd.RunE = runs(func(context.Context, []string) int { return stopLegion(*configPath, stdout, stderr) })
	return cmd
}

func stopLegion(configPath string, stdout, stderr io.Writer) int {
	cfg, err := config.LoadForLookup(configPath, nil)
	if err != nil {
		printRefusal(stderr, "legion stop", err)
		return 1
	}
	entry, found, err := findLegion(cfg.Project)
	if err != nil {
		fmt.Fprintf(stderr, "legion stop: %v\n", err)
		return 1
	}
	if !found {
		fmt.Fprintf(stderr, "legion stop: no legion is registered for %s\n", cfg.Project)
		return 1
	}

	if !registry.Alive(entry.PID) {
		legions, err := registryPath()
		if err != nil {
			fmt.Fprintf(stderr, "legion stop: %v\n", err)
			return 1
		}
		if err := registry.RemoveIf(legions, cfg.Project, entry.PID); err != nil {
			fmt.Fprintf(stderr, "legion stop: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "legion %s: not running (removed the entry of pid %d, which is gone)\n",
			cfg.Project, entry.PID)
		return 0
	}
	if err := stopProcess(entry.PID); err != nil {
		fmt.Fprintf(stderr, "legion stop: %v\n", err)
		return 1
	}
	fmt.Fprintf(stdout, "legion %s: stopped (pid %d)\n", cfg.Project, entry.PID)
	return 0
}

func newStateCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "state",
		Short: "print the daemon's state: admission, the project's pause, issues, pending Dispatch status writes, the claims nothing will wake, the live records' repositories GitHub did not read or a GitHub App is missing from, the durable consumers' lag, the intake's open give-ups (--json for all of it)",
		Args:  configOnly,
	}
	c := newOperatorCall(cmd, "file holding the operator bearer the daemon's operator_token_file names, which the state read presents; the operator_token_file of the legion.yaml the command reads when it is left out", stdout, stderr)
	asJSON := cmd.Flags().Bool("json", false, "print the state as the daemon serves it")
	cmd.RunE = runs(func(ctx context.Context, _ []string) int { return runState(ctx, c, *asJSON, stdout, stderr) })
	return cmd
}

func runState(ctx context.Context, c *operatorCall, asJSON bool, stdout, stderr io.Writer) int {
	if code, ok := c.check(); !ok {
		return code
	}
	op, ok := c.connect()
	if !ok {
		return 1
	}
	if op.bearer == "" && op.configuredTokenFile != "" {
		bearer, err := config.ReadSecretPointer("operator_token_file", op.configuredTokenFile)
		if err != nil {
			printRefusal(c.stderr, c.name(), err)
			return 1
		}
		op.bearer = bearer
	}
	address := op.base
	body, err := get(ctx, address+"/legion/v1/state", op.bearer)
	if err != nil {
		fmt.Fprintf(stderr, "legion state: %v\n", err)
		return 1
	}

	if asJSON {
		if _, err := stdout.Write(body); err != nil {
			fmt.Fprintf(stderr, "legion state: %v\n", err)
			return 1
		}
		return 0
	}

	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		fmt.Fprintf(stderr, "legion state: read the state %s served: %v\n", redact.URL(address), err)
		return 1
	}
	fmt.Fprintf(stdout, "legion %s on %s — schema %d, boot %d started %s (first boot %s)\n",
		state.Daemon.Project, redact.URL(address), state.Daemon.SchemaVersion, state.Daemon.Boots,
		state.Daemon.StartedAt.Format(time.RFC3339), state.Daemon.FirstBootAt.Format(time.RFC3339))
	fmt.Fprintf(stdout, "admission: %d issues hold a slot, cap %d, %d waiting; %d live trees; %d issues\n",
		len(state.Admission.Active), state.Admission.Cap, len(state.Admission.Waiting),
		len(state.Admission.Trees), len(state.Issues))
	if slots := state.Admission.Slots; slots != nil {
		fmt.Fprintln(stdout, slots.Line)
	}
	if line := p0AdmissionLine(state.Admission); line != "" {
		fmt.Fprintln(stdout, line)
	}
	if state.Admission.Rank != nil {
		fmt.Fprintln(stdout, admissionRankLine(*state.Admission.Rank))
	}
	for _, line := range []string{pausedSummary(state.Paused), lastPauseSummary(state.LastPause)} {
		if line != "" {
			fmt.Fprintln(stdout, line)
		}
	}
	for _, line := range waitingLineLines(state.Admission.Waiting, state.Issues) {
		fmt.Fprintln(stdout, line)
	}
	fmt.Fprintln(stdout, blockedSummary(state.Admission.Blocked))
	fmt.Fprintln(stdout, heldAdmissionSummary(state.Admission.Held))
	for _, line := range experimentLines(state.Settings, state.Daemon.Project, state.Issues) {
		fmt.Fprintln(stdout, line)
	}
	fmt.Fprintln(stdout, awaitingSummary(state.Issues))
	fmt.Fprintln(stdout, checksSummary(openChecks(state.Issues)))
	fmt.Fprintln(stdout, mergeWaitsSummary(mergeWaits(state.Issues)))
	fmt.Fprintln(stdout, roundsSummary(state.Issues))
	fmt.Fprintln(stdout, openCallsSummary(state.Issues))
	fmt.Fprintln(stdout, entrySummary(state.Issues))
	for _, key := range slices.Sorted(maps.Keys(state.Issues)) {
		for _, wait := range state.Issues[key].Waits {
			fmt.Fprintf(stdout, "wait %s: %s task %s %s %d attempt %d, claim %s; declared %s; wake %s; %s\n",
				wait.ID, wait.Issue, wait.Task, wait.Kind, wait.Position, wait.Attempt, wait.Claim,
				wait.DeclaredAt.Format(time.RFC3339), wait.WakeAt.Format(time.RFC3339), terminalText(wait.WaitingOn))
		}
	}
	fmt.Fprintln(stdout, pendingSummary(state.PendingStatusWrites))
	fmt.Fprintln(stdout, heldSummary(state.HeldOutboxRows))
	for _, line := range branchRefusedLines(state.Issues) {
		fmt.Fprintln(stdout, line)
	}
	fmt.Fprintln(stdout, strandedSummary(state.StrandedClaims, strandedSuspenders(ctx, op, state.StrandedClaims)))
	if wakes := wakesWaitingSummary(state.WakesWaiting); wakes != "" {
		fmt.Fprintln(stdout, wakes)
	}
	for _, line := range repositoryLines(state.Repositories.Live) {
		fmt.Fprintln(stdout, line)
	}
	for _, line := range webhookAppLines(state.Repositories.WithoutWebhookApp) {
		fmt.Fprintln(stdout, line)
	}
	fmt.Fprintln(stdout, consumerNamesLine(state.Settings))
	for _, line := range consumerLines(state.Consumers, state.Daemon.StartedAt, time.Now()) {
		fmt.Fprintln(stdout, line)
	}
	for _, line := range intakeGiveUpLines(state.IntakeGiveUps) {
		fmt.Fprintln(stdout, line)
	}
	return 0
}

func blockedSummary(blocked []api.BlockedIssue) string {
	if len(blocked) == 0 {
		return "blocked on Dispatch links: none"
	}
	waits := make([]string, len(blocked))
	for i, issue := range blocked {
		waits[i] = issue.Issue + " waits on " + strings.Join(issue.BlockedBy, ", ")
		if issue.Cycle != "" {
			waits[i] += " cycle " + issue.Cycle
		}
	}
	return fmt.Sprintf("blocked on Dispatch links: %d — %s", len(blocked), strings.Join(waits, "; "))
}

func heldAdmissionSummary(held []api.HeldIssue) string {
	if len(held) == 0 {
		return "admission.held: none"
	}
	counts := map[record.HeldReason]int{}
	for _, issue := range held {
		counts[issue.Reason]++
	}
	words := make([]string, 0, len(counts))
	add := func(reason record.HeldReason, count int) {
		words = append(words, fmt.Sprintf("%s %d", reason, count))
	}
	for _, reason := range record.HeldReasons {
		if count, ok := counts[reason]; ok {
			add(reason, count)
			delete(counts, reason)
		}
	}
	for _, reason := range slices.Sorted(maps.Keys(counts)) {
		add(reason, counts[reason])
	}
	noun := "issues"
	if len(held) == 1 {
		noun = "issue"
	}
	return fmt.Sprintf("admission.held: %d %s — %s", len(held), noun, strings.Join(words, ", "))
}

func admissionRankLine(rank api.AdmissionRankView) string {
	if rank.ReadAt == nil {
		if rank.Unread != nil {
			return "rank: not read yet: " + rank.Unread.Reason
		}
		return "rank: not read yet"
	}
	line := fmt.Sprintf("rank: %s, read %s", strings.ReplaceAll(string(rank.Setting), "_", " "),
		rank.ReadAt.UTC().Format(time.RFC3339Nano))
	if rank.Unread != nil {
		line += "; unread: " + rank.Unread.Reason
	}
	return line
}

func waitingLineLines(waiting []string, issues map[string]api.Issue) []string {
	if len(waiting) == 0 {
		return []string{"waiting line: none"}
	}
	rendered := false
	for _, key := range waiting {
		if view := issues[key].WaitingLine; view != nil && view.Reason != "" {
			rendered = true
			break
		}
	}
	if !rendered {
		return []string{"waiting line: the daemon sent no reasons at this caller's contract"}
	}
	named := waiting
	if len(named) > waitingLineNamedCap {
		named = named[:waitingLineNamedCap]
	}
	lines := make([]string, 0, len(named)+2)
	lines = append(lines, fmt.Sprintf("waiting line: %d", len(waiting)))
	for _, key := range named {
		view := issues[key].WaitingLine
		if view == nil {
			lines = append(lines, "  "+key+": the daemon sent no place for this issue")
			continue
		}
		lines = append(lines, fmt.Sprintf("  %s %d of %d, %s: %s", key, view.Place, view.Length, view.Part, view.Reason))
	}
	if len(waiting) > waitingLineNamedCap {
		lines = append(lines, fmt.Sprintf("  and %d more", len(waiting)-waitingLineNamedCap))
	}
	return lines
}

const waitingLineNamedCap = 10

func experimentLines(settings api.Settings, project string, issues map[string]api.Issue) []string {
	declared := settings.Projects[project].DeclaredExperiments(project)
	counts := make(map[string]map[armDraw]int, len(declared))
	count := func(experiment string, draw armDraw) {
		held, counted := counts[experiment]
		if !counted {
			held = map[armDraw]int{}
			counts[experiment] = held
		}
		held[draw]++
	}
	for _, issue := range issues {
		if len(issue.Assignments) == 0 {
			if issue.MemoryGroup != "" {
				count(config.MemoryExperimentName, armDraw{variant: issue.MemoryGroup, mode: issue.MemoryDrawMode})
			}
			continue
		}
		for _, assignment := range issue.Assignments {
			if assignment.DrawnAt == nil || assignment.Plan == string(config.PlanGroupDefault) && assignment.OwnerPlanSelected {
				continue
			}
			count(assignment.Experiment, armDraw{variant: assignment.Variant, mode: assignment.Mode})
		}
	}
	lines := make([]string, len(declared))
	for i, experiment := range declared {
		lines[i] = experimentLine(experiment.Name, counts[experiment.Name])
	}
	return lines
}

type armDraw struct{ variant, mode string }

func (d armDraw) label() string {
	if d.variant == "" {
		return "none"
	}
	return d.variant
}

func experimentLine(name string, counts map[armDraw]int) string {
	held := 0
	for _, count := range counts {
		held += count
	}
	if held == 0 {
		return name + ": none"
	}
	draws := slices.SortedFunc(maps.Keys(counts), func(a, b armDraw) int {
		return cmp.Or(cmp.Compare(a.label(), b.label()), cmp.Compare(a.mode, b.mode))
	})
	named := make([]string, len(draws))
	for i, draw := range draws {
		named[i] = fmt.Sprintf("%d %s (%s)", counts[draw], draw.label(), draw.mode)
	}
	noun := "issues"
	if held == 1 {
		noun = "issue"
	}
	return fmt.Sprintf("%s: %d %s — %s", name, held, noun, strings.Join(named, ", "))
}

func awaitingSummary(issues map[string]api.Issue) string {
	var keys []string
	standing := 0
	for key, issue := range issues {
		if issue.WaitingOn == nil {
			continue
		}
		keys = append(keys, key)
		if issue.WaitingOn.AnsweredAt != nil && issue.WaitingLine != nil {
			standing++
		}
	}
	if len(keys) == 0 {
		return "roots waiting on a person: none"
	}
	slices.Sort(keys)
	waits := make([]string, len(keys))
	for i, key := range keys {
		wait := issues[key].WaitingOn
		on := "ask " + wait.Ask
		if wait.Kind == "gate" {
			on = fmt.Sprintf("spec version %d of %s", wait.GateVersion, wait.ArtifactID)
		}
		state := "unanswered"
		if wait.AnsweredAt != nil {
			state = fmt.Sprintf("answered at %s (%s)", wait.AnsweredAt.UTC().Format(time.RFC3339), wait.AnsweredBy)
		}
		waits[i] = key + " waits on " + on + ", " + state
	}
	return fmt.Sprintf("roots waiting on a person: %d, %d answered and standing in the admission line — %s",
		len(keys), standing, strings.Join(waits, "; "))
}

func pendingSummary(pending []api.PendingStatusWrite) string {
	if len(pending) == 0 {
		return "pending Dispatch status writes: none"
	}
	oldest := pending[0]
	next := oldest.NextAt.UTC().Format(time.RFC3339)
	if oldest.Attempts == 0 {
		return fmt.Sprintf("pending Dispatch status writes: %d; the oldest, for %s, has not run yet, next at %s", len(pending), oldest.Issue, next)
	}
	return fmt.Sprintf("pending Dispatch status writes: %d; the oldest, for %s, has failed %d attempts, next at %s: %s",
		len(pending), oldest.Issue, oldest.Attempts, next, oldest.LastError)
}

type issueCheck struct {
	issue string
	check api.CheckView
}

func openChecks(issues map[string]api.Issue) []issueCheck {
	var checks []issueCheck
	for key, issue := range issues {
		if len(issue.ProductionChecks) == 0 && issue.Check != nil {
			checks = append(checks, issueCheck{issue: key, check: *issue.Check})
		}
		for _, check := range issue.ProductionChecks {
			checks = append(checks, issueCheck{issue: key, check: check})
		}
	}
	slices.SortFunc(checks, func(a, b issueCheck) int {
		return cmp.Or(a.check.OpenedAt.Compare(b.check.OpenedAt), cmp.Compare(a.issue, b.issue))
	})
	return checks
}

func checksSummary(checks []issueCheck) string {
	if len(checks) == 0 {
		return "open production checks: none"
	}
	oldest := checks[0]
	merge := oldest.check.MergeCommit
	if len(merge) > 7 {
		merge = merge[:7]
	}
	if merge == "" {
		merge = "an unrecorded merge"
	}
	look := fmt.Sprintf("look %d", oldest.check.Looks)
	if wake := oldest.check.LastWake; wake != nil {
		look += fmt.Sprintf(" woken by %s at %s", wake.Kind, wake.At.UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("open production checks: %d; the oldest, %s #%d at %s, worked by the %s, %s, next look %s",
		len(checks), oldest.issue, oldest.check.PullRequest, merge, oldest.check.Role, look, oldest.check.NextWakeAt.UTC().Format(time.RFC3339))
}

type issueMergeWait struct {
	issue string
	wait  api.MergeWaitView
	pull  *api.PullRequestView
	own   *api.PullRequestView
}

func mergeWaits(issues map[string]api.Issue) []issueMergeWait {
	var waits []issueMergeWait
	for key, issue := range issues {
		if issue.MergeWait != nil {
			var pull *api.PullRequestView
			if len(issue.Tasks) > 0 {
				tasks := make([]plan.Task, len(issue.Tasks))
				for i := range issue.Tasks {
					task := &issue.Tasks[i]
					tasks[i] = plan.Task{ID: task.ID, Needs: task.Needs}
				}
				if sinks := plan.Sinks(tasks); len(sinks) == 1 {
					for i := range issue.Tasks {
						task := &issue.Tasks[i]
						if task.ID == sinks[0] && task.PullRequest != nil && reflect.DeepEqual(task.MergeWait, issue.MergeWait) {
							pull = task.PullRequest
							break
						}
					}
				}
			}
			if pull == nil {
				pull = issue.PullRequest
				if i := slices.IndexFunc(issue.PullRequests, func(p api.SetPullRequestView) bool { return p.Head == issue.MergeWait.WaitsOn }); i >= 0 {
					pull = &issue.PullRequests[i].PullRequestView
				}
			}
			waits = append(waits, issueMergeWait{issue: key, wait: *issue.MergeWait, pull: pull, own: issue.PullRequest})
		}
	}
	slices.SortFunc(waits, func(a, b issueMergeWait) int {
		return cmp.Or(olderHead(a.wait.HeadUpdatedAt, b.wait.HeadUpdatedAt), cmp.Compare(a.issue, b.issue))
	})
	return waits
}

func olderHead(a, b *time.Time) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return 1
	case b == nil:
		return -1
	}
	return a.Compare(*b)
}

func mergeWaitsSummary(waits []issueMergeWait) string {
	if len(waits) == 0 {
		return "merge waits: none"
	}
	oldest := waits[0]
	head := oldest.wait.WaitsOn
	if len(head) > 7 {
		head = head[:7]
	}
	number := "#unrecorded"
	if pull := oldest.pull; pull != nil {
		number = "#" + strconv.Itoa(pull.Number)
		if oldest.own != nil && !strings.EqualFold(pull.Repo, oldest.own.Repo) {
			number = pull.Repo + number
		}
	}
	var reading string
	state, at := oldest.wait.MergeState, oldest.wait.StateReadAt
	switch {
	case state != "" && at != nil:
		reading = "GitHub said " + state + ", read " + at.UTC().Format(time.RFC3339)
	case state != "":
		reading = "GitHub said " + state + ", read time not recorded"
	case at != nil:
		reading = "read " + at.UTC().Format(time.RFC3339) + " with no merge state"
	default:
		reading = "no read recorded for this head"
	}
	return fmt.Sprintf("merge waits: %d; the oldest head, %s %s, head %s, %s",
		len(waits), oldest.issue, number, head, reading)
}

type issueRound struct {
	issue string
	round string
	roles []string
}

func openRounds(issues map[string]api.Issue) []issueRound {
	rounds := map[string]*issueRound{}
	var keys []string
	add := func(issue, label string, view api.ClaimView) {
		if view.UpdateRound == "" {
			return
		}
		key := issue + " " + view.UpdateRound
		if _, open := rounds[key]; !open {
			rounds[key] = &issueRound{issue: issue, round: view.UpdateRound}
			keys = append(keys, key)
		}
		named := label
		if view.UpdateHead != "" {
			named += " answered at " + strconv.Quote(view.UpdateHead)
		}
		rounds[key].roles = append(rounds[key].roles, named)
	}
	eachStateClaim(issues, add)
	slices.Sort(keys)
	open := make([]issueRound, len(keys))
	for i, key := range keys {
		open[i] = *rounds[key]
	}
	return open
}

func roundsSummary(issues map[string]api.Issue) string {
	rounds := openRounds(issues)
	if len(rounds) == 0 {
		return "open update rounds: none"
	}
	named := make([]string, len(rounds))
	for i, round := range rounds {
		named[i] = fmt.Sprintf("%s on %s: %s", round.issue, round.round, strings.Join(round.roles, ", "))
	}
	return fmt.Sprintf("open update rounds: %d — %s", len(rounds), strings.Join(named, "; "))
}

type claimCall struct {
	issue string
	role  string
	step  api.StepView
}

func openCalls(issues map[string]api.Issue) []claimCall {
	var calls []claimCall
	open := func(issue, label string, view api.ClaimView) {
		if view.State != string(supervise.StateWorking) || openCallWord(view.Step) == "" {
			return
		}
		calls = append(calls, claimCall{issue: issue, role: label, step: *view.Step})
	}
	eachStateClaim(issues, open)
	slices.SortFunc(calls, func(a, b claimCall) int {
		return cmp.Or(cmp.Compare(a.issue, b.issue), cmp.Compare(a.role, b.role))
	})
	return calls
}

func eachStateClaim(issues map[string]api.Issue, visit func(issueKey, label string, view api.ClaimView)) {
	for key, issue := range issues {
		if len(issue.Claims) > 0 {
			for _, token := range slices.Sorted(maps.Keys(issue.Claims)) {
				entry := issue.Claims[token]
				visit(key, string(entry.Role)+" "+string(token), entry.Claim)
			}
			continue
		}
		if issue.Architect != nil {
			visit(key, string(legionclaim.RoleArchitect), *issue.Architect)
		}
		for _, role := range slices.Sorted(maps.Keys(issue.Workers)) {
			visit(key, string(role), issue.Workers[role].Claim)
		}
	}
}

func openCallsSummary(issues map[string]api.Issue) string {
	calls := openCalls(issues)
	if len(calls) == 0 {
		return "agents in a tool call: none"
	}
	named := make([]string, len(calls))
	for i, call := range calls {
		named[i] = fmt.Sprintf("%s %s %s", call.issue, call.role, strconv.Quote(openCallWord(&call.step)))
	}
	return fmt.Sprintf("agents in a tool call: %d — %s", len(calls), strings.Join(named, "; "))
}

func heldSummary(held []api.HeldOutboxRow) string {
	if len(held) == 0 {
		return "held lifecycle rows: none"
	}
	longest := slices.MaxFunc(held, func(a, b api.HeldOutboxRow) int { return cmp.Compare(a.WaitedSeconds, b.WaitedSeconds) })
	return fmt.Sprintf("held lifecycle rows: %d; the longest waiting, %s row %d of %s, has waited %s behind row %d",
		len(held), longest.Kind, longest.ID, longest.Issue, time.Duration(longest.WaitedSeconds)*time.Second, longest.WaitsOn)
}

func branchRefusedLines(issues map[string]api.Issue) []string {
	var lines []string
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		refused := issues[key].BranchRefused
		if refused == nil {
			continue
		}
		lines = append(lines, fmt.Sprintf("  %s row %d, %s refused as %s at %s: %s",
			key, refused.Row, refused.Write, refused.Kind, refused.At.UTC().Format(time.RFC3339), terminalText(refused.Reason)))
	}
	if len(lines) == 0 {
		return []string{"refused issue branches: none"}
	}
	return append([]string{fmt.Sprintf("refused issue branches: %d", len(lines))}, lines...)
}

var strandedPhrases = map[api.StrandedMove]string{
	api.StrandedResume:           "resume",
	api.StrandedSuspendedWorkers: "suspended workers, each brought back as its suspendedBy calls for (legion claims list --json)",
	api.StrandedReleasedNoResume: "released, woken over ten minutes ago and the pod never came back",
	api.StrandedRetry:            "failed, retry",
	api.StrandedWorkflowStart:    "failed or retired, needs a workflow start: the architect's retry_or_escalate of a held phase, a transition into the phase, or a tree close and re-admission",
}

func strandedSummary(stranded []api.StrandedClaim, suspended api.Suspenders) string {
	if len(stranded) == 0 {
		return "claims nothing will wake: none"
	}
	grouped := api.StrandedByMove(stranded, suspended)
	var groups []string
	for _, move := range api.StrandedMoves() {
		if named := grouped[move]; len(named) > 0 {
			groups = append(groups, strandedPhrases[move]+" "+strings.Join(named, ", "))
		}
	}
	return fmt.Sprintf("claims nothing will wake: %d — %s", len(stranded), strings.Join(groups, "; "))
}

type entryBehind struct {
	issue, task  string
	role         legionclaim.Role
	numbered     bool
	entry, given int64
	arms         []record.ArchitectStallArm
}

func entriesBehind(issues map[string]api.Issue) []entryBehind {
	var behind []entryBehind
	for _, key := range slices.Sorted(maps.Keys(issues)) {
		issue := issues[key]
		if legionclaim.IsTreeRoot(key, issue.Tree) {
			if len(issue.ArchitectStalls) == 0 {
				continue
			}
			row := entryBehind{issue: key, role: legionclaim.RoleArchitect, arms: issue.ArchitectStalls}
			if entry, given, works := architectEntry(issue); works {
				row.numbered, row.entry, row.given = true, entry, given
			}
			behind = append(behind, row)
			continue
		}
		if phaseWorkerBehind(issue.PhaseEntryRole, issue.PhaseEntry, issue.GivenEntry) {
			behind = append(behind, entryBehind{issue: key, role: issue.PhaseEntryRole, numbered: true, entry: issue.PhaseEntry, given: issue.GivenEntry})
		}
		for _, task := range issue.Tasks {
			if phaseWorkerBehind(task.PhaseEntryRole, task.PhaseEntry, task.GivenEntry) {
				behind = append(behind, entryBehind{issue: key, task: task.ID, role: task.PhaseEntryRole, numbered: true,
					entry: task.PhaseEntry, given: task.GivenEntry})
			}
		}
	}
	return behind
}

func phaseWorkerBehind(role legionclaim.Role, entry, given int64) bool {
	return role != "" && role != legionclaim.RoleArchitect && entry != given
}

func architectEntry(issue api.Issue) (entry, given int64, works bool) {
	if issue.PhaseEntryRole == legionclaim.RoleArchitect {
		return issue.PhaseEntry, issue.GivenEntry, true
	}
	for _, task := range issue.Tasks {
		if task.PhaseEntryRole == legionclaim.RoleArchitect {
			return task.PhaseEntry, task.GivenEntry, true
		}
	}
	return 0, 0, false
}

func entrySummary(issues map[string]api.Issue) string {
	behind := entriesBehind(issues)
	if len(behind) == 0 {
		return "roles not given their phase entry, and roots a wake names: none"
	}
	named := make([]string, len(behind))
	for i, row := range behind {
		parts := make([]string, 0, 2+len(row.arms))
		if row.numbered {
			parts = append(parts, fmt.Sprintf("entry %d", row.entry), fmt.Sprintf("given %d", row.given))
		}
		for _, arm := range row.arms {
			parts = append(parts, arm.Words())
		}
		if row.task != "" {
			named[i] = fmt.Sprintf("%s task %s %s: %s", row.issue, row.task, row.role, strings.Join(parts, ", "))
		} else {
			named[i] = fmt.Sprintf("%s %s: %s", row.issue, row.role, strings.Join(parts, ", "))
		}
	}
	return fmt.Sprintf("roles not given their phase entry, and roots a wake names: %d — %s",
		len(behind), strings.Join(named, "; "))
}

func wakesWaitingSummary(wakes []api.WakeWaiting) string {
	if len(wakes) == 0 {
		return ""
	}
	held := make([]string, len(wakes))
	for i, wake := range wakes {
		held[i] = fmt.Sprintf("%s %s due %s", wake.Claim, wake.Kind, wake.DueAt.Format(time.RFC3339))
	}
	return fmt.Sprintf("wakes waiting: %d — %s", len(wakes), strings.Join(held, "; "))
}

func strandedSuspenders(ctx context.Context, op operator, stranded []api.StrandedClaim) api.Suspenders {
	if len(stranded) == 0 || op.bearer == "" {
		return nil
	}
	timed, cancel := context.WithTimeout(ctx, programbound.Of(&requestTimeout))
	defer cancel()
	list, ok, err := everyClaimPaged(func(path string) ([]byte, bool) {
		status, answer, err := op.do(timed, http.MethodGet, path, nil)
		return answer, err == nil && status/100 == 2
	}, json.Unmarshal)
	if !ok || err != nil {
		return nil
	}
	return api.SuspendersOfOperatorClaims(list.Claims)
}

func repositoryLines(live []api.LiveRepositoryView) []string {
	var lines []string
	for _, repo := range live {
		var why []string
		for _, reason := range []string{repo.ReadError, repo.NotInstalled()} {
			if reason != "" {
				why = append(why, reason)
			}
		}
		if len(why) == 0 {
			continue
		}
		name := repo.Repo
		if repo.ServedAs != "" {
			name += " (served as " + repo.ServedAs + ")"
		}
		lines = append(lines, "repository "+name+": "+strings.Join(why, "; "))
	}
	return lines
}

func webhookAppLines(gaps []api.WebhookAppGapView) []string {
	if gaps == nil {
		return nil
	}
	if len(gaps) == 0 {
		return []string{"webhook App missing: none"}
	}
	lines := make([]string, len(gaps))
	for i, gap := range gaps {
		lines[i] = "webhook App missing on " + gap.Repo + ": " + gap.Reason
	}
	return lines
}

func consumerNamesLine(settings api.Settings) string {
	mode := settings.ConsumerNames
	if mode == "" {
		mode = consumernames.ModeFixed
	}
	return "durable consumer names: " + string(mode)
}

func consumerLines(consumers []api.ConsumerLagView, startedAt, now time.Time) []string {
	if len(consumers) == 0 {
		return []string{"durable consumers: none"}
	}
	lines := make([]string, len(consumers))
	for i, consumer := range consumers {
		line := "consumer " + consumer.Name + ": "
		if consumer.Unavailable != "" && consumer.Waiting == 0 {
			lines[i] = line + "unavailable: " + consumer.Unavailable
			continue
		}
		switch {
		case consumer.Waiting == 0:
			line += "0 waiting"
		case consumer.OldestAgeSeconds != nil:
			line += fmt.Sprintf("%d waiting, oldest %s", consumer.Waiting, time.Duration(*consumer.OldestAgeSeconds)*time.Second)
		default:
			line += fmt.Sprintf("%d waiting, oldest unknown", consumer.Waiting)
		}
		if consumer.Stalled {
			if consumer.LastHandledAt != nil {
				line += fmt.Sprintf("; STALLED: none handled for %s, the last at %s",
					now.Sub(*consumer.LastHandledAt).Truncate(time.Second), consumer.LastHandledAt.UTC().Format(time.RFC3339))
			} else {
				line += fmt.Sprintf("; STALLED: none handled for %s, none since the daemon started at %s",
					now.Sub(startedAt).Truncate(time.Second), startedAt.UTC().Format(time.RFC3339))
			}
		}
		if consumer.Unavailable != "" {
			line += "; unavailable: " + consumer.Unavailable
		}
		lines[i] = line
	}
	return lines
}

const plainStateGiveUps = 10

func intakeGiveUpLines(giveUps api.IntakeGiveUpsView) []string {
	if len(giveUps.Consumers) == 0 {
		return []string{"intake give-ups: none"}
	}
	listed := giveUps.Newest[:min(len(giveUps.Newest), plainStateGiveUps)]
	lines := make([]string, 0, len(giveUps.Consumers)+len(listed))
	for _, consumer := range giveUps.Consumers {
		lines = append(lines, fmt.Sprintf("intake give-ups %s: %d open, newest seq %d", consumer.Name, consumer.Open, consumer.NewestSeq))
	}
	for _, giveUp := range listed {
		firstLine, _, _ := strings.Cut(giveUp.LastError, "\n")
		lines = append(lines, fmt.Sprintf("intake give-up %d %s %s seq %d gave up %s after %d deliveries (%s): %s",
			giveUp.ID, giveUp.Consumer, terminalText(giveUp.Subject), giveUp.StreamSeq, giveUp.GaveUpAt.UTC().Format(time.RFC3339),
			giveUp.Deliveries, giveUp.Reason, terminalText(firstLine)))
	}
	return lines
}

func terminalText(text string) string {
	first := strings.IndexFunc(text, func(r rune) bool { return !unicode.IsPrint(r) })
	if first < 0 {
		return text
	}
	var shown strings.Builder
	shown.WriteString(text[:first])
	for _, r := range text[first:] {
		if unicode.IsPrint(r) {
			shown.WriteRune(r)
			continue
		}
		quoted := strconv.QuoteRune(r)
		shown.WriteString(quoted[1 : len(quoted)-1])
	}
	return shown.String()
}

func stateAddress(configPath string, port int) (string, *config.Config, error) {
	if configPath == "" && port != 0 {
		return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil, nil
	}
	if configPath == "" {
		configPath = defaultConfigPath
	}
	cfg, err := config.LoadForLookup(configPath, nil)
	if err != nil {
		return "", nil, err
	}
	if port == 0 {
		port = cfg.Port
	}
	return net.JoinHostPort(dialHost(cfg.Bind), strconv.Itoa(port)), &cfg, nil
}

func newLegionsCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "legions",
		Short: "list the daemons registered on this machine",
		Args:  noArguments,
	}
	asJSON := cmd.Flags().Bool("json", false, "print the registry as JSON")
	cmd.RunE = runs(func(context.Context, []string) int { return runLegions(*asJSON, stdout, stderr) })
	return cmd
}

func runLegions(asJSON bool, stdout, stderr io.Writer) int {
	legions, err := registryPath()
	if err != nil {
		fmt.Fprintf(stderr, "legion legions: %v\n", err)
		return 1
	}
	entries, err := registry.Read(legions)
	if err != nil {
		fmt.Fprintf(stderr, "legion legions: %v\n", err)
		return 1
	}

	if asJSON {
		if entries == nil {
			entries = []registry.Entry{}
		}
		encoded, err := json.MarshalIndent(entries, "", "  ")
		if err != nil {
			fmt.Fprintf(stderr, "legion legions: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "%s\n", encoded)
		return 0
	}
	for _, entry := range entries {
		fmt.Fprintf(stdout, "%s %d %d %s\n",
			entry.Team, entry.PID, entry.Port, entry.StartedAt.Format(time.RFC3339))
	}
	return 0
}

func exactWords(n int, what string) cobra.PositionalArgs {
	return func(_ *cobra.Command, args []string) error {
		if len(args) != n {
			return usageError{fmt.Errorf("name %s (got %d words)", what, len(args))}
		}
		return nil
	}
}

func newStatusCommand(stdout, stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "status <team>",
		Short: "say whether a team's daemon is running",
		Args:  exactWords(1, "one team"),
		RunE: runs(func(ctx context.Context, args []string) int {
			return runStatus(ctx, args[0], stdout, stderr)
		}),
	}
}

func runStatus(ctx context.Context, team string, stdout, stderr io.Writer) int {
	entry, found, err := findLegion(team)
	if err != nil {
		fmt.Fprintf(stderr, "legion status: %v\n", err)
		return 1
	}
	if !found || !registry.Alive(entry.PID) {
		fmt.Fprintf(stdout, "legion %s: not running\n", team)
		return 0
	}
	address := net.JoinHostPort(dialHost(entry.Bind), strconv.Itoa(entry.Port))
	if _, err := get(ctx, "http://"+address+"/healthz", ""); err != nil {
		fmt.Fprintf(stderr, "legion %s: pid %d is alive but %s did not answer: %v\n",
			team, entry.PID, address, err)
		return 1
	}
	fmt.Fprintf(stdout, "legion %s: running — pid %d, port %d, healthy, started %s\n",
		team, entry.PID, entry.Port, entry.StartedAt.Format(time.RFC3339))
	return 0
}

func dialHost(bind string) string {
	switch bind {
	case "", "0.0.0.0", "::", "[::]":
		return "127.0.0.1"
	}
	return bind
}

func newRestartCommand(stderr io.Writer) *cobra.Command {
	return &cobra.Command{
		Use:   "restart <team>",
		Short: "stop a registered daemon and start it again from the configuration it recorded",
		Args:  exactWords(1, "one team"),
		RunE: runs(func(ctx context.Context, args []string) int {
			return runRestart(ctx, args[0], stderr)
		}),
	}
}

func runRestart(ctx context.Context, team string, stderr io.Writer) int {
	entry, found, err := findLegion(team)
	if err != nil {
		fmt.Fprintf(stderr, "legion restart: %v\n", err)
		return 1
	}
	if !found {
		fmt.Fprintf(stderr, "legion restart: no legion is registered for %s\n", team)
		return 1
	}
	if registry.Alive(entry.PID) {
		if err := stopProcess(entry.PID); err != nil {
			fmt.Fprintf(stderr, "legion restart: %v\n", err)
			return 1
		}
	}
	return start(ctx, entry.ConfigPath, stderr)
}

func stopProcess(pid int) error {
	if f := fault.ProcKillError(syscall.Kill(pid, syscall.SIGTERM)); f != nil && f.Class != fault.Gone {
		return fmt.Errorf("signal pid %d: %w", pid, f.Err)
	}
	deadline := time.Now().Add(stopTimeout)
	for registry.Alive(pid) {
		if time.Now().After(deadline) {
			return fmt.Errorf("pid %d is still running %s after SIGTERM", pid, stopTimeout)
		}
		time.Sleep(aliveInterval)
	}
	return nil
}

func registryPath() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find the home directory the legions registry lives under: %w", err)
	}
	return registry.Path(nil, home), nil
}

func findLegion(team string) (registry.Entry, bool, error) {
	legions, err := registryPath()
	if err != nil {
		return registry.Entry{}, false, err
	}
	return registry.Find(legions, team)
}

func get(ctx context.Context, route, bearer string) ([]byte, error) {
	budget := programbound.Of(&requestTimeout)
	timed, cancel := context.WithTimeout(ctx, budget)
	defer cancel()
	began := time.Now()
	shown := redact.URL(route)
	refuse := func(err error) error {
		if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
			return fmt.Errorf("read %s: no answer in %s, past the %s this command allows one read of a daemon's API",
				shown, time.Since(began).Round(time.Millisecond), budget)
		}
		return fmt.Errorf("read %w", redact.RequestError(daemonServer, route, err))
	}
	request, err := http.NewRequestWithContext(timed, http.MethodGet, route, nil)
	if err != nil {
		return nil, refuse(err)
	}
	if bearer != "" {
		request.Header.Set("Authorization", "Bearer "+bearer)
	}
	response, err := daemonClient().Do(request)
	if err != nil {
		return nil, refuse(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		return nil, refuse(err)
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s answered %d: %s", shown, response.StatusCode, strings.TrimSpace(string(body)))
	}
	return body, nil
}

func processEnvironment() map[string]string {
	return environmentOf(os.Environ())
}

func environmentOf(environ []string) map[string]string {
	env := make(map[string]string, len(environ))
	for _, pair := range environ {
		if name, value, ok := strings.Cut(pair, "="); ok {
			env[name] = value
		}
	}
	return env
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	startLines.Watch(ctx, killAfterSIGTERM(ctx, stopTimeout))
	os.Exit(run(ctx, os.Args, os.Stdout, os.Stderr))
}
