package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"
	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/bundle"
	"github.com/sjawhar/legion/daemon/internal/agentsession/compact"
	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/mcpclient"
	"github.com/sjawhar/legion/daemon/internal/agentsession/modelcall"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/cli"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func init() {
	registerHarnessCommand(newHarnessRunCommand)
	registerHarnessCommand(newHarnessDriverCommand)
	registerHarnessCommand(newHarnessExecutorCommand)
	registerHarnessCommand(newHarnessMigrateCommand)
}

type routeFlags struct {
	modelsFile                string
	agentsDir                 string
	skillDirs                 []string
	models                    *agentdef.ModelTable
	quotas                    []modelcall.Quota
	prices                    map[string]agentloop.Price
	budgets                   driver.DailyBudgets
	extensions                bundle.Config
	toolUser, toolUserSetting string
}

type driverFlags struct {
	routeFlags
	owner                string
	lease, renew, stop   time.Duration
	executorCallTimeout  time.Duration
	toolEnv              []string
	toolSecretEnv        []string
	compactAt            int
	compactionOrder      []string
	outputTokens         int
	maxModelSteps        int
	maxActiveDescendants int
	costLimit            float64
	memoryBudget         int
}

func (f *routeFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.modelsFile, "models-file", "", "the YAML model table: providers (api, base_url, token_file, account, api_version, models with price, vision, image_limit, remote_compaction, context_window, output_limit, tool_changes, output_tokens, thinking_tokens) and roles")
	cmd.Flags().StringVar(&f.agentsDir, "agents-dir", "", "the directory of agent definitions, one <name>.md each")
	cmd.Flags().StringArrayVar(&f.skillDirs, "skills-dir", nil, "a directory of skills, one <name>/SKILL.md each; repeatable, and the first that holds a skill wins")
}

func (f *driverFlags) register(cmd *cobra.Command) {
	f.routeFlags.register(cmd)
	cmd.Flags().StringVar(&f.owner, "owner", "", "the name this driver takes leases under; <host>-<pid> when empty")
	cmd.Flags().DurationVar(&f.lease, "lease", sessionlog.DefaultLease, "how long a lease lasts, by the database's clock")
	cmd.Flags().DurationVar(&f.renew, "renew", driver.DefaultRenew, "how often the driver renews each lease it holds")
	cmd.Flags().DurationVar(&f.stop, "stop", driver.DefaultStop, "how long without a renewal the driver keeps a session before it gives the lease up")
	cmd.Flags().DurationVar(&f.executorCallTimeout, "executor-call-timeout", driver.DefaultExecutorCallTimeout, "the maximum time for an ordinary executor HTTP request; hook requests use their own deadline")
	cmd.Flags().StringArrayVar(&f.toolEnv, "tool-env", []string{"PATH=/usr/local/bin:/usr/bin:/bin"}, "KEY=VALUE to add to the tool environment; repeatable; use --tool-secret-env for credentials instead")
	cmd.Flags().StringArrayVar(&f.toolSecretEnv, "tool-secret-env", nil, "name of a credential in the driver's environment to inject into workspace tools and mask in their output; repeatable")
	cmd.Flags().IntVar(&f.compactAt, "compact-at", driver.CompactAtWindow, "the request size, in estimated tokens, above which the driver compacts before a model call; -1 is 85% of the first listed model's context_window, 0 compacts only when a client asks or a reply is cut by the context window")
	cmd.Flags().StringArrayVar(&f.compactionOrder, "compaction-order", nil, "a compaction method to try when the agent definition sets no order; repeatable; default order is shake, remote, snapcompact, handoff, soft")
	cmd.Flags().IntVar(&f.outputTokens, "output-tokens", driver.DefaultOutputTokens, "the default answer token allowance when a model's catalog entry does not set output_tokens")
	cmd.Flags().IntVar(&f.maxModelSteps, "max-model-steps", driver.DefaultMaxModelSteps, "the maximum number of model steps in one turn, a positive integer")
	cmd.Flags().IntVar(&f.maxActiveDescendants, "max-active-descendants", sessionlog.DefaultMaxActiveDescendants,
		"the maximum descendants with work per root across all depths, including detached sessions; an idle descendant holds no slot; set the same positive integer on every driver")
	cmd.Flags().Float64Var(&f.costLimit, "cost-limit", 0, "the USD limit on recorded turn spend; positive limits require input and output prices on serving routes, 0 sets none")
	cmd.Flags().IntVar(&f.memoryBudget, "memory-budget", driver.DefaultMemoryBudget>>20, "the resident memory, in MiB, the driver's running turns may take with its idle process (with run, the gateway's and the executor's too): it takes a session's lease only when a reservation for the session's largest context window fits, and a session that does not waits in the log, and it keeps the Go soft memory limit at its idle allowance and the reservations it holds, unless GOMEMLIMIT is set; 0 takes every session and sets no limit")
}

