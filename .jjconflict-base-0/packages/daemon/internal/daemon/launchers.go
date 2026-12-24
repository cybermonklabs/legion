package daemon

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/omplaunch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
)

type launchReads struct {
	launcher   tmux.Launcher
	log        func(*slog.Logger)
	invocation string
}

type launchResolver func(cfg config.Config, lookup func(string) (string, bool), getenv func(string) string) (launchReads, error)

var launchResolvers = map[runtime.Backend]launchResolver{
	runtime.BackendOmp:    resolveOmp,
	runtime.BackendClaude: resolveClaude,
}

func resolveLaunchers(cfg config.Config, lookup func(string) (string, bool), getenv func(string) string, hostOMP bool) (map[runtime.Backend]launchReads, error) {
	reads := map[runtime.Backend]launchReads{}
	for _, backend := range cfg.Backends() {
		if backend == runtime.BackendOmp && !hostOMP {
			continue
		}
		resolve, ok := launchResolvers[backend]
		if !ok {
			return nil, fmt.Errorf("the daemon has no launch for backend %q under runtime: tmux", backend)
		}
		read, err := resolve(cfg, lookup, getenv)
		if err != nil {
			return nil, err
		}
		reads[backend] = read
	}
	return reads, nil
}

func resolveOmp(cfg config.Config, _ func(string) (string, bool), getenv func(string) string) (launchReads, error) {
	invocation, err := omplaunch.ResolveInvocation(cfg.OmpInvocation, getenv)
	if err != nil {
		return launchReads{}, err
	}
	return launchReads{
		launcher:   tmux.NewOmpLauncher(cfg.OmpLaunchPrefix, invocation),
		invocation: invocation,
		log: func(log *slog.Logger) {
			log.Info("legion daemon resolved OMP invocation for boot probes and panes", "invocation", invocation)
		},
	}, nil
}

const claudePluginDirEnv = "LEGION_CLAUDE_PLUGIN_DIR"

func resolveClaude(cfg config.Config, lookupEnv func(string) (string, bool), _ func(string) string) (launchReads, error) {
	var launch tmux.ClaudeLaunch
	var missing []string
	for tool, into := range map[string]*string{"claude": &launch.Binary, "bun": &launch.Bun} {
		found, err := resolveTool(lookupEnv, cfg.StateDir, tool)
		if err != nil {
			return launchReads{}, err
		}
		if found == "" {
			missing = append(missing, fmt.Sprintf("%s (set %s to an absolute executable path)", tool, toolEnv(tool)))
		}
		*into = found
	}
	dir, _ := lookupEnv(claudePluginDirEnv)
	switch {
	case dir == "":
		missing = append(missing, fmt.Sprintf("the claude-envoy plugin (set %s to its package directory)", claudePluginDirEnv))
	case !filepath.IsAbs(dir):
		return launchReads{}, fmt.Errorf("%s is not an absolute path: %q", claudePluginDirEnv, dir)
	default:
		for _, file := range capabilities.ClaudePluginFiles() {
			if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(file))); err != nil {
				return launchReads{}, fmt.Errorf("%s %s holds no %s: build the plugin (unpack an npm pack of the published @sjawhar/claude-envoy, or run bun scripts/build.ts --out <dir> in packages/claude-envoy)", claudePluginDirEnv, dir, file)
			}
		}
		launch.PluginDir = dir
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return launchReads{}, fmt.Errorf("worker_backends runs a role on claude, and boot is missing %s", strings.Join(missing, ", "))
	}
	return launchReads{
		launcher: tmux.NewClaudeLauncher(launch),
		log: func(log *slog.Logger) {
			log.Info("legion daemon resolved Claude Code for the roles worker_backends puts on claude",
				"claude", launch.Binary, "plugin", launch.PluginDir, "bun", launch.Bun)
		},
	}, nil
}
