package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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
			// The numbered retry must not turn a conflicting REST answer into branch-rule reads.
			answer.mergeable, answer.mergeState = "false", "dirty"
			body := answer.json(86, issue, captureHeadUpdated.Add(time.Second))
			var available atomic.Bool
			var requests, failed, recovered atomic.Int32
			github := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if tc.unrecorded {
					http.Error(w, `{"message":"Bad Gateway"}`, http.StatusBadGateway)
					return
				}
				if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls/86" || r.URL.RawQuery != "" {
					githubtest.Unexpected(t, w, r)
					return
				}
				if !available.Load() {
					failed.Add(1)
					http.Error(w, `{"message":"Bad Gateway"}`, http.StatusBadGateway)
					return
				}
				recovered.Add(1)
				fmt.Fprint(w, body)
			}})
			prior := readRuntime(pool, github.URL, quietLogger())
			result, err := complete(t, ctx, pool, "held-before-restart", intake.HandoffComplete{
				Issue: issue, Task: task, Generation: 1, Role: claim.RoleImplementer, Claim: token,
				Commit: commit, Summary: "implemented", HandoffRecord: "implement-before-restart", HandoffVersion: 1, RequireRecordedHead: true,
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
			if got := requests.Load(); got != 0 {
				t.Fatalf("startup tried %d inline GitHub reads; a held report must not read GitHub inline", got)
			}
			now := nextAt
			run := func(w *workflowRuntime) {
				t.Helper()
				runner := w.newOutbox(nil, nil, nil, nil, false)
				runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneDocuments }
				runner.now = func() time.Time { return now }
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			run(w)
			assertHeld()
			if tc.unrecorded {
				if got := requests.Load(); got != 0 {
					t.Fatalf("outbox made %d GitHub requests without a recorded pull request number; want none", got)
				}
				if got, _, _ := read(); got != 0 || removed.RowsAffected() != 1 {
					t.Fatalf("waiting for opened: queued read=%d, original live enqueue=%d; want 0, 1", got, removed.RowsAffected())
				}
				applyFact(t, pool, "github", "opened-after-restart", intake.PullRequestOpened{
					Repo: "acme/widgets", Number: 86, Branch: "legion/CAPTURE-1", Base: "main",
					HeadSHA: commit, UpdatedAt: captureHeadUpdated.Add(time.Second),
				}, w.handlers...)
				if at, pr := capturePhase(t, pool); at != phase.Testing || pr == nil || pr.Number != 86 || pr.HeadSHA != commit {
					t.Fatalf("opened left the issue at %s with %+v; want testing at #%d head %s", at, pr, 86, commit)
				}
				run(w)
				if got := requests.Load(); got != 0 {
					t.Fatalf("opened released the report but made %d GitHub requests; want none", got)
				}
				return
			}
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
			if got, _, _ := read(); got != 0 || requests.Load() != 2 || recovered.Load() != 1 || removed.RowsAffected() != 1 {
				t.Fatalf("after recovery: queued read=%d, requests=%d, successful reads=%d, original live enqueue=%d; want 0, 2, 1, 1",
					got, requests.Load(), recovered.Load(), removed.RowsAffected())
			}
		})
	}
}

