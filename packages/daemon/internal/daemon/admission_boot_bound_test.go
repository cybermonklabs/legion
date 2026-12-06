package daemon

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The admission reconcile has a bound of its own (admissionReconcileBound) and runs on none of the
// boot's budgets, so a reconcile longer than a budget still lets the boot serve. The boot's budget
// here is 500 ms in place of production's thirty seconds (overrides.bootTimeout), and the
// reconcile's insert takes 1.5 s, three budgets, as the name's thirty seconds and more stand to
// production's budget.
//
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
			perform pg_sleep(1.5);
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
	o.bootTimeout = 500 * time.Millisecond
	startDaemon(t, cfg, o)

	var status string
	if err := pool.QueryRow(ctx, `select status from dispatch_issues where key = $1`, cfg.Project+"-1").Scan(&status); err != nil {
		t.Fatalf("read the committed listing: %v", err)
	}
	if status != "backlog" {
		t.Fatalf("the committed issue's status = %q, want backlog", status)
	}
}
