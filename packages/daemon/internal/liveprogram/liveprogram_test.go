package liveprogram

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The programs this test binary holds, which TestRunRunsTheProgramEnvNamesAndExitsByItsResult
// starts it as: one that passes and says it ran, one that fails, and one that fails where Env is
// still in its environment.
const (
	passLine = "the passing program ran"
	failLine = "the failing program failed"
)

// copyEnv marks each copy of this test binary that the test starts. A copy that runs the tests
// rather than a program, as one would where Run returned instead of exiting, fails the test at once
// on it (TestRunRunsTheProgramEnvNamesAndExitsByItsResult) rather than start copies of its own,
// each of which would start more without end. Run never touches it, as it takes Env out.
const copyEnv = "LEGION_LIVEPROGRAM_TEST_COPY"

func TestMain(m *testing.M) {
	Run(map[string]func(*testing.T){
		"pass": func(*testing.T) { fmt.Println(passLine) },
		"fail": func(t *testing.T) { t.Error(failLine) },
		"env": func(t *testing.T) {
			if value, ok := os.LookupEnv(Env); ok {
				t.Errorf("%s is %q in the program's environment, want it unset", Env, value)
			}
		},
	})
	os.Exit(m.Run())
}

// Run with Env set runs that program in place of the tests, once, and exits 0 where it passed, 1
// where it failed, and 2 where Env names no program; the program runs with Env unset. A filter flag
// that leaves the program out (-test.run, -test.skip, -test.list, -test.count=0) runs it all the
// same, so the binary never passes without a program's verdict, and a flag that would run it more
// than once (-test.cpu=1,2) runs it once. Each case counts the program's own line, so a run of
// none and a run of two both fail it. That this test runs at all shows Run returns where Env is
// unset.
func TestRunRunsTheProgramEnvNamesAndExitsByItsResult(t *testing.T) {
	if _, copied := os.LookupEnv(copyEnv); copied {
		t.Fatalf("this process has %s set, so the test started it as a program, but it runs the tests: Run returned instead of running the program and exiting, and a copy started here would run the tests again", copyEnv)
	}
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	filters := []string{"-test.run=^$", "-test.skip=.", "-test.list=.", "-test.count=0", "-test.cpu=1,2"}
	twice := []string{"-test.cpu=1,2"}
	for _, c := range []struct {
		label, program string
		args           []string
		output         string
		exit           int
	}{
		{label: "pass", program: "pass", output: passLine, exit: 0},
		{label: "fail", program: "fail", output: failLine, exit: 1},
		{label: "env", program: "env", output: "PASS", exit: 0},
		{label: "nothing", program: "nothing", output: `names no program of this binary; the programs it holds: env, fail, pass`, exit: 2},
		{label: "pass under filters", program: "pass", args: filters, output: passLine, exit: 0},
		{label: "fail under filters", program: "fail", args: filters, output: failLine, exit: 1},
		{label: "pass under two cpu counts", program: "pass", args: twice, output: passLine, exit: 0},
		{label: "fail under two cpu counts", program: "fail", args: twice, output: failLine, exit: 1},
	} {
		t.Run(c.label, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(self, c.args...)
			cmd.Env = append(os.Environ(), Env+"="+c.program, copyEnv+"=1")
			output, err := cmd.CombinedOutput()
			exit := 0
			var exited *exec.ExitError
			switch {
			case errors.As(err, &exited):
				exit = exited.ExitCode()
			case err != nil:
				t.Fatal(err)
			}
			if runs := strings.Count(string(output), c.output); exit != c.exit || runs != 1 {
				t.Fatalf("%s=%s with %q exited %d with output %q, holding %q %d times; want exit %d and it once", Env, c.program, c.args, exit, output, c.output, runs, c.exit)
			}
			if strings.Contains(string(output), "TestRunRunsTheProgramEnvNamesAndExitsByItsResult") {
				t.Fatalf("%s=%s with %q ran the tests: %q", Env, c.program, c.args, output)
			}
		})
	}
}
