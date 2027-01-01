package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/user"
	"path/filepath"
	"regexp"
	"runtime/debug"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/cli"
)

func init() {
	registerHarnessCommand(newHarnessDriverCommand)
	registerHarnessCommand(newHarnessMigrateCommand)
}

type routeFlags struct {
	modelsFile string
	agentsDir  string
	skillDirs  []string
	models     *agentdef.ModelTable
}

type driverFlags struct {
	routeFlags
	owner                string
	lease, renew, stop   time.Duration
	executorCallTimeout  time.Duration
	toolEnv              []string
	toolSecretEnv        []string
	compactAt            int
	outputTokens         int
	maxModelSteps        int
	maxActiveDescendants int
	costLimit            float64
	memoryBudget         int
}

func (f *routeFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.modelsFile, "models-file", "", "the YAML model table: providers (api, base_url, token_file, account, api_version, models with price, vision, image_limit, remote_compaction, context_window, tool_changes, output_tokens, thinking_tokens) and roles")
	cmd.Flags().StringVar(&f.agentsDir, "agents-dir", "", "the directory of agent definitions, one <name>.md each")
	cmd.Flags().StringArrayVar(&f.skillDirs, "skills-dir", nil, "a directory of skills, one <name>/SKILL.md each; repeatable, and the first that holds a skill wins")
}

func (f *driverFlags) register(cmd *cobra.Command) {
	f.routeFlags.register(cmd)
	cmd.Flags().StringVar(&f.owner, "owner", "", "the name this driver takes leases under; <host>-<pid> when empty")
	cmd.Flags().DurationVar(&f.lease, "lease", sessionlog.DefaultLease, "how long a lease lasts, by the database's clock")
	cmd.Flags().DurationVar(&f.renew, "renew", driver.DefaultRenew, "how often the driver renews each lease it holds")
	cmd.Flags().DurationVar(&f.stop, "stop", driver.DefaultStop, "how long without a renewal the driver keeps a session before it gives the lease up")
	cmd.Flags().DurationVar(&f.executorCallTimeout, "executor-call-timeout", driver.DefaultExecutorCallTimeout, "the maximum time for one HTTP request to an executor, including its response")
	cmd.Flags().StringArrayVar(&f.toolEnv, "tool-env", []string{"PATH=/usr/local/bin:/usr/bin:/bin"}, "KEY=VALUE in every tool process's environment; not for credentials: use --tool-secret-env")
	cmd.Flags().StringArrayVar(&f.toolSecretEnv, "tool-secret-env", nil, "name of a credential in the driver's environment to inject into workspace tools and mask in their output; repeatable")
	cmd.Flags().IntVar(&f.compactAt, "compact-at", driver.CompactAtWindow, "the request size, in estimated tokens, above which the driver compacts before a model call; -1 is 85% of the serving model's context_window, 0 compacts only when a client asks or a reply is cut by the context window")
	cmd.Flags().IntVar(&f.outputTokens, "output-tokens", driver.DefaultOutputTokens, "the default answer token allowance when a model's catalog entry does not set output_tokens")
	cmd.Flags().IntVar(&f.maxModelSteps, "max-model-steps", driver.DefaultMaxModelSteps, "the maximum number of model steps in one turn, a positive integer")
	cmd.Flags().IntVar(&f.maxActiveDescendants, "max-active-descendants", sessionlog.DefaultMaxActiveDescendants,
		"the maximum descendants with work per root across all depths, including detached sessions; an idle descendant holds no slot; set the same positive integer on every driver")
	cmd.Flags().Float64Var(&f.costLimit, "cost-limit", 0, "the USD limit on recorded turn spend; positive limits require input and output prices on serving routes, 0 sets none")
	cmd.Flags().IntVar(&f.memoryBudget, "memory-budget", driver.DefaultMemoryBudget>>20, "the resident memory, in MiB, the driver's running turns may take with its idle process (with run, the gateway's and the executor's too): it takes a session's lease only when a reservation for the session's largest context window fits, and a session that does not waits in the log, and it keeps the Go soft memory limit at its idle allowance and the reservations it holds, unless GOMEMLIMIT is set; 0 takes every session and sets no limit")
}

