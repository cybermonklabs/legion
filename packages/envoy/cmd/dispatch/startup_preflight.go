package main

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

// setDefaultLogger makes every log line of the process, slog's and the standard log package's
// (slog.SetDefault routes that package into the handler), one JSON object on w in the form Cloud
// Logging reads (logging.NewCloudHandler). Every other logger of the process writes through this
// handler or another logging.NewCloudHandler, so the log has one form. main calls it with stderr
// before anything logs, a subcommand included.
func setDefaultLogger(w io.Writer) {
	slog.SetDefault(slog.New(logging.NewCloudHandler(w)))
}

func prepareStartup() *startupState {
	setDefaultLogger(os.Stderr)
	env := processSettings()
	if len(os.Args) > 1 {
		os.Exit(runSubcommand(context.Background(), os.Args[1:], env, os.Stdout, os.Stderr))
	}
	boot, err := resolveBootConfig(env)
	if err != nil {
		slog.Error("dispatch: resolve boot config", "error", err)
		os.Exit(1)
	}
	// Dispatch's Google Cloud identity at the listener needs a metadata server, decided once here:
	// a machine with none refuses to start, naming the setting, and a metadata server that does
	// not answer later fails only the call it was asked for, which its delivery tries again.
	if boot.EnvoyGoogleAudience != "" {
		if err := dispatchenvoy.CheckGoogleIdentity(context.Background()); err != nil {
			slog.Error("dispatch: Envoy listener identity", "error", err)
			os.Exit(1)
		}
	}
	// The registry's pace, before anything registers or reads what is live. The live window stays
	// three beats, as processes.LiveWindow is of processes.HeartbeatInterval, so a run cannot give
	// itself a window shorter than its own heartbeat, and the wait a refused process makes
	// (Register: one live window and one heartbeat) shortens with it.
	if boot.ProcessHeartbeat > 0 {
		processes.HeartbeatInterval = boot.ProcessHeartbeat
		processes.LiveWindow = 3 * boot.ProcessHeartbeat
	}

	envoyConfig, err := loadEnvoyConfig(env, config.LoadOptions{})
	if err != nil {
		slog.Error("dispatch: load envoy config", "error", err)
		os.Exit(1)
	}
	serverURL := ""
	if envoyConfig.Dispatch != nil {
		serverURL = envoyConfig.Dispatch.ServerURL
	}
	// The served and the former addresses are beside the canonical origin: their own spellings
	// were judged with the rest of the settings (collectBootFeatures), and their hosts against the
	// canonical origin's, the proof origins' and each other's only now that the canonical origin
	// is read; so are the sites that may frame the conversation page (checkAddresses).
	if err := checkAddresses(boot, serverURL); err != nil {
		slog.Error("dispatch: resolve boot config", "error", err)
		os.Exit(1)
	}
	// The App credentials are read before anything connects, so the dev sign-in fence refuses a
	// key it will not sign with before NATS or Postgres is dialled.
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
	if boot.DevSignIn {
		cookies := "cookies are valid on this process only"
		if boot.DevSignInSharedKey != "" {
			cookies = "cookies are valid on every process given this DISPATCH_DEV_SIGNIN_SHARED_KEY"
		}
		slog.Warn("dispatch: dev sign-in mounted: any email signs in at /auth/_dev/signin without the sign-in issuer; "+cookies, "origin", serverURL)
	}

	signals, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	ctx, cancel := context.WithCancel(signals)
	return &startupState{
		env:         env,
		boot:        boot,
		envoyConfig: envoyConfig,
		serverURL:   serverURL,
		dataDir:     dataDir,
		appCfg:      appCfg,
		signals:     signals,
		stopSignals: stopSignals,
		ctx:         ctx,
		cancel:      cancel,
		// One registry from the start: a step-on process's starting handler serves /metrics from
		// it (listenWhileStarting) before the parts that count on it are built.
		met: metrics.New(),
	}
}

func defaultDataDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "dispatch"), nil
}

// appCredentialSource is where loadAppCredentials found the App: the environment, or the data
// dir's app.json at Path. The dev sign-in fence decides on it; String is the form the boot log
// prints.
type appCredentialSource struct {
	Path string
}

func (s appCredentialSource) String() string {
	if s.Path != "" {
		return "file:" + s.Path
	}
	return "env"
}

// loadAppCredentials returns the App and where it came from. The environment (the DISPATCH_APP_*
// rows of the settings table) wins over the file; either may be absent, which returns a nil App.
// The environment names the App when DISPATCH_APP_CLIENT_ID is set, and only then is
// DISPATCH_APP_ID read, by the table's integer rule, and handed to the App as that number; where
// app.json names the App, a value left in DISPATCH_APP_ID is not read and refuses no start.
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

// loadEnvoyConfig is envoy.json as Dispatch reads it: the files config.Load finds, the user file
// under the XDG_CONFIG_HOME row, overridden by the DISPATCH_SERVER_URL and NATS_URLS rows of the
// settings table. Each file config.Load found and did not read is logged at WARN once at start.
func loadEnvoyConfig(env settingValues, options config.LoadOptions) (*config.EnvoyConfig, error) {
	return loadEnvoyConfigLogged(env.lookup, options, slog.Default())
}

func loadEnvoyConfigLogged(lookup func(string) (string, bool), options config.LoadOptions, logger *slog.Logger) (*config.EnvoyConfig, error) {
	cfg, err := config.Load(lookup, options)
	if err != nil {
		return nil, err
	}
	for _, warning := range cfg.Warnings {
		logger.Warn(warning.Message, "path", warning.Path, "fix", warning.Fix)
	}
	return cfg, nil
}
