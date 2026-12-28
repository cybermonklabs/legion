
package main

// bzltestutil may change the current directory in its init function to emulate
// 'go test' behavior. It must be initialized before user packages.
// In Go 1.20 and earlier, this import declaration must appear before
// imports of user packages. See comment in bzltestutil/init.go.
import "github.com/bazelbuild/rules_go/go/tools/bzltestutil"

import (
	"flag"
	"log"

	"os"
	"os/exec"

	"reflect"

	"strconv"
	"strings"
	"testing"
	"testing/internal/testdeps"




	l "fx/reexec"

)

var allTests = []testing.InternalTest{

	{"TestRunsInTheReexecutedCopy", l.TestRunsInTheReexecutedCopy },

	{"TestHelperSharesTheRunsOutput", l.TestHelperSharesTheRunsOutput },

	{"TestHelperBody", l.TestHelperBody },

}

var benchmarks = []testing.InternalBenchmark{

}

var fuzzTargets = []testing.InternalFuzzTarget{

}

var examples = []testing.InternalExample{

}

type caseFrameDeps struct{ testdeps.TestDeps }

func (d caseFrameDeps) ImportPath() string {
	bzltestutil.EndCaseFraming()
	return d.TestDeps.ImportPath()
}

func testsInShard() []testing.InternalTest {
	totalShards, err := strconv.Atoi(os.Getenv("TEST_TOTAL_SHARDS"))
	if err != nil || totalShards <= 1 {
		return allTests
	}
	file, err := os.Create(os.Getenv("TEST_SHARD_STATUS_FILE"))
	if err != nil {
		log.Fatalf("Failed to touch TEST_SHARD_STATUS_FILE: %v", err)
	}
	_ = file.Close()
	shardIndex, err := strconv.Atoi(os.Getenv("TEST_SHARD_INDEX"))
	if err != nil || shardIndex < 0 {
		return allTests
	}
	tests := []testing.InternalTest{}
	for i, t := range allTests {
		if i % totalShards == shardIndex {
			tests = append(tests, t)
		}
	}
	return tests
}

func main() {
	// When the test process is originally spawned by Bazel,
	// it should run in a test directory.
	// However, if the test process is re-spawned by the test,
	// it should run wherever that process is set to run.
	//
	// Clearing this environment variable will opt the child process
	// out of the Chdir behavior.
	_ = os.Unsetenv("GO_TEST_RUN_FROM_BAZEL")

	if bzltestutil.ShouldWrap() {
		err := bzltestutil.WrapCases("fx/reexec", len(allTests), len(fuzzTargets)+len(examples))
		exitCode := 0
		if xerr, ok := err.(*exec.ExitError); ok {
			exitCode = xerr.ExitCode()
		} else if err != nil {
			log.Print(err)
			exitCode = bzltestutil.TestWrapperAbnormalExit
		}
		os.Exit(exitCode)
	}

	

	m := testing.MainStart(caseFrameDeps{}, testsInShard(), benchmarks, fuzzTargets, examples)
	bzltestutil.ForceCaseFraming()

	if filter := os.Getenv("TESTBRIDGE_TEST_ONLY"); filter != "" {
		filters := strings.Split(filter, ",")
		var runTests []string
		var skipTests []string

		for _, f := range filters {
			if strings.HasPrefix(f, "-") {
				skipTests = append(skipTests, f[1:])
			} else {
				runTests = append(runTests, f)
			}
		}
		if len(runTests) > 0 {
			flag.Lookup("test.run").Value.Set(strings.Join(runTests, "|"))
		}
		if len(skipTests) > 0 {
			flag.Lookup("test.skip").Value.Set(strings.Join(skipTests, "|"))
		}
	}

	if failfast := os.Getenv("TESTBRIDGE_TEST_RUNNER_FAIL_FAST"); failfast != "" {
		flag.Lookup("test.failfast").Value.Set("true")
	}


	testTimeout := os.Getenv("TEST_TIMEOUT")
	if testTimeout != "" {
		flag.Lookup("test.timeout").Value.Set(testTimeout+"s")
		bzltestutil.RegisterTimeoutHandler()
	}

	
	l.TestMain(m)
	
	res := int(reflect.ValueOf(m).Elem().FieldByName("exitCode").Int())
	
	os.Exit(res)
}
