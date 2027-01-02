package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestLateFailsAfterVerifiedClosesOnScratchDispatch closes three issues through Dispatch's verified
// close and records a failed check on each after its close: a child whose parent's task owns it, a
// root, and a child running as its own tree because no task of its parent owns it. The daemon takes
// the recorded events as its Dispatch consumer hands them over. Only the owning parent's architect is
// told; the root and the unowned child keep their failures, nothing reopens, no attempt starts, and the
// root's next run after a person's reopen starts its architect with the kept failure.
func TestLateFailsAfterVerifiedClosesOnScratchDispatch(t *testing.T) {
	t.Parallel()
	r := newBacklogReopenRigOn(t, true, scratchDispatchOptions{github: parentWaitGitHub(t)})
	ctx, base, project := r.ctx, r.board.base, "LEGION"
	r.reconcile("to start the task")
	r.reconcile("to launch the task")
	snapshot, slot := r.read()
	_, original, _ := r.attempts()
	if original == "" || snapshot.Parent == nil || snapshot.Parent.TaskKey == "" {
		t.Fatalf("premise: the task of the child its parent's plan binds must start: attempt %q, parent %+v", original, snapshot.Parent)
	}
	child, parent, launched := r.issue, snapshot.Parent.Issue, r.launches(original)

	create := func(fields map[string]any) string {
		t.Helper()
		var created scratchIssue
		dispatchCallAs(t, base, http.MethodPost, "/api/v1/issues", fields, &created, asPerson)
		movedByPerson(t, base, created.Key, "in_progress")
		return created.Key
	}
	root := create(map[string]any{"project": project, "title": "A root", "labels": []string{"legion"}})
	owner := create(map[string]any{"project": project, "title": "A parent with no task for its child", "labels": []string{"legion"}})
	unowned := create(map[string]any{"project": project, "title": "A child no task owns", "parent": owner, "labels": []string{"legion"}})
	if read, err := r.client.WorkflowSnapshot(ctx, unowned); err != nil || read.Parent != nil {
		t.Fatalf("premise: no task of %s binds %s: %+v, %v", owner, unowned, read.Parent, err)
	}

	engine := workflow.New(r.w.records, workflow.Config{Project: project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	r.w.engine = engine
	r.w.admission = admit.New(r.w.records, engine, 1, project, r.w.log)
	r.w.handlers = admit.Handlers(r.w.records, project, engine, r.w.admission)
	r.queue.lifecycleHandlers, r.queue.life = r.w.handlers, ctx
	r.queue.offerClosedChildCheckNotice = r.w.offerClosedChildCheckNotice
	local := func(key string, tree string, up *string) {
		t.Helper()
		putOutboxIssue(t, r.w.pool, r.w.records, record.Issue{Key: key, Tree: tree, Parent: up, Project: project, Title: key,
			HandedOver: true, Status: "in_progress", DispatchStatus: "in_progress", Repo: liveRepo, GitHubRepo: liveRepo, DefaultBranch: "main",
			Phase: phase.Implementing, Generation: 1, LastDispatchSeq: 1, Rank: "U"})
		if key == tree {
			openTree(t, r.w.pool, project, tree)
		}
	}
	local(parent, parent, nil)
	local(root, root, nil)
	local(owner, owner, nil)
	local(unowned, unowned, &owner)
	holdSlot(t, r.w.pool, root, unowned)
	if _, err := r.w.pool.Exec(ctx, `update issues set tree = $2, parent = $2, dispatch_status = 'in_progress',
		repo = $3, github_repo = $3, default_branch = 'main' where key = $1`, child, parent, liveRepo); err != nil {
		t.Fatal(err)
	}

	recordScratchProtectedMerges(t, r.board.database, scratchProtectedMerge{issue: child, taskKey: slot.Key},
		scratchProtectedMerge{issue: root}, scratchProtectedMerge{issue: unowned})
	dispatchCallAs(t, base, http.MethodPatch, "/api/v2/projects/"+project, map[string]string{"default_repository": liveRepo}, nil, asPerson)
	result := func(key, verdict, observed string) {
		t.Helper()
		status, answer := dispatchAnswerAs(t, base, http.MethodPost, "/api/v1/issues/"+key+"/results", map[string]any{
			"check": "d1", "verdict": verdict, "commit": parentWaitHead, "observed": observed,
			"negative_control": "A default branch without the document fails the check.",
		}, asPerson)
		if status != http.StatusCreated {
			t.Fatalf("premise: record the %s of d1 on %s: HTTP %d %s", verdict, key, status, answer)
		}
	}
	closed := map[string]dispatch.CloseState{}
	seen := map[string]int64{}
	for _, key := range []string{child, root, unowned} {
		var uploaded struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		dispatchCallAs(t, base, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]string{
			"name": "verification.md", "content": ":::check{#d1 when=\"default_branch\"}\nThe default branch carries the document.\n:::\n",
		}, &uploaded, asSession)
		if status, answer := dispatchAnswerWith(t, base, http.MethodPost, "/api/v1/artifacts/"+uploaded.Artifact.ID+"/reviews",
			map[string]any{"state": "approved"}, signedInAsThePerson); status != http.StatusCreated {
			t.Fatalf("premise: approve the verification of %s: HTTP %d %s", key, status, answer)
		}
		result(key, "pass", "The default branch carries the document.")
		row, err := r.client.IssueRow(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.w.pool.Exec(ctx, `update issues set last_dispatch_seq = $2 where key = $1`, key, row.LastSeq); err != nil {
			t.Fatal(err)
		}
		answer, err := r.client.RequestClose(ctx, key, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: row.LastSeq})
		if err != nil || answer.Outcome != closedOutcome {
			t.Fatalf("premise: Dispatch must close %s verified: %+v, %v", key, answer, err)
		}
		state, err := r.client.ReadCloseState(ctx, key)
		if err != nil || state.Disposition != "verified" || state.Request == nil || state.Request.RequestID != answer.RequestID {
			t.Fatalf("premise: the close of %s must be verified by request %s: %+v, %v", key, answer.RequestID, state, err)
		}
		closed[key], seen[key] = state, row.LastSeq
	}

	deliver := func(key string, after int64) int64 {
		t.Helper()
		last := after
		for _, e := range scratchEventsOf(t, base, key) {
			if e.Seq <= after {
				continue
			}
			if err := r.queue.reconcile(ctx, intake.IssueHint{Issue: key, Event: e.ID, Revision: e.Seq, Kind: e.Type,
				Lifecycle: e.Type == "issue.closed" || e.Type == "issue.updated"}); err != nil {
				t.Fatalf("the daemon refused %s of %s at %d: %v", e.Type, key, e.Seq, err)
			}
			last = e.Seq
		}
		return last
	}
	for _, key := range []string{child, root, unowned} {
		seen[key] = deliver(key, seen[key])
		if got := recordOf(t, r.w.pool, r.w.records, key); got.Status != record.DoneStatus {
			t.Fatalf("premise: the daemon must take the verified close of %s: %+v", key, got)
		}
	}

	sup := r.w.outbox.supervisor
	for _, key := range []string{parent, root, owner, unowned} {
		if _, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: mustClaimToken(t, key, claim.RoleArchitect), Project: "legion",
			Tree: key, Issue: key, Role: claim.RoleArchitect, State: supervise.StateWorking}); err != nil {
			t.Fatalf("hold the architect claim of %s: %v", key, err)
		}
	}
	publisher := &holderPublisher{}
	runner := &outbox{pool: r.w.pool, records: r.w.records, dispatch: r.client, dispatchProject: project, project: "legion", supervisor: sup,
		notices: publisher, handlers: r.w.handlers, log: quietLogger(), now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	runOutbox := func(after int64) []record.OutboxRow {
		t.Helper()
		rows, err := r.w.pool.Query(ctx, `select id, kind, issue, payload from outbox where id > $1 order by id`, after)
		if err != nil {
			t.Fatal(err)
		}
		queued, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (record.OutboxRow, error) {
			var out record.OutboxRow
			return out, row.Scan(&out.ID, &out.Kind, &out.Issue, &out.Payload)
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range queued {
			switch row.Kind {
			case record.OutboxKindNotice, record.OutboxKindControllerNotice, record.OutboxKindDispatchStatus, record.OutboxKindDispatchMessage:
				if err := runner.runRow(ctx, row); err != nil {
					t.Fatalf("run outbox row %d of %s: %v", row.ID, row.Issue, err)
				}
			}
		}
		return queued
	}
	var lastRow int64
	if closes := runOutbox(0); len(closes) != 0 {
		lastRow = closes[len(closes)-1].ID
	}
	sentBefore, deliveredBefore := publisher.snapshot()

	attempts := func(key string) []dispatch.WorkflowAttempt {
		t.Helper()
		read, err := r.client.WorkflowSnapshot(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		return read.Attempts
	}
	before := map[string][]dispatch.WorkflowAttempt{}
	for _, key := range []string{child, root, unowned} {
		before[key] = attempts(key)
		result(key, "fail", "The default branch lost the document.")
	}
	failures := map[string]string{}
	for _, key := range []string{child, root, unowned} {
		for _, e := range scratchEventsOf(t, base, key) {
			var payload struct {
				ResultID string `json:"result_id"`
				Verdict  string `json:"verdict"`
			}
			if e.Seq > seen[key] && e.Type == "result.recorded" && json.Unmarshal(e.Payload, &payload) == nil && payload.Verdict == "fail" {
				failures[key] = payload.ResultID
			}
		}
		if failures[key] == "" {
			t.Fatalf("premise: Dispatch recorded no failure on %s after its close", key)
		}
		seen[key] = deliver(key, seen[key])
	}
	var writes []string
	for _, row := range runOutbox(lastRow) {
		if row.Kind == record.OutboxKindControllerNotice || row.Kind == record.OutboxKindDispatchStatus {
			writes = append(writes, fmt.Sprintf("%s %s %s", row.Kind, row.Issue, row.Payload))
		}
	}

	for _, key := range []string{child, root, unowned} {
		if status := dispatchStatusOf(t, base, r.board.token, key); status != record.DoneStatus {
			t.Errorf("after its late failure Dispatch shows %s %s, want it still done", key, status)
		}
		state, err := r.client.ReadCloseState(ctx, key)
		if err != nil || state.State != closed[key].State || state.Disposition != "verified" || state.Request == nil ||
			state.Request.RequestID != closed[key].Request.RequestID || state.Request.Revision != closed[key].Request.Revision {
			t.Errorf("after its late failure the close of %s reads %+v (%v), want the verified close %+v unchanged", key, state, err, closed[key])
		}
		if got := attempts(key); !slices.EqualFunc(got, before[key], func(a, b dispatch.WorkflowAttempt) bool {
			return a.ID == b.ID && a.Current == b.Current && len(a.Launches) == len(b.Launches)
		}) {
			t.Errorf("after its late failure %s holds the attempts %+v, want %+v unchanged", key, got, before[key])
		}
		held := recordOf(t, r.w.pool, r.w.records, key)
		if held.Status != record.DoneStatus || held.Generation != 1 {
			t.Errorf("after its late failure the daemon holds %s at status %s in generation %d, want done in generation 1", key, held.Status, held.Generation)
		}
		defects, err := store.ReadOnly(ctx, r.w.pool, "read the kept failures", func(ctx context.Context, tx pgx.Tx) ([]record.Defect, error) {
			return r.w.records.OpenDefects(ctx, tx, key)
		})
		if err != nil {
			t.Fatal(err)
		}
		var kept []string
		for _, defect := range defects {
			if defect.Kind == record.DefectKindCheck {
				kept = append(kept, defect.Result)
			}
		}
		if !slices.Equal(kept, []string{failures[key]}) {
			t.Errorf("after its late failure the daemon keeps the failures %v of %s, want Dispatch's failure %s alone", kept, key, failures[key])
		}
	}
	if launches := r.launches(original); launches != launched {
		t.Errorf("the child's attempt %s has %d launches after its late failure, want the %d it had", original, launches, launched)
	}

	sent, delivered := publisher.snapshot()
	told := delivered[len(deliveredBefore):]
	reason := fmt.Sprintf("Dispatch recorded failure %s at commit %s.", failures[child], parentWaitHead)
	if sent-sentBefore != 1 || len(told) != 1 || told[0].topic != architectTopic(t, parent) {
		t.Fatalf("after the late failures the daemon tried %d sends and made %+v, want one send to the architect of %s, whose task owns %s",
			sent-sentBefore, told, parent, child)
	}
	if notice, ok := told[0].payload.(record.Notice); !ok || notice.Kind != record.ClosedCheckFailedNotice || notice.Reason != reason {
		t.Errorf("the architect of %s was told %#v, want the failure notice %q", parent, told[0].payload, reason)
	}
	if len(writes) != 0 {
		t.Errorf("the late failures queued the controller notices and status writes %q, want none", writes)
	}

	todo := movedByPerson(t, base, root, "todo")
	deliver(root, seen[root])
	listed, err := r.client.ListIssues(ctx, project, []string{"todo"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.w.reconcileTaskAdmission(ctx, listed, false); err != nil {
		t.Fatalf("admit the root the person reopened: %v", err)
	}
	if _, err := r.w.applyOwedAdmissionPass(ctx, "late-fail-reopen", intake.OwedPass{Since: time.Now()}); err != nil {
		t.Fatalf("run the admission pass after the person's reopen: %v", err)
	}
	if reopened := recordOf(t, r.w.pool, r.w.records, root); reopened.Generation != 2 || reopened.ReadmittedSeq != todo.LastSeq {
		t.Fatalf("premise: the person's reopen at %d must start the root's next run: generation %d, readmitted at %d",
			todo.LastSeq, reopened.Generation, reopened.ReadmittedSeq)
	}
	kept := fmt.Sprintf("Dispatch recorded failure %s at commit %s.", failures[root], parentWaitHead)
	var carried []string
	for _, start := range queuedStarts(t, r.w.pool, root) {
		if strings.Contains(start.request.Task, kept) {
			carried = append(carried, fmt.Sprintf("%s: %s", start.request.Role, start.request.Task))
		}
	}
	if len(carried) != 1 || !strings.HasPrefix(carried[0], string(claim.RoleArchitect)+": ") || strings.Count(carried[0], kept) != 1 {
		t.Fatalf("the starts queued for the reopened root %s that carry its kept failure %q are %q, want the one start of its architect naming it once",
			root, kept, carried)
	}
}
