package daemon

import (
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const heldReadTestKind record.OutboxKind = "pull_request_handoff_read"

func TestRestartRestoresHeldPullRequestReadsAfterAnOutage(t *testing.T) {
	t.Parallel()
	const (
		issue  = "CAPTURE-1"
		task   = "default"
		commit = "2222222222222222222222222222222222222222"
		kind   = "pull_request_handoff_read"
	)
	for _, tc := range []struct {
		name       string
		unrecorded bool
	}{
		{name: "unrecorded_pull_request", unrecorded: true},
		{name: "numbered_head_follow"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := isolatedOutboxPool(t)
			captureOnMain(phase.Implementing, "in_progress")(t, pool)
			if tc.unrecorded {
				if _, err := pool.Exec(ctx, "delete from pull_requests where issue = $1", issue); err != nil {
					t.Fatal(err)
				}
			}
			token := captureClaim(t, issue, claim.RoleImplementer)
			answer := currentAnswer
			answer.head = commit
			body := answer.json(86, issue, captureHeadUpdated.Add(time.Second))
			var available atomic.Bool
			var failed, recovered atomic.Int32
			github := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/repos/acme/widgets/pulls":
					if !tc.unrecorded || r.URL.Query().Get("head") != "acme:legion/CAPTURE-1" {
						githubtest.Unexpected(t, w, r)
						return
					}
					if !available.Load() {
						failed.Add(1)
						http.Error(w, `{"message":"Bad Gateway"}`, http.StatusBadGateway)
						return
					}
					recovered.Add(1)
					fmt.Fprint(w, "["+body+"]")
				case "/repos/acme/widgets/pulls/86":
					fmt.Fprint(w, body)
				case "/repos/acme/widgets/activity":
					if !available.Load() {
						failed.Add(1)
						w.Header().Set("Retry-After", "1")
						http.Error(w, `{"message":"You have exceeded a secondary rate limit."}`, http.StatusTooManyRequests)
						return
					}
					recovered.Add(1)
					fmt.Fprint(w, "[]")
				default:
					githubtest.Unexpected(t, w, r)
				}
			}})
			prior := readRuntime(pool, github.URL, quietLogger())
			result, err := complete(t, ctx, pool, "held-before-restart", intake.HandoffComplete{
				Issue: issue, Task: task, Generation: 1, Role: claim.RoleImplementer, Claim: token,
				Commit: commit, Summary: "implemented", HandoffRecord: "implement-before-restart", HandoffVersion: 1, GitHubUnread: true,
				Received: time.Now().UTC(),
			}, prior.handlers...)
			if err != nil || result.Refusal != nil || result.Duplicate {
				t.Fatalf("complete before restart = %+v, %v; want the report accepted and held", result, err)
			}
			// Model a report held by the previous release, before this kind of row existed.
			removed, err := pool.Exec(ctx, "delete from outbox where issue = $1 and kind = $2", issue, kind)
			if err != nil {
				t.Fatal(err)
			}
			read := func() (id int64, attempts int, nextAt time.Time) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select id, attempts, next_at from outbox
					where issue = $1 and kind = $2`, issue, kind).Scan(&id, &attempts, &nextAt); err != nil && !errors.Is(err, pgx.ErrNoRows) {
					t.Fatal(err)
				}
				return id, attempts, nextAt
			}
			assertHeld := func() {
				t.Helper()
				if at, pr := capturePhase(t, pool); at != phase.Implementing ||
					(tc.unrecorded && pr != nil) || (!tc.unrecorded && (pr == nil || pr.HeadSHA != "code")) {
					t.Fatalf("during outage, got %s at %+v; want the pre-restart hold", at, pr)
				}
			}
			assertHeld()
			w := readRuntime(pool, github.URL, quietLogger())
			w.readIssuesAtStart(ctx)
			assertHeld()
			id, _, nextAt := read()
			if id == 0 {
				t.Fatalf("restart during the GitHub outage left the report held with no durable read (failed inline reads: %d)", failed.Load())
			}
			if got := failed.Load(); got != 0 {
				t.Fatalf("startup tried %d inline GitHub reads; want its first read to run from the outbox", got)
			}
			now := nextAt
			run := func(w *workflowRuntime) {
				t.Helper()
				runner := w.newOutbox(nil, nil, nil, nil, false)
				runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneRoleMessage }
				runner.now = func() time.Time { return now }
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			run(w)
			assertHeld()
			gotID, attempts, due := read()
			if gotID != id || attempts != 1 || !due.After(now) || failed.Load() != 1 {
				t.Fatalf("failed read left id=%d attempts=%d due=%s reads=%d; want the same row backing off after one failure", gotID, attempts, due, failed.Load())
			}
			w = readRuntime(pool, github.URL, quietLogger())
			w.readIssuesAtStart(ctx)
			if got, count, next := read(); got != id || count != attempts || !next.Equal(due) || failed.Load() != 1 {
				t.Fatalf("second restart changed the pending read: id=%d attempts=%d due=%s failures=%d", got, count, next, failed.Load())
			}
			available.Store(true)
			run(w)
			assertHeld()
			now = due
			run(w)
			if at, pr := capturePhase(t, pool); at != phase.Testing || pr == nil || pr.HeadSHA != commit {
				t.Fatalf("retry left the issue at %s with %+v; want testing at %s", at, pr, commit)
			}
			if got, _, _ := read(); got != 0 || recovered.Load() != 1 || removed.RowsAffected() != 1 {
				t.Fatalf("after recovery: queued read=%d, recovery calls=%d, original live enqueue=%d; want 0, 1, 1", got, recovered.Load(), removed.RowsAffected())
			}
		})
	}
}

func runHeldPullRequestReads(t *testing.T, w *workflowRuntime) {
	t.Helper()
	runner := w.newOutbox(nil, nil, nil, nil, false)
	rows, err := runner.listDue(t.Context(), "", []record.OutboxKind{heldReadTestKind}, runner.now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range rows {
		if err := runner.runRow(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
}
