package app

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/app/legiontest"
)

//nolint:paralleltest // it sets environment variables of the whole process (legiontest.LegionState, and the variable row).
func TestConfigCheckPassesADeploymentThatStillNamesAPrivateNameRuleFile(t *testing.T) {
	legiontest.LegionState(t)
	for _, tc := range []struct {
		name, extra string
		environ     bool
		says        string
	}{
		{name: "the key", extra: "private_name_rules_file: {file}\n", says: "setting private_name_rules_file changes nothing: "},
		{name: "the variable", environ: true, says: "LEGION_PRIVATE_NAME_RULES_FILE in the daemon's environment changes nothing: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			absent := filepath.Join(t.TempDir(), "private-names.toml")
			config := legiontest.KubernetesCheckConfig(t, strings.ReplaceAll(tc.extra, "{file}", absent))
			if tc.environ {
				t.Setenv("LEGION_PRIVATE_NAME_RULES_FILE", absent)
			}
			var out, errb bytes.Buffer
			code := Main([]string{"config", "check", "--config", config}, strings.NewReader(""), &out, &errb)
			if code != 0 || errb.Len() != 0 {
				t.Fatalf("legion config check = exit %d, stderr %q; want 0 and nothing on stderr", code, errb.String())
			}
			if got := strings.Count(out.String(), tc.says); got != 1 {
				t.Errorf("stdout %q holds %q %d times, want once", out.String(), tc.says, got)
			}
		})
	}
}