func TestTheUnnumberedStartupReadWaitsWhenAReportArrivesAfterInventory(t *testing.T) {
	t.Parallel()
	const issue, task = "CAPTURE-1", "default"
	const commit = "2222222222222222222222222222222222222222"
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "")
	github := newIssueReadStandIn(t, captureHeadUpdated.Add(time.Second))
	w := readRuntime(pool, github.URL, quietLogger())
	reads, err := w.issuesInWorkflow(ctx)
	if err != nil || len(reads) != 1 || reads[0].issue != issue || reads[0].task != task || reads[0].held || reads[0].pull.number != 0 {
		t.Fatalf("startup inventoried %+v, %v; want one unnumbered, unheld task", reads, err)
	}
	result, err := complete(t, ctx, pool, "held-after-inventory", intake.HandoffComplete{
		Issue: issue, Task: task, Generation: 1, Role: claim.RoleImplementer, Claim: captureClaim(t, issue, claim.RoleImplementer),
		Commit: commit, Summary: "implemented", HandoffRecord: "implement-after-inventory", HandoffVersion: 1, RequireRecordedHead: true,
		Received: time.Now().UTC(),
	}, w.handlers...)
	if err != nil || result.Refusal != nil || result.Duplicate || !result.HeldPullRequestReadQueued {
		t.Fatalf("complete after inventory = %+v, %v; want the report accepted and held", result, err)
	}
	if _, err := w.readStartRead(ctx, reads[0]); err != nil {
		t.Fatalf("run the startup read from the stale inventory: %v; want no GitHub read", err)
	}
	if got := github.counts(); len(got) != 0 {
		t.Fatalf("startup sent %v before opened; want no GitHub requests", got)
	}
	if count := outboxRowsOfKind(t, pool, issue, heldReadTestKind); count != 1 {
		t.Fatalf("startup left %d queued reads; want the original held read", count)
	}
}

func TestAnInFlightStartupBranchReadCannotOpenForAHeldReport(t *testing.T) {
	testInFlightStartupListLeavesTheHeldReportAlone(t, true)
}

func TestAnInFlightEmptyStartupListCannotTellTheArchitectOfAHeldReport(t *testing.T) {
	testInFlightStartupListLeavesTheHeldReportAlone(t, false)
}

func testInFlightStartupListLeavesTheHeldReportAlone(t *testing.T, open bool) {
	t.Helper()
	t.Parallel()
	const issue, task = "CAPTURE-1", "default"
	const commit = "2222222222222222222222222222222222222222"
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "")
	answer := currentAnswer
	answer.head = commit
	updated := captureHeadUpdated.Add(time.Second)
	body := answer.json(86, issue, updated)
	list := "[]"
	if open {
		list = "[" + body + "]"
	}
	listed, releaseList := make(chan struct{}, 1), make(chan struct{})
	var detailReads atomic.Int32
	github := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/acme/widgets/pulls":
			if r.Method != http.MethodGet || r.URL.Query().Get("head") != "acme:legion/"+issue {
				githubtest.Unexpected(t, w, r)
				return
			}
			listed <- struct{}{}
			select {
			case <-releaseList:
				fmt.Fprint(w, list)
			case <-r.Context().Done():
			}
		case "/repos/acme/widgets/pulls/86":
			detailReads.Add(1)
			fmt.Fprint(w, body)
		default:
			githubtest.Unexpected(t, w, r)
		}
	}})
	w := readRuntime(pool, github.URL, quietLogger())
	reads, err := w.issuesInWorkflow(ctx)
	if err != nil || len(reads) != 1 || reads[0].task != task || reads[0].held || reads[0].pull.number != 0 {
		t.Fatalf("startup inventoried %+v, %v; want one unnumbered, unheld task", reads, err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := w.readStartRead(ctx, reads[0])
		done <- err
	}()
	testwait.Receive(t, "the startup branch request before handoff", listed)
	result, err := complete(t, ctx, pool, "held-during-branch-list", intake.HandoffComplete{
		Issue: issue, Task: task, Generation: 1, Role: claim.RoleImplementer, Claim: captureClaim(t, issue, claim.RoleImplementer),
		Commit: commit, Summary: "implemented", HandoffRecord: "implement-during-branch-list", HandoffVersion: 1,
		RequireRecordedHead: true, Received: time.Now().UTC(),
	}, w.handlers...)
	if err != nil || result.Refusal != nil || result.Duplicate || !result.HeldPullRequestReadQueued {
		t.Fatalf("complete while the branch request is in flight = %+v, %v; want an accepted, held report", result, err)
	}
	close(releaseList)
	if err := testwait.Receive(t, "the held startup branch answer", done); err != nil {
		t.Fatalf("startup branch read = %v; want it to leave the held report alone", err)
	}
	if at, pr := capturePhase(t, pool); at != phase.Implementing || pr != nil || detailReads.Load() != 0 {
		t.Fatalf("the branch answer left phase %s, PR %+v and %d detail reads; want implementing, no PR and no detail read",
			at, pr, detailReads.Load())
	}
	if reasons := noticeReasons(t, pool, "pull-request-missing"); len(reasons) != 0 {
		t.Fatalf("the branch answer told the architect %d times, want no legacy notice after the report became held: %q", len(reasons), reasons)
	}
	if count := outboxRowsOfKind(t, pool, issue, record.OutboxKindRoleMessage); count != 1 {
		t.Fatalf("the held report queued %d worker notices, want one", count)
	}
	applyFact(t, pool, "github", "actual-open-after-branch-list", intake.PullRequestOpened{
		Repo: "acme/widgets", Number: 86, Branch: "legion/" + issue, Base: "main", HeadSHA: commit, UpdatedAt: updated,
	}, w.handlers...)
	if at, pr := capturePhase(t, pool); at != phase.Testing || pr == nil || pr.Number != 86 || pr.HeadSHA != commit {
		t.Fatalf("the actual opened event left phase %s and PR %+v; want testing on #86 at %s", at, pr, commit)
	}
}

