package testpg

import (
	"context"
	"errors"
	"flag"
	"os"
	"os/exec"
	"regexp"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testdbcost"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const copyPolicyChildVariable = "LEGION_TESTPG_COPY_POLICY_CHILD"

// A marked copy must never start another copy, even in a build without TestMain.
func copyPolicyCopyRefusal() error {
	if os.Getenv(copyPolicyChildVariable) != "" {
		return errors.New("a testpg policy copy starts no copy of itself")
	}
	return nil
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
			recording bool
		}{
			{"ordinary", false},
			{"ordinary-recording", true},
		} {
			t.Run(row.name, func(t *testing.T) {
				if err := copyPolicyCopyRefusal(); err != nil {
					t.Fatal(err)
				}
				dir := ""
				if row.recording {
					dir = testdbcost.Divert(t)
				}
				child := exec.CommandContext(testwait.Context(t), os.Args[0],
					"-test.run=^"+regexp.QuoteMeta(name)+"$", "-test.count=1", "-test.timeout=0")
				child.Env = append(os.Environ(), copyPolicyChildVariable+"="+row.name,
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
	recording := false
	switch mode {
	case "ordinary":
	case "ordinary-recording":
		recording = true
	default:
		t.Fatalf("unknown policy copy mode %q", mode)
	}
	if (os.Getenv("DATABASE_COST_DIR") != "") != recording || os.Getenv("RUNNER_TEMP") != "" {
		t.Fatalf("the %s policy copy does not have its mode's recorder markers", mode)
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
			want := acquire.ordinary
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
