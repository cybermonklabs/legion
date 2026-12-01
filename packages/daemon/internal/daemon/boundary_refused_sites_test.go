package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAReviewPermissionRefusalTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		reads.Add(1)
		http.Error(w, `{"message":"Resource not accessible by integration"}`, http.StatusForbidden)
	}))
	defer server.Close()
	pool := reviewPermissionPool(t)
	workflow := reviewPermissionRuntime(pool, server.URL, quietLogger())
	// Use two authors, so both reads reach GitHub despite the permission cache.
	for _, author := range []string{"alice", "bob"} {
		canWrite, err := workflow.reviewerCanWrite(t.Context(), intake.PullRequestReview{Repo: "acme/widgets", Number: 42, Author: author})
		if canWrite || err != nil {
			t.Fatalf("403: reviewerCanWrite = %v, %v; want false, nil", canWrite, err)
		}
	}
	if got := reads.Load(); got != 2 {
		t.Fatalf("GitHub read %d times, want two refusals", got)
	}
	queued := noticesOfKind(t, pool, "LEGION-208", record.BoundaryRefusedNotice)
	if len(queued) != 1 {
		t.Fatalf("architect's boundary_refused notices for LEGION-208 = %d, want 1", len(queued))
	}
	checkBoundaryNotice(t, queued[0], "github", string(fault.GitHubReviewPermission), "403")
}

func TestABrokerEnrollmentRefusalTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/launcher-credentials/token":
			fmt.Fprintf(w, `{"credential_id":"cred-1","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "/v1/enrollments":
			http.Error(w, `{"code":"DENIED","message":"enrollment refused"}`, http.StatusForbidden)
		default:
			t.Errorf("unexpected broker call %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	pool := isolatedOutboxPool(t)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("test-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	refusals := newProjectRefusals("LEGION", quietLogger())
	refusals.open(pool)
	client := &cipher.Client{URL: server.URL, TokenFile: tokenFile, HTTP: server.Client(), Log: quietLogger(), TellRefusal: refusals.tell}
	if _, err := client.Login(t.Context()); err != nil {
		t.Fatal(err)
	}
	enroller := brokerEnroller{client: client}
	for range 2 {
		_, err := enroller.Enroll(t.Context(), supervise.PodEnrollment{PodUID: "pod-1", Slot: "planner", Thumbprint: "tp", PodToken: "a.b.c"})
		var refusal *cipher.APIError
		if !errors.As(err, &refusal) || !refusal.Permanent() {
			t.Fatalf("Enroll = %v, want a permanent broker refusal", err)
		}
	}
	checkControllerBoundaryRefusal(t, pool, "broker", fault.BrokerEnroll, "DENIED")
}

func TestAProjectListingRefusalTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	refusal := &dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_QUERY", Message: "listing refused"}
	workflow := &workflowRuntime{pool: pool, records: projectRecords{Store: record.NewStore(), project: "LEGION"},
		dispatchProject: "LEGION", dispatch: &refusedProjectListing{err: refusal}, log: quietLogger()}
	for range 2 {
		if err := workflow.reconcile(t.Context()); !errors.Is(err, refusal) {
			t.Fatalf("reconcile = %v, want the listing's refusal", err)
		}
	}
	checkControllerBoundaryRefusal(t, pool, "dispatch", fault.DispatchReach, "INVALID_QUERY")
}

type refusedProjectListing struct {
	outboxDispatch
	err error
}

func (d refusedProjectListing) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, d.err
}

func checkControllerBoundaryRefusal(t *testing.T, pool *store.Pool, boundary string, op fault.Op, code string) {
	t.Helper()
	if got := outboxRowsOfKind(t, pool, "LEGION", record.OutboxKindControllerNotice); got != 1 {
		t.Fatalf("controller's notice rows for LEGION = %d, want 1", got)
	}
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	publisher := &outboxPublisher{}
	publisher.holds(legionController, "ses_controller")
	runner := &outbox{project: "legion", dispatchProject: "LEGION", pool: pool, records: record.NewStore(), notices: publisher,
		log: quietLogger(), now: time.Now}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := publisher.topics(); len(got) != 1 || got[0] != controllerRoleTopic {
		t.Fatalf("notice topics = %v, want only the controller", got)
	}
	checkBoundaryNotice(t, publisher.payloads()[0], boundary, string(op), code)
}