func (f *driverFlags) registerConfig(cmd *cobra.Command, gateway *harnessFlags) {
	registerHarnessConfig(cmd, &f.models, gateway)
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
	return driver.Config{
		Log: log, Executor: cached, CurrentExecutor: current, Owner: owner, Agents: definitionsIn(agentsDir),
		Deployment: deployment, SkillDirs: f.skillDirs, ToolEnv: env, ToolSecrets: secrets,
		Renew: f.renew, Stop: f.stop, CompactAt: f.compactAt, OutputTokens: f.outputTokens, CostLimit: f.costLimit, Logger: logger,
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

func definitionsIn(dir string) func(string) ([]byte, string, error) {
	return func(name string) ([]byte, string, error) {
		if !agentName.MatchString(name) {
			return nil, "", fmt.Errorf("%q names no agent definition file", name)
		}
		file := name + ".md"
		path := filepath.Join(dir, file)
		root, err := os.OpenRoot(dir)
		if err != nil {
			return nil, path, err
		}
		defer root.Close()
		body, err := root.ReadFile(file)
		return body, path, err
	}
}

func (f routeFlags) deployment() (agentdef.Deployment, error) {
	if f.modelsFile != "" {
		t, err := agentdef.ReadModelTable(f.modelsFile)
		if err != nil {
			return agentdef.Deployment{}, fmt.Errorf("--models-file: %w", err)
		}
		return t.Deployment()
	}
	if f.models == nil {
		return agentdef.Deployment{}, errors.New("no model table: give --models-file, or harness.models in --config")
	}
	return f.models.Deployment()
}

type executorLookup func(context.Context, string) (command.Commander, error)

func executors(log *sessionlog.PG, local command.Commander, localID string, timeout time.Duration) (cached, current executorLookup) {
	dir := driver.NewExecutorDirectory(log, timeout)
	if local == nil {
		return dir.Cached, dir.Current
	}
	return func(ctx context.Context, id string) (command.Commander, error) {
		if id == localID {
			return local, nil
		}
		return dir.Cached(ctx, id)
	}, dir.Current
}

var (
	lookupHarnessToolUser   = user.Lookup
	lookupHarnessToolGroups = (*user.User).GroupIds
)

// harnessToolAccount is the identity the named tool account gives its tools: its UID, primary GID
// and groups. It refuses an account whose tools would keep root's user or root's group, for each
// command that takes --tool-user, before any check of this process's capabilities.
func harnessToolAccount(name string) (*toolwrap.Identity, error) {
	if name == "" {
		return nil, nil
	}
	account, err := lookupHarnessToolUser(name)
	if err != nil {
		return nil, toolUserError(name, err)
	}
	groups, err := lookupHarnessToolGroups(account)
	if err != nil {
		return nil, toolUserError(name, err)
	}
	identity, err := toolwrap.NewIdentity(account.Uid, account.Gid, groups)
	if err != nil {
		return nil, toolUserError(name, err)
	}
	return identity, nil
}

func toolUserError(name string, err error) error {
	return fmt.Errorf("--tool-user (harness.executor.tool_user) %q: %w", name, err)
}

func newHarnessDriverCommand(_, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "driver",
		Short: "drive the harness's sessions, with the gateway and the executors in other processes",
		Args:  cli.NoArguments,
	}
	var dsnFile, toolUser string
	var df driverFlags
	cmd.Flags().StringVar(&dsnFile, "postgres-dsn-file", "", "the file holding the DSN of the harness's own Postgres database, reached directly, not through a transaction pooler, since the driver LISTENs")
	cmd.Flags().StringVar(&toolUser, "tool-user", "", "validate the configured non-root Unix tool user at startup; in split mode the executor runs workspace tools")
	df.register(cmd)
	df.registerConfig(cmd, nil)
	cmd.RunE = cli.Runs(func(ctx context.Context, _ []string) int {
		logger := slog.New(slog.NewTextHandler(stderr, nil))
		if err := runHarnessDriver(ctx, dsnFile, df, toolUser, logger); err != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "legion-harness driver: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

func runHarnessDriver(ctx context.Context, dsnFile string, df driverFlags, toolUser string, logger *slog.Logger) error {
	if _, err := harnessToolAccount(toolUser); err != nil {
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
	d, err := driver.New(cfg)
	if err != nil {
		return err
	}
	return d.Run(ctx)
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
