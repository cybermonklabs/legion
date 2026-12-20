package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/agentloop"

	"github.com/sjawhar/legion/daemon/internal/agentsession/agentdef"
	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func init() {
	registerHarnessCommand(newHarnessRunCommand)
	registerHarnessCommand(newHarnessDriverCommand)
	registerHarnessCommand(newHarnessExecutorCommand)
	registerHarnessCommand(newHarnessMigrateCommand)
}

// localExecutor is the id of `run`'s executor when --executor-id names none.
const localExecutor = "local"

// driverFlags are the flags of every harness command that drives sessions.
type driverFlags struct {
	modelsFile         string
	agentsDir          string
	skillDirs          []string
	owner              string
	lease, renew, stop time.Duration
	toolEnv            []string
	compactAt          int
	outputTokens       int
	costLimit          float64
	// models is harness.models of --config, which --models-file overrides.
	models *modelTable
}

func (f *driverFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.modelsFile, "models-file", "", "the YAML model table: providers (api, base_url, token_file, account, api_version, models) and roles")
	cmd.Flags().StringVar(&f.agentsDir, "agents-dir", "", "the directory of agent definitions, one <name>.md each")
	cmd.Flags().StringArrayVar(&f.skillDirs, "skills-dir", nil, "a directory of skills, one <name>/SKILL.md each; repeatable, and the first that holds a skill wins")
	cmd.Flags().StringVar(&f.owner, "owner", "", "the name this driver takes leases under; <host>-<pid> when empty")
	cmd.Flags().DurationVar(&f.lease, "lease", sessionlog.DefaultLease, "how long a lease lasts, by the database's clock")
	cmd.Flags().DurationVar(&f.renew, "renew", driver.DefaultRenew, "how often the driver renews each lease it holds")
	cmd.Flags().DurationVar(&f.stop, "stop", driver.DefaultStop, "how long without a renewal the driver keeps a session before it gives the lease up")
	cmd.Flags().StringArrayVar(&f.toolEnv, "tool-env", []string{"PATH=/usr/local/bin:/usr/bin:/bin"}, "KEY=VALUE in every tool process's environment; repeatable, and nothing else of this process's environment reaches a tool")
	cmd.Flags().IntVar(&f.compactAt, "compact-at", 0, "the request size, in estimated tokens, above which the driver compacts before a model call; 0 compacts only when a client asks")
	cmd.Flags().IntVar(&f.outputTokens, "output-tokens", driver.DefaultOutputTokens, "the most tokens one model reply may hold")
	cmd.Flags().Float64Var(&f.costLimit, "cost-limit", 0, "the most a turn's model calls may cost, in US dollars, before the turn ends with cost_limit; 0 sets none")
}

