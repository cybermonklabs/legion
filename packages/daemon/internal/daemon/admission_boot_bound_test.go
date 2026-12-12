package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// admissionReconcileSleeping lists one issue and delays its insert by sleep inside PostgreSQL,
// rather than the HTTP read, so the test exercises the reconcile's transaction bound.
func admissionReconcileSleeping(t *testing.T, sleep time.Duration) (config.Config, *pgxpool.Pool) {
	t.Helper()
	cfg := workflowConfigOn(t, workflowNATS(t), func(t *testing.T, project string) string {
		return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
			if servedBootCall(t, w, r, project) {
				return
			}
			if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues" {
				t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode([]map[string]any{{
				"key": project + "-1", "project": project, "title": "Listed issue", "status": "backlog", "last_seq": 2,
			}}); err != nil {
				t.Errorf("write Dispatch listing: %v", err)
			}
		})
	})
	ctx := testwait.Context(t)
	pool, err := pgxpool.New(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		create function slow_dispatch_issue_insert() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(%g);
			return new;
		end;
		$$;
		create trigger slow_dispatch_issue_insert before insert on dispatch_issues
		for each row execute function slow_dispatch_issue_insert();
	`, sleep.Seconds())); err != nil {
		t.Fatalf("install the delay in the test database: %v", err)
	}
	return cfg, pool
}

// The admission reconcile has a bound of its own (admissionReconcileBound) and runs on none of the
// boot's budgets, so a reconcile longer than a budget still lets the boot serve. The test runs on
// production's budgets, with no overrides.bootTimeout, and the reconcile's insert takes 32 s, past
// bootTimeout's thirty seconds: a reconcile cut at that constant fails the boot here, and a test's
// shorter budget would leave such a cut unreached. The wait is a real span past the constant.
//
// Put the delay in the reconcile's PostgreSQL transaction, not in Dispatch's HTTP response:
// an individual Dispatch request has its own, shorter deadline.
func TestBootServesAfterAdmissionReconcileTakesMoreThanThirtySeconds(t *testing.T) {
	t.Parallel()
	cfg, pool := admissionReconcileSleeping(t, 32*time.Second)
	ctx := testwait.Context(t)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	startDaemon(t, cfg, o)

	var status string
	if err := pool.QueryRow(ctx, `select status from dispatch_issues where key = $1`, cfg.Project+"-1").Scan(&status); err != nil {
		t.Fatalf("read the committed listing: %v", err)
	}
	if status != "backlog" {
		t.Fatalf("the committed issue's status = %q, want backlog", status)
	}
}

// The reconcile's own PostgreSQL deadline is still a refusal. Only the catch-up opts into
// retrying its attempt's own bound; a Dispatch client's HTTP timeout cannot exercise this.
func TestBootRefusesAdmissionReconcilesOwnDeadline(t *testing.T) {
	t.Parallel()
	cfg, _ := admissionReconcileSleeping(t, 20*time.Second)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = repositoriesGitHub(t)
	o.admissionReconcileBound = 3 * time.Second
	var logs syncBuffer
	ctx, cancel, done := runTo(t, cfg, o, &logs)
	returned := false
	t.Cleanup(func() {
		if !returned {
			stopRun(t, cancel, done, &logs, stopHangGuard(stopBudget))
		}
	})
	var runErr error
	reconcileRetried := false
	testwait.Eventually(t, "the admission reconcile's deadline refusal, not a readiness retry", func() bool {
		if len(bootProbeWaits(t, logs.String(), "list Dispatch issues for admission")) != 0 {
			reconcileRetried = true
			return true
		}
		select {
		case runErr = <-done:
			returned = true
			return true
		default:
			return false
		}
	})
	if reconcileRetried {
		t.Fatalf("the admission reconcile retried its own PostgreSQL deadline; only catch-up may retry its own bound:\n%s", logs.String())
	}
	if ctx.Err() != nil || !errors.Is(runErr, context.DeadlineExceeded) {
		t.Fatalf("run = %v with daemon context error %v, want a deadline refusal while the daemon context stays live\n%s", runErr, ctx.Err(), logs.String())
	}
}
