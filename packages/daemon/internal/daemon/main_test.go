package daemon

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/testparallel"
	"github.com/sjawhar/envoy/testtransport"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/testbinary"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// daemonTestParallelism is how many of this package's tests run at once when the command line
// names no -parallel. Every test calls t.Parallel as its first statement but those that cannot
// run beside the others, each of which says why in a `Not parallel:` comment on its first line: it
// changes something the whole process shares, it is a helper process that exits the binary, or it
// holds a wall-clock bound the parallel tests' load could make it miss (docs/testing.md says
// which). Those run first, one at a time. TestEveryTestCallsParallelOrSaysWhyNot fails a test that
// does neither.
// Each parallel test clones a database and boots daemons whose pools hold up to four connections
// each, and go test's default of GOMAXPROCS would run as many at once as the machine has cores:
// four on CI's runner, hundreds on a dev box, where it would open more connections than a test
// server allows (the shared one allows 483). Four is the runner's own count, the one the race
// step's measurements were taken at.
//
// go test parses its flags inside m.Run, so a -parallel on the command line still wins:
// daemon_test's Bazel target passes -test.parallel=8 (BUILD.bazel), since its tests mostly wait
// on processes and clocks, and the group targets keep four.
const daemonTestParallelism = 4

// processDSN is LEGION_TEST_PG_DSN as this test process started with it, after the guard: the
// server whose template testDSN clones each test's database from. A test that sets the variable to
// a server of its own differs from it, and testDSN hands that test what it set.
var processDSN string