// config is the driver's configuration over log, with resolve answering each executor id.
func (f driverFlags) config(log sessionlog.Log, resolve func(context.Context, string) (executor.Commander, error), logger *slog.Logger) (driver.Config, error) {
	if f.agentsDir == "" {
		return driver.Config{}, errors.New("--agents-dir names no directory")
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
	owner := f.owner
	if owner == "" {
		host, _ := os.Hostname()
		owner = fmt.Sprintf("%s-%d", host, os.Getpid())
	}
	return driver.Config{
		Log: log, Executor: resolve, Owner: owner, Agents: definitionsIn(f.agentsDir),
		Deployment: deployment, SkillDirs: f.skillDirs, ToolEnv: env,
		Renew: f.renew, Stop: f.stop, CompactAt: f.compactAt, OutputTokens: f.outputTokens, CostLimit: f.costLimit, Logger: logger,
	}, nil
}

// agentName is a definition's name as a file of the definitions directory may carry it: no path.
var agentName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// definitionsIn reads the definition named name as <dir>/<name>.md.
func definitionsIn(dir string) func(string) ([]byte, error) {
	return func(name string) ([]byte, error) {
		if !agentName.MatchString(name) {
			return nil, fmt.Errorf("%q names no agent definition file", name)
		}
		return os.ReadFile(filepath.Join(dir, name+".md"))
	}
}

// modelTable is the YAML form of agentdef.Deployment.
type modelTable struct {
	Providers map[string]struct {
		API        string `yaml:"api"`
		BaseURL    string `yaml:"base_url"`
		TokenFile  string `yaml:"token_file"`
		Account    string `yaml:"account"`
		APIVersion string `yaml:"api_version"`
		Models     map[string]struct {
			Price struct {
				Input      float64 `yaml:"input"`
				Output     float64 `yaml:"output"`
				CacheWrite float64 `yaml:"cache_write"`
				CacheRead  float64 `yaml:"cache_read"`
			} `yaml:"price"`
			Vision           bool `yaml:"vision"`
			ImageLimit       int  `yaml:"image_limit"`
			RemoteCompaction bool `yaml:"remote_compaction"`
		} `yaml:"models"`
	} `yaml:"providers"`
	Roles map[string][]string `yaml:"roles"`
}

// deployment is the model table of --models-file, else the one under harness.models of --config.
func (f driverFlags) deployment() (agentdef.Deployment, error) {
	t := f.models
	if f.modelsFile != "" {
		read, err := readModelTable(f.modelsFile)
		if err != nil {
			return agentdef.Deployment{}, err
		}
		t = read
	}
	if t == nil {
		return agentdef.Deployment{}, errors.New("no model table: give --models-file, or harness.models in --config")
	}
	d := agentdef.Deployment{Roles: t.Roles, Providers: map[string]agentdef.Provider{}}
	for name, p := range t.Providers {
		provider := agentdef.Provider{API: agentloop.Kind(p.API), BaseURL: p.BaseURL, TokenFile: p.TokenFile, Account: p.Account,
			APIVersion: p.APIVersion, Models: map[string]agentdef.ModelEntry{}}
		for id, m := range p.Models {
			provider.Models[id] = agentdef.ModelEntry{
				Price:  agentloop.Price{Input: m.Price.Input, Output: m.Price.Output, CacheWrite: m.Price.CacheWrite, CacheRead: m.Price.CacheRead},
				Vision: m.Vision, ImageLimit: m.ImageLimit, RemoteCompaction: m.RemoteCompaction,
			}
		}
		d.Providers[name] = provider
	}
	return d, nil
}

// readModelTable reads the model table at path, refusing a key it does not know.
func readModelTable(path string) (*modelTable, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var t modelTable
	dec := yaml.NewDecoder(f)
	dec.KnownFields(true)
	if err := dec.Decode(&t); err != nil {
		return nil, fmt.Errorf("model table %s: %w", path, err)
	}
	return &t, nil
}

// executors resolves an executor id: the one in this process, else the one the log's registry
// names, reached over HTTP with its token.
func executors(log *sessionlog.PG, local executor.Commander, localID string) func(context.Context, string) (executor.Commander, error) {
	return func(ctx context.Context, id string) (executor.Commander, error) {
		if local != nil && id == localID {
			return local, nil
		}
		e, err := log.ResolveExecutor(ctx, id)
		if err != nil {
			return nil, err
		}
		return executor.NewClient(e.URL, e.Token, nil), nil
	}
}

// executorFlags are the flags of a harness command that runs tools.
type executorFlags struct {
	dir     string
	workdir string
}

func (f *executorFlags) register(cmd *cobra.Command) {
	cmd.Flags().StringVar(&f.dir, "executor-dir", "", "the directory of the executor's call records, which no other executor may use; <user cache dir>/legion/harness/executor when empty")
	cmd.Flags().StringVar(&f.workdir, "workdir", "", "the directory each tool process starts in; the current directory when empty")
}

// open starts an executor that writes to log as id.
func (f executorFlags) open(log *sessionlog.PG, id string, logger *slog.Logger) (*executor.Executor, error) {
	dir := f.dir
	if dir == "" {
		cache, err := os.UserCacheDir()
		if err != nil {
			return nil, fmt.Errorf("--executor-dir names no directory and there is no user cache directory: %w", err)
		}
		dir = filepath.Join(cache, "legion", "harness", "executor")
	}
	workdir := f.workdir
	if workdir == "" {
		wd, err := os.Getwd()
		if err != nil {
			return nil, err
		}
		workdir = wd
	}
	self, err := os.Executable()
	if err != nil {
		return nil, err
	}
	// The executor runs only the built-in workspace tools: a compiled-in tool is driver-placed.
	registry, err := tools.NewRegistry()
	if err != nil {
		return nil, err
	}
	return executor.New(executor.Config{
		ID: id, Dir: dir, Workdir: workdir,
		Toolwrap: []string{self, "harness", "toolwrap"}, Resolve: registry.Resolver(self), Log: log, Start: procgroup.NoReaper,
		Logf: func(format string, args ...any) { logger.Warn(fmt.Sprintf(format, args...)) },
	})
}

// newHarnessRunCommand is `legion harness run`: the gateway, a driver and an executor in this
// process, serving ACP on --stdio or --listen. It brings the log's schema forward itself, as a
// one-process harness has no operator step; on exit its driver releases every lease it holds.
func newHarnessRunCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "run",
		Short: "run the gateway, a driver and an executor in this process and serve ACP on --stdio or --listen",
		Args:  noArguments,
	}
	var hf harnessFlags
	var df driverFlags
	var ef executorFlags
	hf.register(cmd)
	df.register(cmd)
	ef.register(cmd)
	registerHarnessConfig(cmd, &df.models)
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		logger := slog.New(slog.NewTextHandler(stderr, nil))
		if err := runHarness(ctx, hf, df, ef, cmd.InOrStdin(), stdout, logger); err != nil {
			fmt.Fprintf(stderr, "legion harness run: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

func runHarness(ctx context.Context, hf harnessFlags, df driverFlags, ef executorFlags, stdin io.Reader, stdout io.Writer, logger *slog.Logger) error {
	if err := hf.check(); err != nil {
		return err
	}
	log, err := dialHarnessLog(ctx, hf, sessionlog.Config{Lease: df.lease})
	if err != nil {
		return err
	}
	defer log.Close()
	if _, err := log.Migrate(ctx); err != nil {
		return fmt.Errorf("bring the log's schema forward: %w", err)
	}
	if hf.executorID == "" {
		hf.executorID = localExecutor
	}
	ex, err := ef.open(log, hf.executorID, logger)
	if err != nil {
		return err
	}
	defer ex.Close()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g, err := gateway.New(ctx, log, gateway.Options{Agent: hf.agent, Executor: hf.executorID, Version: dispatchRelease(), Logger: logger})
	if err != nil {
		return err
	}
	cfg, err := df.config(log, executors(log, ex, hf.executorID), logger)
	if err != nil {
		return err
	}
	d, err := driver.New(cfg, driver.WithLiveSink(g))
	if err != nil {
		return err
	}
	driverCtx, stopDriver := context.WithCancel(ctx)
	driven := make(chan error, 1)
	go func() { driven <- d.Run(driverCtx) }()
	served := serveGateway(ctx, g, hf, stdin, stdout, logger)
	stopDriver()
	if err := <-driven; err != nil && served == nil {
		return err
	}
	return served
}

// newHarnessDriverCommand is `legion harness driver`: a driver alone, which drives every session
// whose lease it takes and reaches each session's executor through the log's registry.
func newHarnessDriverCommand(_, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "driver",
		Short: "drive the harness's sessions, with the gateway and the executors in other processes",
		Args:  noArguments,
	}
	var dsnFile string
	var df driverFlags
	cmd.Flags().StringVar(&dsnFile, "postgres-dsn-file", "", "the file holding the DSN of the harness's own Postgres database, reached directly, not through a transaction pooler, since the driver LISTENs")
	df.register(cmd)
	registerHarnessConfig(cmd, &df.models)
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		logger := slog.New(slog.NewTextHandler(stderr, nil))
		if err := runHarnessDriver(ctx, dsnFile, df, logger); err != nil {
			fmt.Fprintf(stderr, "legion harness driver: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

func runHarnessDriver(ctx context.Context, dsnFile string, df driverFlags, logger *slog.Logger) error {
	if dsnFile == "" {
		return errors.New("--postgres-dsn-file names no file")
	}
	log, err := openHarnessLog(ctx, harnessFlags{dsnFile: dsnFile}, sessionlog.Config{Lease: df.lease})
	if err != nil {
		return err
	}
	defer log.Close()
	cfg, err := df.config(log, executors(log, nil, ""), logger)
	if err != nil {
		return err
	}
	d, err := driver.New(cfg)
	if err != nil {
		return err
	}
	return d.Run(ctx)
}

// newHarnessExecutorCommand is `legion harness executor`: an executor alone, serving the
// executor protocol over HTTP on a loopback address to drivers that send its token, and
// registered in the log so drivers find it by its id.
func newHarnessExecutorCommand(_, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "executor",
		Short: "run the tools of the harness's sessions beside a workspace, for drivers in other processes",
		Args:  noArguments,
	}
	var dsnFile, id, listen, tokenFile, url string
	var ef executorFlags
	cmd.Flags().StringVar(&dsnFile, "postgres-dsn-file", "", "the file holding the DSN of the harness's own Postgres database")
	cmd.Flags().StringVar(&id, "executor-id", "", "the id drivers find this executor by, which workspaces name")
	cmd.Flags().StringVar(&listen, "executor-listen", "", "serve the executor protocol on this loopback address (127.0.0.1:<port>)")
	cmd.Flags().StringVar(&tokenFile, "executor-token-file", "", "the file holding the bearer token a driver sends")
	cmd.Flags().StringVar(&url, "executor-url", "", "the URL drivers reach this executor at; http://<the address it listens on> when empty")
	ef.register(cmd)
	registerHarnessConfig(cmd, nil)
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		logger := slog.New(slog.NewTextHandler(stderr, nil))
		if err := runHarnessExecutor(ctx, dsnFile, id, listen, tokenFile, url, ef, logger); err != nil {
			fmt.Fprintf(stderr, "legion harness executor: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

func runHarnessExecutor(ctx context.Context, dsnFile, id, listen, tokenFile, url string, ef executorFlags, logger *slog.Logger) error {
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
	ex, err := ef.open(log, id, logger)
	if err != nil {
		return err
	}
	defer ex.Close()
	handler, err := executor.Handler(ex, token)
	if err != nil {
		return err
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	if url == "" {
		url = "http://" + ln.Addr().String()
	}
	if err := log.RegisterExecutor(ctx, sessionlog.Executor{ID: id, URL: url, Token: token}); err != nil {
		_ = ln.Close()
		return fmt.Errorf("register executor %s: %w", id, err)
	}
	logger.Info("legion harness executor: serving", "id", id, "url", url)
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	stopped := make(chan struct{})
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
		close(stopped)
	}()
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	<-stopped
	return nil
}

// newHarnessMigrateCommand is `legion harness migrate`: the operator's step that brings the log's
// schema forward, with a login that owns it. Every other harness command but `run` refuses an
// older schema.
func newHarnessMigrateCommand(stdout, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "bring the harness log's schema forward, with a login that owns it",
		Args:  noArguments,
	}
	var dsnFile string
	cmd.Flags().StringVar(&dsnFile, "postgres-dsn-file", "", "the file holding the DSN of the harness's own Postgres database, as a login that owns its schema")
	registerHarnessConfig(cmd, nil)
	cmd.RunE = runs(func(ctx context.Context, _ []string) int {
		if dsnFile == "" {
			fmt.Fprintln(stderr, "legion harness migrate: --postgres-dsn-file names no file")
			return 1
		}
		log, err := dialHarnessLog(ctx, harnessFlags{dsnFile: dsnFile}, sessionlog.Config{})
		if err != nil {
			fmt.Fprintf(stderr, "legion harness migrate: %v\n", err)
			return 1
		}
		defer log.Close()
		n, err := log.Migrate(ctx)
		if err != nil {
			fmt.Fprintf(stderr, "legion harness migrate: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "applied %d migrations\n", n)
		return 0
	})
	return cmd
}
