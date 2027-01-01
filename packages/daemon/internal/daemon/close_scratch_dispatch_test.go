package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type closeAsks struct {
	ask     func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error)
	answers []string
}

func (c *closeAsks) request(ctx context.Context, issue string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
	answer, err := c.ask(ctx, issue, request)
	var refusal *dispatch.Error
	switch {
	case errors.As(err, &refusal):
		c.answers = append(c.answers, refusal.Code)
	case err != nil:
		c.answers = append(c.answers, err.Error())
	default:
		c.answers = append(c.answers, answer.Outcome)
	}
	return answer, err
}

func scratchCloses(t *testing.T, baseURL string) *closeAsks {
	t.Helper()
	cfg := config.Config{Project: "LEGION", DispatchURL: baseURL, DispatchTokenBroker: true}
	environ := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(t.Context(), cfg, func(name string) string {
		value, _ := envValue(environ, name)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("authenticate the daemon to scratch Dispatch: %v", err)
	}
	return &closeAsks{ask: daemonDispatchClient(cfg, transport, "").RequestClose}
}

func TestSettledCloseRefusalReachesTheArchitectSession(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const project, repository = "LEGION", "acme/widgets"
	const pending = "CLOSE_CHECK_PENDING"

	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, board.base, "legion")
	setDispatchStatus(t, board.base, issue, "in_progress")
	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: issue})
	fixture := &personHandoverRig{t: t, baseURL: board.base}
	checkBlock := func(id string) string {
		return ":::check{#" + id + " when=\"after_merge\"}\nVerify " + id + " on the protected merge.\n:::\n"
	}
	const firstCheck = "merge-smoke"
	verification := fixture.uploadDocument(issue, "verification.md", checkBlock(firstCheck))
	fixture.approve(verification)
	addCheck := func(id string) {
		t.Helper()
		fixture.editDocument(verification, map[string]string{"op": "insert", "after": "end", "markdown": checkBlock(id)})
		fixture.approve(verification)
	}

	token := mustClaimToken(t, issue, claim.RoleArchitect)
	live := newRealServiceRigFor(t, project, nil, string(token))
	session, epoch := live.claims(t, string(token))
	conn := live.daemon(t, tokenAccount, true)
	service, err := notify.NewRoleService(project, func() *nats.Conn { return conn })
	if err != nil {
		t.Fatal(err)
	}
	publisher := notify.BySide(service, notify.New(live.listener.url, live.listener.bearer))
	if holder, err := publisher.RoleHolder(ctx, string(token)); err != nil || holder.Session != session || holder.State != notify.StateLive || holder.Epoch != epoch {
		t.Fatalf("the architect's live role holder = %+v, %v, want %s with epoch %d", holder, err, session, epoch)
	}

	st := openOutboxStore(t, isolatedOutboxPool(t))
	pool, records := st.Pool(), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{
		Key: issue, Project: project, Tree: issue, Title: issue, Repo: repository, GitHubRepo: repository, DefaultBranch: "main",
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Phase: phase.Implementing, Rank: "U",
	})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, issue, supervise.StateWorking, session)
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	closes := scratchCloses(t, board.base)
	runner := &outbox{
		pool: pool, records: records, project: "legion", dispatchProject: project, supervisor: sup, notices: publisher,
		log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	work := &workflowRuntime{
		pool: pool, bootStore: st, records: records, dispatch: client, projectID: "legion", dispatchProject: project,
		log: quietLogger(), requestClose: closes.request,
	}
	work.outboxWake.Store(runner)
	held := native.HeldRole{Role: string(token), Project: project, HolderEpoch: epoch}
	var after uint64

	receive := func(t *testing.T, label string) []record.Notice {
		t.Helper()
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("deliver %s: %v", label, err)
		}
		barrier := "after " + label
		if sent, err := publisher.Publish(ctx, notify.RoleTopicPrefix+string(token), barrier, nil, "close-notice-"+label); err != nil || sent.Holder != session {
			t.Fatalf("send barrier to %s after %s: %+v, %v", session, label, sent, err)
		}
		request, err := native.EncodeRoleCatchupRequest(native.RoleCatchupRequest{HeldRole: held, After: after})
		if err != nil {
			t.Fatal(err)
		}
		page, err := native.DecodeRoleCatchupAnswer(live.calls(t, session, native.RoleCallVerbCatchup, request))
		if err != nil || page.Result != native.RoleCatchupResultPage || page.More || page.GapAt != 0 {
			t.Fatalf("read %s's role mailbox after %s: %+v, %v", session, label, page, err)
		}
		var notices []record.Notice
		for i, copy := range page.Copies {
			var envelope idleRigEnvelope
			if err := json.Unmarshal([]byte(copy.Body), &envelope); err != nil {
				t.Fatalf("decode a message to %s: %v", session, err)
			}
			if envelope.PayloadSummary == barrier {
				if i != len(page.Copies)-1 {
					t.Fatalf("session %s received messages after the barrier for %s: %+v", session, label, page.Copies[i+1:])
				}
				after = page.Next
				return notices
			}
			var notice record.Notice
			if err := json.Unmarshal([]byte(envelope.Payload), &notice); err != nil || notice.Kind != "close-refused" {
				t.Fatalf("session %s received payload %s, want a close-refused notice: %v", session, envelope.Payload, err)
			}
			notices = append(notices, notice)
		}
		t.Fatalf("session %s did not receive the barrier after %s: %+v", session, label, page)
		return nil
	}

	var revision int64
	var checks []dispatch.WorkflowCheck
	for _, tc := range []struct {
		name, check, snapshotState string
		add, edit, wantsNotice     bool
	}{
		{name: "first-close", check: firstCheck, snapshotState: "unknown", wantsNotice: true},
		{name: "repeat-cause", check: firstCheck, snapshotState: "unknown", edit: true},
		{name: "changed-cause", check: "merge-api", snapshotState: "unknown", add: true, wantsNotice: true},
		{name: "snapshot-passed", check: "merge-storage", snapshotState: "yes", add: true, wantsNotice: true},
		{name: "snapshot-absent", check: "merge-metrics", add: true, wantsNotice: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.add {
				addCheck(tc.check)
			}
			if tc.edit {
				fixture.comment(issue, "An unrelated comment changes the issue revision.")
			}
			before, err := client.ReadCloseState(ctx, issue)
			if err != nil || before.State != "open" || before.Revision <= revision {
				t.Fatalf("before %s: Dispatch close state %+v, %v, want open at a revision after %d", tc.name, before, err, revision)
			}
			revision = before.Revision
			snapshot := settledTaskSnapshot(project, issue)
			snapshot.Revision = revision
			if tc.snapshotState != "" {
				if tc.wantsNotice {
					checks = append(checks, dispatch.WorkflowCheck{ID: tc.check})
				}
				for i := range checks {
					checks[i].State = tc.snapshotState
				}
				snapshot.Checks = []dispatch.WorkflowCheckSet{{Repository: repository, Current: true, Checks: checks}}
			}
			beforeRequests := len(closes.answers)
			if err := work.applyTaskSnapshot(ctx, snapshot, client, nil); err != nil {
				t.Fatalf("reconcile the settled task snapshot: %v", err)
			}
			if got := closes.answers[beforeRequests:]; !slices.Equal(got, []string{pending}) {
				t.Fatalf("Dispatch close answers = %q, want one %s", got, pending)
			}
			after, err := client.ReadCloseState(ctx, issue)
			if err != nil || after.State != "open" {
				t.Fatalf("after %s: Dispatch close state %+v, %v, want open", tc.name, after, err)
			}
			notices := receive(t, tc.name)
			if !tc.wantsNotice {
				if len(notices) != 0 {
					t.Fatalf("session %s received %d repeat notices, want zero: %+v", session, len(notices), notices)
				}
				return
			}
			if len(notices) != 1 {
				t.Fatalf("session %s received %d close-refused notices, want one: %+v", session, len(notices), notices)
			}
			notice := notices[0]
			if notice.Role != claim.RoleArchitect || !strings.Contains(notice.Reason, pending) || !strings.Contains(notice.Reason, tc.check) {
				t.Fatalf("session %s received %+v, want the architect's refusal naming %s", session, notice, tc.check)
			}
			if !strings.Contains(notice.Reason, "run the check and record its result yourself") ||
				!strings.Contains(notice.Reason, "add a task with role design that waits for delivery, runs the check and records its result") {
				t.Errorf("session %s received %q, want both remedies: the architect runs and records the check or assigns a design task to do both", session, notice.Reason)
			}
		})
	}
}

