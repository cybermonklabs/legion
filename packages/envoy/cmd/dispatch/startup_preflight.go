package main

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/KimMachineGun/automemlimit/memlimit"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
)

// setGoMemoryLimit gives the Go runtime a soft memory limit of 90% of the container's, so the
// collector works harder as the heap nears it rather than letting garbage pile up until the
// container is killed at its limit (the deployment's appMemory, which sizedResources sets as the
// container's limit for newDispatchKubernetes: 4Gi where the stack leaves it unset,
// defaultDispatchAppMemory); nothing else tells the runtime that limit exists. The ratio is
// automemlimit's default, 0.9. provider reads the container's limit: main passes
// memlimit.FromCgroup, which reads memory.max under control group v2 and memory.limit_in_bytes
// under v1, takes the smallest in the hierarchy and reports `max` as no limit; a test passes its
// own rather than depending on the runner's control group. Where no limit is readable the runtime
// keeps having none. GOMEMLIMIT and AUTOMEMLIMIT stay automemlimit's own variables, read inside
// memlimit.Set and not settings rows (setting): a GOMEMLIMIT, or AUTOMEMLIMIT=off, skips the
// provider, and any other AUTOMEMLIMIT replaces the ratio. It logs one line naming the limit it
// read and the limit it set, or why it set none.
func setGoMemoryLimit(provider memlimit.Provider) {
	read, readErr, called := uint64(0), error(nil), false
	limit, err := memlimit.Set(memlimit.WithProvider(func() (uint64, error) {
		called = true
		read, readErr = provider()
		return read, readErr
	}))
	switch {
	case called && readErr != nil:
		// memlimit.ErrNoLimit, or no control group to read (a laptop, a host outside a
		// container): either way the limit stays unset.
		slog.Info("dispatch: no go memory limit set: no container memory limit readable", "reason", readErr.Error())
	case err != nil:
		// An AUTOMEMLIMIT that is neither `off` nor a ratio in (0, 1]: the library refuses it
		// before reading anything and leaves the limit as it was.
		slog.Warn("dispatch: no go memory limit set", "error", err)
	case called:
		slog.Info("dispatch: go memory limit set from the container's", "container_limit_bytes", read, "go_memory_limit_bytes", limit)
	case limit == math.MaxInt64:
		slog.Info("dispatch: no go memory limit set: GOMEMLIMIT or AUTOMEMLIMIT=off in the environment, so the container's was not read")
	default:
		slog.Info("dispatch: go memory limit taken from GOMEMLIMIT; the container's was not read", "go_memory_limit_bytes", limit)
	}
}

func prepareStartup() (prepared *startupState) {
	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))
	// First, before the server allocates anything the collector would have to catch up on.
	setGoMemoryLimit(memlimit.FromCgroup)
	env := processSettings()
	if len(os.Args) > 1 {
		os.Exit(runSubcommand(context.Background(), os.Args[1:], env, os.Stdout, os.Stderr))
	}
	// Before the server serves, so an operator's trace holds the whole of what it then maps; a
	// subcommand, which has exited by here, writes none. Its context never ends, so the trace
	// runs to the end of the process.
	startMemoryTrace(context.Background(), env.get("DISPATCH_MEMORY_TRACE"))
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
	// were judged with the rest of the settings (parseAddressLists), and their hosts against the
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

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	// The return transfers cleanup to main; a panic before it must still run these defers.
	defer func() {
		if prepared == nil {
			cancel()
		}
	}()
	// The profiler binds first, before NATS, migrations and the rest of boot, so a slow or hung
	// boot can be profiled and a port clash refuses the boot before anything connects.
	if _, err := startPprof(ctx, boot.PprofAddr); err != nil {
		slog.Error("dispatch: pprof", "error", err)
		os.Exit(1)
	}
	return &startupState{
		env:         env,
		boot:        boot,
		envoyConfig: envoyConfig,
		serverURL:   serverURL,
		dataDir:     dataDir,
		appCfg:      appCfg,
		ctx:         ctx,
		cancel:      cancel,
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
func loadAppCredentials(env settingValues, dataDir string) (*auth.AppConfig, appCredentialSource, error) {
	if cfg, err := auth.LoadAppFromEnv(env.get); err != nil {
		return nil, appCredentialSource{}, fmt.Errorf("load app from env: %w", err)
	} else if cfg != nil {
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
	cfg, err := config.Load(env.lookup, options)
	if err != nil {
		return nil, err
	}
	for _, warning := range cfg.Warnings {
		slog.Warn(warning.Message, "path", warning.Path, "fix", warning.Fix)
	}
	return cfg, nil
}