func TestALegacyEmptyStartupListStillTellsTheArchitectForANonOwnMerge(t *testing.T) {
	t.Parallel()
	const issue, task = "CAPTURE-1", "default"
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "handoff")
	if err := store.Transact(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutPullRequest(ctx, tx, record.PullRequest{
			Issue: issue, Task: task, Repo: "acme/widgets", Number: 86,
			Branch: "legion/" + issue, Base: "legion/CAPTURE-2", HeadSHA: "handoff",
			State: record.PullRequestMerged, MergedIntoIssueBase: true,
		})
	}); err != nil {
		t.Fatal(err)
	}
	server, listed := listingStandIn(t)
	w := readRuntime(pool, server.URL, quietLogger())
	if held, err := w.startReadIsHeld(t.Context(), startRead{issue: issue, task: task}); err != nil || held {
		t.Fatalf("the task holds a report eligible for a durable read: %t, %v; want the legacy path", held, err)
	}
	if _, err := w.readStartRead(t.Context(), startRead{issue: issue, task: task}); err != nil {
		t.Fatal(err)
	}
	if branches := listed(); len(branches) != 1 || branches[0] != "acme:legion/"+issue {
		t.Fatalf("startup listed %v; want the legacy branch list once", branches)
	}
	if reasons := noticeReasons(t, pool, "pull-request-missing"); len(reasons) != 1 || !strings.Contains(reasons[0], "GitHub shows no open pull request") {
		t.Fatalf("the empty legacy answer told the architect %q; want the existing missing-pull-request notice", reasons)
	}
}

