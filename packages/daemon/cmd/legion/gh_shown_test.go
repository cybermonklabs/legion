package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghroute/ghroutetest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
)

var ghCanaryRows = map[string][]ghroutetest.CanaryRun{
	`withGitHubUseHTTPPath: "a value that is not printed"`: {
		{Run: func() error {
			_, err := withGitHubUseHTTPPath([]string{"GIT_CONFIG_COUNT=" + ghroutetest.Canary})
			return err
		}, Names: "GIT_CONFIG_COUNT holds a value that is not printed, which is no count"},
	},
}

const ghOwnSource = "gh*.go"

// If this test fails because it is brittle, delete it.
func TestNoRefusalPathPrintsACanary(t *testing.T) {
	t.Parallel()
	paths, own := ghroutetest.RequireCanaryRows(t, ghOwnSource, ghCanaryRows, ghPrinted, "ghCanaryRows")
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"printf 'gh ran %s\\n' \"$*\"\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	pane := map[string]string{
		"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PATH": ghWrapperDir(t) + ":" + os.Getenv("PATH"), "PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
	}
	ran := 0
	for _, key := range slices.Sorted(maps.Keys(ghroutetest.CanaryRows)) {
		for i, row := range ghroutetest.CanaryRows[key] {
			ran++
			t.Run("legion gh/"+key+"/"+strconv.Itoa(i), func(t *testing.T) {
				env := maps.Clone(pane)
				maps.Copy(env, row.Env)
				code, stdout, stderr := legionGh(t, env, row.Argv...)
				if code != 2 || strings.Contains(stdout, ghroutetest.Canary) || strings.Contains(stderr, ghroutetest.Canary) || !strings.Contains(stderr, row.Names) {
					t.Errorf("the path %s: legion gh %q = exit %d, stdout %q, stderr %q; want exit 2 naming %q, the canary in neither", key, row.Argv, code, stdout, stderr, row.Names)
				}
			})
		}
	}
	t.Logf("%d refusal paths of legion gh's own, %d rows; %d rows of internal/ghroute's run as legion gh", paths, own, ran)
}
