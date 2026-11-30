package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestAPermanentErrorOfAnIssuesOperationTellsItsArchitectOnce(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-3"
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-2", supervise.StateWorking)
	publisher := &outboxPublisher{}
	now := time.Now().UTC()
	client := &outboxDispatch{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, dispatch: client,
		notices: publisher, supervisor: sup, project: "legion", now: func() time.Time { return now }}
	for i, code := range []string{"ISSUE_NOT_FOUND", "ISSUE_NOT_FOUND", "ISSUE_CLOSED"} {
		client.getErr = &dispatch.Error{Status: http.StatusNotFound, Code: code, Message: "refused"}
		enqueueOutbox(t, pool, records, mustOutboxRow(t, issue, record.ClaimRelease{}, now))
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		want := []int{1, 1, 2}[i]
		if got := publisher.payloads(); len(got) != want {
			t.Fatalf("after refusal %d, delivered %v; want %d notices", i, got, want)
		}
		checkBoundaryNotice(t, publisher.payloads()[want-1], "dispatch", "release_claim", code)
	}
	want := architectTopic(t, "LEGION-2")
	if got := publisher.topics(); !reflect.DeepEqual(got, []string{want, want}) {
		t.Fatalf("notice topics = %v, want only the owning architect %s", got, want)
	}
}

func TestAPermanentErrorOfAProjectsOperationTellsTheControllerOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	publisher := &outboxPublisher{}
	publisher.holds(legionController, "ses_controller")
	now := time.Now().UTC()
	runner := &outbox{project: "legion", dispatchProject: "LEGION", pool: pool, records: record.NewStore(), notices: publisher,
		log: quietLogger(), now: func() time.Time { return now }}
	// The project-scoped Dispatch publication retries every failure, so it
	// cannot drive a permanent settlement. Exercise the same durable writer
	// with the failure of a policy whose recipient is the controller.
	for i, code := range []string{"DENIED", "DENIED", "WRONG_OWNER"} {
		failure := &fault.Error{Boundary: fault.GitHubBoundary, Op: fault.GitHubRepository, Class: fault.Permanent, Code: code}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return runner.tellBoundaryRefused(ctx, tx, "LEGION", failure)
		}); err != nil {
			t.Fatal(err)
		}
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		want := []int{1, 1, 2}[i]
		if got := publisher.payloads(); len(got) != want {
			t.Fatalf("after refusal %d, delivered %v; want %d notices", i, got, want)
		}
		checkBoundaryNotice(t, publisher.payloads()[want-1], "github", "read_github_repository", code)
	}
	if got := publisher.topics(); !reflect.DeepEqual(got, []string{controllerRoleTopic, controllerRoleTopic}) {
		t.Fatalf("notice topics = %v, want only the controller", got)
	}
}

func checkBoundaryNotice(t *testing.T, payload any, boundary, op, code string) {
	t.Helper()
	got, ok := payload.(record.Notice)
	if !ok || got.Kind != record.BoundaryRefusedNotice {
		t.Fatalf("delivered %#v, want a boundary_refused notice", payload)
	}
	for _, words := range []string{"Boundary: " + boundary + ".", "Operation: " + op + ".", "Class: permanent.", "Code: " + code + "."} {
		if !strings.Contains(got.Reason, words) {
			t.Errorf("notice %q does not contain %q", got.Reason, words)
		}
	}
}

func checkQueuedBoundaryNotices(t *testing.T, pool *store.Pool, issue, operation string, codes ...string) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox
		where issue = $1 and kind = 'notice' and payload->>'kind' = $2 order by id`,
		issue, string(record.BoundaryRefusedNotice))
	if err != nil {
		t.Fatal(err)
	}
	bodies, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatal(err)
	}
	if len(bodies) != len(codes) {
		t.Fatalf("%s: got %d queued boundary refusals, want codes %v", issue, len(bodies), codes)
	}
	for i, body := range bodies {
		var notice record.Notice
		if err := json.Unmarshal(body, &notice); err != nil {
			t.Fatal(err)
		}
		checkBoundaryNotice(t, notice, "dispatch", operation, codes[i])
	}
}
