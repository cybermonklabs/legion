package shimwire

import "strings"

// GitHubSessionProfile is the capability name Cipher resolves against the enrolled session's role.
const GitHubSessionProfile = "GITHUB_SESSION"

// GitCredentialConfigDir is the default owner directory used only by legion git-credential.
const GitCredentialConfigDir = "LEGION_GIT_CREDENTIAL_CONFIG_DIR"

// TmuxGitHubLaunch is exchanged only through the private launch file.
type TmuxGitHubLaunch struct {
	EnrollmentID string `json:"enrollment_id"`
	Key          []byte `json:"key"`
	BrokerURL    string `json:"broker_url"`
	Binary       string `json:"binary"`
}

// WarmCodegraphEnv is set to 1 in the environment of an agent whose shim builds the CodeGraph
// index of the agent's workspace (internal/shim's Config.WarmCodegraph, `legion worker-shim
// --warm-codegraph`, which an issue pod's runtime passes to each role but the controller): the
// role's `legion working-copy` then starts that same build, under the issue pod's guard, for each
// task's working copy it makes or brings up. The agent of a tmux pane, whose workspace the daemon
// warms itself, and the controller's, which has no workspace, find it unset.
const WarmCodegraphEnv = "LEGION_WARM_CODEGRAPH"

// OpWarmCodegraphPodRun is the `legion worker-shim host` op of the detached build of a task's
// working copy's CodeGraph index that a role's `legion working-copy` starts in an issue pod, where
// WarmCodegraphEnv is set: `legion worker-shim host warm-codegraph-pod-run <working copy>`, the
// build the role's shim runs for the issue's workspace, under the issue pod's guard. It reads no
// request: the working copy it builds is the word after it in its own argv. The issue pod's
// memory guard knows the build by these words (internal/launcher's codegraphBuild), since the
// build is no child of the shim.
const OpWarmCodegraphPodRun = "warm-codegraph-pod-run"

// EnvValue is name's value in env, the last entry naming it, as it does for a process started with
// env; "" where none does. An entry names name only by its whole `NAME=` prefix.
func EnvValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value
		}
	}
	return ""
}

// WithoutEnv is env with every entry naming any of names dropped, by its whole `NAME=` prefix, and
// every other entry kept in its order. Giving a name a value cannot take it away: a process that
// must be told nothing of a name has to find it unset, as a role that read an empty DSN would take
// it for a server at libpq's defaults rather than for none.
func WithoutEnv(env []string, names ...string) []string {
	out := make([]string, 0, len(env))
entries:
	for _, entry := range env {
		for _, name := range names {
			if strings.HasPrefix(entry, name+"=") {
				continue entries
			}
		}
		out = append(out, entry)
	}
	return out
}