func TestAQueuedHeldReportNoticeKeepsOnlyItsLiveClaimPod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, otherClaim string
		waitForClaim     bool
		mark             bool
	}{
		{name: "reporting claim's notice", waitForClaim: true},
		{name: "ordinary role message", mark: true},
		{name: "notice for a claim that has no pod here", otherClaim: "another-claim", waitForClaim: true, mark: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			rig := newIdleRig(t)
			issue := rig.issue.Key
			rig.rt.ScriptIssuePod(issue, releasedPodUID)
			to := string(rig.token)
			if tc.otherClaim != "" {
				to = tc.otherClaim
			}
			enqueueOutbox(t, rig.pool, rig.issues, mustOutboxRow(t, issue,
				record.RoleMessage{Role: to, Body: "Your report waits for its pull request."}, time.Now()))
			if tc.waitForClaim {
				// The old release can store the marked row without knowing what the mark means.
				tag, err := rig.pool.Exec(ctx, `update outbox set payload = jsonb_set(payload, '{waitForClaim}', 'true')
					where issue = $1 and kind = $2`, issue, record.OutboxKindRoleMessage)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("mark one held report notice: %v, %v", tag, err)
				}
			}
			rig.w.releaseIdlePod(ctx, issue)
			if marked := rig.marked(t); marked != tc.mark {
				t.Fatalf("release marked = %t, want %t with %s pending", marked, tc.mark, tc.name)
			}
			if tc.mark {
				return
			}
			rig.runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneBoard }
			if err := rig.runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			published := rig.runner.notices.(*outboxPublisher).publishes()
			if len(published) != 1 || published[0].topic != notify.RoleTopicPrefix+to ||
				outboxRowsOfKind(t, rig.pool, issue, record.OutboxKindRoleMessage) != 0 {
				t.Fatalf("the Board lane sent %+v; want one delivered notice to %s with no row left", published, to)
			}
			rig.w.releaseIdlePod(ctx, issue)
			if !rig.marked(t) {
				t.Fatal("the delivered notice still holds the pod")
			}
			rig.runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneLifecycle }
			rig.drain(t)
			if got := rig.machine.Claim(); !got.Released() || len(rig.records(t).Releases) != 1 || rig.marked(t) {
				t.Fatalf("after delivery, claim %s by %s and marked %t; want a completed, recorded idle release",
					got.State, got.SuspendedBy, rig.marked(t))
			}
		})
	}
}

func TestTheReadAfterAHandoffWithoutANumberWaitsForOpened(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedUnrecorded(t, pool, "handoff")
	seedSecondIssue(t, pool)
	github := newIssueReadStandIn(t, captureHeadUpdated.Add(time.Second))
	w := readRuntime(pool, github.URL, quietLogger())
	w.handedOff = newWakeSetBy(compareTaskReads)
	// Both reads are in the same wake. The numbered issue sorts after the unnumbered one,
	// so observing its updated head proves the worker has already handled the first issue.
	w.handoffCompleted("CAPTURE-1", "default")
	w.handoffCompleted("CAPTURE-2", "")
	ctx, cancel := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		w.readHandedOff(ctx)
		close(stopped)
	}()
	defer func() {
		cancel()
		testwait.Receive(t, "the handed-off reader to stop", stopped)
	}()
	testwait.Eventually(t, "the following numbered read to apply its head", func() bool {
		pr, err := w.pullRequestRow(ctx, pullReadOf("acme/widgets", 87))
		return err == nil && pr != nil && pr.HeadSHA == "pushed"
	})
	if reads := github.counts(); len(reads) != 1 || reads["/repos/acme/widgets/pulls/87"] != 1 {
		t.Fatalf("handoff reader sent %v; want only one numbered read of #87", reads)
	}
	if at, pr := capturePhase(t, pool); at != phase.Implementing || pr != nil {
		t.Fatalf("handoff reader left the unnumbered issue at %s with %+v; want implementing without a pull request", at, pr)
	}
}

