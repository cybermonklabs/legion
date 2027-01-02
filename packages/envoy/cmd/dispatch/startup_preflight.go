package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api/github"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/memorybudget"
	"github.com/sjawhar/envoy/internal/dispatch/platform/serverlog"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/processor"
	dispatchroles "github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/metrics"
)

func setDefaultLogger(w io.Writer) {
	slog.SetDefault(slog.New(serverlog.NewHandler(w)))
}

func prepareStartup(build buildOptions) *startupState {
	log := &switchedLines{direct: build.holds.diagnostics(os.Stderr)}
	setDefaultLogger(log)
	env := processSettings()
	slog.Info("dispatch: starting", "processor", processor.Name())
	memory, goLimit := memorybudget.SetGoLimit(env.get("GOMEMLIMIT"))
	slog.Info("dispatch: memory limits", "memory_bytes", memory, "go_memory_limit_bytes", goLimit)
	boot, err := resolveBootConfig(env)
	if err != nil {
		slog.Error("dispatch: resolve boot config", "error", err)
		os.Exit(1)
	}
	editorCode, err := startEditorCode(context.Background(), boot.EditorCode, memory, goLimit)
	if err != nil {
		slog.Error("dispatch: DISPATCH_EDITOR_CODE is on, and the editor's code does not start", "error", err)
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
	processes.HeartbeatInterval = cmp.Or(boot.ProcessHeartbeat, processes.HeartbeatInterval)
	processes.LiveWindow = cmp.Or(3*boot.ProcessHeartbeat, processes.LiveWindow)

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
	if err := github.RefuseMixedGitHubCredentials(appCfg, boot.ResultsGitHubTokenSource != nil); err != nil {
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

	codec, err := documentCodec(boot.EditorCode)
	if err != nil {
		slog.Error("dispatch: the code that reads and writes Markdown", "error", err)
		os.Exit(1)
	}

	signals, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx, cancelWork := context.WithCancelCause(context.Background())
	state := &startupState{
		env:             env,
		boot:            boot,
		envoyConfig:     envoyConfig,
		serverURL:       serverURL,
		dataDir:         dataDir,
		appCfg:          appCfg,
		codec:           codec,
		signals:         signals,
		stopSignals:     stopSignals,
		grace:           build.grace,
		holds:           build.holds,
		ctx:             ctx,
		cancelWork:      cancelWork,
		runner:          runner,
		leaseCallers:    leaseCallers,
		leases:          leases,
		declaredCallers: declaredCallers,
		met:             metrics.New(),
		editorCode:      editorCode,
		log:             log,
		natsLog:         slog.Default(),
		stopping:        stopProgress{clock: clock.Real()},
	}
	state.lines.Watch(signals, state.killAfter)
	state.cancel = func() {
		state.lines.Begin()
		state.holds.holdForSignal(signals)
		state.stopWork()
	}
	return state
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
	return loadEnvoyConfigLogged(env.lookup, options, slog.Default())
}

func loadEnvoyConfigLogged(lookup func(string) (string, bool), options config.LoadOptions, logger *slog.Logger) (*config.EnvoyConfig, error) {
	cfg, err := config.Load(lookup, options)
	if err != nil {
		return nil, err
	}
	for _, warning := range cfg.Warnings {
		logger.Warn(warning.Message, "path", warning.Path, "fix", cmp.Or(warning.Command, warning.Fix))
	}
	return cfg, nil
}

func logEnvoyConfigRefusal(err error) {
	var unread *config.UnreadFileError
	if errors.As(err, &unread) && unread.Command != "" {
		slog.Error("dispatch: load envoy config", "error", unread.Notice, "fix", unread.Command)
		return
	}
	slog.Error("dispatch: load envoy config", "error", err)
}
