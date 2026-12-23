package main

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
)

// ghCanaryRows are the rows of every refusal path of this package's gh*.go (ghOwnSource), each
// one call with ghroutetest.Canary in its slots, keyed as ghroutetest.RequireCanaryRows keys a
// call of ghroute.Shown: the function that makes it and the source of the place it names the
// value by. internal/ghroute's paths have rows of their own, which internal/ghroute's
// TestNoRefusalPathPrintsACanary holds to its source: ghroutetest.CanaryRows.
var ghCanaryRows = map[string][]ghroutetest.CanaryRun{
	`withGitHubUseHTTPPath: "a value that is not printed"`: {
		{Run: func() error {
			_, err := withGitHubUseHTTPPath([]string{"GIT_CONFIG_COUNT=" + ghroutetest.Canary})
			return err
		}, Names: "GIT_CONFIG_COUNT holds a value that is not printed, which is no count"},
	},
}

// ghOwnSource is this package's gh*.go, the non-test files of legion gh itself, which the source
// walk of its refusal paths reads alone (TestNoRefusalPathPrintsACanary): internal/ghroute
// holds its own source to tables of its own.
const ghOwnSource = "gh*.go"

// If this test fails because it is brittle, delete it.
// Every refusal path of legion gh's own gh*.go that puts a value a person gave it into a refusal
// — every call of ghroute.Shown that source holds, as ghroutetest.RequireCanaryRows reads them —
// has rows in ghCanaryRows, and every row's path is one the source holds: a new path fails this
// until it joins the table. Each row puts ghroutetest.Canary in every slot of its call and
// reaches its path, which names the value by its place (the row's Names), and its refusal printed
// as legion gh prints it (ghroute.PrintRefusal) holds no part of the canary. A source holding no
// path at all is refused: the table would test nothing. ghroutetest.RequireCanaryRows makes this
// check, as it does for internal/ghroute's paths by its own test of this name; here every row of
// ghroutetest.CanaryRows, a ghroute.TargetOf call, is also run as `legion gh` itself, as a pane
// runs it, with the saved help's stand-in gh, whose own output the help read never prints, and
// must exit 2 with the canary on neither stdout nor stderr and stderr naming the row's words.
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
