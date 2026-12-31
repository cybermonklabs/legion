package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/metrics"
)

func prepareStartup(build buildOptions) *startupState {
	log := &switchedLines{direct: os.Stderr}
	if build.holdLines {
		log.direct = os.Stdout
	}
	slog.SetDefault(slog.New(slog.NewTextHandler(log, nil)))
	env := processSettings()
	memory := memorybudget.SetFromContainer()
	slog.Info("dispatch: Go memory limit", "limit_bytes", debug.SetMemoryLimit(-1), "from_container", memory.Server > 0,
		"agent_ceiling_bytes", memory.AgentCeiling, "agent_limit_bytes", memory.AgentLimit)
	boot, err := resolveBootConfig(env)
	if err != nil {
		slog.Error("dispatch: resolve boot config", "error", err)
		os.Exit(1)
	}
	runner, leaseCallers, leases, declaredCallers := reserveLeases(boot)
	logConnectionBudget(boot.ConnectionBudget)

	if boot.EnvoyGoogleAudience != "" {
		if err := dispatchenvoy.CheckGoogleIdentity(context.Background()); err != nil {
			slog.Error("dispatch: Envoy listener identity", "error", err)
			os.Exit(1)
		}
	}
	if boot.ProcessHeartbeat > 0 {
		processes.HeartbeatInterval = boot.ProcessHeartbeat
		processes.LiveWindow = 3 * boot.ProcessHeartbeat
	}

	envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
	if err != nil {
		logEnvoyConfigRefusal(err)
		os.Exit(1)
	}
	serverURL := ""
	if envoyConfig.Dispatch != nil {
		serverURL = envoyConfig.Dispatch.ServerURL
	}
	if err := checkAddresses(boot, serverURL); err != nil {
		slog.Error("dispatch: resolve boot config", "error", err)
		os.Exit(1)
	}
	dataDir, err := defaultDataDir()
	if err != nil {
		slog.Error("dispatch: resolve data dir", "error", err)
		os.Exit(1)
	}
	appCfg, appSource, err := loadAppCredentials(env, dataDir)
	if err != nil {
		slog.Error("dispatch: load app credentials", "error", err)
		os.Exit(1)
	}
	if err := api.RefuseMixedGitHubCredentials(appCfg, boot.ResultsGitHubTokenSource); err != nil {
		slog.Error("dispatch: configure GitHub reads", "error", err)
		os.Exit(1)
	}
	if err := devSignInLoadedFence(boot, serverURL, appCfg, appSource); err != nil {
		slog.Error("dispatch: dev sign-in", "error", err)
		os.Exit(1)
	}
	if appCfg == nil {
		slog.Info("dispatch: no app credentials yet — dashboard will respond 503 until configured")
	} else {
		slog.Info("dispatch: loaded github app", "slug", appCfg.Slug, "client_id", appCfg.ClientID, "source", appSource.String())
	}
	if boot.DevSignIn && boot.Roles.Has(dispatchroles.API) {
		cookies := "cookies are valid on this process only"
		if boot.DevSignInSharedKey != "" {
			cookies = "cookies are valid on every process given this DISPATCH_DEV_SIGNIN_SHARED_KEY"
		}
		slog.Warn("dispatch: dev sign-in mounted: any email signs in at /auth/_dev/signin without the sign-in issuer; "+cookies, "origin", serverURL)
	}

	signals, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx, cancelWork := context.WithCancelCause(context.Background())
	state := &startupState{
		env:             env,
		boot:            boot,
		memory:          memory,
		envoyConfig:     envoyConfig,
		serverURL:       serverURL,
		dataDir:         dataDir,
		appCfg:          appCfg,
		signals:         signals,
		stopSignals:     stopSignals,
		grace:           build.grace,
		marks:           build.marks,
		holdLines:       build.holdLines,
		serveFailure:    build.serveFailure,
		holdStop:        build.holdStop,
		ctx:             ctx,
		cancelWork:      cancelWork,
		runner:          runner,
		leaseCallers:    leaseCallers,
		leases:          leases,
		declaredCallers: declaredCallers,
		met:             metrics.New(),
		log:             log,
	}
	state.lines.Watch(signals, state.killAfter)
	state.cancel = func() {
		state.lines.Begin()
		state.holdStopForSignal()
		state.stopWork()
	}
	return state
}

