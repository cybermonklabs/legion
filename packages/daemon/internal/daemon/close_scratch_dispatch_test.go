package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestTheDaemonsOwnCloseLandsOnScratchDispatchAfterAnEventOvertakesItsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		close func(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, issue, baseURL string)
	}{
		{name: "the merge's close", close: mergeClosesTheIssue},
		{name: "an architect's close_root", close: architectClosesTheRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseURL, token := startScratchDispatch(t)
			issue := createScratchDispatchIssue(t, baseURL)
			setDispatchStatus(t, baseURL, issue, "in_progress")
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			tc.close(t, pool, records, engine, issue, baseURL)

			client := &interleaving{Client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), act: func() {
				dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "any news?"}, nil)
			}}
			runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client,
				handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the close: %v", err)
			}

			if !client.done {
				t.Fatal("the comment was never made, so nothing overtook the row's read")
			}
			if got := dispatchStatusOf(t, baseURL, token, issue); got != "done" {
				t.Fatalf("Dispatch shows %s at %q, want done: the close read again and wrote", issue, got)
			}
			if rows := statusRowsOf(t, pool, issue); rows != 0 {
				t.Fatalf("status rows after the close = %d, want the close's finished", rows)
			}
		})
	}
}

func TestExactChoiceWaitKeepsOnlyAStillCurrentClose(t *testing.T) {
	t.Parallel()
	for _, disposition := range []string{"applied", "retracted", "no change", "another choice applied", "superseded", "cancelled", "changed after recheck"} {
		t.Run(disposition, func(t *testing.T) {
			d := startScratchDispatchOn(t, scratchDispatchOptions{env: []string{"DISPATCH_EXACT_EDIT_OFFERS=on"}})
			ctx := t.Context()
			issue := scratchExactIssue(t, d, "LEGION", nil)
			key := issue.Key
			var other, invalid scratchIssue
			for title, target := range map[string]*scratchIssue{"Prepare the help pages": &other, "Import the sales sample": &invalid} {
				dispatchCall(t, d.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": "LEGION", "title": title}, target)
				setDispatchStatus(t, d.base, target.Key, "in_progress")
			}
			open := func() string {
				return scratchExactOffer(t, d.base, key)
			}
			answer := func(id, label string) {
				t.Helper()
				dispatchCall(t, d.base, http.MethodPost, "/api/v1/asks/"+id+"/answer", map[string]any{
					"selected": []string{label}, "expected_edited_at": nil, "exact_edit_version": 1,
				}, nil)
			}
			first := open()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			observed := "testing"
			if disposition == "retracted" || disposition == "applied" {
				observed = "in_progress"
				architectClosesTheRoot(t, pool, records, engine, key, d.base)
			} else {
				mergeClosesTheIssue(t, pool, records, engine, key, d.base)
			}
			var original record.StatusWrite
			var closeID int64
			if err := pool.QueryRow(ctx, `select id, payload from outbox where issue=$1 and kind='dispatch_status'`, key).Scan(&closeID, &original); err != nil {
				t.Fatal(err)
			}
			now := time.Now().UTC()
			enqueue := func(issue string, payload record.StatusWrite, at time.Time) {
				t.Helper()
				row, err := record.NewOutboxRow(issue, payload, at)
				if err != nil {
					t.Fatal(err)
				}
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return records.Enqueue(ctx, tx, row)
				}); err != nil {
					t.Fatal(err)
				}
			}
			enqueue(other.Key, record.OrdinaryStatusWrite("testing", "in_progress", ""), now)
			enqueue(invalid.Key, record.OrdinaryStatusWrite("no_such_status", "in_progress", ""), now)
			writes := 0
			var statuses []int
			var betweenReadAndWrite func()
			transport := roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if req.Method == http.MethodPatch && req.URL.Path == "/api/v1/issues/"+key {
					writes++
					if req.Header.Get(dispatch.IdempotencyKeyHeader) != "" {
						t.Error("the real queued status write became keyed")
					}
					if f := betweenReadAndWrite; f != nil {
						betweenReadAndWrite = nil
						f()
					}
					response, err := http.DefaultTransport.RoundTrip(req)
					if response != nil {
						statuses = append(statuses, response.StatusCode)
					}
					return response, err
				}
				return http.DefaultTransport.RoundTrip(req)
			})
			newRunner := func() *outbox {
				return &outbox{dispatchProject: "LEGION", pool: pool, records: records,
					dispatch: dispatch.New(d.base, api.DaemonAPIVersion(), dispatch.BearerTransport(d.token, transport)),
					handlers: []intake.Handler{engine}, now: func() time.Time { return now }, log: quietLogger(),
					owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
			}
			drain := func() {
				t.Helper()
				if err := newRunner().RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			var snapshot dispatch.ExactCloseGuard
			nextWake := func(wantAttempts int) time.Time {
				t.Helper()
				var next time.Time
				var lease string
				var saved record.ExactCloseWait
				var attempts int
				if err := pool.QueryRow(ctx, `select next_at, lease_token, payload->'exactClose', attempts from outbox
					where id=$1 and issue=$2 and kind='dispatch_status' and payload->>'kind'='close'`, closeID, key).
					Scan(&next, &lease, &saved, &attempts); err != nil {
					t.Fatalf("the original blocked close was not durably deferred: %v", err)
				}
				if lease != "" || saved.Guard != snapshot || saved.ReasonPosted != (original.Reason != "") ||
					attempts != wantAttempts || !next.After(now) || next.Sub(now) > 64*time.Second {
					t.Fatalf("blocked close did not retain its original basis and release its lease at a bounded wake: %s %q %+v attempts %d", next, lease, saved, attempts)
				}
				t.Logf("held close %d for %s generation %d: original ask %s, attempt %d, delay %s, reason posted %t, lease released",
					closeID, key, original.CloseGeneration, saved.Guard.AskID, attempts, next.Sub(now), saved.ReasonPosted)
				return next
			}
			drain()
			if writes != 1 || statusRowsOf(t, pool, key) != 1 || dispatchStatusOf(t, d.base, d.token, other.Key) != "testing" {
				t.Fatalf("a held offer should leave one close owed without stopping the other issue; sent %d writes", writes)
			}
			if len(statuses) != 1 || statuses[0] != http.StatusConflict {
				t.Fatalf("the first close responses were %v, want one conflict", statuses)
			}
			if got := dispatchStatusOf(t, d.base, d.token, invalid.Key); got != "in_progress" || statusRowsOf(t, pool, invalid.Key) != 0 {
				t.Fatalf("the invalid status was not kept as a terminal failure: issue %s, status %s", invalid.Key, got)
			}
			requireExactCloseNotices(t, pool, invalid.Key, "INVALID_STATUS")
			var reading struct {
				Close struct {
					Guard dispatch.ExactCloseGuard `json:"guard"`
					State string                   `json:"state"`
				} `json:"exact_close"`
			}
			dispatchCall(t, d.base, http.MethodGet, "/api/v1/asks/"+first+"?close_basis=true", nil, &reading)
			snapshot = reading.Close.Guard
			if snapshot.AskID != first || snapshot.Issue != key || snapshot.Basis == "" || reading.Close.State != "waiting" {
				t.Fatalf("Dispatch did not return the original exact choice and package: %+v", reading)
			}
			now = nextWake(1)
			if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				leased, claimed, err := records.ClaimRow(ctx, tx, closeID, now, 5*time.Second)
				if err == nil && (!claimed || leased.LeaseToken == "") {
					t.Fatal("the worker being replaced did not claim the due close")
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			drain()
			if writes != 1 {
				t.Fatalf("the replacement worker ran while the old lease was live: writes %d", writes)
			}
			now = now.Add(6 * time.Second)
			drain()
			if writes != 1 {
				t.Fatalf("a restarted worker sent %d closes before the blocked choice was disposed", writes)
			}
			now = nextWake(2)
			switch disposition {
			case "no change":
				answer(first, "No change")
			case "applied":
				answer(first, "Split")
			case "another choice applied":
				answer(open(), "Split")
			case "superseded":
				reopenTheIssue(t, pool, records, key)
				enqueue(key, record.OrdinaryStatusWrite("in_progress", "testing", ""), now)
			case "cancelled":
				if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					return records.DropStatusWrites(ctx, tx, key)
				}); err != nil {
					t.Fatal(err)
				}
				enqueue(key, record.OrdinaryStatusWrite("in_progress", "testing", ""), now)
			default:
				dispatchCall(t, d.base, http.MethodPost, "/api/v1/asks/"+first+"/resolve",
					map[string]string{"kind": "retracted", "reason": "The choice is no longer needed."}, nil)
				if disposition == "changed after recheck" {
					betweenReadAndWrite = func() { answer(open(), "Split") }
				}
			}
			drain()
			wantStatus, wantSends := observed, 1
			switch disposition {
			case "no change", "retracted":
				wantStatus, wantSends = "done", 2
			case "changed after recheck":
				wantSends = 2
			case "superseded", "cancelled":
				drain()
				wantStatus, wantSends = "in_progress", 2
			}
			shown := dispatchStatusOf(t, d.base, d.token, key)
			if shown != wantStatus || writes != wantSends || statusRowsOf(t, pool, key) != 0 {
				t.Fatalf("after %s: status %s and %d writes; want %s and %d writes with no queued status", disposition, shown, writes, wantStatus, wantSends)
			}
			drain()
			wantNotice := ""
			if wantStatus != record.DoneStatus {
				wantNotice = first
			}
			requireExactCloseNotices(t, pool, key, wantNotice)
			if disposition == "applied" {
				sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
				architectClaimOn(t, sup, key, supervise.StateWorking, "ses_exact_close_architect")
				publisher := &holderPublisher{}
				for range 2 {
					worker := newRunner()
					worker.project, worker.supervisor, worker.notices = "legion", sup, publisher
					now = now.Add(time.Minute)
					rows, err := worker.listDue(ctx, key, []record.OutboxKind{record.OutboxKindNotice}, now)
					if err != nil {
						t.Fatal(err)
					}
					for _, row := range rows {
						if err := worker.runRow(ctx, row); err != nil {
							t.Fatal(err)
						}
					}
				}
				recorded := recordOf(t, pool, records, key)
				if recorded.Status != record.DoneStatus || shown == recorded.Status {
					t.Fatalf("the fixture must make the close stale while Legion records it done: Legion %s, Dispatch %s",
						recorded.Status, shown)
				}
				_, delivered := publisher.snapshot()
				if len(delivered) != 1 || delivered[0].topic != architectTopic(t, key) {
					t.Fatalf("retiring the close should deliver one notice to the architect: %+v", delivered)
				}
				published, ok := delivered[0].payload.(record.Notice)
				if !ok || published.Kind != "message-refused" || published.Role != claim.RoleArchitect ||
					!strings.Contains(published.Reason, first) || !strings.Contains(published.Reason, recorded.Status) ||
					!strings.Contains(published.Reason, shown) {
					t.Fatalf("the published notice must identify the held choice and the two recorded statuses: %+v", delivered[0].payload)
				}
				t.Logf("retired close %d: topic %s, summary %q, kind %s, role %s, reason %q",
					closeID, delivered[0].topic, delivered[0].message, published.Kind, published.Role, published.Reason)
				requireExactCloseNotices(t, pool, key, "")
			}
			client := dispatch.New(d.base, api.DaemonAPIVersion(), dispatch.BearerTransport(d.token, nil))
			events := loggedEventsAfter(t, client, key, 0)
			closed := 0
			for _, event := range events {
				if event.kind == "issue.closed" {
					closed++
				}
			}
			if (wantStatus == "done" && closed != 1) || (wantStatus != "done" && closed != 0) {
				t.Fatalf("after %s: issue %s has %d close events", disposition, key, closed)
			}
			t.Logf("close %d for %s after %s: status %s, PATCH responses %v, close events %d", closeID, key, disposition, wantStatus, statuses, closed)
			if original.Reason != "" {
				bodies, err := client.NoticeBodiesSince(ctx, key, time.Time{})
				count := 0
				for _, body := range bodies {
					if strings.Contains(body.Body, original.Reason) && strings.Contains(body.Body, record.MessageMarker(closeID)) {
						count++
					}
				}
				if err != nil || count != 1 {
					t.Fatalf("after %s: saw %d copies of the original reason (%v)", disposition, count, err)
				}
			}
		})
	}
}