func (f *driverFlags) registerConfig(cmd *cobra.Command, gateway *harnessFlags) {
	registerHarnessConfig(cmd, &f.routeFlags, gateway)
	loadConfig := cmd.PreRunE
	cmd.PreRunE = func(cmd *cobra.Command, args []string) error {
		if err := loadConfig(cmd, args); err != nil {
			return err
		}
		if f.maxModelSteps < 1 {
			return errors.New("--max-model-steps must be positive")
		}
		if f.maxActiveDescendants < 1 {
			return errors.New("--max-active-descendants must be positive")
		}
		if f.memoryBudget < 0 {
			return errors.New("--memory-budget must not be negative")
		}
		return nil
	}
}

func (f driverFlags) config(log sessionlog.Log, cached, current executorLookup, logger *slog.Logger) (driver.Config, error) {
	if f.agentsDir == "" {
		return driver.Config{}, errors.New("--agents-dir names no directory")
	}
	agentsDir, err := filepath.Abs(f.agentsDir)
	if err != nil {
		return driver.Config{}, fmt.Errorf("--agents-dir: %w", err)
	}
	deployment, err := f.deployment()
	if err != nil {
		return driver.Config{}, err
	}
	extensions, bundles, err := prepareHarnessExtensions(f.extensions, "")
	if err != nil {
		return driver.Config{}, err
	}
	if err := configureHarnessInterceptor(f.extensions.BashInterceptor); err != nil {
		return driver.Config{}, err
	}
	env := map[string]string{}
	for _, kv := range f.toolEnv {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" {
			return driver.Config{}, fmt.Errorf("--tool-env %q is not KEY=VALUE", kv)
		}
		env[k] = v
	}
	var secrets map[string]string
	if len(f.toolSecretEnv) != 0 {
		secrets = make(map[string]string, len(f.toolSecretEnv))
	}
	for _, name := range f.toolSecretEnv {
		if !toolEnvName.MatchString(name) {
			return driver.Config{}, errors.New("--tool-secret-env requires an environment variable name, not a value")
		}
		if _, exists := env[name]; exists {
			return driver.Config{}, fmt.Errorf("%s is set by both --tool-env and --tool-secret-env; use only --tool-secret-env for credentials", name)
		}
		value := os.Getenv(name)
		if len(value) < toolwrap.MinSecretBytes {
			return driver.Config{}, fmt.Errorf("--tool-secret-env %s is unset or shorter than %d bytes", name, toolwrap.MinSecretBytes)
		}
		secrets[name] = value
	}
	owner := f.owner
	if owner == "" {
		host, _ := os.Hostname()
		owner = fmt.Sprintf("%s-%d", host, os.Getpid())
	}
	order := make([]compact.Name, len(f.compactionOrder))
	for i, name := range f.compactionOrder {
		order[i] = compact.Name(name)
	}
	store, _ := log.(modelcall.PaceStore)
	pacer, err := modelcall.NewPacer(store, f.quotas)
	if err != nil {
		return driver.Config{}, err
	}
	return driver.Config{
		Log: log, Executor: cached, CurrentExecutor: current, Owner: owner, Agents: loadedDefinitionsIn(agentsDir),
		Deployment: deployment, SkillDirs: f.skillDirs, ToolEnv: env, ToolSecrets: secrets,
		Extensions: extensions, Bundles: bundles,
		Renew: f.renew, Stop: f.stop, CompactAt: f.compactAt, OutputTokens: f.outputTokens, CostLimit: f.costLimit, Logger: logger,
		Pacer: pacer, Budgets: f.budgets,
		CompactionOrder: order,
		// Oh My Pi's compaction defaults.
		ShakeProtectTokens: driver.DefaultShakeProtectTokens, ShakeMinSavings: driver.DefaultShakeMinSavings,
		KeepRecentTokens: driver.DefaultKeepRecentTokens,
		MaxModelSteps:    f.maxModelSteps,
		MemoryBudget:     int64(f.memoryBudget) << 20,
		MemoryLimit:      debug.SetMemoryLimit,
		GCPercent:        driver.DefaultGCPercent,
		SetGCPercent:     debug.SetGCPercent,
	}, nil
}