func TestTheDaemonsCloseRequestIsAskedAgainOnScratchDispatchAfterAnEventOvertakesItsRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		shown string
		close func(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, issue, baseURL string)
	}{
		{name: "an architect's close_root", shown: "in_progress", close: architectClosesTheRoot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseURL, token := startScratchDispatch(t)
			issue := createScratchDispatchIssue(t, baseURL)
			setDispatchStatus(t, baseURL, issue, "in_progress")
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			tc.close(t, pool, records, engine, issue, baseURL)

			direct := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
			client := &interleaving{Client: direct, act: func() {
				dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "any news?"}, nil)
			}}
			closes := scratchCloses(t, baseURL)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, issue, supervise.StateWorking, "ses_architect")
			runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, requestClose: closes.request, closeState: direct.ReadCloseState, supervisor: sup,
				handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the close request: %v", err)
			}

			if !client.done {
				t.Fatal("the comment was never made, so nothing overtook the row's read")
			}
			if want := []string{dispatch.CloseRevisionStale, "CLOSE_DELIVERY_MISSING"}; !slices.Equal(closes.answers, want) {
				t.Fatalf("Dispatch answered the close requests %q, want %q: the stale revision asked again at the new one, then Dispatch's own basis judged", closes.answers, want)
			}
			if got := dispatchStatusOf(t, baseURL, token, issue); got != tc.shown {
				t.Fatalf("Dispatch shows %s at %q, want %s: the daemon writes no status, and Dispatch refused the close", issue, got, tc.shown)
			}
			if rows := statusRowsOf(t, pool, issue); rows != 0 {
				t.Fatalf("status rows after the refused close = %d, want the close finished", rows)
			}
			var told int
			if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'kind' = 'close-refused'`,
				issue, string(record.OutboxKindNotice)).Scan(&told); err != nil || told != 1 {
				t.Fatalf("close-refused notices queued after the refused close = %d, %v; want the architect's one", told, err)
			}
		})
	}
}

// A close the architect's close_root queued in generation 1 is stale once a person has reopened the
// issue into generation 2: the retry asks Dispatch nothing, the person's in_progress stands, and no
// status row is left. A close the current generation asks still reaches Dispatch, and the daemon
// takes Dispatch's close of it from the issue's event.
func TestAReopenedIssueKeepsTheStatusThePersonGaveItAndTheCloseAsksNothing(t *testing.T) {
	t.Parallel()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	baseURL, token := board.base, board.token
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	architectClosesTheRoot(t, pool, records, engine, issue, baseURL)

	reopenTheIssue(t, pool, records, issue)
	setDispatchStatus(t, baseURL, issue, "in_progress")

	client := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	closes := scratchCloses(t, baseURL)
	runner := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client,
		requestClose: closes.request, closeState: client.ReadCloseState, handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close of the reopened issue: %v", err)
	}

	if len(closes.answers) != 0 {
		t.Fatalf("the close of the run before the reopen asked Dispatch %d times (%q), want none", len(closes.answers), closes.answers)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want the in_progress the reopen left", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the reopen = %d, want the stale close finished having asked nothing", rows)
	}

	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: issue})
	applied := recordOf(t, pool, records, issue).LastDispatchSeq
	architectClosesTheCurrentRoot(t, pool, engine, issue)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close of the current generation: %v", err)
	}
	if want := []string{closedOutcome}; !slices.Equal(closes.answers, want) {
		t.Fatalf("Dispatch answered the current generation's close %q, want %q", closes.answers, want)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != record.DoneStatus {
		t.Fatalf("Dispatch shows %s at %q after the current close, want done", issue, got)
	}
	for _, event := range loggedEventsAfter(t, client, issue, applied) {
		if event.fact == nil {
			continue
		}
		id := fmt.Sprintf("%s-%d", issue, event.seq)
		if result, err := intake.ApplyFact(context.Background(), pool, "dispatch", id, event.fact, engine); err != nil || result.Refusal != nil {
			t.Fatalf("apply %s (%T): refusal %v, error %v", id, event.fact, result.Refusal, err)
		}
	}
	if closed := recordOf(t, pool, records, issue); closed.Status != record.DoneStatus || closed.Generation != 2 {
		t.Fatalf("after Dispatch's close event %s stands at status %s in generation %d, want done in generation 2", issue, closed.Status, closed.Generation)
	}
}

type unavailableCloseHistory struct{ *dispatch.HTTPClient }

func (unavailableCloseHistory) EventsPage(context.Context, string, int64) (dispatch.EventPage, error) {
	return dispatch.EventPage{}, errors.New("issue event ranges are unavailable")
}

func (unavailableCloseHistory) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, errors.New("issue event ranges are unavailable")
}

func TestScratchDispatchMissedRootCloseAndReadmission(t *testing.T) {
	t.Parallel()
	testScratchDispatchRootReadmission(t, false, true)
}

func TestScratchDispatchMissedRootCloseAndControllerReadmission(t *testing.T) {
	t.Parallel()
	testScratchDispatchRootReadmission(t, true, true)
}

func TestScratchDispatchDeliveredControllerTodoAfterVerifiedClose(t *testing.T) {
	t.Parallel()
	testScratchDispatchRootReadmission(t, true, false)
}

func testScratchDispatchRootReadmission(t *testing.T, controller, missed bool) {
	t.Helper()
	const project = "LEGION"
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, board.base, "legion")
	setDispatchStatus(t, board.base, issue, "in_progress")
	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: issue})
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	before, err := client.WorkflowSnapshot(ctx, issue)
	if err != nil {
		t.Fatal(err)
	}
	pool, records := isolatedOutboxPool(t), record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	putOutboxIssue(t, pool, records, record.Issue{
		Key: issue, Tree: issue, Project: project, Title: issue, HandedOver: true, Status: before.Status, DispatchStatus: before.Status,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Phase: phase.Verifying, Generation: 1, LastDispatchSeq: before.Revision, Rank: "U",
	})
	holdSlot(t, pool, issue)
	openTree(t, pool, project, issue)
	var events dispatch.Client = client
	if missed {
		events = unavailableCloseHistory{client}
	}
	w := &workflowRuntime{pool: pool, records: records, engine: engine, dispatch: events,
		dispatchProject: project, projectID: "legion", log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	w.taskIssues = queue
	w.admission = admit.New(records, engine, 1, project, w.log)
	queue.lifecycleHandlers = admit.Handlers(records, project, engine, w.admission)
	closed, err := client.RequestClose(ctx, issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: before.Revision})
	if err != nil || closed.Outcome != closedOutcome {
		t.Fatalf("Dispatch close = %+v, %v", closed, err)
	}
	deliver := func(revision int64) {
		t.Helper()
		for _, event := range scratchEventsOf(t, board.base, issue) {
			if event.Seq == revision {
				if err := queue.reconcile(ctx, intake.IssueHint{Issue: issue, Event: event.ID, Revision: event.Seq,
					Kind: event.Type, Lifecycle: true}); err != nil {
					t.Fatalf("deliver %s at %d: %v", event.Type, revision, err)
				}
				return
			}
		}
		t.Fatalf("Dispatch has no event at revision %d", revision)
	}
	if !missed {
		deliver(closed.Revision)
	}
	setDispatchStatus(t, board.base, issue, "todo")
	if controller {
		db, err := pgx.Connect(ctx, board.database)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close(context.Background()) })
		var move int64
		if err := db.QueryRow(ctx, `update events
			set actor = '{"kind":"session","id":"controller"}', payload = payload || '{"status_role":"controller"}'
			where issue_key = $1 and seq = $2 and type = 'issue.updated' returning seq`, issue, closed.Revision+1).Scan(&move); err != nil {
			t.Fatalf("attribute the direct Todo to the controller: %v", err)
		}
	}
	after, err := client.WorkflowSnapshot(ctx, issue)
	if err != nil || !after.Open || after.Status != "todo" || after.Revision <= closed.Revision {
		t.Fatalf("Dispatch after Todo = %+v, %v", after, err)
	}
	if missed {
		for range 2 {
			if err := queue.reconcile(ctx, intake.IssueHint{Issue: issue, Revision: after.Revision, Reload: true}); err != nil {
				t.Fatalf("reconcile missed close and Todo with event ranges unavailable: %v", err)
			}
		}
	} else {
		deliver(after.Revision)
	}
	want := recordOf(t, pool, records, issue)
	if want.Generation != 2 || want.ReadmittedSeq != after.Revision || want.ClosedOnChecksAt == nil {
		t.Fatalf("verified close and Todo left generation %d, readmission %d, verified close %v", want.Generation, want.ReadmittedSeq, want.ClosedOnChecksAt)
	}
	if !missed {
		return
	}
	if held, err := w.reopenedRootCloseWaits(ctx, after); err != nil || held == controller {
		t.Fatalf("automatic close hold after readmission with event ranges unavailable: %t, want %t, error %v", held, !controller, err)
	}
	start := supervise.Claim{Token: mustClaimToken(t, issue, claim.RoleArchitect), Project: "legion", Tree: issue, Issue: issue,
		Role: claim.RoleArchitect, Generation: 2, ServingGeneration: 1, State: supervise.StateLaunching}
	stored, err := client.IssueRow(ctx, issue)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.SetStatusAt(ctx, stored, "in_progress"); err != nil {
		t.Fatalf("promote the issue as the daemon after readmission: %v", err)
	}
	if err := w.checkArchitectProcessStart(ctx, start); err != nil {
		t.Fatalf("start the readmitted architect after promotion with event ranges unavailable: %v", err)
	}
	for _, e := range scratchEventsOf(t, board.base, issue) {
		if e.Seq < closed.Revision || e.Type != "issue.closed" && e.Type != "issue.updated" {
			continue
		}
		if err := queue.reconcile(ctx, intake.IssueHint{Issue: issue, Event: e.ID, Revision: e.Seq, Kind: e.Type, Lifecycle: true}); err != nil {
			t.Fatalf("late %s at %d: %v", e.Type, e.Seq, err)
		}
	}
	if got := recordOf(t, pool, records, issue); got.Generation != want.Generation || got.ReadmittedSeq != want.ReadmittedSeq || got.Status != want.Status {
		t.Fatalf("late notices changed generation, readmission or status: before %+v, after %+v", want, got)
	}
}

func TestScratchDispatchMissedBoundChildCloseAndReadmission(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"person", "controller", "worker", "park", "reparent", "fresh Todo after reparent", "second close"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newBacklogReopenRigOf(t, true)
			before, _ := r.read()
			parent := before.Parent.Issue
			w := r.w
			w.dispatch = unavailableCloseHistory{r.client}
			w.engine = workflow.New(w.records, workflow.Config{Project: before.Project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			r.queue.lifecycleHandlers = []intake.Handler{w.engine}
			putOutboxIssue(t, w.pool, w.records, record.Issue{
				Key: parent, Tree: parent, Project: before.Project, Title: parent, HandedOver: true, Status: "in_progress", DispatchStatus: "in_progress",
				Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Phase: phase.Implementing, Generation: 1, Rank: "U",
			})
			openTree(t, w.pool, before.Project, parent)
			if _, err := w.pool.Exec(r.ctx, `update issues set parent = $1, tree = $1,
				last_dispatch_seq = $3, dispatch_status = 'in_progress', repo = 'acme/widgets', github_repo = 'acme/widgets', default_branch = 'main'
				where key = $2`, parent, r.issue, before.Revision); err != nil {
				t.Fatal(err)
			}

			db, err := pgx.Connect(r.ctx, r.board.database)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close(context.Background()) })
			write := func(kind string, actor dispatch.Actor, fields map[string]any) int64 {
				t.Helper()
				var seq int64
				if err := db.QueryRow(r.ctx, `insert into events(issue_key, seq, type, actor, payload, notify)
					values ($1, (select max(seq)+1 from events where issue_key = $1), $2, $3, $4, false) returning seq`,
					r.issue, kind, map[string]string{"kind": actor.Kind, "id": actor.ID}, fields).Scan(&seq); err != nil {
					t.Fatal(err)
				}
				return seq
			}
			writeClose := func() int64 {
				return write("issue.closed", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(r.issue)},
					map[string]any{"key": r.issue, "status": "done", "parent": parent,
						"closed_at": time.Now(), "close": map[string]string{"disposition": "verified", "request_id": uuid.NewString()}})
			}
			closedAtSeq := writeClose()
			returnsToParent := name == "reparent" || name == "fresh Todo after reparent"
			wantStart := name == "person" || name == "controller" || name == "fresh Todo after reparent"
			for _, result := range []string{rvResultA, rvResultB} {
				write("result.recorded", rvPerson(), map[string]any{
					"issue": r.issue, "check_issue": r.issue, "result_id": result, "check_block_id": "verify-doc", "verdict": "fail", "commit_sha": rvHead,
				})
			}
			write("result.retracted", rvPerson(), map[string]any{
				"issue": r.issue, "check_issue": r.issue, "result_id": rvResultB, "check_block_id": "verify-doc", "commit_sha": rvHead,
			})
			actor := rvPerson()
			todo := map[string]any{"key": r.issue, "status": "todo", "parent": parent, "changed": []string{"status", "closed_at"}}
			if name == "worker" || name == "controller" {
				actor = dispatch.Actor{Kind: "session", ID: name}
				if name == "controller" {
					todo["status_role"] = "controller"
				}
			}
			firstTodo := write("issue.updated", actor, todo)
			todoSeq := firstTodo
			status := "todo"
			if returnsToParent {
				status = "in_progress"
				write("issue.updated", rvPerson(), map[string]any{"key": r.issue, "status": status, "parent": parent, "changed": []string{"status"}})
				for _, p := range []string{"LEGION-9999", parent} {
					write("issue.updated", rvPerson(), map[string]any{"key": r.issue, "status": status, "parent": p, "changed": []string{"parent"}})
				}
				if wantStart {
					status = "todo"
					todoSeq = write("issue.updated", rvPerson(), map[string]any{"key": r.issue, "status": status, "parent": parent, "changed": []string{"status"}})
				}
			}
			switch name {
			case "park":
				status = "backlog"
				write("issue.updated", rvPerson(), map[string]any{"key": r.issue, "status": status, "parent": parent, "changed": []string{"status"}})
			case "second close":
				status = "done"
				writeClose()
			}
			if _, err := db.Exec(r.ctx, `update issues set status = $2, closed_at = case when $2 = 'done' then now() end,
				last_seq = (select max(seq) from events where issue_key = $1) where key = $1`, r.issue, status); err != nil {
				t.Fatal(err)
			}
			snapshot, err := r.client.WorkflowSnapshot(r.ctx, r.issue)
			if err != nil || snapshot.Status != status || snapshot.Revision <= closedAtSeq {
				t.Fatalf("Dispatch after the missed changes = %+v, %v", snapshot, err)
			}
			reload := intake.IssueHint{Issue: r.issue, Revision: snapshot.Revision, Reload: true}
			for range 2 {
				if err := r.queue.reconcile(r.ctx, reload); err != nil {
					t.Fatalf("reconcile missed child close and Todo with event ranges unavailable: %v", err)
				}
			}
			current := recordOf(t, w.pool, w.records, r.issue)
			wantGeneration := uint64(1)
			if wantStart {
				wantGeneration = 2
			}
			if current.Generation != wantGeneration || wantStart && current.ReadmittedSeq != todoSeq {
				t.Fatalf("child generation %d and readmission %d, want generation %d after Todo %d",
					current.Generation, current.ReadmittedSeq, wantGeneration, todoSeq)
			}
			if !wantStart {
				return
			}
			for _, e := range scratchEventsOf(t, r.board.base, r.issue) {
				if e.Seq < closedAtSeq || returnsToParent && e.Type == "issue.updated" && e.Seq != firstTodo && e.Seq != todoSeq {
					continue
				}
				if err := r.queue.reconcile(r.ctx, intake.IssueHint{Issue: r.issue, Event: e.ID, Revision: e.Seq, Kind: e.Type,
					Lifecycle: e.Type == "issue.closed" || e.Type == "issue.updated"}); err != nil {
					t.Fatalf("late %s at %d: %v", e.Type, e.Seq, err)
				}
			}
			var noticeID int64
			var notices int
			if err := w.pool.QueryRow(r.ctx, `select count(*), coalesce(min(id), 0) from outbox
				where issue = $1 and payload->>'kind' = 'child-closed'`, r.issue).Scan(&notices, &noticeID); err != nil || notices != 1 {
				t.Fatalf("parent has %d child-closed notices, want one, error %v", notices, err)
			}
			sup := w.outbox.supervisor
			architectClaim(t, sup, parent, supervise.StateWorking)
			publisher := &holderPublisher{}
			runner := &outbox{pool: w.pool, records: w.records, dispatch: w.dispatch, dispatchProject: before.Project,
				project: "legion", supervisor: sup, notices: publisher, log: w.log, now: time.Now,
				owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			for range 2 {
				if err := runner.runRow(r.ctx, record.OutboxRow{ID: noticeID, Kind: record.OutboxKindNotice, Issue: r.issue}); err != nil {
					t.Fatal(err)
				}
			}
			_, delivered := publisher.snapshot()
			if len(delivered) != 1 || delivered[0].topic != architectTopic(t, parent) {
				t.Fatalf("child close reached %+v, want one notice to the parent architect", delivered)
			}
			defects, err := store.ReadOnly(r.ctx, w.pool, "read the child's carried results", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
				return w.records.OpenDefects(ctx, tx, r.issue)
			})
			if err != nil {
				t.Fatal(err)
			}
			var failures []string
			for _, defect := range defects {
				if defect.Kind == record.DefectKindCheck {
					failures = append(failures, defect.Result)
				}
			}
			wantFailures := []string{rvResultA}
			if returnsToParent {
				wantFailures = nil
			}
			if !slices.Equal(failures, wantFailures) {
				t.Fatalf("the next run carried failed results %v, want %v", failures, wantFailures)
			}
			if late := recordOf(t, w.pool, w.records, r.issue); late.Generation != current.Generation || late.ReadmittedSeq != current.ReadmittedSeq {
				t.Fatalf("late notices changed the child's run from %d/%d to %d/%d",
					current.Generation, current.ReadmittedSeq, late.Generation, late.ReadmittedSeq)
			}
		})
	}
}

func TestAnAutomaticRootCloseCannotFollowAReopenBeforeReadmission(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const project = "LEGION"
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	issue := createScratchDispatchIssue(t, board.base, "legion")
	setDispatchStatus(t, board.base, issue, "in_progress")
	recordScratchProtectedMerges(t, board.database, scratchProtectedMerge{issue: issue})
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	before, err := client.WorkflowSnapshot(ctx, issue)
	if err != nil {
		t.Fatal(err)
	}
	pool, records := isolatedOutboxPool(t), record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	putOutboxIssue(t, pool, records, record.Issue{
		Key: issue, Tree: issue, Project: project, Title: issue, HandedOver: true, Status: before.Status, DispatchStatus: before.Status,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main",
		Phase: phase.Verifying, Generation: 1, LastDispatchSeq: before.Revision, Rank: "U",
	})
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return engine.CloseDelivered(ctx, tx, issue, before.Status)
	}); err != nil {
		t.Fatal(err)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 1 {
		t.Fatalf("the review of revision %d queued %d status rows, want one automatic close", before.Revision, rows)
	}
	var payload []byte
	if err := pool.QueryRow(ctx, `select payload from outbox where issue = $1 and kind = $2`, issue, record.OutboxKindDispatchStatus).Scan(&payload); err != nil {
		t.Fatalf("read the waiting automatic close: %v", err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	keys := slices.Sorted(maps.Keys(fields))
	if want := []string{"closeGeneration", "kind", "observedStatus", "status"}; !slices.Equal(keys, want) {
		t.Fatalf("the waiting close wrote keys %q, want the close keys read by 51.0.0: %q", keys, want)
	}
	t.Logf("the waiting close wrote only keys read by 51.0.0: %q", keys)
	closed, err := client.RequestClose(ctx, issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: before.Revision})
	if err != nil || closed.Outcome != closedOutcome {
		t.Fatalf("Dispatch did not verify the competing close: %+v, %v", closed, err)
	}
	setDispatchStatus(t, board.base, issue, "todo")
	reopened, err := client.WorkflowSnapshot(ctx, issue)
	if err != nil || reopened.Status != "todo" || reopened.Revision <= closed.Revision {
		t.Fatalf("Dispatch did not reopen the issue: %+v, %v", reopened, err)
	}
	work := &workflowRuntime{pool: pool, records: records, dispatch: client, dispatchProject: project, log: quietLogger()}
	work.taskIssues = &taskIssueQueue{client: client}
	if waiting, err := work.reopenedRootCloseWaits(ctx, reopened); err != nil || !waiting {
		t.Fatalf("with the close and reopen both still in Dispatch history, the close guard = %t, %v; want a hold", waiting, err)
	}
	closes := scratchCloses(t, board.base)
	runner := &outbox{dispatchProject: project, pool: pool, records: records, dispatch: client,
		requestClose: closes.request, closeState: client.ReadCloseState, checkAutomaticClose: work.readAutomaticCloseWait, now: time.Now, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	reread := false
	runner.wakeFoldTasks = func(string) { reread = true }
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the automatic close queued before the reopen: %v", err)
	}
	if reread || len(closes.answers) != 0 || statusRowsOf(t, pool, issue) != 0 ||
		dispatchStatusOf(t, board.base, board.token, issue) != "todo" {
		t.Fatalf("the automatic close over the obsolete revision did not finish quietly: reread %t, Dispatch answers %q", reread, closes.answers)
	}
	t.Logf("the automatic close of revision %d asked nothing over the person's todo at revision %d", before.Revision, reopened.Revision)
}

// A close whose first attempt failed is retried later; once a person has reopened the issue in
// between, the retry finds the close stale and asks Dispatch nothing over the reopen.
func TestACloseWhoseAttemptFailedAsksNothingOverAReopen(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
	architectClosesTheRoot(t, pool, records, engine, issue, baseURL)

	client := dispatch.New(baseURL, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, "LEGION", nil))
	failing := &closeAsks{ask: func(context.Context, string, dispatch.CloseRequest) (dispatch.CloseRecord, error) {
		return dispatch.CloseRecord{}, &dispatch.Error{Status: http.StatusBadGateway, Code: "BAD_GATEWAY"}
	}}
	first := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, requestClose: failing.request, closeState: client.ReadCloseState,
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := first.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the first attempt: %v", err)
	}
	if len(failing.answers) != 1 {
		t.Fatalf("the first attempt asked Dispatch's close %d times, want once", len(failing.answers))
	}
	if rows := statusRowsOf(t, pool, issue); rows != 1 {
		t.Fatalf("status rows after the failed attempt = %d, want the close still waiting for a fresh attempt", rows)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q after the failed attempt, want in_progress: nothing was closed", issue, got)
	}

	reopenTheIssue(t, pool, records, issue)
	setDispatchStatus(t, baseURL, issue, "in_progress")
	if _, err := pool.Exec(context.Background(), "update outbox set next_at = now() where issue = $1", issue); err != nil {
		t.Fatalf("let the row's backoff go: %v", err)
	}

	closes := scratchCloses(t, baseURL)
	restarted := &outbox{dispatchProject: "LEGION", pool: pool, records: records, dispatch: client, requestClose: closes.request, closeState: client.ReadCloseState,
		handlers: []intake.Handler{engine}, now: time.Now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := restarted.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the close after the restart: %v", err)
	}

	if len(closes.answers) != 0 {
		t.Fatalf("the fresh attempt of the close asked Dispatch %d times (%q) over the reopen, want none", len(closes.answers), closes.answers)
	}
	if got := dispatchStatusOf(t, baseURL, token, issue); got != "in_progress" {
		t.Fatalf("Dispatch shows %s at %q, want the in_progress the reopen left", issue, got)
	}
	if rows := statusRowsOf(t, pool, issue); rows != 0 {
		t.Fatalf("status rows after the fresh attempt = %d, want the close finished having asked nothing", rows)
	}
}

// architectClosesTheCurrentRoot applies the architect's close_root to the issue as it stands, so
// the close request it queues carries the issue's current generation.
func architectClosesTheCurrentRoot(t *testing.T, pool *store.Pool, engine *workflow.Engine, issue string) {
	t.Helper()
	result, err := intake.ApplyFact(context.Background(), pool, "api", "close-current",
		intake.CloseRoot{Issue: issue, Reason: "the reopened work is done"}, engine)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply the architect's close of the current generation = %+v, %v", result.Refusal, err)
	}
}

type scratchProtectedMerge struct {
	issue   string
	taskKey string
}

// recordScratchProtectedMerges records attributed delivery and the owning task for native pulls.
func recordScratchProtectedMerges(t *testing.T, database string, merges ...scratchProtectedMerge) {
	t.Helper()
	ctx := t.Context()
	conn, err := pgx.Connect(ctx, database)
	if err != nil {
		t.Fatalf("open scratch Dispatch's database: %v", err)
	}
	defer conn.Close(ctx)
	const repositoryID, firstPullID = 1, 1000
	branchHead := fmt.Sprintf("%040x", firstPullID+len(merges)-1)
	if err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
			values ('acme/widgets', 'main', $1, '{}', now())`, branchHead); err != nil {
			return fmt.Errorf("record the default branch of acme/widgets: %w", err)
		}
		for i, work := range merges {
			number, pullID := 42+i, firstPullID+i
			head, merge := fmt.Sprintf("%040x", number), fmt.Sprintf("%040x", pullID)
			branch := claim.IssueBranch(work.issue)
			if _, err := tx.Exec(ctx, `insert into pull_request_heads
				(repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at, merge_commit_sha, merged_at,
				attribution_complete, verified_head_repository, verified_repository_head_sha, verified_repository_event_at,
				pull_repository_id, pull_request_id, verified_repository_pull_repository_id, verified_repository_pull_request_id)
				values ('acme/widgets', $1, $2, $3, 'main', 'merged', $4, now(), now(), $5, now(), true,
				        'acme/widgets', $2, now(), $6, $7, $6, $7)`,
				number, head, branch, work.issue, merge, repositoryID, pullID); err != nil {
				return fmt.Errorf("record the merge of %s: %w", work.issue, err)
			}
			if work.taskKey == "" {
				continue
			}
			if _, err := tx.Exec(ctx, `insert into workflow_task_pull_requests
				(repo, number, issue_key, task_key, original_branch, original_repository_id, original_pull_request_id)
				values ('acme/widgets', $1, $2, $3, $4, $5, $6)`,
				number, work.issue, work.taskKey, branch, repositoryID, pullID); err != nil {
				return fmt.Errorf("bind the merge of %s to task %s: %w", work.issue, work.taskKey, err)
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("record the protected merges on scratch Dispatch: %v", err)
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
