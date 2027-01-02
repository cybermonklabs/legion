package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func admissionReconcileSleeping(t *testing.T, seconds int) (config.Config, *pgxpool.Pool) {
	t.Helper()
	cfg := workflowConfigOn(t, workflowNATS(t), func(t *testing.T, project string) string {
		return dispatchBoard(t, func(w http.ResponseWriter, r *http.Request) {
			if servedBootCall(t, w, r, project) {
				return
			}
			key := project + "-1"
			if r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+key+"/workflow" {
				w.Header().Set("Content-Type", "application/json")
				if err := json.NewEncoder(w).Encode(map[string]any{
					"issue": key, "project": project, "revision": 2, "open": true, "labeled": true,
					"status": "todo", "admission": map[string]bool{"eligible": false},
				}); err != nil {
					t.Errorf("write Dispatch workflow: %v", err)
				}
				return
			}
			if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues" {
				t.Errorf("Dispatch request = %s %s", r.Method, r.URL.Path)
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			if err := json.NewEncoder(w).Encode(dispatchtest.Page(r.URL.Query(), []map[string]any{{
				"key": key, "project": project, "title": "Listed issue", "status": "todo", "last_seq": 2,
				"labels": []string{"legion"}, "resolved_repo": "acme/widgets",
			}})); err != nil {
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
			perform pg_sleep(%d);
			return new;
		end;
		$$;
		create trigger slow_dispatch_issue_insert before insert on dispatch_issues
		for each row execute function slow_dispatch_issue_insert();
	`, seconds)); err != nil {
		t.Fatalf("install the delay in the test database: %v", err)
	}
	return cfg, pool
}

func TestBootServesAfterAdmissionReconcileOutlastsTheBootBudget(t *testing.T) {
	t.Parallel()
	const budget = 4 * time.Second
	cfg, pool := admissionReconcileSleeping(t, int((budget+time.Second)/time.Second))
	ctx := testwait.Context(t)
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = repositoriesGitHub(t)
	o.bootTimeout = budget
	started := time.Now()
	startDaemon(t, cfg, o)
	if elapsed := time.Since(started); elapsed < budget {
		t.Fatalf("the daemon served after %s, before the held admission exceeded %s", elapsed, budget)
	}

	var status string
	if err := pool.QueryRow(ctx, `select status from dispatch_issues where key = $1`, cfg.Project+"-1").Scan(&status); err != nil {
		t.Fatalf("read the committed listing: %v", err)
	}
	if status != "todo" {
		t.Fatalf("the committed issue's status = %q, want todo", status)
	}
}

func TestBootRefusesAdmissionReconcilesOwnDeadline(t *testing.T) {
	t.Parallel()
	cfg, _ := admissionReconcileSleeping(t, 20)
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

func TestBootRefusesAProjectTheBrokerPersonCannotRead(t *testing.T) {
	t.Parallel()
	var projectReads, issueReads atomic.Int64
	cfg := workflowConfigOn(t, workflowNATS(t), func(t *testing.T, project string) string {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := project + "-1"
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/"+project+"/controller":
				caller, minted := sharedScratchBroker().presented(r)
				if !minted || caller.Person != scratchBrokerOperator {
					t.Error("project read did not carry the daemon's broker credential")
				}
				projectReads.Add(1)
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"PROJECT_NOT_FOUND","error":"project not found"}`))
			case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues" && r.URL.Query().Get("project") == project:
				issueReads.Add(1)
				_ = json.NewEncoder(w).Encode(dispatchtest.Page(r.URL.Query(), []map[string]any{{
					"key": key, "title": "Labelled triage root", "status": "triage", "last_seq": 1,
					"labels": []string{"legion"},
				}}))
			case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues/"+key+"/events":
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"code":"ISSUE_NOT_FOUND","error":"issue not found"}`))
			case servedBootCall(t, w, r, project):
			default:
				t.Errorf("unexpected Dispatch request: %s %s", r.Method, r.URL)
				http.NotFound(w, r)
			}
		}))
		t.Cleanup(server.Close)
		return server.URL
	})
	err := bootProjectRefusal(t, cfg)
	if err == nil || !strings.Contains(err.Error(), scratchBrokerOperator) ||
		!strings.Contains(err.Error(), cfg.Project) || !strings.Contains(err.Error(), "BROKER_EXCHANGE_ACCOUNTS") {
		t.Fatalf("boot returned %v, want a refusal naming the broker exchange entry, its person and project %s", err, cfg.Project)
	}
	if got := projectReads.Load(); got != 1 {
		t.Errorf("Dispatch saw %d reads of the project, want one", got)
	}
	if got := issueReads.Load(); got != 0 {
		t.Errorf("Dispatch saw %d issue listings after the project read was refused, want none", got)
	}
}

//nolint:paralleltest // It writes the package variable readinessRetry (fastReadiness).
func TestBootChecksDispatchProjectResponseBeforeListingIssues(t *testing.T) {
	const attempts = 3
	fastReadiness(t, bootprobe.Retry{Initial: time.Millisecond, Max: time.Millisecond, Attempts: attempts})
	const noController = `{"session":null,"status_session":null,"written_at":null,"revision":null}`
	for _, tc := range []struct {
		name        string
		body        string
		status      int
		contentType string
		unavailable int64
		wantError   string
	}{
		{name: "HTML", body: "<html>Proxy page</html>", contentType: "text/html", wantError: "decode Dispatch GET"},
		{name: "unrelated project response", body: `{"project":"OTHER"}`, wantError: "project controller record"},
		{name: "redirect to a valid record", status: http.StatusFound, wantError: "302"},
		{name: "no daemon setting or registered controller", body: noController},
		{name: "two outages then no controller", body: noController, unavailable: 2},
		{
			name: "outage then project not found", unavailable: 1, status: http.StatusNotFound,
			body: `{"code":"PROJECT_NOT_FOUND","error":"project not found"}`, wantError: "BROKER_EXCHANGE_ACCOUNTS",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var projectReads, issueReads, retiredReads, redirectReads atomic.Int64
			wantReads := tc.unavailable + 1
			if tc.status == http.StatusFound {
				wantReads = attempts
			}
			cfg := workflowConfigOn(t, workflowNATS(t), func(t *testing.T, project string) string {
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch {
					case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/"+project+"/legion/daemon":
						retiredReads.Add(1)
						w.Header().Set("Content-Type", "application/json")
						w.WriteHeader(http.StatusNotFound)
						_, _ = w.Write([]byte(`{"code":"NO_ROUTE","error":"no route for the retired daemon setting"}`))
					case r.Method == http.MethodGet && r.URL.Path == "/redirected-controller":
						redirectReads.Add(1)
						w.Header().Set("Content-Type", "application/json")
						_, _ = w.Write([]byte(noController))
					case r.Method == http.MethodGet && r.URL.Path == "/api/v2/projects/"+project+"/controller":
						w.Header().Set("Content-Type", "application/json")
						if projectReads.Add(1) <= tc.unavailable {
							w.WriteHeader(http.StatusServiceUnavailable)
							_, _ = w.Write([]byte(`{"code":"DATABASE_UNAVAILABLE","error":"database unavailable"}`))
							return
						}
						if tc.contentType != "" {
							w.Header().Set("Content-Type", tc.contentType)
						}
						if tc.status == http.StatusFound {
							w.Header().Set("Location", "/redirected-controller")
						}
						if tc.status != 0 {
							w.WriteHeader(tc.status)
						}
						_, _ = w.Write([]byte(tc.body))
					case r.Method == http.MethodGet && r.URL.Path == "/api/v2/issues" && r.URL.Query().Get("project") == project:
						issueReads.Add(1)
						if got := projectReads.Load(); got != wantReads {
							t.Errorf("issue listing followed %d project reads, want %d", got, wantReads)
						}
						w.Header().Set("Content-Type", "application/json")
						_ = json.NewEncoder(w).Encode(dispatchtest.Page(r.URL.Query(), []any{}))
					case servedBootCall(t, w, r, project):
					default:
						t.Errorf("unexpected Dispatch request: %s %s", r.Method, r.URL)
						http.NotFound(w, r)
					}
				}))
				t.Cleanup(server.Close)
				return server.URL
			})
			if tc.wantError != "" {
				err := bootProjectRefusal(t, cfg)
				if err == nil || !strings.Contains(err.Error(), tc.wantError) {
					t.Fatalf("boot returned %v, want a project read failure containing %q", err, tc.wantError)
				}
				if tc.status == http.StatusNotFound &&
					(!strings.Contains(err.Error(), cfg.Project) || !strings.Contains(err.Error(), scratchBrokerOperator)) {
					t.Fatalf("boot returned %v, want a refusal naming %s and %s", err, cfg.Project, scratchBrokerOperator)
				}
				if got := issueReads.Load(); got != 0 {
					t.Fatalf("Dispatch saw %d issue listings after the failed project read, want none", got)
				}
			} else {
				o := fakeRuntime(fake.NewRuntime(), &built{})
				o.workflowTokens = &workflowTokenRecorder{}
				startDaemon(t, cfg, o)
				if issueReads.Load() == 0 {
					t.Fatal("Dispatch saw no issue listing after a successful project read")
				}
			}
			if got := retiredReads.Load(); got != 0 {
				t.Errorf("Dispatch saw %d reads of the retired daemon setting, want none", got)
			}
			if got := redirectReads.Load(); got != 0 {
				t.Errorf("Dispatch saw %d reads of the redirect target, want none", got)
			}
			if got := projectReads.Load(); got != wantReads {
				t.Fatalf("Dispatch saw %d reads of the project, want %d", got, wantReads)
			}
		})
	}
}

func bootProjectRefusal(t *testing.T, cfg config.Config) error {
	t.Helper()
	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = repositoriesGitHub(t)
	serving := make(chan struct{})
	o.beforeServingLatched = func(context.Context) { close(serving) }
	var logs syncBuffer
	_, cancel, done := runTo(t, cfg, o, &logs)
	exited := false
	t.Cleanup(func() {
		if !exited {
			stopRun(t, cancel, done, &logs, stopHangGuard(stopBudget))
		}
	})
	select {
	case <-serving:
		t.Fatal("the daemon served HTTP instead of refusing the project read")
	case err := <-done:
		exited = true
		return err
	case <-testwait.Context(t).Done():
		t.Fatalf("the daemon did not refuse boot:\n%s", logs.String())
	}
	return nil
}
