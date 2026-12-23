package launcher

import (
	"encoding/json"
	"fmt"
	"os"
	"testing"
)

// packRefsEnv carries what the init of one pack is given to the test binary re-entered as `legion
// launcher pack-refs` (TestPackRefsHelper), as JSON, as roleInitEnv carries role-init's flags to
// its helper. It registers its marker so TestMain runs no fixtureenv.Guard in such a child
// (helperChildVariables, main_test.go).
const packRefsEnv = "LEGION_LAUNCHER_PACK_REFS"

func init() {
	helperChildVariables = append(helperChildVariables, packRefsEnv)
}

// RoleCover.systemRoot is unexported, so the helper plan must carry it separately through JSON.
type packRefsHelperPlan struct {
	Config     PackRefsConfig `json:"config"`
	SystemRoot string         `json:"systemRoot"`
}

// packHelperLaunch is packLaunch for a test binary: it re-enters the binary as TestPackRefsHelper,
// with what the launcher would pass on the command line carried in packRefsEnv, and the image's
// own paths rooted where the pack's cover roots them (RoleCover.systemRoot). Each init it starts
// is a child of t, which ends before t's own deadline (reentry), and exits without the race
// runtime's sleep (childRaceOptions).
func packHelperLaunch(t *testing.T) packLauncher {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return func(cfg PackRefsConfig) ([]string, []string, error) {
		body, err := json.Marshal(packRefsHelperPlan{Config: cfg, SystemRoot: cfg.systemRoot})
		if err != nil {
			return nil, nil, err
		}
		return append([]string{self}, reentry(t, "TestPackRefsHelper")...), []string{packRefsEnv + "=" + string(body)}, nil
	}
}

func usePackHelper(t *testing.T) {
	t.Helper()
	launch := packHelperLaunch(t)
	withLauncher(t, func(cfg *Config) { cfg.gitLock.launch = launch })
}

// TestPackRefsHelper is the pack's init itself, as `legion launcher pack-refs` runs it: the sweep
// clones it into namespaces of its own with the status pipe as its one extra file, and it reads
// what it would have been given on the command line from its environment. Its standard output
// and error are git's, which it hands git as they are. It exits rather than returning, so nothing
// of the test framework is written on the output the pack's line quotes.
//
//nolint:paralleltest // a helper child, run in a process of its own; here it returns at once.
func TestPackRefsHelper(t *testing.T) {
	body := os.Getenv(packRefsEnv)
	if body == "" {
		return
	}
	var plan packRefsHelperPlan
	if err := json.Unmarshal([]byte(body), &plan); err != nil {
		fmt.Fprintln(os.Stderr, "pack-refs: what this init was given:", err)
		os.Exit(PackRefsSetupFailedExit)
	}
	plan.Config.systemRoot = plan.SystemRoot
	plan.Config.Stdout, plan.Config.Stderr = os.Stdout, os.Stderr
	if err := PackRefs(plan.Config); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(PackRefsSetupFailedExit)
	}
	exitHelper(t)
}