var agentName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

var toolEnvName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func definitionPath(dir, name string) (string, error) {
	if !agentName.MatchString(name) {
		return "", fmt.Errorf("%q names no agent definition file", name)
	}
	return filepath.Join(dir, name+".md"), nil
}

// definitionsIn gives the gateway the original bytes; admission decides how to parse them.
func definitionsIn(dir string) func(string) ([]byte, string, error) {
	return func(name string) ([]byte, string, error) {
		path, err := definitionPath(dir, name)
		if err != nil {
			return nil, "", err
		}
		body, err := os.ReadFile(path)
		return body, path, err
	}
}

func loadedDefinitionsIn(dir string) func(string) (agentdef.Definition, error) {
	return func(name string) (agentdef.Definition, error) {
		path, err := definitionPath(dir, name)
		if err != nil {
			return agentdef.Definition{}, err
		}
		return agentdef.Load(path)
	}
}

func (f routeFlags) deployment() (agentdef.Deployment, error) {
	table := f.models
	if f.modelsFile != "" {
		t, err := agentdef.ReadModelTable(f.modelsFile)
		if err != nil {
			return agentdef.Deployment{}, fmt.Errorf("--models-file: %w", err)
		}
		table = &t
	}
	if table == nil {
		return agentdef.Deployment{}, errors.New("no model table: give --models-file, or harness.models in --config")
	}
	d, err := table.Deployment()
	d.Prices = f.prices
	return d, err
}

type executorLookup func(context.Context, string) (executor.Commander, error)

// localRun avoids a round trip for tool execution. The embedded client retains the
// authenticated transport for all the other commands, including hooks.
type localRun struct {
	*executor.Client
	ex *executor.Executor
}

func (l localRun) Run(ctx context.Context, run executor.Run) error { return l.ex.Run(ctx, run) }

func executors(log *sessionlog.PG, local executor.Commander, localID string, timeout time.Duration) (cached, current executorLookup) {
	dir := driver.NewExecutorDirectory(log, timeout)
	if local == nil {
		return dir.Cached, dir.Current
	}
	return func(ctx context.Context, id string) (executor.Commander, error) {
		if id == localID {
			return local, nil
		}
		return dir.Cached(ctx, id)
	}, dir.Current
}

type executorFlags struct {
	recordDir string
	outputDir string
	workdir   string
	toolUser  string
	toolwrap  string
}

func (f *executorFlags) register(cmd *cobra.Command) {
	kind := cmd.Name()
	cachePath := "<user cache dir>/legion/harness/" + kind + "/<executor id>"
	cmd.Flags().StringVar(&f.recordDir, "record-dir", "", "the executor's exclusive call-record directory; "+cachePath+"/records when empty. For speed, set it to tmpfs. On hosts using $XDG_RUNTIME_DIR or /dev/shm, keep it across logout with loginctl enable-linger or logind's RemoveIPC=no, as appropriate. If it disappears, the executor exits; restart it to settle its calls")
	cmd.Flags().StringVar(&f.outputDir, "output-dir", "", "the executor's exclusive tool-output directory, on disk because output may exceed memory; "+cachePath+"/output when empty, whatever --record-dir names")
	if kind == "run" {
		cmd.Flags().StringVar(&f.workdir, "workdir", "", "the registered workspace directory used to derive the local executor ID; the current directory when empty")
	} else {
		cmd.Flags().StringVar(&f.workdir, "workdir", "", "the workspace directory registered for gateway requests; the current directory when empty")
	}
	cmd.Flags().StringVar(&f.toolwrap, "toolwrap", "", "the legion-toolwrap binary each tool runs under; the one beside this executable when empty")
	cmd.Flags().StringVar(&f.toolUser, "tool-user", "", "the non-root Unix user that tools and stdio MCP servers run as, which must not be able to read this process's credential files (the DSN file, the gateway's token files, the model key files); empty runs them as this process's user")
}

func (f executorFlags) open(log *sessionlog.PG, id string, identity *toolwrap.Identity, logger *slog.Logger, activity func(int)) (*executor.Executor, error) {
	registry, err := tools.NewRegistry()
	if err != nil {
		return nil, err
	}
	return executor.New(executor.Config{
		ID: id, Dir: f.recordDir, OutputDir: f.outputDir, Toolwrap: f.toolwrap,
		User:                 identity,
		EnableToolNamespaces: true,
		Resolve:              registry.Resolver(), Log: log, Start: procgroup.NoReaper,
		Logf:     func(format string, args ...any) { logger.Warn(fmt.Sprintf(format, args...)) },
		Activity: activity,
		Logger:   logger,
	})
}