// TestMain takes out of the process every variable that could lead the tests' real git and jj to
// a workspace, remote or credential not their own (fixtureenv.MustGuard), keeping the three the
// kept-decision property test reads: LEGION_KEPT_PROPERTY_SEED, which replays one run, and
// LEGION_KEPT_PROPERTY_RUNS and LEGION_KEPT_PROPERTY_STEPS, its two counts. CI sets none of them,
// so it runs the test's own defaults; the guard keeps all three, so a developer may set any of
// them by hand. It keeps the news record's model test's four the same way
// (TestTheNewsRecordHoldsToWhatTheHolderWasReallyTold):
// LEGION_NEWS_MODEL_SEED, LEGION_NEWS_MODEL_RUNS, LEGION_NEWS_MODEL_STEPS and
// LEGION_NEWS_MODEL_TRACE, which prints each seed's steps. It also keeps LEGION_CLAIMS_MEASURE,
// which selects the claim-index build proofs' large seed and scan row, so a builds Job cannot
// silently run their small-seed mode.
//
// It drops the migrated template testDSN and isolatedOutboxPool clone their databases from
// (testpg.Main), drops the one template each scratch Dispatch of this process's build clones its
// database from (scratchDispatchTemplateMain), removes the directory the tests' Envoy binaries
// were built into (testbuild.Main), and shuts down testnats' in-process servers and ends its image
// helper, which removes the containers the tests left (testnats.Main).
//
// It names one gh for every daemon the tests boot, LEGION_GH_PATH, this test binary: a boot
// resolves gh from the process's environment (resolveTools), and the first gh on a machine's PATH
// may be a script, which a boot refuses (RefuseScriptGH). Each test that booted a daemon on a
// workflow configuration named this same binary itself (workflowConfigOn); named once here, those
// tests can run beside each other, which a t.Setenv refuses. The tests of the resolution itself
// hand resolveTools an environment of their own (tools_test.go).
//
// The guard runs for the test process alone. This binary is also the rig's role process, which its
// launcher re-enters as TestIdleRigRoleProcess (idle_rig_pod_test.go) with the environment a role
// of an issue pod is given: LEGION_IDLE_RIG_URL names the rig to serve, and LEGION_SANDBOX,
// LEGION_ISSUE, LEGION_ROLE and LEGION_DAEMON_URL say which role of which issue it is. Guard takes
// every LEGION_* variable out, so guarding that run would leave the child naming no rig at all: it
// would return from its test, print PASS and exit 0, and the daemon would read every one of its
// roles as a process that died at once. So the child's run is told apart by that variable and
// skips the guard, keeping what its launcher handed it, which is what Guard's own doc asks for a
// helper child ("that child keeps the variables its test hands it"); it runs no git or jj of its
// own, and goes on into m.Run as any other run of this binary does, where the one test it names
// serves the rig. That child serves one rig and clones no database and builds nothing, so it
// takes neither template nor build directory, and it is told of no database either: the rig's
// launchers run without TestPostgres, so testPGEnv takes LEGION_TEST_PG_DSN out of the child.
func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(daemonTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	if os.Getenv(idleRigURLVariable) != "" {
		os.Exit(testnats.Main(m))
	}
	// After the idle rig's role process above, which keeps the default transport as it is.
	testtransport.Install()
	fixtureenv.MustGuard("LEGION_KEPT_PROPERTY_SEED", "LEGION_KEPT_PROPERTY_RUNS", "LEGION_KEPT_PROPERTY_STEPS",
		"LEGION_NEWS_MODEL_SEED", "LEGION_NEWS_MODEL_RUNS", "LEGION_NEWS_MODEL_STEPS", "LEGION_NEWS_MODEL_TRACE",
		"LEGION_CLAIMS_MEASURE")
	processDSN = os.Getenv("LEGION_TEST_PG_DSN")
	executable, err := os.Executable()
	if err == nil {
		err = os.Setenv("LEGION_GH_PATH", executable)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: name this test binary as every daemon's gh (LEGION_GH_PATH): %v\n", err)
		os.Exit(1)
	}
	// The idle rig's launchers read their database password from PGPASSWORD alone
	// (idleRigSessionPassword), and every rig's database is a clone on LEGION_TEST_PG_DSN's
	// server and login, so the password is named once here rather than by each rig.
	if processDSN != "" {
		cfg, err := pgconn.ParseConfig(processDSN)
		if err == nil && cfg.Password != "" {
			err = os.Setenv("PGPASSWORD", cfg.Password)
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "TestMain: name LEGION_TEST_PG_DSN's password as PGPASSWORD for the idle rig's launchers: %v\n", err)
			os.Exit(1)
		}
	}
	// Build Dispatch before m.Run starts the test binary's deadline for the
	// due-work test. Leave the build lazy for unrelated selections.
	var prebuild []string
	flag.Parse()
	if processDSN != "" && dueWorkTestSelected() {
		prebuild = []string{"./cmd/dispatch"}
	}
	status := testpg.Main("legion_daemon_test", func() int {
		return testbuild.Main(func() int {
			return scratchDispatchTemplateMain(func() int { return testnats.Main(m) })
		}, prebuild...)
	})
	if evidence := os.Getenv("LEGION_E2E_STEP_MODELS_EVIDENCE"); status == 0 && evidence != "" {
		if err := checkStepModelsEvidence(evidence); err != nil {
			fmt.Fprintln(os.Stderr, err)
			status = 1
		}
	}
	os.Exit(status)
}

func dueWorkTestSelected() bool {
	if flag.Lookup("test.list").Value.String() != "" {
		return false
	}
	run, skip := flag.Lookup("test.run").Value.String(), flag.Lookup("test.skip").Value.String()
	return dueWorkSelectedBy(run, skip)
}

func dueWorkSelectedBy(run, skip string) bool {
	for _, name := range []string{
		"TestADueWorkPointTellsTheOwnerWithinTheRunnersAllowance",
		"TestADueWorkPointAfterTheRunnersAllowanceFailsTheTimingCheck",
	} {
		if matchesTestParent(run, name, true) && (skip == "" || !matchesTestParent(skip, name, false)) {
			return true
		}
	}
	return false
}