func TestAHeldPullRequestReadCanStartTheTesterAfterIdleRelease(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	rig := newIdleRig(t)
	issue := rig.issue.Key
	const head = "2222222222222222222222222222222222222222"
	if _, err := rig.pool.Exec(ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now())`, issue); err != nil {
		t.Fatalf("seed the issue's admission slot: %v", err)
	}
	if err := store.Transact(ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.issues.PutPullRequest(ctx, tx, record.PullRequest{
			Issue: issue, Repo: rig.issue.GitHubRepo, Number: 86, Branch: claim.IssueBranch(issue), Base: "main",
			State: record.PullRequestOpen, HeadSHA: "code", HeadUpdatedAt: captureHeadUpdated,
		})
	}); err != nil {
		t.Fatal(err)
	}

	answer := currentAnswer
	answer.head = head
	body := answer.json(86, issue, captureHeadUpdated.Add(time.Second))
	var available atomic.Bool
	var failed, recovered atomic.Int32
	github := githubtest.Serve(t, githubtest.Spec{Token: "outbox-token", Handle: func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/repos/acme/widgets/pulls/86" || r.URL.RawQuery != "" {
			githubtest.Unexpected(t, w, r)
			return
		}
		if !available.Load() {
			failed.Add(1)
			http.Error(w, `{"message":"Bad Gateway"}`, http.StatusBadGateway)
			return
		}
		recovered.Add(1)
		fmt.Fprint(w, body)
	}})
	w := rig.w
	w.githubAPI, w.tokens, w.etags = github.URL, outboxTokens{}, githubrest.NewETags(etagBytes)
	w.engine = workflow.New(w.records, workflow.Config{Project: w.projectID, Repositories: testRepositories}, w.log, w.workflowCore)
	w.handlers = []intake.Handler{w.engine}
	result, err := complete(t, ctx, rig.pool, "held-before-release", intake.HandoffComplete{
		Issue: issue, Task: "default", Generation: rig.issue.Generation, Role: claim.RoleImplementer, Claim: rig.token,
		Commit: head, Summary: "implemented", HandoffRecord: "implement-before-release", HandoffVersion: 1, RequireRecordedHead: true,
		Received: time.Now().UTC(),
	}, w.handlers...)
	if err != nil || result.Refusal != nil || result.Duplicate {
		t.Fatalf("complete before release = %+v, %v; want the report accepted and held", result, err)
	}

	runner := w.newOutbox(nil, rig.sup, rig.st, nil, false)
	runner.engine = w.engine
	now := time.Now().UTC()
	runner.now = func() time.Time { return now }
	rows, err := runner.listDue(ctx, issue, []record.OutboxKind{heldReadTestKind}, now)
	if err != nil || len(rows) != 1 {
		t.Fatalf("the held report queued %d due reads, %v; want one", len(rows), err)
	}
	read := rows[0]
	// First establish a real backoff under either lane assignment. Recovery below runs Documents.
	if err := runner.runRow(ctx, read); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var retryAt time.Time
	if err := rig.pool.QueryRow(ctx, `select attempts, next_at from outbox where id = $1`, read.ID).Scan(&attempts, &retryAt); err != nil {
		t.Fatalf("read the held report's retry: %v", err)
	}
	if attempts != 1 || !retryAt.After(now) || failed.Load() != 1 {
		t.Fatalf("failed read left attempts=%d due=%s failed calls=%d; want one failure and a future retry", attempts, retryAt, failed.Load())
	}

	rig.rt.ScriptIssuePod(issue, releasedPodUID)
	// The release runtime reports that it took the old pod; reflect that in its pod lookup.
	rig.runner.podEnded = func(_ context.Context, issues []string) {
		for _, key := range issues {
			rig.rt.ScriptIssuePod(key, "")
		}
	}
	// A report at a different head also queues a notice. The notice, not the backed-off
	// document read, must keep the pod until the notice is delivered.
	if got := outboxRowsOfKind(t, rig.pool, issue, record.OutboxKindNotice); got != 1 {
		t.Fatalf("notices queued for the held report = %d, want one", got)
	}
	w.releaseIdlePod(ctx, issue)
	if rig.marked(t) {
		t.Fatal("the idle release was marked while the report's notice was still queued")
	}
	rig.runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneBoard }
	if err := rig.runner.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := outboxRowsOfKind(t, rig.pool, issue, record.OutboxKindNotice); got != 0 {
		t.Fatalf("the notice lane left %d notices, want none before testing the backed-off read alone", got)
	}

	rig.runner.runs = func(lane record.OutboxLane) bool { return lane == record.LaneLifecycle }
	w.releaseIdlePod(ctx, issue)
	rig.drain(t)
	_, teardowns := rig.rt.reads()
	releases, marked := len(rig.records(t).Releases), rig.marked(t)
	if got := rig.machine.Claim(); !got.Released() || teardowns != 1 || releases != 1 || marked {
		t.Fatalf("with the read backed off, claim=%s by %s, teardowns=%d, releases=%d, marked=%t; want a completed, recorded idle release",
			got.State, got.SuspendedBy, teardowns, releases, marked)
	}
	if pod, known := rig.rt.IssuePod(issue); !known || pod != "" {
		t.Fatalf("pod after release = %q (known=%t); want no pod", pod, known)
	}

	testerStart := func() (count int, id int64, task string) {
		t.Helper()
		if err := rig.pool.QueryRow(ctx, `select count(*), coalesce(max(id), 0), coalesce(max(payload->>'task'), '')
			from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'
				and payload->>'role' = 'tester' and payload->>'phase' = 'testing'`, issue).Scan(&count, &id, &task); err != nil {
			t.Fatalf("read the queued tester start: %v", err)
		}
		return count, id, task
	}
	run := func(lane record.OutboxLane) {
		t.Helper()
		runner.runs = func(candidate record.OutboxLane) bool { return lane == candidate }
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if count, _, _ := testerStart(); count != 0 {
		t.Fatalf("before GitHub recovered, queued %d tester starts; want none", count)
	}
	available.Store(true)
	now = retryAt
	run(record.LaneDocuments)
	count, startID, task := testerStart()
	if count != 1 || !strings.Contains(task, "Handoff commit: "+head+".") || recovered.Load() != 1 {
		t.Fatalf("Documents recovery queued %d tester starts with task %q and %d successful numbered reads; want one start at %s after one read",
			count, task, recovered.Load(), head)
	}
	if got := outboxRowsOfKind(t, rig.pool, issue, heldReadTestKind); got != 0 {
		t.Fatalf("after recovery, %d held reads remain; want none", got)
	}

	const nextPod = "pod-for-the-tester"
	tester := mustClaimToken(t, issue, claim.RoleTester)
	rig.rt.InPod = true
	rig.rt.ScriptSpawn(fake.SpawnResult{Locator: *podUpdateLocator(tester, issue, nextPod)})
	now = time.Now().UTC().Add(time.Minute)
	run(record.LaneLifecycle)
	machine, found := rig.sup.Machine(tester)
	if !found {
		t.Fatal("the recovered start did not create the tester's claim")
	}
	got := machine.Claim()
	if got.State != supervise.StateLaunching || got.LastStartRow != startID || got.Pending == nil ||
		got.Pending.Phase != phase.Testing || got.Pending.Task != task ||
		got.Locator == nil || got.Locator.Sandbox == nil || got.Locator.Sandbox.PodUID != nextPod {
		t.Fatalf("tester after start row %d = %+v; want it launching in %s with the queued testing task", startID, got, nextPod)
	}
	if count, _, _ := testerStart(); count != 0 {
		t.Fatalf("after the tester launched, %d tester starts remain; want none", count)
	}

	// Replay the original payload through PostgreSQL and Documents after its first row settled.
	payload, err := record.DecodeOutboxPayload(read)
	if err != nil {
		t.Fatal(err)
	}
	enqueueOutbox(t, rig.pool, w.records, mustOutboxRow(t, issue, payload, now))
	run(record.LaneDocuments)
	if count, _, _ := testerStart(); count != 0 {
		t.Fatalf("replaying the held read queued %d more tester starts; want none", count)
	}
	if failed.Load() != 1 || recovered.Load() != 1 {
		t.Fatalf("replaying the held read made GitHub calls: %d failures, %d successes; want the original 1 and 1", failed.Load(), recovered.Load())
	}
	run(record.LaneLifecycle)
	spawns := 0
	for _, call := range rig.rt.CallsOf("Spawn") {
		if call.Spec.Claim == tester {
			spawns++
		}
	}
	remaining := outboxRowsOfKind(t, rig.pool, issue, heldReadTestKind)
	if got := machine.Claim(); spawns != 1 || got.LastStartRow != startID || remaining != 0 {
		t.Fatalf("after replay, tester spawns=%d last start=%d held reads=%d; want one spawn from row %d and no held read",
			spawns, got.LastStartRow, remaining, startID)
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
