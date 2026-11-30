package textcheck

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
)

// The configuration reference (`legion config reference --json`, config.ConfigReference) says
// what readGitHubApp and readRole take: an App's one credential may be a token_command, and a
// role's model and App are optional.
func TestTheConfigReferenceSaysWhatAnAppAndARoleTake(t *testing.T) {
	descriptions := map[string]string{}
	for _, key := range config.ConfigReference() {
		descriptions[key.Name] = key.Description
	}
	for _, tc := range []struct{ key, want, gone string }{
		{
			key:  "github_apps",
			want: "each with its id and exactly one credential: a private key, from which the daemon mints every agent's GitHub token, or a `token_command` that prints those tokens.",
			gone: "each with its id and its private key",
		},
		{
			key:  "roles",
			want: "each value the role's `type` and `prompt_file`, and its optional `model` and `github_app`.",
			gone: "each value the role's `type`, `prompt_file`, `model` and `github_app`.",
		},
	} {
		description, ok := descriptions[tc.key]
		if !ok {
			t.Errorf("the configuration reference has no key %s", tc.key)
			continue
		}
		if !strings.Contains(description, tc.want) {
			t.Errorf("%s's description %q omits %q", tc.key, description, tc.want)
		}
		if strings.Contains(description, tc.gone) {
			t.Errorf("%s's description still says %q", tc.key, tc.gone)
		}
	}
}
