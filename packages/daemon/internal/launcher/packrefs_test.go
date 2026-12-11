package launcher

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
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

// packRefsHelperPlan is what the init of a row's pack is built over: the flags it would have been
// given on the command line (PackRefsConfig), and the root the image's own paths are taken from
// (the cover's systemRoot, which JSON does not carry), which the child must be told since it is a
// process of its own.
type packRefsHelperPlan struct {
	Config     PackRefsConfig `json:"config"`
	SystemRoot string         `json:"systemRoot"`
}

// packHelperLaunch is packLaunch for a test binary: it re-enters the binary as TestPackRefsHelper,
// with what the launcher would pass on the command line carried in packRefsEnv, and the image's
// own paths rooted where the pack's cover roots them (RoleCover.systemRoot). Each init it starts
// is a child of t, which ends before t's own deadline (reentry).
//
// A binary built with -race sleeps atexit_sleep_ms (1 s by default) before it exits, which an init
// would spend after every git, whose end the launcher reads only once the init has gone, so a stop
// a row times would carry that second. The helper turns the sleep off, keeping whatever else
// GORACE asks for (roleInitHelperLaunch).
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
		gorace := strings.TrimSpace(os.Getenv("GORACE") + " atexit_sleep_ms=0")
		return append([]string{self}, reentry(t, "TestPackRefsHelper")...), []string{packRefsEnv + "=" + string(body), "GORACE=" + gorace}, nil
	}
}

// usePackHelper has the sweep of every launcher this row starts (newGitLockSweep) start its pack's
// init as packHelperLaunch does, until the row's end (gitLockConfig.launch, withLauncher).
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
func TestPackRefsHelper(t *testing.T) {
	// Not parallel: a helper child, run in a process of its own; here it returns at once.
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
