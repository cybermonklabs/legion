package app

import (
	"bytes"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/app/legiontest"
)

//nolint:paralleltest // it sets environment variables of the whole process (legiontest.LegionState).
func TestConfigCheckPassesADeploymentThatStillSetsPrepushRepositories(t *testing.T) {
	legiontest.LegionState(t)
	const says = "setting prepush_repositories changes nothing: "
	for _, tc := range []struct{ name, extra string }{
		{name: "a list", extra: "prepush_repositories:\n  - https://github.com/cybermonklabs/legion.git\n"},
		{name: "an empty list", extra: "prepush_repositories: []\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			config := legiontest.KubernetesCheckConfig(t, tc.extra)
			var out, errb bytes.Buffer
			code := Main([]string{"config", "check", "--config", config}, strings.NewReader(""), &out, &errb)
			if code != 0 || errb.Len() != 0 {
				t.Fatalf("legion config check = exit %d, stderr %q; want 0 and nothing on stderr", code, errb.String())
			}
			if got := strings.Count(out.String(), says); got != 1 {
				t.Errorf("stdout %q holds %q %d times, want once", out.String(), says, got)
			}
		})
	}
}
