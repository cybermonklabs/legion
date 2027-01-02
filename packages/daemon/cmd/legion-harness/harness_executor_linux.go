package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/sjawhar/legion/daemon/internal/agentsession/executor"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/tools"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/cli"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func init() {
	registerHarnessCommand(newHarnessExecutorCommand)
}

type executorFlags struct {
	recordDir string
	outputDir string
	workdir   string
	toolUser  string
	toolwrap  string
	toolreap  string
}

func (f *executorFlags) register(cmd *cobra.Command) {
	kind := cmd.Name()
	cachePath := "<user cache dir>/legion/harness/" + kind + "/<executor id>"
	cmd.Flags().StringVar(&f.recordDir, "record-dir", "", "the executor's exclusive call-record directory; "+cachePath+"/records when empty. For speed, set it to tmpfs. On hosts using $XDG_RUNTIME_DIR or /dev/shm, keep it across logout with loginctl enable-linger or logind's RemoveIPC=no, as appropriate. If it disappears, the executor exits; restart it to settle its calls")
	cmd.Flags().StringVar(&f.outputDir, "output-dir", "", "the executor's exclusive tool-output directory, on disk because output may exceed memory; "+cachePath+"/output when empty, whatever --record-dir names")
	if kind == "run" {
		cmd.Flags().StringVar(&f.workdir, "workdir", "", "the directory used to derive the local executor ID; the current directory when empty")
	}
	cmd.Flags().StringVar(&f.toolwrap, "toolwrap", "", "the legion-toolwrap binary each tool runs under; the one beside this executable when empty")
	cmd.Flags().StringVar(&f.toolreap, "toolreap", "", "the legion-toolreap binary that forks each session's tools and outlives this process; the one beside this executable when empty")
	cmd.Flags().StringVar(&f.toolUser, "tool-user", "", "the non-root Unix user that tools and stdio MCP servers run as, which must not be able to read this process's credential files (the DSN file, the gateway's token files, the model key files); empty runs them as this process's user")
}

// config is the executor's setting from these flags. The executor itself reads what only it may
// know, its record directory's identity, its host and its evidence, when it is prepared.
func (f executorFlags) config(log executor.Log, id, token, cgroupRoot string, identity *toolwrap.Identity, logger *slog.Logger, activity func(int)) (executor.Config, error) {
	registry, err := tools.NewRegistry()
	if err != nil {
		return executor.Config{}, err
	}
	return executor.Config{
		ID: id, Token: token, CgroupRoot: cgroupRoot,
		Dir: f.recordDir, OutputDir: f.outputDir, Toolwrap: f.toolwrap, Reaper: f.toolreap,
		User:                 identity,
		EnableToolNamespaces: true,
		Resolve:              registry.Resolver(), Log: log, Start: procgroup.NoReaper,
		Logf:     func(format string, args ...any) { logger.Warn(fmt.Sprintf(format, args...)) },
		Activity: activity,
	}, nil
}

func (f executorFlags) toolIdentity() (*toolwrap.Identity, error) {
	identity, err := harnessToolAccount(f.toolUser)
	if identity == nil {
		return nil, err
	}
	if err := checkToolUserCapabilities(); err != nil {
		return nil, toolUserError(f.toolUser, err)
	}
	return identity, nil
}

var checkToolUserCapabilities = requireToolUserCapabilities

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

func lostExecutor(dir string, err error) error {
	return fmt.Errorf("the executor lost its record directory %s: %w; start it again", dir, err)
}

func newHarnessExecutorCommand(_, stderr io.Writer) *cobra.Command {
	cmd := &cobra.Command{
		Use:   "executor",
		Short: "run the tools of the harness's sessions beside a workspace, for drivers in other processes",
		Long:  "Run workspace tools for drivers on this host. Each tool starts in its session's recorded directory; an unusable directory is refused. The registration expires unless this process renews it. With --harness-address it is an issue pod's executor: it reaches the central harness over TLS 1.3 and writes no database.",
		Args:  cli.NoArguments,
	}
	var dsnFile, id, listen, tokenFile, url string
	var ef executorFlags
	var pf podFlags
	cmd.Flags().StringVar(&dsnFile, "postgres-dsn-file", "", "the file holding the DSN of the harness's own Postgres database")
	cmd.Flags().StringVar(&id, "executor-id", "", "the id drivers find this executor by, which workspaces name")
	cmd.Flags().StringVar(&listen, "executor-listen", "", "serve the executor protocol on this loopback address (127.0.0.1:<port>)")
	cmd.Flags().StringVar(&tokenFile, "executor-token-file", "", "the file holding the bearer token a driver sends")
	cmd.Flags().StringVar(&url, "executor-url", "", "the URL drivers reach this executor at; http://<the address it listens on> when empty")
	ef.register(cmd)
	pf.register(cmd)
	registerHarnessConfig(cmd, nil, nil)
	cmd.AddCommand(newExecutorTerminationEvidenceCommand(stderr))
	cmd.RunE = cli.Runs(func(ctx context.Context, _ []string) int {
		logger := slog.New(slog.NewTextHandler(stderr, nil))
		err := runExecutorCommand(ctx, cmd, pf, ef, map[string]string{
			"postgres-dsn-file": dsnFile, "executor-id": id, "executor-listen": listen, "executor-token-file": tokenFile, "executor-url": url,
		}, logger)
		if err != nil && ctx.Err() == nil {
			fmt.Fprintf(stderr, "legion-harness executor: %v\n", err)
			return 1
		}
		return 0
	})
	return cmd
}

// runExecutorCommand runs the executor in the mode its flags choose. An issue pod's executor makes
// itself not dumpable before anything else, so no credential it opens later can be read through
// /proc by another process of the pod.
func runExecutorCommand(ctx context.Context, cmd *cobra.Command, pf podFlags, ef executorFlags, host map[string]string, logger *slog.Logger) error {
	if pf.harnessAddress != "" {
		if err := notDumpable(); err != nil {
			return err
		}
	}
	if err := checkExecutorMode(cmd, pf, ef, host); err != nil {
		return err
	}
	if pf.harnessAddress == "" {
		return runHarnessExecutor(ctx, host["postgres-dsn-file"], host["executor-id"], host["executor-listen"], host["executor-token-file"], host["executor-url"], ef, logger)
	}
	setup, err := settlePod(pf, ef, os.Getenv)
	if err != nil {
		return err
	}
	if setup.identity, err = ef.toolIdentity(); err != nil {
		return err
	}
	stopTracing, err := startTracing(ctx, "executor")
	if err != nil {
		return err
	}
	defer stopTracing()
	return runPodExecutor(ctx, setup, logger)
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
	cfg, err := ef.config(log, id, token, "", identity, logger, activity)
	if err != nil {
		return err
	}
	ex, registration, err := startExecutor(ctx, log, cfg, addr, url, logger)
	if err != nil {
		return err
	}
	defer ex.Close()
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
