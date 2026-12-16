// Package liveprogram runs a measurement program that a package's Go test binary holds, in place of
// the binary's tests. The memory guard's live measurements run the real guard, as the first process
// of a gVisor pod, on that pod's own memory (docs/kubernetes/the-memory-guard-in-the-controllers-pod.md
// and docs/kubernetes/the-memory-guard-in-an-issue-pod.md, "Measuring it again"). No CI job can run
// them, so they are programs an operator runs, not tests: each lives in the test files of the
// package whose internals it drives, and the package's TestMain hands it to Run.
package liveprogram

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
)

// Env is the variable that names the program a test binary runs in place of its tests. The memory
// guard's programs are `controller` and `issue` (internal/launcher's test binary) and `guard`
// (internal/memoryguard's).
const Env = "LEGION_MEMORY_GUARD_LIVE"

// Run runs the program of programs that Env names, in place of the test binary's tests, and exits:
// 0 where the program passed, 1 where it failed, and 2 where Env names no program of this binary. It
// returns where Env is unset or empty, so the caller's TestMain goes on to run the tests.
//
// It takes Env out of the process's environment before the program starts, so that no copy of the
// binary which the program starts, and which inherits that environment, runs the program again.
//
// The program gets a *testing.T, as the helpers of its package take one. testing.Main runs it alone,
// under its name, so the testing package's flags (-test.v, -test.timeout) still apply, and the
// binary prints PASS or FAIL last, as a test binary does.
//
// The program runs once whatever filter flag the command gives. A -test.run or -test.skip that
// leaves its name out, a -test.list, or a -test.count of 0 would have testing.Main run nothing,
// print PASS and exit 0, a pass with no verdict, as an old Job script's
// -test.run=^TestControllerPodMemoryGuardLiveSandbox$ would. A -test.cpu that names more than one
// count would run it once for each, outside -test.count, and a second run of a live program
// measures a pod the first one has already filled. So Run parses the flags, sets those five back to
// running every test once (filters), and hands testing.Main a match function that takes every name.
func Run(programs map[string]func(*testing.T)) {
	name := os.Getenv(Env)
	if name == "" {
		return
	}
	if err := os.Unsetenv(Env); err != nil {
		fmt.Fprintf(os.Stderr, "liveprogram: take %s out of the environment: %v\n", Env, err)
		os.Exit(2)
	}
	program, ok := programs[name]
	if !ok {
		held := "none"
		if len(programs) > 0 {
			held = strings.Join(slices.Sorted(maps.Keys(programs)), ", ")
		}
		fmt.Fprintf(os.Stderr, "liveprogram: %s=%q names no program of this binary; the programs it holds: %s\n", Env, name, held)
		os.Exit(2)
	}
	flag.Parse()
	for _, setting := range filters {
		if err := flag.Set(setting[0], setting[1]); err != nil {
			fmt.Fprintf(os.Stderr, "liveprogram: set -%s=%s, so no flag drops the program or runs it again: %v\n", setting[0], setting[1], err)
			os.Exit(2)
		}
	}
	testing.Main(func(string, string) (bool, error) { return true, nil }, []testing.InternalTest{{Name: name, F: program}}, nil, nil)
}

// filters are the testing package's flags that can drop a test from a run or run it more than once,
// each with the value that runs every test once: -test.cpu empty runs at the process's GOMAXPROCS
// alone.
var filters = [][2]string{{"test.run", ""}, {"test.skip", ""}, {"test.list", ""}, {"test.count", "1"}, {"test.cpu", ""}}
