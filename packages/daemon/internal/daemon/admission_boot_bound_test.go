package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Put the delay in the reconcile's PostgreSQL transaction, not in Dispatch's HTTP response:
// an individual Dispatch request has its own, shorter deadline.
func TestBootServesAfterAdmissionReconcileTakesMoreThanThirtySeconds(t *testing.T) {
	t.Parallel()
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
	if _, err := pool.Exec(ctx, `
		create function slow_dispatch_issue_insert() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(32);
			return new;
		end;
		$$;
		create trigger slow_dispatch_issue_insert before insert on dispatch_issues
		for each row execute function slow_dispatch_issue_insert();
	`); err != nil {
		t.Fatalf("install the delay in the test database: %v", err)
	}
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
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	pool, err := pgxpool.New(ctx, cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(ctx, `
		create function slow_dispatch_issue_insert() returns trigger language plpgsql as $$
		begin
			perform pg_sleep(20);
			return new;
		end;
		$$;
		create trigger slow_dispatch_issue_insert before insert on dispatch_issues
		for each row execute function slow_dispatch_issue_insert();
	`); err != nil {
		t.Fatalf("install the delay in the test database: %v", err)
	}
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = repositoriesGitHub(t)
	o.admissionReconcileBound = 3 * time.Second
	var logs syncBuffer
	done := make(chan error, 1)
	go func() { done <- run(ctx, cfg, slog.New(slog.NewJSONHandler(&logs, nil)), o) }()
	returned := false
	t.Cleanup(func() {
		cancel()
		if !returned {
			select {
			case <-done:
			case <-time.After(stopHangGuard(stopBudget)):
				t.Error("run did not stop after cancellation")
			}
		}
	})
	var runErr error
	reconcileRetried := false
	testwait.Eventually(t, "the admission reconcile's deadline refusal, not a readiness retry", func() bool {
		for _, line := range loggedMessages(t, logs.String(), "boot probe failed transiently; waiting to run it again") {
			if line["probe"] == "list Dispatch issues for admission" {
				reconcileRetried = true
				return true
			}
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
		// Fail at the first transient line, rather than spend the package deadline in a
		// planted adapter-wide retry. Cancel its next attempt before waiting for teardown.
		cancel()
		testwait.ReceiveWithin(t, stopHangGuard(stopBudget), "the wrongly retrying boot to stop",
			"the unrelated-probe control must fail without waiting for the package deadline", done)
		returned = true
		t.Fatalf("the admission reconcile retried its own PostgreSQL deadline; only catch-up may retry its own bound:\n%s", logs.String())
	}
	if ctx.Err() != nil || !errors.Is(runErr, context.DeadlineExceeded) {
		t.Fatalf("run = %v with daemon context error %v, want a deadline refusal while the daemon context stays live\n%s", runErr, ctx.Err(), logs.String())
	}
	for _, line := range loggedMessages(t, logs.String(), "boot probe") {
		if line["probe"] == "catch up the roots that run or wait on a person" {
			t.Fatalf("catch-up ran after admission refused: %v", line)
		}
		if line["msg"] == "boot probe failed transiently; waiting to run it again" && line["probe"] == "list Dispatch issues for admission" {
			t.Fatalf("admission retried its deadline refusal: %v", line)
		}
	}
}