var lookupHarnessToolUser = user.Lookup

func harnessToolAccount(name, setting string) (*user.User, uint32, error) {
	if name == "" {
		return nil, 0, nil
	}
	account, err := lookupHarnessToolUser(name)
	if err != nil {
		return nil, 0, toolUserError(name, setting, err)
	}
	uid, err := strconv.ParseUint(account.Uid, 10, 32)
	if err != nil {
		return nil, 0, toolUserError(name, setting, fmt.Errorf("read UID: %w", err))
	}
	if uid == 0 {
		return nil, 0, toolUserError(name, setting, errors.New("uid 0 is not allowed"))
	}
	return account, uint32(uid), nil
}

func toolUserError(name, setting string, err error) error {
	return fmt.Errorf("%s %q: %w", setting, name, err)
}

func (f executorFlags) toolIdentity() (*toolwrap.Identity, error) {
	return resolveToolIdentity(f.toolUser, "--tool-user (harness.executor.tool_user)")
}

func resolveToolIdentity(name, setting string) (*toolwrap.Identity, error) {
	account, uid, err := harnessToolAccount(name, setting)
	if account == nil {
		return nil, err
	}
	fail := func(err error) (*toolwrap.Identity, error) {
		return nil, toolUserError(name, setting, err)
	}
	if err := requireToolUserCapabilities(); err != nil {
		return fail(err)
	}
	gid, err := strconv.ParseUint(account.Gid, 10, 32)
	if err != nil {
		return fail(fmt.Errorf("read GID: %w", err))
	}
	groupIDs, err := account.GroupIds()
	if err != nil {
		return fail(err)
	}
	groups := make([]uint32, 0, len(groupIDs))
	for _, group := range groupIDs {
		id, err := strconv.ParseUint(group, 10, 32)
		if err != nil {
			return fail(fmt.Errorf("read supplementary GID: %w", err))
		}
		groups = append(groups, uint32(id))
	}
	return &toolwrap.Identity{UID: uid, GID: uint32(gid), Groups: groups}, nil
}

func requireToolUserCapabilities() error {
	const setGID, setUID = 1 << 6, 1 << 7
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return fmt.Errorf("cannot check CAP_SETUID and CAP_SETGID: %w", err)
	}
	for line := range strings.Lines(string(status)) {
		mask, ok := strings.CutPrefix(line, "CapEff:")
		if !ok {
			continue
		}
		effective, err := strconv.ParseUint(strings.TrimSpace(mask), 16, 64)
		if err != nil {
			return fmt.Errorf("cannot read CAP_SETUID and CAP_SETGID: %w", err)
		}
		if effective&setUID == 0 {
			return errors.New("switching tool users requires CAP_SETUID")
		}
		if effective&setGID == 0 {
			return errors.New("switching tool groups requires CAP_SETGID")
		}
		return nil
	}
	return errors.New("cannot check CAP_SETUID and CAP_SETGID: /proc/self/status has no CapEff")
}

func harnessCache(kind string) (string, error) {
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("locate the harness's user cache directory: %w", err)
	}
	return filepath.Join(cache, "legion", "harness", kind), nil
}

func executorPathID(id string) string {
	if id == "." || id == ".." {
		return strings.ReplaceAll(id, ".", "%2E")
	}
	return url.PathEscape(id)
}

func (f *executorFlags) directories(cache, id string) {
	base := filepath.Join(cache, executorPathID(id))
	if f.recordDir == "" {
		f.recordDir = filepath.Join(base, "records")
	}
	if f.outputDir == "" {
		f.outputDir = filepath.Join(base, "output")
	}
}

func (f *executorFlags) absoluteWorkdir() error {
	if f.workdir == "" {
		f.workdir = "."
	}
	path, err := filepath.Abs(f.workdir)
	if err == nil {
		f.workdir = path
	}
	return err
}

