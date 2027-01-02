package rolestart

import (
	"maps"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claudelaunch"
	"github.com/sjawhar/legion/daemon/internal/launcher"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/ompsessions"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

var gitConfigPairs = slices.Concat(workspace.GitHubCredentialPairs(), [][2]string{
	{"core.fsmonitor", ""},
	{"core.hooksPath", "/dev/null"},
}, workspace.PackWindowConfig())

// GitConfigPairs are the Git settings that every role's Git reads from its environment: the GitHub
// credential helper, no fsmonitor and no hooks, and the pack windows.
func GitConfigPairs() [][2]string { return slices.Clone(gitConfigPairs) }

// GitConfigEnvironment is GitConfigPairs as NAME=value: GIT_CONFIG_COUNT, then the key and the value
// of each pair.
func GitConfigEnvironment() []string {
	env := []string{"GIT_CONFIG_COUNT=" + strconv.Itoa(len(gitConfigPairs))}
	for i, pair := range gitConfigPairs {
		env = append(env, "GIT_CONFIG_KEY_"+strconv.Itoa(i)+"="+pair[0], "GIT_CONFIG_VALUE_"+strconv.Itoa(i)+"="+pair[1])
	}
	return env
}

var runtimeOwned = func() map[string]bool {
	owned := map[string]bool{
		"LEGION_TREE": true, "LEGION_ISSUE": true, "LEGION_ISSUE_TRAILER": true, "LEGION_ROLE": true, "LEGION_CONTROLLER": true,
		"LEGION_GENERATION": true, "LEGION_PROJECT": true, "LEGION_DAEMON_URL": true,
		"LEGION_STATE_DIR": true, "LEGION_WORKSPACE": true, "ENVOY_NATS_URL": true, "ENVOY_NATIVE_NATS_URL": true, "ENVOY_URL": true,
		"DISPATCH_URL": true, "GH_CONFIG_DIR": true, "GH_TOKEN": true, "GITHUB_TOKEN": true, "GH_HOST": true,
		"LEGION_GH_OWNERS_DIR": true, "LEGION_GH_PATH": true,
		"PATH": true, "PI_SHELL_PREFIX": true, "GIT_TERMINAL_PROMPT": true, leakguard.CheckVar: true, leakguard.CheckerVar: true,
		shimwire.WarmCodegraphEnv: true,
		"XDG_CONFIG_HOME":         true, "XDG_CACHE_HOME": true, "XDG_DATA_HOME": true, "XDG_STATE_HOME": true,
		"TMPDIR": true, "GOCACHE": true, "GOMODCACHE": true, "BUN_INSTALL_CACHE_DIR": true, "CODEGRAPH_BUILD_LOCK": true,
		"POD_UID": true, "LEGION_BOOT_TOKEN_FILE": true, "DISPATCH_TOKEN_FILE": true,
		"AGENT_SECRETS_URL": true, "AGENT_SECRETS_KEY_DIR": true,
		"UV_PYTHON_INSTALL_DIR": true, "UV_CACHE_DIR": true, "UV_LINK_MODE": true,
		"CLAUDE_CONFIG_DIR": true, "CLAUDE_CODE_DISABLE_CRON": true, "XDG_RUNTIME_DIR": true,
		claudelaunch.SessionVariable: true, ompsessions.StorageVariable: true, ompsessions.DSNFileVariable: true,
		launcher.TestPGVariable:          true,
		launcher.ProbeAddressVariable:    true,
		runtime.SessionExclusiveVariable: true,
		runtime.SystemPromptArmsVariable: true,
	}
	for _, name := range []string{
		"GIT_CONFIG_GLOBAL", "GIT_CONFIG_NOSYSTEM",
		"GIT_CONFIG_KEY_9", "GIT_CONFIG_VALUE_9", "GIT_CONFIG_KEY_10", "GIT_CONFIG_VALUE_10",
		"GIT_CONFIG_KEY_11", "GIT_CONFIG_VALUE_11", "GIT_CONFIG_KEY_12", "GIT_CONFIG_VALUE_12",
	} {
		owned[name] = true
	}
	for _, pair := range GitConfigEnvironment() {
		name, _, _ := strings.Cut(pair, "=")
		owned[name] = true
	}
	for _, name := range []string{
		workspace.ReviewHeadEnv, workspace.ReviewBaseEnv, workspace.ReviewBaseRefEnv, workspace.ReviewComparisonEnv,
		workspace.ReviewCheckoutOnlyEnv, workspace.ReviewGitExecEnv,
		workspace.TaskRepositoryVariable, workspace.TaskDefaultBranchVariable, workspace.TaskWorktreeNameVariable,
		workspace.TaskWorktreeHeadVariable,
	} {
		owned[name] = true
	}
	return owned
}()

// RuntimeOwned is the variables that a role's start sets itself, which a spawn spec's Env may
// therefore not set (runtime.ValidateSpawnSpec). A runtime adds the variables that only it sets.
func RuntimeOwned() map[string]bool { return maps.Clone(runtimeOwned) }
