package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/prompts"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestAReviewerOwedNewsWhenItsTreeIsReadmittedIsToldItOnceAfterItsTaskLaunch(t *testing.T) {
	t.Parallel()
	r := newNewsPathRigOn(t, newsModelStepsBefore, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.client.before = func(_ string, version int) (int, error) { return version - 1, nil }
	token := mustClaimToken(t, pathChild, claim.RoleReviewer)
	r.complete(pathChild)
	if got := r.run(startOf(pathChild, claim.RoleReviewer, false)); len(got) != 1 {
		t.Fatalf("the reviewer's start rows = %d, want the one the tester's pass queued", len(got))
	}
	reviewer, _ := r.connect(pathChild, claim.RoleReviewer)
	r.delivered(reviewer)
	r.startTurn(reviewer)
	endTurn(r.ctx, t, reviewer, token)
	r.wantTold("after the reviewer took its task", pathChild, record.AudienceHolder, 4, false)
	r.dispatchEvent(intake.DispatchArtifactVersion, 5)
	r.dispatchEvent(intake.DispatchArtifactApproved, 5)
	r.wantTold("after version 5 was approved", pathChild, record.AudienceHolder, 4, true)

	before := readIssue(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, record.DoneStatus)
	confirmOutboxNeverMerged(t, r.pool, pathRoot)
	var mu sync.Mutex
	reads := 0
	r.admission.UseTaskReader(func(key string) {
		if key == pathChild {
			mu.Lock()
			defer mu.Unlock()
			reads++
		}
	})
	r.statusEvent(pathRoot, "todo")
	r.admission.UseTaskReader(nil)
	mu.Lock()
	asked := reads
	mu.Unlock()
	if root := readIssue(t, r.pool, pathRoot); root.Generation != before.Generation+1 || root.Lingers() || asked != 1 {
		t.Fatalf("%s = %+v after it was closed and set back to todo, with %d reads of %s's tasks; want generation %d, no linger and one read",
			pathRoot, root, asked, pathChild, before.Generation+1)
	}

	st := r.sup.deps.Store.(*store.Store)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = specs{project: "legion", stateDir: t.TempDir(), prompts: composer}
	r.rt.ScriptPodRepository(token, "acme/widgets")
	workspace := "worktree"
	board := newReadmitTaskBoard("LEGION")
	board.placement = report.Placement{Workspace: workspace, PlaceKey: pathChild + "/review", Repository: "acme/widgets",
		PullRequest: 801, Revision: pathHead(pathChild)}
	w := &workflowRuntime{pool: r.pool, bootStore: st, dispatch: board, dispatchProject: "LEGION", projectID: "legion",
		outbox: r.runner, records: r.records, engine: r.engine, log: quietLogger(), now: time.Now}
	snapshot := dispatch.WorkflowSnapshot{Issue: pathChild, Project: "LEGION", Open: true, Labeled: true, Status: "in_progress",
		PullRequests: []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: 801, Head: pathHead(pathChild)}}}
	if err := w.launchSelectedTask(r.ctx, snapshot, dispatch.WorkflowTaskSlot{Key: "review", Ready: true, ReadinessRevision: 1}); err != nil {
		t.Fatalf("take the reviewer's ready task: %v", err)
	}
	team, err := st.TaskTeamRun(r.ctx, pathChild)
	if grants := board.granted(); len(grants) != 1 || err != nil || team == "" {
		t.Fatalf("the take of the reviewer's task granted %v on team %q: %v", grants, team, err)
	}
	attempt := dispatch.WorkflowAttempt{ID: board.granted()[0], TaskKey: "review", TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: "review", Role: "reviewer", Agent: "reviewer", Workspace: &workspace,
			Repository: "acme/widgets", PullRequest: 801}}
	launch := func(revision int64) {
		t.Helper()
		snapshot.Attempts = []dispatch.WorkflowAttempt{attempt}
		if err := w.launchSelectedTask(r.ctx, snapshot, dispatch.WorkflowTaskSlot{Key: "review", TeamRun: team, Attempt: attempt.ID,
			LaunchReady: true, ReadinessRevision: revision}); err != nil {
			t.Fatalf("launch the reviewer's task at revision %d: %v", revision, err)
		}
		machine, found := r.sup.Machine(token)
		if !found {
			t.Fatalf("the launch of the reviewer's task at revision %d left no claim %s", revision, token)
		}
		testwait.Returns(t, "the reviewer's decisions in flight to end", machine.Wait)
	}
	launch(2)
	reviewer, _ = r.connect(pathChild, claim.RoleReviewer)
	saved, found, err := st.LatestTaskLaunch(r.ctx, pathChild, "review", attempt.ID)
	if err != nil || !found || saved.Claim != token {
		t.Fatalf("the reviewer's launch = %+v (found %t): %v", saved, found, err)
	}
	placement := board.placement
	attempt.Launches = []dispatch.WorkflowLaunch{{Number: saved.Launch, Agent: "reviewer", Placement: &placement, BindingID: saved.BindingID}}
	launch(3)
	if saved, _, err = st.LatestTaskLaunch(r.ctx, pathChild, "review", attempt.ID); err != nil || saved.Session != reviewer.Claim().Session {
		t.Fatalf("the reviewer's launch after its process registered = %+v, want its session %q: %v", saved, reviewer.Claim().Session, err)
	}
	if held := reviewer.Claim().Pending; held == nil || held.TaskLaunch == nil || *held.TaskLaunch != saved.TaskLaunch {
		t.Fatalf("the reviewer holds %+v after its launch took its session, want the task of launch %+v", held, saved.TaskLaunch)
	}

	notices := &readmitNoticeDispatch{changeSetDispatch: r.client}
	r.runner.dispatch = notices
	r.marks++
	applyFact(t, r.pool, "api", fmt.Sprintf("register-%s-%d", pathDoc, r.marks), intake.GateRegistered{Issue: pathRoot,
		ArtifactID: pathDoc, Version: 5, ApprovedVersion: 5, ApprovedMark: record.EventMark{Seq: r.marks},
		ReviewedBy: dispatch.Actor{Kind: "user", ID: "alice"}}, r.engine, r.admission)
	settle := func() int {
		t.Helper()
		r.later(time.Hour)
		r.sweepNews()
		for _, row := range r.held(ofKind(record.OutboxKindDesignChanges)) {
			if err := r.runner.runRow(r.ctx, record.OutboxRow{ID: row.id, Kind: row.kind, Issue: row.issue}); err != nil {
				t.Fatalf("run design_changes row %d: %v", row.id, err)
			}
		}
		r.later(time.Hour)
		starts := r.held(startOf(pathChild, claim.RoleReviewer, true))
		for _, row := range starts {
			if err := r.runner.runRow(r.ctx, record.OutboxRow{ID: row.id, Kind: row.kind, Issue: row.issue}); err != nil {
				t.Fatalf("run the reviewer's news-only start %d: %v", row.id, err)
			}
		}
		testwait.Returns(t, "the reviewer's decisions in flight to end", reviewer.Wait)
		return len(starts)
	}
	if starts := settle(); starts != 1 {
		t.Fatalf("the reconcile after the gate was registered again queued %d news-only starts of the reviewer, want one", starts)
	}
	sent := notices.texts()
	if len(sent) != 1 || !strings.Contains(sent[0], "while you hold its task review") ||
		!strings.Contains(sent[0], "The spec document (artifact-800): version 5") {
		t.Fatalf("the reviewer's task launch was sent %q, want one notice of version 5 of the spec", sent)
	}
	var took int
	if err := r.pool.QueryRow(r.ctx, `select coalesce((design_versions->>'spec')::int, 0) from task_agent_launches
		where binding_id = $1::uuid`, saved.BindingID).Scan(&took); err != nil || took != 5 {
		t.Fatalf("the reviewer's launch took spec version %d after its notice, want 5: %v", took, err)
	}
	for round := range 2 {
		if starts := settle(); starts != 0 {
			t.Fatalf("reconcile %d after the notice queued %d news-only starts of the reviewer, want none", round+1, starts)
		}
	}
	if sent := notices.texts(); len(sent) != 1 {
		t.Fatalf("the reviewer's task launch was sent %d notices after the later reconciles, want the one", len(sent))
	}
}

