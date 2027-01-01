package shimwire

import "strings"

// WarmCodegraphEnv is 1 for a role whose workspaces get a CodeGraph index: the launcher builds it for the agent
// that it runs itself, and the working-copy command for each copy that it makes.
const WarmCodegraphEnv = "LEGION_WARM_CODEGRAPH"

// AgentRunEnv names one run of an agent that the launcher runs, as `<process of the launcher>/<role>/<generation>`.
// Each build that the run's end ends has it in its record: the one beside the agent, and those of its working copies.
const AgentRunEnv = "LEGION_AGENT_RUN"

const OpWarmCodegraphPodRun = "warm-codegraph-pod-run"

const (
	GitHubCipherEnabled    = "LEGION_GH_CIPHER"
	GitHubCipherDir        = "LEGION_GH_CIPHER_DIR"
	GitHubCipherLaunchFile = "LEGION_GH_CIPHER_LAUNCH_FILE"
)

// GitHubCipherLegacyRoute is the marker beside a session directory that keeps managed gh on the
// launch's owner credential until the worker's first Cipher GitHub session is ready.
func GitHubCipherLegacyRoute(sessionDir string) string { return sessionDir + ".legacy" }

type TmuxGitHubLaunch struct {
	EnrollmentID string `json:"enrollment_id"`
	Key          []byte `json:"key"`
	BrokerURL    string `json:"broker_url"`
	Binary       string `json:"binary"`
}

func EnvValue(env []string, name string) string {
	for i := len(env) - 1; i >= 0; i-- {
		if value, ok := strings.CutPrefix(env[i], name+"="); ok {
			return value
		}
	}
	return ""
}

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
