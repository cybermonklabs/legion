package fixtureenv_test

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
	shared "github.com/cybermonklabs/legion/packages/envoy/testwait"
)

var beforeRun struct {
	end         string
	budget      string
	timeout     time.Duration
	beforeParse time.Time
}

func TestMain(m *testing.M) {
	beforeRun.end = os.Getenv("LEGION_DEADLINE_END")
	beforeRun.budget = os.Getenv("LEGION_DEADLINE_BUDGET")
	fixtureenv.MustGuard()
	beforeRun.beforeParse = time.Now()
	flag.Parse()
	beforeRun.timeout = flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration)
	os.Exit(testwait.Run(m))
}

const deadlineScript = "bazel/sh/deadline.sh"

const allowancePastTheDeadline = 10 * time.Second

const guardMargin = 100 * time.Millisecond

func deadlineExports(t *testing.T) []string {
	t.Helper()
	if _, err := exec.LookPath("timeout"); err != nil && os.Getenv("TEST_SRCDIR") == "" {
		t.Skipf("the machine lacks timeout: %s runs its command under timeout; //packages/daemon/internal/fixtureenv:fixtureenv_test runs this test under Bazel", deadlineScript)
	}
	path := filepath.Join(testcheckout.RepositoryRoot(t), deadlineScript)
	cmd := exec.CommandContext(t.Context(), "bash", path, "10", "env")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH")}
	var stderr strings.Builder
	cmd.Stderr = &stderr
	output, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s 10 env: %v\n%s", path, err, stderr.String())
	}
	var names []string
	for _, line := range strings.Split(string(output), "\n") {
		if name, _, found := strings.Cut(line, "="); found && strings.HasPrefix(name, "LEGION_") {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		t.Fatalf("%s gave its command no LEGION_ variable, so this test has no variable of the run's deadline to check; the command printed:\n%s", deadlineScript, output)
	}
	return names
}

func TestGuardKeepsTheVariablesOfTheRunsDeadlineThatDeadlineShExports(t *testing.T) {
	// Not parallel: Guard and t.Setenv change the process environment.
	names := deadlineExports(t)
	t.Setenv("PATH", "")
	t.Setenv("GIT_ALLOW_PROTOCOL", "https")
	kept := map[string]string{}
	cleared := []string{"LEGION_ACTION_DEADLINE_MS", "LEGION_BASE_SHA"}
	for i, name := range names {
		kept[name] = strconv.Itoa(i + 1)
		t.Setenv(name, kept[name])
		cleared = append(cleared, name+"_EXTRA")
	}
	for _, name := range cleared {
		t.Setenv(name, "guarded")
	}
	if err := fixtureenv.Guard(); err != nil {
		t.Fatal(err)
	}
	for name, want := range kept {
		if got, set := os.LookupEnv(name); !set || got != want {
			t.Errorf("after Guard, %s is %q (set %t); want %q kept: %s exports it to the test binary, and Guard keeps what it exports", name, got, set, want, deadlineScript)
		}
	}
	for _, name := range cleared {
		if got, set := os.LookupEnv(name); set {
			t.Errorf("after Guard, %s is %q; want it unset: Guard keeps the deadline's variables by their exact names, and rules_go's test main reads LEGION_ACTION_DEADLINE_MS before TestMain", name, got)
		}
	}
	fixtureenv.RequireGuarded(t)
}

func TestGuardKeepsTheTwoVariablesOfTheRunsDeadlineByTheirExactNames(t *testing.T) {
	// Not parallel: Guard and t.Setenv change the process environment.
	t.Setenv("PATH", "")
	t.Setenv("GIT_ALLOW_PROTOCOL", "https")
	t.Setenv("TEST_TIMEOUT", "3")
	end, budget := time.Unix(4102444800, 0), 25*time.Second
	kept := map[string]string{"LEGION_DEADLINE_END": strconv.FormatInt(end.Unix(), 10), "LEGION_DEADLINE_BUDGET": strconv.Itoa(int(budget.Seconds()))}
	for name, value := range kept {
		t.Setenv(name, value)
	}
	cleared := []string{"LEGION_ACTION_DEADLINE_MS", "LEGION_DEADLINE_OTHER", "LEGION_DEADLINE_ENDS", "LEGION_DEADLINE_BUDGETS"}
	for _, name := range cleared {
		t.Setenv(name, "guarded")
	}
	if err := fixtureenv.Guard(); err != nil {
		t.Fatal(err)
	}
	for name, want := range kept {
		if got, set := os.LookupEnv(name); !set || got != want {
			t.Errorf("after Guard, %s is %q (set %t); want %q kept: testwait reads it", name, got, set, want)
		}
	}
	if got, bounded := shared.OuterDeadline(); !bounded || !got.Equal(end) {
		t.Errorf("after Guard, testwait.OuterDeadline() = %s, %t; want %s, true: testwait reads it from LEGION_DEADLINE_END", got, bounded, end)
	}
	if got, bounded := shared.OuterBudget(); !bounded || got != budget {
		t.Errorf("after Guard, testwait.OuterBudget() = %s, %t; want %s, true: testwait reads it from LEGION_DEADLINE_BUDGET while LEGION_DEADLINE_END is set, else from TEST_TIMEOUT", got, bounded, budget)
	}
	for _, name := range cleared {
		if got, set := os.LookupEnv(name); set {
			t.Errorf("after Guard, %s is %q; want it unset: of the run's deadline variables, Guard keeps only the two exact names that testwait reads", name, got)
		}
	}
	fixtureenv.RequireGuarded(t)
}

