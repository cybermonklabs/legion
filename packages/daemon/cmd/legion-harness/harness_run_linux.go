package main

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/spf13/cobra"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/driver"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/gateway"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/cli"
)

func init() {
	registerHarnessCommand(newHarnessRunCommand)
}

type localRun struct {
	command.Commander
	ex *executor.Executor
}

func (l localRun) Run(ctx context.Context, run command.Run) error { return l.ex.Run(ctx, run) }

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
	cmd.Flags().StringVar(&hf.podNamespace, "pod-namespace", "", "the Kubernetes namespace whose pod deletions this service records, when it holds cluster credentials and a fencer login")
	cmd.Flags().Lookup("executor-id").Usage = "the ID this run's executor registers under; local-<workdir hash>, or local-<workdir hash>-<n> while another run holds it, when empty"
	df.register(cmd)
	ef.register(cmd)
	df.registerConfig(cmd, &hf)
	cmd.RunE = cli.Runs(func(ctx context.Context, _ []string) int {
		logger := slog.New(slog.NewTextHandler(stderr, nil))
		run := func() error { return runHarness(ctx, hf, df, ef, cmd.InOrStdin(), stdout, logger) }
		if relaysToHost(hf.stdio, hf.dsnFile, hf.configPath) {
			run = func() error { return runRelay(ctx, hostSocket, cmd.InOrStdin(), stdout) }
		}
		if err := run(); err != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "legion-harness run: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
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
	var host hostGateway
	var pods *podEvidence
	if endpoint.socket != "" {
		if host, err = loadHostGateway(ctx); err != nil {
			return err
		}
		if pods, err = loadPodEvidence(ctx, hf.podNamespace); err != nil {
			return err
		}
		defer pods.Close()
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
	cgroupRoot := ""
	var helper, reaper string
	if endpoint.socket != "" {
		if ef.trustReadOnlyUnmapped {
			return errors.New("--trust-read-only-unmapped is refused on a host: the service's reapers trust only what root owns")
		}
		if helper, reaper, err = hostExecutorBinaries(ef.toolwrap, ef.toolreap); err != nil {
			return err
		}
		cgroupRoot = host.cgroupRoot
	}
	token := rand.Text()
	execCfg, err := ef.config(log, hf.executorID, token, cgroupRoot, identity, logger, activity)
	if err != nil {
		return err
	}
	if endpoint.socket != "" {
		execCfg.Toolwrap, execCfg.Reaper = helper, reaper
	}
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	ex, registration, err := startExecutor(ctx, log, execCfg, "127.0.0.1:0", "", logger)
	if err != nil {
		return err
	}
	defer ex.Close()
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
	local := localRun{Commander: command.NewClient(registration.url, token, nil), ex: ex}
	cached, current := executors(log, local, hf.executorID, df.executorCallTimeout)
	cfg, err := df.config(log, cached, current, logger)
	if err != nil {
		return err
	}
	cfg.Activity = activity
	cfg.MemoryBeside = driver.TogetherMemory
	opts := gateway.Options{
		Agent: hf.agent, Executor: hf.executorID, Version: dispatchRelease(), StdioActor: endpoint.stdioActor, Logger: logger,
		Agents: cfg.Agents, Deployment: cfg.Deployment, Rules: cfg.Rules, SkillDirs: cfg.SkillDirs,
		Retirements: log,
	}
	if endpoint.socket != "" {
		opts.RequireToolUser, opts.ToolUsers, opts.PeerUsers, opts.PeerCgroupRoot = true, host.toolUsers, host.peers, host.cgroupRoot
		opts.PeerSessions = ex
		opts.Pods = pods.pods()
	}
	g, err := gateway.New(ctx, log, opts)
	if err != nil {
		return err
	}
	d, err := driver.New(cfg, driver.WithLiveSink(g))
	if err != nil {
		return err
	}
	if pods != nil {
		go func() {
			if err := pods.watch(ctx); err != nil && ctx.Err() == nil {
				logger.Error("legion-harness: the pod watch stopped; a later stop may need a reboot to settle", "error", err)
			}
		}()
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