type readmitNoticeDispatch struct {
	*changeSetDispatch
	sent []string
}

func (d *readmitNoticeDispatch) PostTaskLaunchNotice(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof, key, text string) (report.TaskLaunchNoticeReceipt, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if session == "" || proof.TeamRun == "" || proof.BindingID == "" {
		return report.TaskLaunchNoticeReceipt{}, fmt.Errorf("launch %+v was sent a notice with no proof", launch)
	}
	d.sent = append(d.sent, text)
	return report.TaskLaunchNoticeReceipt{MessageID: key, DeliveryState: report.TaskNoticeSent}, nil
}

func (d *readmitNoticeDispatch) texts() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]string(nil), d.sent...)
}

// Once the root was closed and re-admitted, the reviewer's undelivered start is gone, so no older start
// starts the work again. The re-admission asks for one new read of the child's tasks, from which the
// reviewer starts: it queues no start by the child's phase, and so records nothing that the reviewer took.
func TestAReadmissionWhileTheReviewersOwedStartIsUndeliveredReadsTheChildsTasksAndQueuesNoStart(t *testing.T) {
	t.Parallel()
	r := newNewsPathRigOn(t, newsModelStepsBefore, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.complete(pathChild)
	if child := readIssue(t, r.pool, pathChild); child.Phase != phase.Reviewing {
		t.Fatalf("%s stands in %s after its tester's pass, want reviewing", pathChild, child.Phase)
	}
	if owed := reviewerStartRows(t, r); len(owed) == 0 {
		t.Fatalf("the tester's pass queued no start of %s's reviewer", pathChild)
	}
	before := readIssue(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, record.DoneStatus)
	confirmOutboxNeverMerged(t, r.pool, pathRoot)
	closed := readIssue(t, r.pool, pathRoot)
	var mu sync.Mutex
	reads := map[string]int{}
	r.admission.UseTaskReader(func(key string) {
		mu.Lock()
		defer mu.Unlock()
		reads[key]++
	})
	applyFact(t, r.pool, "dispatch", "root-back-to-todo", asTheIssueWorkerReads(t, r.pool, intake.DispatchIssue{Key: pathRoot, ResolvedRepo: closed.Repo,
		Seq: closed.LastDispatchSeq + 1, Type: "issue.updated", Status: "todo", Title: closed.Title, Rank: closed.Rank, HandedOver: true}), r.engine, r.admission)
	if root := readIssue(t, r.pool, pathRoot); root.Generation != before.Generation+1 || root.Lingers() {
		t.Fatalf("%s = %+v after it was closed and set back to todo, want generation %d and no linger", pathRoot, root, before.Generation+1)
	}
	if child := readIssue(t, r.pool, pathChild); child.Phase != phase.Reviewing {
		t.Fatalf("%s stands in %s after the re-admission of %s, want it still reviewing", pathChild, child.Phase, pathRoot)
	}
	mu.Lock()
	asked := reads[pathChild]
	mu.Unlock()
	starts := reviewerStartRows(t, r)
	var records int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from design_news_told where issue = $1 and audience = 'holder' and agent = 'reviewer'`,
		pathChild).Scan(&records); err != nil {
		t.Fatalf("read the record of %s's reviewer: %v", pathChild, err)
	}
	if asked != 1 || len(starts) != 0 || records != 0 {
		t.Fatalf("the re-admission of %s asked for %d reads of %s's tasks (want 1) and left its reviewer %d starts (want 0) and %d records of what it took (want 0); its starts: %+v",
			pathRoot, asked, pathChild, len(starts), records, starts)
	}
}

func TestAReviewerRunningThroughItsTreesReadmissionIsToldTheVersionApprovedAfterIt(t *testing.T) {
	t.Parallel()
	r := newNewsPathRigOn(t, newsModelStepsBefore, 4, pathMember{key: pathRoot, at: phase.Implementing},
		pathMember{key: pathChild, parent: pathRoot, at: phase.Testing})
	r.client.before = func(_ string, version int) (int, error) { return version - 1, nil }
	r.told(pathRoot, record.AudienceHolder, 4)
	r.told(pathRoot, record.AudienceArchitect, 4)
	r.told(pathChild, record.AudienceHolder, 4)
	reviewer, conn, token := r.reviewerBetweenTurns(pathChild)

	before := readIssue(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, record.DoneStatus)
	confirmOutboxNeverMerged(t, r.pool, pathRoot)
	r.statusEvent(pathRoot, "todo")
	if root := readIssue(t, r.pool, pathRoot); root.Generation != before.Generation+1 || root.Lingers() {
		t.Fatalf("%s = %+v after it was closed and set back to todo, want generation %d and no linger", pathRoot, root, before.Generation+1)
	}
	if child := readIssue(t, r.pool, pathChild); child.Phase != phase.Reviewing || len(child.Running) == 0 {
		t.Fatalf("%s = %+v after the re-admission of %s, want it still reviewing with its step running", pathChild, child, pathRoot)
	}
	var open int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from step_starts where issue = $1 and claim = $2 and run = 'open'`,
		pathChild, string(token)).Scan(&open); err != nil {
		t.Fatalf("read the open runs of %s's reviewer: %v", pathChild, err)
	}
	if open != 0 {
		t.Fatalf("%s's reviewer has %d open runs after the re-admission of %s, want none: the close ended its run, and nothing opens it again", pathChild, open, pathRoot)
	}
	r.marks++
	applyFact(t, r.pool, "api", fmt.Sprintf("register-%s-%d", pathDoc, r.marks), intake.GateRegistered{Issue: pathRoot,
		ArtifactID: pathDoc, Version: 4, ApprovedVersion: 4, ApprovedMark: record.EventMark{Seq: r.marks},
		ReviewedBy: dispatch.Actor{Kind: "user", ID: "alice"}}, r.engine, r.admission)
	r.run(ofKind(record.OutboxKindRoleMessage))

	r.approve(5)
	r.later(time.Hour)
	if got := r.run(ofKind(record.OutboxKindDesignChanges)); len(got) == 0 {
		t.Fatal("no design_changes row ran after version 5 was approved, want the one that settles the tree's news")
	}
	prompts := len(conn.Prompts())
	if got := r.run(startOf(pathChild, claim.RoleReviewer, true)); len(got) != 1 {
		t.Fatalf("the reviewer's news-only starts after version 5 was approved = %d, want 1", len(got))
	}
	testwait.Returns(t, "the reviewer's machine's decisions in flight to end", reviewer.Wait)
	if held := reviewer.Claim().Pending; held == nil {
		t.Fatalf("the reviewer of %s holds no task after its news-only start ran, want a task telling version 5", pathChild)
	}
	if news := pendingNewsOf(t, reviewer); len(news.Items) != 1 || news.Items[0].To != 5 {
		t.Fatalf("the reviewer's task carries %+v, want spec 5", news)
	}
	sent := r.delivered(reviewer)
	if prompted := promptsAfter(conn, prompts); len(prompted) != 1 || prompted[0].DeliveryID != sent.ID {
		t.Fatalf("the reviewer's prompts after its news-only start = %+v, want one under %s", prompted, sent.ID)
	}
	r.startTurn(reviewer)
	endTurn(r.ctx, t, reviewer, token)
	if took, _ := r.toldOf(pathChild, record.AudienceHolder).Took(record.DesignStepSpec); took != 5 {
		t.Fatalf("the reviewer of %s took spec %d after its news task's confirmation, want 5", pathChild, took)
	}
}

type reviewerStartRow struct {
	id           int64
	readmittedBy string
}

func reviewerStartRows(t *testing.T, r *newsPathRig) []reviewerStartRow {
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id, payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'reviewer' order by id`, pathChild)
	if err != nil {
		t.Fatalf("read the reviewer starts of %s: %v", pathChild, err)
	}
	defer rows.Close()
	var starts []reviewerStartRow
	for rows.Next() {
		var id int64
		var payload []byte
		if err := rows.Scan(&id, &payload); err != nil {
			t.Fatalf("read a reviewer start of %s: %v", pathChild, err)
		}
		var start struct {
			Readmission *struct {
				Issue string `json:"issue"`
			} `json:"readmission"`
		}
		if err := json.Unmarshal(payload, &start); err != nil {
			t.Fatalf("decode reviewer start row %d of %s: %v", id, pathChild, err)
		}
		row := reviewerStartRow{id: id}
		if start.Readmission != nil {
			row.readmittedBy = start.Readmission.Issue
		}
		starts = append(starts, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the reviewer starts of %s: %v", pathChild, err)
	}
	return starts
}
