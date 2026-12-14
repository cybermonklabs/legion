package claimwalk

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"testing"
)

// claimwalkTestParallelism is the most of this package's tests that run at once when the command
// line names no -parallel. Each walk of a planted program runs the go command for each target, and
// each go command starts threads and compilers of its own, so the package's count of processes and
// threads grows with the tests that run at once. go test's default -parallel is GOMAXPROCS: on a
// 288-processor host the package peaked at 14,370 to 23,960 tasks in three runs, up to 73% of the
// 32,768 an agent session's cgroup allows (its pids.max), and a go command that cannot start a
// thread fails its walk. At 32 the peak was 4,010 to 4,132 in three runs, which took 98 to 116 s,
// against 96 to 179 s at 288. A host with fewer processors, such as CI's four-processor runner,
// keeps go test's default.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins.
const claimwalkTestParallelism = 32

// TestMain sets this package's default -parallel: GOMAXPROCS, at most claimwalkTestParallelism.
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(min(claimwalkTestParallelism, runtime.GOMAXPROCS(0)))); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	os.Exit(m.Run())
}