func requireExactCloseNotices(t *testing.T, pool *store.Pool, issue, reason string) {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where issue=$1 and kind='notice' and payload->>'kind'='message-refused'`, issue)
	if err != nil {
		t.Fatal(err)
	}
	notices, err := pgx.CollectRows(rows, pgx.RowTo[record.Notice])
	if err != nil {
		t.Fatal(err)
	}
	if reason == "" {
		if len(notices) != 0 {
			t.Fatalf("completed close of %s queued %d refusal notices", issue, len(notices))
		}
		return
	}
	if len(notices) != 1 || notices[0].Role != claim.RoleArchitect || !strings.Contains(notices[0].Reason, reason) {
		t.Fatalf("%s's architect needs one notice about %q, got %+v", issue, reason, notices)
	}
}

func scratchExactIssue(t *testing.T, d *scratchDispatch, project string, labels []string) scratchIssue {
	t.Helper()
	dispatchCall(t, d.base, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": "Exact close test"}, nil)
	var issue scratchIssue
	dispatchCall(t, d.base, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": project, "title": "Release the work", "labels": labels,
		"spec": "# Spec\n\n:::requirement{#release}\nShip together.\n:::\n",
	}, &issue)
	if issue.Key == "" || issue.PrimaryArtifactID == "" {
		t.Fatalf("create the issue and requirements: %+v", issue)
	}
	setDispatchStatus(t, d.base, issue.Key, "in_progress")
	var verification struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	dispatchCall(t, d.base, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts",
		map[string]string{"name": "verification.md", "content": "# Checks\n\nRead the release.\n"}, &verification)
	for _, artifact := range []string{issue.PrimaryArtifactID, verification.Artifact.ID} {
		dispatchCall(t, d.base, http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", map[string]string{"state": "approved"}, nil)
	}
	var current scratchIssue
	dispatchCall(t, d.base, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, &current)
	return current
}

func scratchExactOffer(t *testing.T, base, issue string) string {
	t.Helper()
	var ask struct {
		ID string `json:"id"`
	}
	dispatchCallAs(t, base, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"kind": "exact_edit", "question": "When should the release ship?",
		"options": []any{
			map[string]any{"label": "Split", "exact_edit": map[string]any{"replacements": []map[string]string{
				{"block_id": "release", "before": "Ship together.", "after": "Ship separately."},
			}}},
			map[string]string{"label": "No change"},
		},
	}, &ask, asSession)
	if ask.ID == "" {
		t.Fatal("offer read returned no ask")
	}
	return ask.ID
}

func TestAReopenedIssueKeepsTheStatusThePersonGaveItAndTheCloseWritesNothing(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	mergeClosesTheIssue(t, pool, records, engine, issue, baseURL)

	reopenTheIssue(t, pool, records, issue)
	setDispatchStatus(t, baseURL, issue, "in_progress")

	client := &interleaving{Client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)), act: func() {
		dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "reopening this"}, nil)
	}}
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client,
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close of the reopened issue: %v", err)
	}

	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want the in_progress the reopen left: the close of the run before it writes nothing", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the reopen = %d, want the close's finished having written nothing", rows)
	}
}

type failingStatus struct {
	dispatch.Client
	failed bool
}

func (d *failingStatus) SetStatusAt(context.Context, dispatch.Issue, string) (dispatch.Issue, error) {
	d.failed = true
	return dispatch.Issue{}, &dispatch.Error{Status: http.StatusBadGateway, Code: "BAD_GATEWAY"}
}

func (d *failingStatus) IssueEvent(ctx context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return d.Client.IssueEvent(ctx, key, id)
}

func (d *failingStatus) SetStatusMarked(ctx context.Context, issue dispatch.Issue, status, _ string, _ int) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}

func TestACloseWhoseAttemptFailedWritesNothingOverAReopen(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	mergeClosesTheIssue(t, pool, records, engine, issue, baseURL)

	failing := &failingStatus{Client: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))}
	first := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: failing,
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := first.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the first attempt: %v", err)
	}
	if !failing.failed {
		t.Fatal("the first attempt never reached Dispatch's status write")
	}
	if rows := statusRowsOf(t, pool, issue); rows != 1 {
		t.Fatalf("status rows after the failed attempt = %d, want the close still waiting for a fresh attempt", rows)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "testing" {
		t.Fatalf("Dispatch shows %s at %q after the failed attempt, want testing: nothing was written", issue, got)
	}

	reopenTheIssue(t, pool, records, issue)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	if _, err := pool.Exec(context.Background(), "update outbox set next_at = now() where issue = $1", issue); err != nil {
		t.Fatalf("let the row's backoff go: %v", err)
	}

	restarted := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: dispatch.New(baseURL, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil)),
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := restarted.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close after the restart: %v", err)
	}

	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want the in_progress the reopen left: a fresh attempt of a close is fenced as its retry is", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the fresh attempt = %d, want the close's finished having written nothing", rows)
	}
}

func reopenTheIssue(t *testing.T, pool *store.Pool, records record.Store, issue string) {
	t.Helper()
	reopened := recordOf(t, pool, records, issue)
	reopened.Generation, reopened.Phase, reopened.Status = reopened.Generation+1, phase.Implementing, "in_progress"
	reopened.LingerUntil = nil
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, records, reopened, phase.Implementing)
		return err
	}); err != nil {
		t.Fatalf("reopen the issue: %v", err)
	}
}

func mergeClosesTheIssue(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, issue, baseURL string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: issue, Project: "LEGION", Title: issue, Phase: phase.Merging, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "U"}, phase.Merging); err != nil {
			return err
		}
		return records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: issue,
			Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch(issue), HeadSHA: "head"})
	}); err != nil {
		t.Fatalf("seed the merging root: %v", err)
	}
	if _, err := intake.ApplyFact(ctx, pool, "github", "merged",
		intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: "merge"}, engine); err != nil {
		t.Fatalf("apply the merge: %v", err)
	}
	finishRowsOf(t, pool, issue)
	setDispatchStatus(t, baseURL, issue, "testing")
	if _, err := intake.ApplyFact(ctx, pool, "outbox", "read", intake.CloseChecksRead{Issue: issue, Generation: 1, ReadAt: time.Now().Add(time.Second),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: issue}}}, engine); err != nil {
		t.Fatalf("apply the read of the checks: %v", err)
	}
	if _, err := pool.Exec(ctx, "delete from outbox where issue = $1 and kind in ('close_read', 'close_wait_publish')", issue); err != nil {
		t.Fatalf("finish the close's other rows: %v", err)
	}
	wantsOneCloseRow(t, pool, issue, "testing")
}

func finishRowsOf(t *testing.T, pool *store.Pool, issue string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "delete from outbox where issue = $1", issue); err != nil {
		t.Fatalf("finish the rows of %s: %v", issue, err)
	}
}

func architectClosesTheRoot(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, issue, _ string) {
	t.Helper()
	ctx := context.Background()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main",
			GitHubRepo: "acme/widgets", Tree: issue, Project: "LEGION", Title: issue, Phase: phase.Admitted, Generation: 1,
			Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, Rank: "U"})

	}); err != nil {
		t.Fatalf("seed the admitted root: %v", err)
	}
	result, err := intake.ApplyFact(ctx, pool, "api", "close",
		intake.CloseRoot{Issue: issue, Reason: "the human decided no change is needed"}, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the architect's close = %+v, %v", result.Refusal, err)
	}
	wantsOneCloseRow(t, pool, issue, "in_progress")
}

func wantsOneCloseRow(t *testing.T, pool *store.Pool, issue, observed string) {
	t.Helper()
	var kind, status, over string
	var generation int64
	if err := pool.QueryRow(context.Background(), `select payload->>'kind', payload->>'status', payload->>'observedStatus',
		coalesce((payload->>'closeGeneration')::bigint, 0) from outbox where kind = 'dispatch_status' and issue = $1`,
		issue).Scan(&kind, &status, &over, &generation); err != nil {
		t.Fatalf("read the close row of %s: %v", issue, err)
	}
	if kind != string(record.CloseStatusRow) || status != "done" || over != observed || generation != 1 {
		t.Errorf("the close row is kind %q writing %q over %q at generation %d, want a close row writing done over %s at generation 1",
			kind, status, over, generation, observed)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 1 {
		t.Fatalf("status rows the close queued = %d, want one", rows)
	}
}