const stopHeldLine = "dispatch: the stop holds its start for a signal"

func (state *startupState) holdStopForSignal() {
	if state.holdStop {
		slog.Info(stopHeldLine)
		<-state.signals.Done()
	}
}

const heldStandardErrorFD = 3

const stopEndedLine = "dispatch: the ordered stop and its deferred cleanup ended"

func (state *startupState) reportStopEnded() {
	if state.holdLines {
		slog.Info(stopEndedLine)
	}
}

func (state *startupState) startEventLines() {
	if state.holdLines {
		holdStandardError()
	}
	startLines(state.marks)
	if state.holdLines {
		os.Stderr = os.Stdout
	}
}

func holdStandardError() {
	var stat unix.Stat_t
	if err := unix.Fstat(heldStandardErrorFD, &stat); err != nil || stat.Mode&unix.S_IFMT != unix.S_IFIFO {
		slog.Error("dispatch: the held-lines build needs its full standard-error pipe", "fd", heldStandardErrorFD, "error", err)
		os.Exit(2)
	}
	if err := unix.Dup2(heldStandardErrorFD, syscall.Stderr); err != nil {
		slog.Error("dispatch: install the held standard-error pipe", "error", err)
		os.Exit(2)
	}
	if err := unix.SetNonblock(syscall.Stderr, false); err != nil {
		slog.Error("dispatch: make the held standard-error pipe blocking", "error", err)
		os.Exit(2)
	}
	_ = unix.Close(heldStandardErrorFD)
}

func defaultDataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "dispatch"), nil
}

type appCredentialSource struct {
	Path string
}

func (s appCredentialSource) String() string {
	if s.Path != "" {
		return "file:" + s.Path
	}
	return "env"
}

func loadAppCredentials(env settingValues, dataDir string) (*auth.AppConfig, appCredentialSource, error) {
	if env.get("DISPATCH_APP_CLIENT_ID") != "" {
		appID, _, err := integerSetting(env, "DISPATCH_APP_ID")
		if err != nil {
			return nil, appCredentialSource{}, fmt.Errorf("load app from env: %w", err)
		}
		cfg, err := auth.LoadAppFromEnv(env.get, appID)
		if err != nil {
			return nil, appCredentialSource{}, fmt.Errorf("load app from env: %w", err)
		}
		return cfg, appCredentialSource{}, nil
	}
	path := filepath.Join(dataDir, "app.json")
	cfg, err := auth.ReadApp(path)
	if err != nil {
		return nil, appCredentialSource{}, fmt.Errorf("read %s: %w", path, err)
	}
	if cfg == nil {
		return nil, appCredentialSource{}, nil
	}
	return cfg, appCredentialSource{Path: path}, nil
}

func loadEnvoyConfig(env settingValues, options config.LoadOptions) (*config.EnvoyConfig, error) {
	return loadEnvoyConfigLogged(env.lookup, options, slog.Default(), os.Stderr)
}

func loadEnvoyConfigLogged(lookup func(string) (string, bool), options config.LoadOptions, logger *slog.Logger, stderr io.Writer) (*config.EnvoyConfig, error) {
	cfg, err := config.Load(lookup, options)
	if err != nil {
		return nil, err
	}
	for _, warning := range cfg.Warnings {
		if warning.Command == "" {
			logger.Warn(warning.Message, "path", warning.Path, "fix", warning.Fix)
		} else {
			logThenCommand(logger, stderr, slog.LevelWarn, warning.Command, warning.Message, "path", warning.Path)
		}
	}
	return cfg, nil
}

func logEnvoyConfigRefusal(err error) {
	var unread *config.UnreadFileError
	if errors.As(err, &unread) && unread.Command != "" {
		logThenCommand(slog.Default(), os.Stderr, slog.LevelError, unread.Command, "dispatch: load envoy config", "error", unread.Notice)
		return
	}
	slog.Error("dispatch: load envoy config", "error", err)
}

func logThenCommand(logger *slog.Logger, stderr io.Writer, level slog.Level, command, msg string, args ...any) {
	logger.Log(context.Background(), level, msg, append(args, "fix", "run the command on the next line")...)
	fmt.Fprintln(stderr, command)
}