// Match the parent pattern of each top-level Go test alternative. A skip
// restricted to subtests does not skip setup of the parent.
func matchesTestParent(filter, name string, includeChildren bool) bool {
	start, slash, classes, groups := 0, -1, 0, 0
	for i := 0; i <= len(filter); i++ {
		if i == len(filter) || filter[i] == '|' && classes == 0 && groups == 0 {
			end := i
			if slash >= 0 {
				end = slash
			}
			if match, _ := regexp.MatchString(filter[start:end], name); match {
				return slash < 0 || includeChildren
			}
			start, slash = i+1, -1
			continue
		}
		switch filter[i] {
		case '\\':
			i++
		case '[':
			classes++
		case ']':
			classes = max(0, classes-1)
		case '(':
			if classes == 0 {
				groups++
			}
		case ')':
			if classes == 0 {
				groups--
			}
		case '/':
			if slash < 0 && classes == 0 && groups == 0 {
				slash = i
			}
		}
	}
	return false
}

func TestDueWorkPrebuildFollowsTestSelection(t *testing.T) {
	t.Parallel()
	const due = "^TestADueWorkPointTellsTheOwnerWithinTheRunnersAllowance$"
	for _, tc := range []struct {
		run, skip string
		want      bool
	}{
		{want: true},
		{run: "^TestOther$/sub"},
		{run: "^TestOther$/sub|" + due, want: true},
		{run: due, skip: due},
		{run: due + "/boundary", want: true},
		{run: due, skip: due + "/boundary", want: true},
		{run: due, skip: due + "/boundary|" + due, want: true},
		{run: due, skip: due + "|" + due + "/boundary"},
		{run: "^TestADueWorkPointAfterTheRunnersAllowanceFailsTheTimingCheck$", want: true},
	} {
		if got := dueWorkSelectedBy(tc.run, tc.skip); got != tc.want {
			t.Errorf("prebuild with run=%q skip=%q: got %t, want %t", tc.run, tc.skip, got, tc.want)
		}
	}
}

// checkStepModelsEvidence keeps a skipped chain or an empty -test.run match from passing its
// target: only the whole chain writes a nonempty passed.txt. Other test targets set no evidence
// directory and retain their ordinary exit status.
func checkStepModelsEvidence(directory string) error {
	path := filepath.Join(directory, "passed.txt")
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("TestMain: %s: %w", path, err)
	}
	if info.Size() == 0 {
		return fmt.Errorf("TestMain: %s is empty: the step-models chain did not pass", path)
	}
	return nil
}

func TestStepModelsEvidenceRequiresANonemptyPassFile(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"missing", "empty", "passed"} {
		t.Run(state, func(t *testing.T) {
			t.Parallel()
			directory := t.TempDir()
			if state != "missing" {
				var contents []byte
				if state == "passed" {
					contents = []byte("the chain passed\n")
				}
				if err := os.WriteFile(filepath.Join(directory, "passed.txt"), contents, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			err := checkStepModelsEvidence(directory)
			if (err == nil) != (state == "passed") {
				t.Fatalf("checkStepModelsEvidence(%s) = %v", state, err)
			}
		})
	}
}

// Every test of this package calls t.Parallel() as its first statement or says why not
// (daemonTestParallelism, testparallel.Require).
func TestEveryTestCallsParallelOrSaysWhyNot(t *testing.T) {
	t.Parallel()
	testparallel.Require(t, ".")
}

// A request on http.DefaultTransport keeps its connection when another server of this process
// closes. The daemons these tests boot, in parallel beside many test servers, send their Dispatch
// calls on http.DefaultTransport and their broker and GitHub calls on the transport under it
// (clientBase; daemon_credentials.go, rate_reading.go), and a reply lost to another server's
// Close makes the outbox run its row again. TestMain's testtransport.Install is what keeps the
// connection open.
func TestAnotherServersCloseLeavesTheDefaultTransportsConnectionOpen(t *testing.T) {
	t.Parallel()
	testtransport.RequireCloseLeavesConnectionOpen(t)
}

// This test binary links no module of testcontainers-go (testbinary.LinksNoTestcontainers). It
// starts itself again for each role process of the idle rig (TestIdleRigRoleProcess above), and
// each of those starts paid that library's package init.
func TestThisTestBinaryLinksNoTestcontainers(t *testing.T) {
	t.Parallel()
	testbinary.LinksNoTestcontainers(t)
}
