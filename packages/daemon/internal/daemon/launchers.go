package daemon

import (
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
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
	runtime.BackendCodex:  resolveCodex,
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

func resolveOmp(cfg config.Config, lookupEnv func(string) (string, bool), getenv func(string) string) (launchReads, error) {
	invocation, err := omplaunch.Resolve(cfg.OmpInvocation, getenv)
	if err != nil {
		return launchReads{}, err
	}
	resolved := []any{"invocation", invocation.Words}
	var skillInstaller string
	if slices.ContainsFunc(cfg.ACPRoles, func(role claim.Role) bool { return cfg.BackendFor(role) == runtime.BackendOmp }) {
		if skillInstaller, err = resolveTool(lookupEnv, cfg.StateDir, skillInstallerTool); err != nil {
			return launchReads{}, err
		}
		if skillInstaller == "" {
			return launchReads{}, fmt.Errorf("acp_roles names a role on Oh My Pi, and boot is missing %s (set %s to an absolute executable path)",
				skillInstallerTool, toolEnv(skillInstallerTool))
		}
		resolved = append(resolved, "skill_installer", skillInstaller)
	}
	return launchReads{
		launcher:   tmux.NewOmpAgentLauncher(cfg.OmpLaunchPrefix, invocation.Words, invocation.File, skillInstaller),
		invocation: invocation.Words,
		log: func(log *slog.Logger) {
			log.Info("legion daemon resolved OMP invocation for boot probes and panes", resolved...)
		},
	}, nil
}

const skillInstallerTool = "activate-role"

const claudePluginDirEnv = "LEGION_CLAUDE_PLUGIN_DIR"

func resolveClaude(cfg config.Config, lookupEnv func(string) (string, bool), _ func(string) string) (launchReads, error) {
	var launch tmux.ClaudeLaunch
	var adapter string
	var missing []string
	tools := map[string]*string{"claude": &launch.Binary, "bun": &launch.Bun}
	if len(cfg.ACPRoles) > 0 {
		tools["claude-agent-acp"], tools[skillInstallerTool] = &adapter, &launch.SkillInstaller
	}
	for tool, into := range tools {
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
	resolved := []any{"claude", launch.Binary, "plugin", launch.PluginDir, "bun", launch.Bun}
	if adapter != "" {
		launch.Adapter = []string{adapter}
		resolved = append(resolved, "adapter", adapter, "skill_installer", launch.SkillInstaller)
	}
	return launchReads{
		launcher: tmux.NewClaudeLauncher(launch),
		log: func(log *slog.Logger) {
			log.Info("legion daemon resolved Claude Code for the roles worker_backends puts on claude", resolved...)
		},
	}, nil
}

const codexGatewayTokenSetting = "runtime.tmux.pane_env." + runtime.CodexTokenFileVariable

func codexGatewayTokenFile(cfg config.Config) string {
	if cfg.Runtime.Tmux == nil || !slices.Contains(cfg.Backends(), runtime.BackendCodex) {
		return ""
	}
	return cfg.Runtime.Tmux.PaneEnv[runtime.CodexTokenFileVariable]
}

func resolveCodex(cfg config.Config, lookupEnv func(string) (string, bool), _ func(string) string) (launchReads, error) {
	if err := cfg.CheckCodex(); err != nil {
		return launchReads{}, err
	}
	onCodex := func(role claim.Role) bool { return cfg.BackendFor(role) == runtime.BackendCodex }
	launched := slices.ContainsFunc(cfg.ACPRoles, onCodex)
	bridged := onCodex(claim.RoleImplementer) && !cfg.ACPRole(claim.RoleImplementer)
	reason := "worker_backends.implementer runs on codex"
	if !bridged {
		reason = "acp_roles names a role on codex"
	}
	var install runtime.CodexInstall
	var adapter, skillInstaller string
	type needed struct {
		name string
		dest *string
	}
	tools := []needed{{"codex", &install.Binary}}
	if bridged {
		tools = append(tools, needed{"bun", &install.Bun})
	}
	if launched {
		tools = append(tools, needed{"codex-acp", &adapter}, needed{"activate-role", &skillInstaller})
	}
	for _, tool := range tools {
		found, err := resolveTool(lookupEnv, cfg.StateDir, tool.name)
		if err != nil {
			return launchReads{}, err
		}
		if found == "" {
			return launchReads{}, fmt.Errorf("%s: set %s to an absolute executable path or install %s on PATH", reason, toolEnv(tool.name), tool.name)
		}
		*tool.dest = found
	}
	resolved := []any{"codex", install.Binary}
	if bridged {
		install.Plugin, _ = lookupEnv(runtime.CodexPluginVariable)
		roleBundle, _ := lookupEnv(claudePluginDirEnv)
		if !filepath.IsAbs(install.Plugin) || !filepath.IsAbs(roleBundle) {
			return launchReads{}, fmt.Errorf("worker_backends.implementer runs on codex: set %s and %s to absolute package directories", runtime.CodexPluginVariable, claudePluginDirEnv)
		}
		install.RoleEntry = filepath.Join(roleBundle, runtime.CodexRoleEntry)
		if err := install.Validate(); err != nil {
			return launchReads{}, err
		}
		resolved = append(resolved, "plugin", install.Plugin)
	}
	if launched {
		resolved = append(resolved, "adapter", adapter, "skill_installer", skillInstaller)
	}
	env := cfg.Runtime.Tmux.PaneEnv
	tokenFile := codexGatewayTokenFile(cfg)
	if cfg.Runtime.Tmux.PaneUser == "" {
		info, err := os.Stat(tokenFile)
		if err != nil {
			return launchReads{}, fmt.Errorf("%s: %w", codexGatewayTokenSetting, err)
		}
		if !info.Mode().IsRegular() || info.Size() == 0 {
			return launchReads{}, fmt.Errorf("%s must name a non-empty regular file", codexGatewayTokenSetting)
		}
		if err := unix.Faccessat(unix.AT_FDCWD, tokenFile, unix.R_OK, unix.AT_EACCESS); err != nil {
			return launchReads{}, fmt.Errorf("%s is unreadable to the pane user: %w", codexGatewayTokenSetting, err)
		}
	}
	return launchReads{
		launcher: tmux.NewCodexAgentLauncher(install, env[runtime.CodexURLVariable], env[runtime.CodexModelVariable], tokenFile, adapter, skillInstaller),
		log: func(log *slog.Logger) {
			log.Info("legion daemon resolved Codex for the roles worker_backends puts on codex", resolved...)
		},
	}, nil
}
