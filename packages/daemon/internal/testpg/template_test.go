package testpg

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testdbcost"
	"github.com/sjawhar/envoy/testdbcost/setunset"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// cloneChildVariable marks the run of this test binary that does the cloning, so the parent run
// reads one child's whole stderr rather than its own, which holds whatever else the package's
// tests logged.
const cloneChildVariable = "LEGION_TESTPG_CLONE_CHILD"

// Every clone of a test process copies the one template that process migrated: the whole point of
// Clone over testdb.Database plus Migrate. The child run clones twice and its stderr must hold one
// `testdb: migrated template` line, the line testdb.Template logs when it migrates; a second line
// is a second migration run, which is the regression this guards — a template rebuilt per test, or
// per clone.
func TestTwoClonesInOneProcessBuildOneTemplate(t *testing.T) {
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Skip(testdb.SkipMessage)
	}
	if os.Getenv(cloneChildVariable) != "" {
		first, second := Clone(t, "legion_testpg_clone_test"), Clone(t, "legion_testpg_clone_test")
		if first == second {
			t.Fatalf("both clones are the same database: %s", first)
		}
		return
	}

	child := exec.Command(os.Args[0], "-test.run=^"+t.Name()+"$", "-test.count=1")
	child.Env = append(os.Environ(), cloneChildVariable+"=1")
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	if err := child.Run(); err != nil {
		t.Fatalf("the cloning run of this test binary failed: %v\n%s%s", err, stdout.String(), stderr.String())
	}
	if builds := strings.Count(stderr.String(), "testdb: migrated template"); builds != 1 {
		t.Fatalf("two clones in one process built %d templates, want 1; the run's stderr was:\n%s", builds, stderr.String())
	}
}

const copyPolicyChildVariable = "LEGION_TESTPG_COPY_POLICY_CHILD"

// A marked copy must never start another copy, even in a build without TestMain.
func copyPolicyCopyRefusal() error {
	if os.Getenv(copyPolicyChildVariable) != "" || setunset.InCopy() || os.Getenv("SETUNSET_TEST") != "" {
		return errors.New("a testpg policy copy starts no copy of itself")
	}
	return nil
}

func TestTheCopyPolicyCopyRefusesToStartAnotherCopy(t *testing.T) {
	// Not parallel: checks the refusal under changes to the process's copy markers.
	t.Setenv(copyPolicyChildVariable, "")
	t.Setenv("SETUNSET_MODE", "")
	t.Setenv("SETUNSET_TEST", "")
	if err := copyPolicyCopyRefusal(); err != nil {
		t.Fatalf("an unmarked parent was refused: %v", err)
	}
	for _, row := range []struct {
		variable string
		value    string
	}{
		{copyPolicyChildVariable, "ordinary"},
		{"SETUNSET_MODE", "set"},
		{"SETUNSET_MODE", "unset"},
		{"SETUNSET_TEST", "another test"},
	} {
		t.Run(row.variable+"="+row.value, func(t *testing.T) {
			t.Setenv(row.variable, row.value)
			if err := copyPolicyCopyRefusal(); err == nil {
				t.Fatal("a marked copy was allowed to start another copy")
			}
		})
	}
}