// TestAGuardedBinaryReadsTheDeadlineThatDeadlineShSet fails at once when the -test.timeout that
// TestMain records ends no later than allowancePastTheDeadline plus guardMargin past
// LEGION_DEADLINE_END, counted from the time that TestMain reads before flag.Parse. guardMargin is in
// that sum because testwait.Run sets -test.timeout again after TestMain records it, and rules_go can
// cut it once more then. That count is safe because the target passes -test.timeout, so flag.Parse
// sets the flag after that read; without that argument, rules_go's test main sets the flag from
// TEST_TIMEOUT before TestMain runs, and the margin covers only 100 ms of the time from that set to
// the read.
func TestAGuardedBinaryReadsTheDeadlineThatDeadlineShSet(t *testing.T) {
	t.Parallel()
	if os.Getenv("TEST_SRCDIR") == "" {
		t.Skipf("not under Bazel: //packages/daemon/internal/fixtureenv:fixtureenv_test runs this test under %s", deadlineScript)
	}
	target := os.Getenv("TEST_TARGET")
	seconds, err := strconv.ParseInt(beforeRun.end, 10, 64)
	if err != nil {
		t.Fatalf("%s has a deadline, so %s gives it LEGION_DEADLINE_END in epoch seconds before TestMain's Guard; TestMain read %q", target, deadlineScript, beforeRun.end)
	}
	budget, err := strconv.ParseInt(beforeRun.budget, 10, 32)
	if err != nil || budget <= 0 {
		t.Fatalf("%s has a deadline, so %s gives it LEGION_DEADLINE_BUDGET in whole seconds above 0 before TestMain's Guard; TestMain read %q", target, deadlineScript, beforeRun.budget)
	}
	fixtureenv.RequireGuarded(t)
	want := time.Unix(seconds, 0)
	if got, bounded := shared.OuterDeadline(); !bounded || !got.Equal(want) {
		t.Errorf("after TestMain's Guard, testwait.OuterDeadline() = %s, %t; want LEGION_DEADLINE_END's %s, true, the end testwait.Run cuts go test's alarm to", got, bounded, want)
	}
	if got, bounded := shared.OuterBudget(); !bounded || got != time.Duration(budget)*time.Second {
		t.Errorf("after TestMain's Guard, testwait.OuterBudget() = %s, %t; want LEGION_DEADLINE_BUDGET's %ds, true", got, bounded, budget)
	}
	if left := want.Sub(beforeRun.beforeParse); beforeRun.timeout > 0 && beforeRun.timeout <= left+allowancePastTheDeadline+guardMargin {
		t.Fatalf("before testwait.Run, -test.timeout was %s with %s left until LEGION_DEADLINE_END, so without testwait.Run's cut go test's alarm could come within %s past it, and this test could not be sure to see the cut: %s must pass -test.timeout=1h as its last -test.timeout, and LEGION_ACTION_DEADLINE_MS (1 s before Bazel's TERM) must come more than %s after LEGION_DEADLINE_END, since rules_go cuts -test.timeout to it; the binary's arguments: %q", beforeRun.timeout, left.Round(time.Millisecond), allowancePastTheDeadline+guardMargin, target, allowancePastTheDeadline+guardMargin, os.Args)
	}
	if got, bounded := t.Deadline(); !bounded || got.After(want.Add(allowancePastTheDeadline)) {
		t.Errorf("t.Deadline() = %s, %t; want at most %s, %s past LEGION_DEADLINE_END: testwait.Run cuts the Go timeout to what is left until LEGION_DEADLINE_END", got, bounded, want.Add(allowancePastTheDeadline), allowancePastTheDeadline)
	}
}