func holdRunID(cache, requested, absWorkdir string) (string, *os.File, error) {
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return "", nil, err
	}
	base, attempts := requested, 1
	if base == "" {
		digest := sha256.Sum256([]byte(absWorkdir))
		base, attempts = fmt.Sprintf("local-%x", digest[:6]), 16
	}
	for n := range attempts {
		id := base
		if n != 0 {
			id = fmt.Sprintf("%s-%d", base, n)
		}
		path := filepath.Join(cache, executorPathID(id)+".lock")
		lock, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			return "", nil, err
		}
		if err = unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err == nil {
			return id, lock, nil
		}
		_ = lock.Close()
		if !errors.Is(err, unix.EWOULDBLOCK) {
			return "", nil, fmt.Errorf("lock %s: %w", path, err)
		}
	}
	if requested != "" {
		return "", nil, fmt.Errorf("another harness run holds executor ID %q", requested)
	}
	return "", nil, fmt.Errorf("all 16 harness executor IDs for workdir %s are held", absWorkdir)
}

func lostExecutor(dir string, err error) error {
	return fmt.Errorf("the executor lost its record directory %s: %w; start it again", dir, err)
}

func newHarnessRunCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run",
		Short: "run the gateway, a driver and an executor in this process and serve ACP on --stdio or --listen",
		Long:  "Run the gateway, driver and executor together. The executor registers a loopback endpoint so other drivers on this host can run its sessions' tools. Tools start in the directory recorded for their session.",
		Args:  cli.NoArguments,
	}
	var hf harnessFlags
	var df driverFlags
	var ef executorFlags
	hf.register(cmd)
	cmd.Flags().Lookup("executor-id").Usage = "the ID this run's executor registers under; local-<workdir hash>, or local-<workdir hash>-<n> while another run holds it, when empty"
	df.register(cmd)
	ef.register(cmd)
	df.registerConfig(cmd, &hf)
	cmd.RunE = cli.Runs(func(ctx context.Context, _ []string) int {
		logger := slog.New(slog.NewTextHandler(stderr, nil))
		if err := runHarness(ctx, hf, df, ef, cmd.InOrStdin(), stdout, logger); err != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "legion-harness run: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

func driverMCP(log *sessionlog.PG, identity *toolwrap.Identity, logger *slog.Logger) *mcpclient.Manager {
	options := mcpclient.Options{Tokens: mcpclient.NewTokenStore(log.Pool()), Logger: logger}
	if identity != nil {
		options.ToolCred = &syscall.Credential{Uid: identity.UID, Gid: identity.GID, Groups: identity.Groups}
	}
	return mcpclient.NewManager(options)
}

func runHarness(ctx context.Context, hf harnessFlags, df driverFlags, ef executorFlags, stdin io.Reader, stdout io.Writer, logger *slog.Logger) error {
	identity, err := ef.toolIdentity()
	if err != nil {
		return err
	}
	endpoint, err := hf.check()
	if err != nil {
		return err
	}
	stopTracing, err := startTracing(ctx, "run")
	if err != nil {
		return err
	}
	defer stopTracing()
	build, err := driverBuildRevision()
	if err != nil {
		return err
	}
	log, err := dialHarnessLog(ctx, hf, sessionlog.Config{
		Lease: df.lease, Operators: hf.operators, MaxActiveDescendants: df.maxActiveDescendants, DriverRevision: build,
	})
	if err != nil {
		return err
	}
	defer log.Close()
	if _, err := log.Migrate(ctx); err != nil {
		return fmt.Errorf("bring the log's schema forward: %w", err)
	}
	if err := ef.absoluteWorkdir(); err != nil {
		return err
	}
	cache, err := harnessCache("run")
	if err != nil {
		return err
	}
	id, idLock, err := holdRunID(cache, hf.executorID, ef.workdir)
	if err != nil {
		return err
	}
	defer idLock.Close()
	hf.executorID = id
	ef.directories(cache, id)
	activity, stopRelease := releaseIdleHeap(ctx, logger)
	defer stopRelease()
	ex, err := ef.open(log, hf.executorID, identity, logger, activity)
	if err != nil {
		return err
	}
	defer ex.Close()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	token := rand.Text()
	registration, err := serveExecutor(ctx, log, ex, hf.executorID, "127.0.0.1:0", token, "", ef.workdir, logger)
	if err != nil {
		return err
	}
	defer registration.stop()
	go func() {
		select {
		case <-ex.Lost():
			cancel(ex.Err())
		case err := <-registration.failed:
			cancel(err)
		case <-ctx.Done():
		}
	}()
	local := localRun{Client: executor.NewClient(registration.url, token, nil), ex: ex}
	cached, current := executors(log, local, hf.executorID, df.executorCallTimeout)
	cfg, err := df.config(log, cached, current, logger)
	if err != nil {
		return err
	}
	cfg.Activity = activity
	// The gateway and the executor share this process, and so its soft memory limit.
	cfg.MemoryBeside = driver.TogetherMemory
	g, err := gateway.New(ctx, log, gateway.Options{
		Agent: hf.agent, Executor: hf.executorID, Version: dispatchRelease(), StdioActor: endpoint.stdioActor, Logger: logger,
		LocalWorkdir: ef.workdir, Agents: definitionsIn(df.agentsDir),
		Deployment: cfg.Deployment, Rules: cfg.Rules, SkillDirs: cfg.SkillDirs,
		BudgetLimit: cfg.Budgets.Limit,
	})
	if err != nil {
		return err
	}
	mcp := driverMCP(log, identity, logger)
	defer mcp.Shutdown()
	d, err := driver.New(cfg, harnessCompactionMethods(), driver.WithLiveSink(g), driver.WithMCP(mcp))
	if err != nil {
		return err
	}
	err = runBeside(ctx, d.Run, func(ctx context.Context) error {
		return serveGateway(ctx, g, endpoint, stdin, stdout, logger)
	})
	if lost := ex.Err(); lost != nil {
		return lostExecutor(ef.recordDir, lost)
	}
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		return cause
	}
	return err
}

// runBeside drives sessions beside the gateway that serves them, until the gateway ends. A driver
// that stops while ctx lives ends the gateway too, since nothing would drive the sessions it
// serves, and its error is the command's: a supervisor then starts the process again.
func runBeside(ctx context.Context, drive, serve func(context.Context) error) error {
	serveCtx, stopServing := context.WithCancel(ctx)
	defer stopServing()
	driveCtx, stopDriving := context.WithCancel(ctx)
	defer stopDriving()
	driven := make(chan error, 1)
	go func() {
		err := drive(driveCtx)
		if driveCtx.Err() != nil {
			driven <- err
			return
		}
		if err == nil {
			err = errors.New("it returned")
		}
		stopServing()
		driven <- fmt.Errorf("the driver stopped: %w", err)
	}()
	served := serve(serveCtx)
	stopDriving()
	driverErr := <-driven
	if served != nil {
		return served
	}
	return driverErr
}

func newHarnessDriverCommand(_, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "driver",
		Short: "drive the harness's sessions, with the gateway and the executors in other processes",
		Args:  cli.NoArguments,
	}
	var dsnFile string
	var df driverFlags
	cmd.Flags().StringVar(&dsnFile, "postgres-dsn-file", "", "the file holding the DSN of the harness's own Postgres database, reached directly, not through a transaction pooler, since the driver LISTENs")
	df.register(cmd)
	df.toolUserSetting = "--tool-user"
	cmd.Flags().StringVar(&df.toolUser, "tool-user", "", "the Unix user for stdio MCP servers on the driver host (harness.driver.tool_user); empty uses the driver's user")
	df.registerConfig(cmd, nil)
	cmd.RunE = cli.Runs(func(ctx context.Context, _ []string) int {
		logger := slog.New(slog.NewTextHandler(stderr, nil))
		if err := runHarnessDriver(ctx, dsnFile, df, logger); err != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "legion-harness driver: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

func runHarnessDriver(ctx context.Context, dsnFile string, df driverFlags, logger *slog.Logger) error {
	identity, err := resolveToolIdentity(df.toolUser, df.toolUserSetting)
	if err != nil {
		return err
	}
	if dsnFile == "" {
		return errors.New("--postgres-dsn-file names no file")
	}
	stopTracing, err := startTracing(ctx, "driver")
	if err != nil {
		return err
	}
	defer stopTracing()
	build, err := driverBuildRevision()
	if err != nil {
		return err
	}
	log, err := openHarnessLog(ctx, harnessFlags{dsnFile: dsnFile}, sessionlog.Config{
		Lease: df.lease, MaxActiveDescendants: df.maxActiveDescendants, DriverRevision: build,
	})
	if err != nil {
		return err
	}
	defer log.Close()
	cached, current := executors(log, nil, "", df.executorCallTimeout)
	cfg, err := df.config(log, cached, current, logger)
	if err != nil {
		return err
	}
	activity, stopRelease := releaseIdleHeap(ctx, logger)
	defer stopRelease()
	cfg.Activity = activity
	mcp := driverMCP(log, identity, logger)
	defer mcp.Shutdown()
	d, err := driver.New(cfg, harnessCompactionMethods(), driver.WithMCP(mcp))
	if err != nil {
		return err
	}
	return d.Run(ctx)
}

func harnessCompactionMethods() driver.Option {
	return driver.WithCompactionMethods(compact.NewRemote(), compact.NewSnapcompact(), compact.NewHandoff(), compact.NewNewWindow())
}

func newHarnessExecutorCommand(_, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "executor",
		Short: "run the tools of the harness's sessions beside a workspace, for drivers in other processes",
		Long:  "Run workspace tools for drivers on this host. Each tool starts in its session's recorded directory; an unusable directory is refused. The registration expires unless this process renews it.",
		Args:  cli.NoArguments,
	}
	var dsnFile, id, listen, tokenFile, url string
	var ef executorFlags
	var debug bool
	cmd.Flags().StringVar(&dsnFile, "postgres-dsn-file", "", "the file holding the DSN of the harness's own Postgres database")
	cmd.Flags().StringVar(&id, "executor-id", "", "the id drivers find this executor by, which workspaces name")
	cmd.Flags().StringVar(&listen, "executor-listen", "", "serve the executor protocol on this loopback address (127.0.0.1:<port>)")
	cmd.Flags().StringVar(&tokenFile, "executor-token-file", "", "the file holding the bearer token a driver sends")
	cmd.Flags().StringVar(&url, "executor-url", "", "the URL drivers reach this executor at; http://<the address it listens on> when empty")
	cmd.Flags().BoolVar(&debug, "debug", false, "log executor commands without argument or credential values")
	ef.register(cmd)
	registerHarnessConfig(cmd, nil, nil)
	cmd.RunE = cli.Runs(func(ctx context.Context, _ []string) int {
		level := slog.LevelInfo
		if debug {
			level = slog.LevelDebug
		}
		logger := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{Level: level}))
		if err := runHarnessExecutor(ctx, dsnFile, id, listen, tokenFile, url, ef, logger); err != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "legion-harness executor: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

func runHarnessExecutor(ctx context.Context, dsnFile, id, listen, tokenFile, url string, ef executorFlags, logger *slog.Logger) error {
	identity, err := ef.toolIdentity()
	if err != nil {
		return err
	}
	stopTracing, err := startTracing(ctx, "executor")
	if err != nil {
		return err
	}
	defer stopTracing()
	switch {
	case dsnFile == "":
		return errors.New("--postgres-dsn-file names no file")
	case id == "":
		return errors.New("--executor-id names no executor")
	case tokenFile == "":
		return errors.New("--executor-token-file names no file: a driver authenticates with its token")
	}
	addr, err := loopbackAddr(listen)
	if err != nil {
		return fmt.Errorf("--executor-listen: %w", err)
	}
	if err := ef.absoluteWorkdir(); err != nil {
		return err
	}
	raw, err := os.ReadFile(tokenFile)
	if err != nil {
		return fmt.Errorf("read the token: %w", err)
	}
	token := strings.TrimSpace(string(raw))
	log, err := openHarnessLog(ctx, harnessFlags{dsnFile: dsnFile}, sessionlog.Config{})
	if err != nil {
		return err
	}
	defer log.Close()
	if ef.recordDir == "" || ef.outputDir == "" {
		cache, err := harnessCache("executor")
		if err != nil {
			return err
		}
		ef.directories(cache, id)
	}
	activity, stopRelease := releaseIdleHeap(ctx, logger)
	defer stopRelease()
	ex, err := ef.open(log, id, identity, logger, activity)
	if err != nil {
		return err
	}
	defer ex.Close()
	registration, err := serveExecutor(ctx, log, ex, id, addr, token, url, ef.workdir, logger)
	if err != nil {
		return err
	}
	defer registration.stop()
	select {
	case <-ctx.Done():
		return nil
	case <-ex.Lost():
		return lostExecutor(ef.recordDir, ex.Err())
	case err := <-registration.failed:
		return err
	}
}

type executorRegistration struct {
	url    string
	failed <-chan error
	stop   func()
}

// serveExecutor registers the actual endpoint before any driver or gateway can use it.
// Shutdown closes the endpoint but leaves the registration to expire. Until then
// drivers see an unreachable executor, not a missing one, so a restart with the
// same records can recover its running calls.
func serveExecutor(ctx context.Context, log *sessionlog.PG, ex *executor.Executor, id, addr, token, url, workdir string, logger *slog.Logger) (executorRegistration, error) {
	handler, err := executor.Handler(ex, token)
	if err != nil {
		return executorRegistration{}, err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return executorRegistration{}, err
	}
	if url == "" {
		url = "http://" + ln.Addr().String()
	}
	incarnation, err := log.RegisterExecutor(ctx, sessionlog.Executor{ID: id, URL: url, Token: token, Workdir: workdir})
	if err != nil {
		_ = ln.Close()
		return executorRegistration{}, err
	}
	ex.BindRegistration(incarnation)
	logger.Info("legion-harness executor: serving", "id", id, "url", url, "incarnation", incarnation)
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	failed := make(chan error, 2)
	go func() {
		if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			failed <- fmt.Errorf("serve executor %s: %w", id, err)
		}
	}()
	lifetime, finish := context.WithCancel(ctx)
	renewed := make(chan struct{})
	go func() {
		defer close(renewed)
		const interval = sessionlog.ExecutorLease / 6
		tick := time.NewTicker(interval)
		defer tick.Stop()
		last := time.Now()
		for {
			select {
			case <-lifetime.Done():
				return
			case <-tick.C:
				start := time.Now()
				attempt, cancel := context.WithTimeout(lifetime, interval)
				err := log.RenewExecutor(attempt, id, incarnation)
				cancel()
				if err == nil {
					last = start
				} else if errors.Is(err, sessionlog.ErrNoExecutor) || time.Since(last) >= sessionlog.ExecutorLease-interval {
					failed <- fmt.Errorf("executor %s lost its registration: %w", id, err)
					return
				} else if lifetime.Err() == nil {
					logger.Warn("executor registration renewal failed; retrying", "id", id, "error", err)
				}
			}
		}
	}()
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		client := executor.NewClient("http://"+ln.Addr().String(), token, nil)
		tick := time.NewTicker(sessionlog.ExecutorLease / 6)
		defer tick.Stop()
		for lifetime.Err() == nil {
			stopExecutorCalls(lifetime, log, client, id, incarnation, logger)
			select {
			case <-lifetime.Done():
				return
			case <-tick.C:
			}
		}
	}()
	return executorRegistration{url: url, failed: failed, stop: func() {
		finish()
		<-renewed
		<-stopped
		bound, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		if err := srv.Shutdown(bound); err != nil {
			_ = srv.Close()
		}
	}}, nil
}

// Stop obligations survive both the terminal tool result and the lifetime of the
// driver that requested the stop. The executor with the usable records retries them.
func stopExecutorCalls(ctx context.Context, log *sessionlog.PG, client executor.Commander, id string, incarnation uuid.UUID, logger *slog.Logger) {
	lookup, cancel := context.WithTimeout(ctx, 5*time.Second)
	stops, err := log.ExecutorStops(lookup, id, incarnation)
	cancel()
	if err != nil {
		if ctx.Err() == nil {
			logger.Warn("executor could not read its owed stops", "id", id, "error", err)
		}
		return
	}
	for _, stop := range stops {
		if ctx.Err() != nil {
			return
		}
		attempt, cancel := context.WithTimeout(ctx, driver.DefaultExecutorCallTimeout)
		err := client.Kill(attempt, executor.Kill{Session: stop.Session, Call: stop.Call, Epoch: stop.Epoch})
		if err == nil {
			err = log.FinishExecutorStop(attempt, id, incarnation, stop)
		}
		cancel()
		if err != nil && ctx.Err() == nil {
			logger.Warn("executor still owes a tool stop", "id", id, "session", stop.Session, "call", stop.Call, "error", err)
		}
	}
}

func newHarnessMigrateCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "bring the harness log's schema forward, with a login that owns it",
		Args:  cli.NoArguments,
	}
	var dsnFile string
	cmd.Flags().StringVar(&dsnFile, "postgres-dsn-file", "", "the file holding the DSN of the harness's own Postgres database, as a login that owns its schema")
	registerHarnessConfig(cmd, nil, nil)
	cmd.RunE = cli.Runs(func(ctx context.Context, _ []string) int {
		if dsnFile == "" {
			fmt.Fprintln(stderr, "legion-harness migrate: --postgres-dsn-file names no file")
			return 1
		}
		log, err := dialHarnessLog(ctx, harnessFlags{dsnFile: dsnFile}, sessionlog.Config{})
		if err != nil {
			fmt.Fprintf(stderr, "legion-harness migrate: %v\n", err)
			return 1
		}
		defer log.Close()
		n, err := log.Migrate(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "legion-harness migrate: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "applied %d migrations\n", n)
		return 0
	})
	return cmd
}