func TestTheCopyPolicyReachesThePool(t *testing.T) {
	// Not parallel: each child needs a fresh Main and template, with its markers set before Main.
	mode := os.Getenv(copyPolicyChildVariable)
	if mode == "" {
		if err := copyPolicyCopyRefusal(); err != nil {
			t.Fatal(err)
		}
		if os.Getenv("LEGION_TEST_PG_DSN") == "" {
			t.Skip(testdb.SkipMessage)
		}
		name := t.Name()
		for _, row := range []struct {
			name      string
			copyMode  string
			recording bool
		}{
			{"ordinary", "", false},
			{"ordinary-recording", "", true},
			{"set", "set", true},
			{"unset", "unset", false},
		} {
			t.Run(row.name, func(t *testing.T) {
				if err := copyPolicyCopyRefusal(); err != nil {
					t.Fatal(err)
				}
				dir, selected := "", ""
				if row.recording {
					dir = testdbcost.Divert(t)
				}
				if row.copyMode != "" {
					selected = name
				}
				child := exec.CommandContext(testwait.Context(t), os.Args[0],
					"-test.run=^"+regexp.QuoteMeta(name)+"$", "-test.count=1", "-test.timeout=0")
				child.Env = append(os.Environ(), copyPolicyChildVariable+"="+row.name,
					"SETUNSET_MODE="+row.copyMode, "SETUNSET_TEST="+selected,
					"DATABASE_COST_DIR="+dir, "RUNNER_TEMP=")
				if output, err := child.CombinedOutput(); err != nil {
					t.Fatalf("the %s policy copy failed: %v\n%s", row.name, err, output)
				}
			})
		}
		return
	}

	// A named-test child needs no TestMain role: without TestMain it still runs only this test.
	// Refuse a different selector rather than letting a marked process start any child of its own.
	if selected := flag.Lookup("test.run").Value.String(); selected != "^"+regexp.QuoteMeta(t.Name())+"$" {
		t.Fatalf("the policy copy has selector %q, want only %s", selected, t.Name())
	}
	var copied, recording bool
	switch mode {
	case "ordinary":
	case "ordinary-recording":
		recording = true
	case "set":
		copied, recording = true, true
	case "unset":
		copied = true
	default:
		t.Fatalf("unknown policy copy mode %q", mode)
	}
	wantMode, wantTest := "", ""
	if copied {
		wantMode, wantTest = mode, t.Name()
	}
	if os.Getenv("SETUNSET_MODE") != wantMode || os.Getenv("SETUNSET_TEST") != wantTest ||
		(os.Getenv("DATABASE_COST_DIR") != "") != recording || os.Getenv("RUNNER_TEMP") != "" {
		t.Fatalf("the %s policy copy does not have its mode's recorder and selector markers", mode)
	}
	if (CopyPolicy() != nil) != copied {
		t.Errorf("Main entered the tests with a copy policy = %t, want %t before the first clone", CopyPolicy() != nil, copied)
	}

	check := func(t *testing.T, config *pgxpool.Config, ping func(context.Context) error) {
		t.Helper()
		ctx := testwait.Context(t)
		bounded, cancel := store.BoundAfterAcquire(ctx, time.Minute, time.Second)
		defer cancel()
		if config.ShouldPing == nil {
			t.Fatal("the daemon store's explicit ShouldPing is nil")
		}
		for _, acquire := range []struct {
			name     string
			ctx      context.Context
			idle     time.Duration
			ordinary bool
		}{
			{"fresh", ctx, 0, false},
			{"at the idle threshold", ctx, time.Second, false},
			{"past the idle threshold", ctx, time.Second + time.Nanosecond, true},
			{"bounded fresh", bounded, 0, false},
			{"bounded at the idle threshold", bounded, time.Second, false},
			{"bounded past the idle threshold", bounded, time.Second + time.Nanosecond, false},
		} {
			want := copied || acquire.ordinary
			if got := config.ShouldPing(acquire.ctx, pgxpool.ShouldPingParams{IdleDuration: acquire.idle}); got != want {
				t.Errorf("%s ShouldPing = %t, want %t", acquire.name, got, want)
			}
		}
		if err := ping(bounded); err != nil {
			t.Fatalf("bounded acquire on the cloned database: %v", err)
		}
	}
	t.Run("ClonePool", func(t *testing.T) {
		pool := ClonePool(t, "legion_testpg_pool_policy")
		check(t, pool.Config(), pool.Ping)
	})
	t.Run("CloneStore", func(t *testing.T) {
		st := CloneStore(t, "legion_testpg_store_policy")
		check(t, st.Pool().Config(), st.Pool().Ping)
	})
}
