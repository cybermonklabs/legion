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

const WarmCodegraphEnv = "LEGION_WARM_CODEGRAPH"

const OpWarmCodegraphPodRun = "warm-codegraph-pod-run"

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
