package liveprogram

import (
	"errors"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// The programs this test binary holds, which TestRunRunsTheProgramEnvNamesAndExitsByItsResult
// starts it as: one that passes, one that fails, and one that fails where Env is still in its
// environment.
const failLine = "the failing program failed"

func TestMain(m *testing.M) {
	Run(map[string]func(*testing.T){
		"pass": func(*testing.T) {},
		"fail": func(t *testing.T) { t.Error(failLine) },
		"env": func(t *testing.T) {
			if value, ok := os.LookupEnv(Env); ok {
				t.Errorf("%s is %q in the program's environment, want it unset", Env, value)
			}
		},
	})
	os.Exit(m.Run())
}

// Run with Env set runs that program in place of the tests and exits 0 where it passed, 1 where it
// failed, and 2 where Env names no program; the program runs with Env unset. That this test runs at
// all shows Run returns where Env is unset.
func TestRunRunsTheProgramEnvNamesAndExitsByItsResult(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name, output string
		exit         int
	}{
		{name: "pass", output: "PASS", exit: 0},
		{name: "fail", output: failLine, exit: 1},
		{name: "env", output: "PASS", exit: 0},
		{name: "nothing", output: `names no program of this binary; the programs it holds: env, fail, pass`, exit: 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			cmd := exec.Command(self)
			cmd.Env = append(os.Environ(), Env+"="+c.name)
			output, err := cmd.CombinedOutput()
			exit := 0
			var exited *exec.ExitError
			switch {
			case errors.As(err, &exited):
				exit = exited.ExitCode()
			case err != nil:
				t.Fatal(err)
			}
			if exit != c.exit || !strings.Contains(string(output), c.output) {
				t.Fatalf("%s=%s exited %d with output %q, want exit %d and output that holds %q", Env, c.name, exit, output, c.exit, c.output)
			}
			if strings.Contains(string(output), "TestRunRunsTheProgramEnvNamesAndExitsByItsResult") {
				t.Fatalf("%s=%s ran the tests: %q", Env, c.name, output)
			}
		})
	}
}
