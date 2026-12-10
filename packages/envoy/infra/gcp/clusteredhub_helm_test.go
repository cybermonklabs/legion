package gcp_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/testexec"
)

// helmTool is the Helm pulumi-kubernetes v4.35.0's provider renders charts with (its
// provider/go.mod), and the one pin of the Helm the natslive chart renders run. helmTemplate
// runs the helm on PATH only where installedHelmVersion selects it at exactly this version, and
// otherwise installs this module with go install in the render's own directory and holds the
// executable's Go build metadata to it. .github/scripts/check-ci-tools.sh holds the helm and
// helm-aarch64 rows of .github/ci-tools.yaml, which .github/actions/install-helm puts on a CI
// runner's PATH, to this version.
const helmTool = "helm.sh/helm/v3/cmd/helm@v3.20.2"

// installedHelmVersion runs candidate as `version --template '{{.Version}}'` under ctx and
// returns its trimmed answer, its raw standard output, and whether it selects candidate: only an
// answer that exits 0 and is exactly want does.
func installedHelmVersion(ctx context.Context, candidate, want string) (version, stdout string, selected bool) {
	out, err := exec.CommandContext(ctx, candidate, "version", "--template", "{{.Version}}").Output()
	stdout = string(out)
	version = strings.TrimSpace(stdout)
	return version, stdout, err == nil && version == want
}

// Only an executable that successfully answers the exact pin can replace the source install.
// The longer version catches a selector that accepts a prefix instead of the whole answer.
func TestTheInstalledHelmIsUsedOnlyAtThePinnedVersion(t *testing.T) {
	t.Parallel()
	_, wantVersion, _ := strings.Cut(helmTool, "@")
	for _, row := range []struct {
		name, stdout string
		exit         int
		mode         os.FileMode
		missing      bool
		selected     bool
	}{
		{name: "exact_version", stdout: wantVersion, mode: 0o700, selected: true},
		{name: "exact_version_with_newline", stdout: wantVersion + "\n", mode: 0o700, selected: true},
		{name: "older_version", stdout: "v3.19.0", mode: 0o700},
		{name: "longer_version", stdout: "v3.20.20", mode: 0o700},
		{name: "exact_version_with_failure", stdout: wantVersion, exit: 1, mode: 0o700},
		{name: "missing_path", missing: true},
		{name: "non_executable", stdout: wantVersion, mode: 0o600},
	} {
		t.Run(row.name, func(t *testing.T) {
			candidate := filepath.Join(t.TempDir(), "helm")
			if !row.missing {
				script := "#!/bin/sh\n" +
					"[ \"$#\" -eq 3 ] && [ \"$1\" = version ] && [ \"$2\" = --template ] && [ \"$3\" = '{{.Version}}' ] || exit 2\n" +
					"printf '%s' '" + row.stdout + "'\nexit " + strconv.Itoa(row.exit) + "\n"
				require.NoError(t, testexec.WriteFile(candidate, []byte(script), row.mode))
			}
			version, stdout, selected := installedHelmVersion(gcp.ScriptContext(t), candidate, wantVersion)
			require.Equal(t, row.selected, selected, "only a successful exact version selects the candidate")
			if !row.missing && row.mode&0o100 != 0 {
				require.Equal(t, row.stdout, stdout, "the candidate's raw stdout is retained")
				require.Equal(t, strings.TrimSpace(row.stdout), version, "the checked version is the candidate's actual answer")
			}
		})
	}
}
