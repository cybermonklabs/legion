package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const trsTeamArchitect = "ses-team-architect"

type trsSent struct {
	mu   sync.Mutex
	next http.RoundTripper
	seen []string
}

func (s *trsSent) RoundTrip(req *http.Request) (*http.Response, error) {
	s.mu.Lock()
	s.seen = append(s.seen, req.Method+" "+req.URL.Path)
	s.mu.Unlock()
	return s.next.RoundTrip(req)
}

func (s *trsSent) since(from int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.seen[min(from, len(s.seen)):])
}

func (s *trsSent) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.seen)
}

type trsRig struct {
	t        *testing.T
	ctx      context.Context
	board    *scratchDispatch
	client   *dispatch.HTTPClient
	sent     *trsSent
	pool     *store.Pool
	records  record.Store
	st       *store.Store
	sup      *supervisor
	rt       *fake.Runtime
	runner   *outbox
	w        *workflowRuntime
	queue    *taskIssueQueue
	admitted []intake.Handler
	halt     context.CancelFunc
	tokens   map[string]claim.Token
	started  map[string]record.OutboxRow
	reached  map[string]int

	parent, sibling, grandchild, cancelled, moved, newParent, team, queued, between string
}

type trsCustody struct {
	Slot    dispatch.WorkflowTaskSlot
	Attempt dispatch.WorkflowAttempt
	Launch  store.SavedTaskLaunch
}

func newTrsRig(t *testing.T) *trsRig {
	t.Helper()
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{github: blockersGitHubWithDelivery(t, true)})
	scratchProject(t, board.base, "LEGION", gcRepo)
	cfg := config.Config{Project: "LEGION", DispatchURL: board.base, DispatchTokenBroker: true}
	identity := sharedScratchBroker().withDaemonIdentity(nil)
	transport, err := settledDispatch(ctx, cfg, func(key string) string {
		value, _ := envValue(identity, key)
		return value
	}, quietLogger())
	if err != nil {
		t.Fatalf("settle the daemon's Dispatch credential: %v", err)
	}
	sent := &trsSent{next: transport}
	r := &trsRig{t: t, ctx: ctx, board: board, client: daemonDispatchClient(cfg, sent, ""), sent: sent, pool: isolatedOutboxPool(t),
		records: record.NewStore(), tokens: map[string]claim.Token{}, started: map[string]record.OutboxRow{}, reached: map[string]int{}}
	r.parent = r.open("A parent a person parks", "", true)
	r.sibling = r.open("A child that stays beneath it", r.parent, false)
	r.grandchild = r.open("An open grandchild beneath the staying child", r.sibling, false)
	r.cancelled = r.open("A child its parent gives up", r.parent, false)
	r.moved = r.open("A child a writer moves elsewhere", "", false)
	r.newParent = r.open("The parent the child moves to", "", true)
	r.team = r.open("A team that works on another tree's task", "", true)
	return r
}

func (r *trsRig) open(title, parent string, legion bool) string {
	r.t.Helper()
	body := map[string]any{"project": "LEGION", "title": title}
	if legion {
		body["labels"] = []string{dispatch.LegionLabel}
	}
	if parent != "" {
		body["parent"] = parent
	}
	var created scratchIssue
	dispatchCallAs(r.t, r.board.base, http.MethodPost, "/api/v1/issues", body, &created, asPerson)
	dispatchCallAs(r.t, r.board.base, http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]string{"status": "in_progress"}, nil, asPerson)
	return created.Key
}

func (r *trsRig) queueRoot() {
	t := r.t
	t.Helper()
	create := func(title string, labels []string) string {
		var created scratchIssue
		dispatchCallAs(t, r.board.base, http.MethodPost, "/api/v1/issues", map[string]any{"project": "LEGION", "title": title, "parent": r.moved,
			"labels": labels}, &created, asPerson)
		return created.Key
	}
	r.queued = create("A root queued beneath the child a writer moves", []string{dispatch.LegionLabel})
	r.between = create("An unlabelled issue between them", []string{})
	dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+r.between, map[string]string{"status": "backlog"}, nil, asPerson)
	dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+r.queued, map[string]string{"parent": r.between}, nil, asPerson)
	dispatchCallAs(t, r.board.base, http.MethodPatch, "/api/v1/issues/"+r.queued, map[string]string{"status": "todo"}, nil, asPerson)
	row := r.row(r.queued)
	if row.Status != "todo" || !row.HandedOver || row.Parent == nil || *row.Parent != r.between {
		t.Fatalf("premise: Dispatch shows %s as %+v, want a labelled todo beneath %s", r.queued, row, r.between)
	}
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: r.queued, Tree: r.queued, Project: "LEGION", Title: row.Title, Parent: row.Parent,
		Ancestry: []string{r.between, r.moved, r.parent}, Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: row.Rank,
		HandedOver: true, LastDispatchSeq: row.LastSeq, Repo: gcRepo, DefaultBranch: "main", GitHubRepo: gcRepo})
}

func (r *trsRig) row(key string) dispatch.Issue {
	r.t.Helper()
	row, err := r.client.IssueRow(r.ctx, key)
	if err != nil {
		r.t.Fatalf("read %s from Dispatch: %v", key, err)
	}
	return row
}

func (r *trsRig) write(key string, fields map[string]any) intake.IssueHint {
	r.t.Helper()
	before := r.row(key).LastSeq
	dispatchCallAs(r.t, r.board.base, http.MethodPatch, "/api/v1/issues/"+key, fields, nil, asPerson)
	return r.hintAfter(key, before, "issue.updated")
}

func (r *trsRig) hintAfter(key string, after int64, kind string) intake.IssueHint {
	r.t.Helper()
	for _, event := range scratchEventsOf(r.t, r.board.base, key) {
		if event.Seq <= after || event.Type != kind {
			continue
		}
		var payload struct {
			Status            string   `json:"status"`
			Changed           []string `json:"changed"`
			LegionLabelChange string   `json:"legion_label_change"`
			StatusRights      *bool    `json:"status_rights"`
		}
		if err := json.Unmarshal(event.Payload, &payload); err != nil {
			r.t.Fatalf("decode Dispatch event %d of %s: %v", event.ID, key, err)
		}
		hint := intake.IssueHint{Issue: key, Event: event.ID, Revision: event.Seq, Kind: event.Type,
			ParentChanged: slices.Contains(payload.Changed, "parent")}
		if kind == "issue.updated" {
			moved := slices.Contains(payload.Changed, "status")
			hint.Lifecycle = payload.LegionLabelChange == "removed" ||
				moved && (intake.TaskIssueParked(payload.Status) || payload.Status == "todo") ||
				!moved && payload.Status == "backlog" && payload.StatusRights != nil && *payload.StatusRights
		}
		return hint
	}
	r.t.Fatalf("Dispatch holds no %s event of %s after revision %d", kind, key, after)
	return intake.IssueHint{}
}

func (r *trsRig) seed() {
	t := r.t
	t.Helper()
	for _, key := range []string{r.parent, r.sibling, r.grandchild, r.cancelled, r.moved, r.team} {
		row := r.row(key)
		tree := r.parent
		if key == r.team {
			tree = r.team
		}
		putOutboxIssue(t, r.pool, r.records, record.Issue{Key: key, Repo: gcRepo, DefaultBranch: "main", GitHubRepo: gcRepo, Project: "LEGION",
			Tree: tree, Title: row.Title, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
			Rank: row.Rank, LastDispatchSeq: row.LastSeq, HandedOver: key == tree, Parent: row.Parent})
	}
	for index, key := range []string{r.parent, r.team} {
		if _, err := r.pool.Exec(r.ctx, `insert into slots (issue, index, admitted_at) values ($1, $2, now())`, key, index); err != nil {
			t.Fatalf("admit %s: %v", key, err)
		}
	}
	for _, key := range []string{r.sibling, r.moved, r.grandchild} {
		if _, err := r.pool.Exec(r.ctx, `insert into flow_runs (project, issue, began_at, began_by) values ('LEGION', $1, now(), 'admission')`, key); err != nil {
			t.Fatalf("open the flow run of %s: %v", key, err)
		}
	}
	r.st = outboxTreeStore(t, r.pool, r.parent, r.team)
	r.sup, r.rt = newOutboxSupervisor(t, "legion", t.TempDir())
	r.sup.deps.Store = r.st
	r.runner = &outbox{dispatchProject: "LEGION", pool: r.pool, records: r.records, supervisor: r.sup, trees: r.st, tokens: outboxTokens{},
		project: "legion", stateDir: t.TempDir(), notices: &outboxPublisher{}, now: time.Now, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
		acts: outboxActs{provision: func(_ context.Context, request workspace.Request) (workspace.Workspace, error) {
			return workspace.Workspace{Dir: t.TempDir(), Bookmark: "legion/" + request.Issue}, nil
		}}}
	r.runner.releaseOutsideForTeam = func(ctx context.Context, row record.OutboxRow, mayClose bool) error {
		r.reached[row.Issue]++
		return r.w.releaseExecutingTeamTasks(ctx, row, mayClose)
	}
	for _, key := range []string{r.parent, r.sibling, r.grandchild, r.cancelled, r.moved, r.team} {
		tree := r.parent
		if key == r.team {
			tree = r.team
		}
		r.tokens[key] = mustClaimToken(t, key, claim.RoleImplementer)
		launchedClaimAs(t, r.sup, tree, key, claim.RoleImplementer, "ses-"+key, r.tokens[key])
	}
	for _, key := range []string{r.parent, r.grandchild, r.cancelled} {
		row := mustOutboxRow(t, key, record.SuperviseRequest{Op: "start", Tree: r.parent, Role: claim.RoleImplementer, Generation: 1}, time.Now())
		enqueueOutbox(t, r.pool, r.records, row)
		if err := r.pool.QueryRow(r.ctx, `update outbox set next_at = now() + interval '1 day'
			where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' returning id`, key).Scan(&row.ID); err != nil {
			t.Fatalf("hold the queued start of %s: %v", key, err)
		}
		r.started[key] = row
	}
	r.start()
}

func (r *trsRig) start() {
	t := r.t
	t.Helper()
	engine := workflow.New(r.records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()},
		quietLogger(), workflowtest.Core)
	w := &workflowRuntime{pool: r.pool, bootStore: r.st, dispatch: r.client, dispatchProject: "LEGION", projectID: "legion", records: r.records,
		engine: engine, outbox: r.runner, log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, r.client, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	r.admitted = admit.Handlers(r.records, "LEGION", engine, admit.New(r.records, engine, 1, "LEGION", quietLogger()))
	queue.life, queue.lifecycleHandlers = life, r.admitted
	w.taskIssues = queue
	r.w, r.queue, r.halt = w, queue, cancel
}

func (r *trsRig) read(hint intake.IssueHint) {
	r.t.Helper()
	for attempt := 1; ; attempt++ {
		done := make(chan error, 1)
		if r.queue.offer(r.ctx, hint, func(err error) { done <- err }) {
			select {
			case err := <-done:
				if err != nil {
					r.t.Fatalf("the issue worker's read of %s (kind %q, event %d, revision %d): %v", hint.Issue, hint.Kind, hint.Event, hint.Revision, err)
				}
			case <-time.After(time.Minute):
				r.t.Fatalf("the issue worker did not finish its read of %s (kind %q, event %d) within a minute", hint.Issue, hint.Kind, hint.Event)
			}
			r.settle()
			return
		}
		if attempt == 3 {
			r.t.Fatalf("the issue worker refused the read of %s three times", hint.Issue)
		}
		r.settle()
	}
}

func (r *trsRig) settle() {
	r.t.Helper()
	testwait.WithinPolling(r.t, time.Minute, testwait.Poll, "the issue worker to finish every read it was given or woke", func() bool {
		r.queue.mu.Lock()
		defer r.queue.mu.Unlock()
		return len(r.queue.issues) == 0
	})
}

func (r *trsRig) restart() {
	r.t.Helper()
	r.settle()
	r.halt()
	r.start()
	if err := r.queue.readRoster(r.ctx); err != nil {
		r.t.Fatalf("the daemon's roster read after its restart: %v", err)
	}
	r.settle()
	listed, err := r.client.ListIssues(r.ctx, "LEGION", nil)
	if err != nil {
		r.t.Fatalf("list the project's issues after the restart: %v", err)
	}
	for _, summary := range listed {
		if summary.Status != record.DoneStatus {
			r.read(intake.IssueHint{Issue: summary.Key, Reload: true, Revision: summary.LastSeq})
		}
	}
}

func (r *trsRig) replayFromTheStream(hint intake.IssueHint) {
	t := r.t
	t.Helper()
	raw, found, err := r.client.IssueEvent(r.ctx, hint.Issue, hint.Event)
	if err != nil || !found {
		t.Fatalf("read the stored event %d of %s: found %t, %v", hint.Event, hint.Issue, found, err)
	}
	fact, _, err := intake.DecodeDispatchEvent("LEGION", hint.Issue, raw)
	if err != nil {
		t.Fatalf("decode the stored event %d of %s: %v", hint.Event, hint.Issue, err)
	}
	issue, ok := fact.(intake.DispatchIssue)
	if !ok {
		t.Fatalf("the stored event %d of %s decodes as %T, want an issue event", hint.Event, hint.Issue, fact)
	}
	prepared, err := r.w.prepareRepository(r.ctx, issue)
	if err != nil {
		t.Fatalf("prepare the delayed event %d of %s: %v", hint.Event, hint.Issue, err)
	}
	result, err := intake.ApplyFact(r.ctx, r.pool, "dispatch", intake.DispatchEventID(hint.Event), prepared, r.admitted...)
	if err != nil || result.Refusal != nil || result.Defect != nil {
		t.Fatalf("apply the delayed event %d of %s: %+v, %v", hint.Event, hint.Issue, result, err)
	}
	r.settle()
}

func (r *trsRig) selectTask(key string) dispatch.WorkflowTaskSlot {
	r.t.Helper()
	tasks := []dispatch.WorkflowTask{{ID: "check", Role: "tester", Type: "testing", Agent: "tester", Needs: []string{}, Merges: new(false)}}
	plan, err := r.client.PutTaskPlan(r.ctx, key, workflow.PlanID(key, 1), dispatch.TaskPlanWrite{Generation: 1, Source: "default", Group: "owner", Tasks: tasks})
	if err != nil || len(plan.Tasks) != len(tasks) {
		r.t.Fatalf("select the task of %s: %+v, %v", key, plan, err)
	}
	return r.slot(key, "check")
}

func (r *trsRig) snapshot(key string) dispatch.WorkflowSnapshot {
	r.t.Helper()
	snapshot, err := r.client.WorkflowSnapshot(r.ctx, key)
	if err != nil {
		r.t.Fatalf("read the workflow of %s: %v", key, err)
	}
	return snapshot
}

func (r *trsRig) slot(key, id string) dispatch.WorkflowTaskSlot {
	r.t.Helper()
	snapshot := r.snapshot(key)
	for _, slot := range taskSlots(snapshot) {
		if slot.ID == id {
			return slot
		}
	}
	r.t.Fatalf("the workflow of %s holds no task %s: %+v", key, id, snapshot.Tasks)
	return dispatch.WorkflowTaskSlot{}
}

func (r *trsRig) ownLaunch(key string) store.SavedTaskLaunch {
	t := r.t
	t.Helper()
	slot := r.selectTask(key)
	saved, err := r.st.ReserveTaskTake(r.ctx, key, slot.Key, slot.ReadinessRevision)
	if err != nil {
		t.Fatalf("reserve the take of %s's task: %v", key, err)
	}
	grant, err := r.client.TakeTask(r.ctx, key, slot.Key, dispatch.TaskTake{TeamRun: saved.TeamRun, RequestID: saved.RequestID,
		ReadinessRevision: saved.ReadinessRevision})
	if err != nil {
		t.Fatalf("take %s's task in Dispatch: %v", key, err)
	}
	if err := r.st.RecordTaskTake(r.ctx, saved, grant.Attempt); err != nil {
		t.Fatalf("record the take of %s's task: %v", key, err)
	}
	return r.bindLaunch(key, slot.Key, grant.Attempt, saved.TeamRun, key)
}

func (r *trsRig) outsideLaunch() store.SavedTaskLaunch {
	t := r.t
	t.Helper()
	if err := r.client.PutRoleHolders(r.ctx, r.team, []dispatch.RoleHolder{{Role: string(claim.RoleArchitect), Session: trsTeamArchitect}}); err != nil {
		t.Fatalf("record the team's architect in Dispatch: %v", err)
	}
	run, err := r.st.EnsureAdmittedTaskTeamRun(r.ctx, "LEGION", r.team)
	if err != nil || run == "" {
		t.Fatalf("open the team run of %s: %q, %v", r.team, run, err)
	}
	slot := r.selectTask(r.grandchild)
	grant, err := r.queue.takeOutsideTask(r.ctx, r.team, run, trsTeamArchitect, r.snapshot(r.grandchild), slot.Key,
		func(context.Context, string, dispatch.WorkflowTask, ghrepo.Repository) error { return nil }, func() error { return nil })
	if err != nil {
		t.Fatalf("the team's take of %s's task: %v", r.grandchild, err)
	}
	r.settle()
	if err := r.st.RememberOutsideTaskGrants(r.ctx, []store.OutsideTaskGrant{{Issue: r.grandchild, Task: slot.Key, Attempt: grant.Attempt,
		TeamRun: run, Team: r.team}}); err != nil {
		t.Fatalf("record the team's grant of %s's task: %v", r.grandchild, err)
	}
	return r.bindLaunch(r.grandchild, slot.Key, grant.Attempt, run, r.team)
}

func (r *trsRig) bindLaunch(issue, task, attempt, team, worker string) store.SavedTaskLaunch {
	t := r.t
	t.Helper()
	saved, err := r.st.ReserveTaskLaunch(r.ctx, claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: 1}, team, r.tokens[worker])
	if err != nil {
		t.Fatalf("reserve the first launch of %s's task: %v", issue, err)
	}
	snapshot := r.snapshot(issue)
	held, found := taskAttemptOf(snapshot, attempt)
	if !found {
		t.Fatalf("the workflow of %s holds no attempt %s", issue, attempt)
	}
	var slot dispatch.WorkflowTaskSlot
	for _, candidate := range taskSlots(snapshot) {
		if candidate.Key == task {
			slot = candidate
		}
	}
	binding, err := taskLaunchBinding(snapshot, held, slot, saved, taskAgentKey(snapshot, held))
	if err != nil {
		t.Fatalf("bind the first launch of %s's task: %v", issue, err)
	}
	binding.Session = "ses-" + worker
	if _, err := r.client.ConfirmTaskLaunch(r.ctx, issue, attempt, 1, binding); err != nil {
		t.Fatalf("confirm the first launch of %s's task in Dispatch: %v", issue, err)
	}
	var generation uint64
	if err := r.pool.QueryRow(r.ctx, `select generation from claims where token = $1`, r.tokens[worker]).Scan(&generation); err != nil {
		t.Fatalf("read the generation of %s's agent: %v", worker, err)
	}
	if err := r.st.BindTaskProcess(r.ctx, saved, generation); err != nil {
		t.Fatalf("bind the launch of %s's task to %s's agent: %v", issue, worker, err)
	}
	bound, err := r.st.ReadTaskLaunch(r.ctx, saved.TaskLaunch, team)
	if err != nil || bound.ProcessLocator == nil || bound.EndedAt != nil || bound.Claim != r.tokens[worker] {
		t.Fatalf("premise: the launch of %s's task is not bound to %s's live agent: %+v, %v", issue, worker, bound, err)
	}
	return bound
}

func (r *trsRig) custody(key string, launch store.SavedTaskLaunch) trsCustody {
	r.t.Helper()
	snapshot := r.snapshot(key)
	got := trsCustody{}
	for _, slot := range taskSlots(snapshot) {
		if slot.Key == launch.Task {
			got.Slot = slot
		}
	}
	got.Attempt, _ = taskAttemptOf(snapshot, launch.Attempt)
	after, err := r.st.ReadTaskLaunch(r.ctx, launch.TaskLaunch, launch.TeamRun)
	if err != nil {
		r.t.Fatalf("read the launch of %s's task: %v", key, err)
	}
	got.Launch = after
	return got
}

func (r *trsRig) cancel() intake.IssueHint {
	t := r.t
	t.Helper()
	before := r.row(r.cancelled).LastSeq
	status, answer := dispatchAnswerAs(t, r.board.base, http.MethodPost, "/api/v2/issues/"+r.cancelled+"/close", map[string]any{
		"request_id": "5d2c7f1e-8b4a-4c3e-9f61-2a7b0c9d1e53", "expected_revision": before, "reason": "The parent no longer needs this work.",
	}, asPerson)
	if status != http.StatusOK && status != http.StatusCreated {
		t.Fatalf("cancel %s in Dispatch: %d %s", r.cancelled, status, answer)
	}
	return r.hintAfter(r.cancelled, before, "issue.closed")
}

func (r *trsRig) endRows(key string) []int64 {
	r.t.Helper()
	rows, err := r.pool.Query(r.ctx, `select id from outbox where issue = $1 and kind = 'supervise' and payload->>'op' <> 'start' order by id`, key)
	if err != nil {
		r.t.Fatalf("read the supervise rows of %s: %v", key, err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		r.t.Fatalf("read the supervise rows of %s: %v", key, err)
	}
	return ids
}

func (r *trsRig) run(key string) {
	t := r.t
	t.Helper()
	r.runner.drain(context.Background(), key, []record.OutboxKind{record.OutboxKindSupervise, record.OutboxKindIssueSuspend})
	rows, err := r.pool.Query(r.ctx, `select issue || ' ' || kind || ' ' || coalesce(payload->>'op', '') || ': ' || last_error
		from outbox where kind in ('supervise', 'issue_suspend') and issue = $1 and next_at <= now() order by id`, key)
	if err != nil {
		t.Fatal(err)
	}
	left, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("rows of %s left after the launcher ran them: %q", key, left)
	}
}

func (r *trsRig) deliver(key string) []fake.Call {
	r.t.Helper()
	called := len(r.rt.Calls())
	if tag, err := r.pool.Exec(r.ctx, `update outbox set next_at = now() where id = $1`, r.started[key].ID); err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("deliver the start of %s held since before the stop: %v, %d rows", key, err, tag.RowsAffected())
	}
	r.run(key)
	return launchesSince(r.rt, r.tokens[key], called)
}

func (r *trsRig) ends(key string) int {
	token, n := r.tokens[key], 0
	for _, call := range r.rt.CallsOf("Stop") {
		if call.Locator.Claim == token {
			n++
		}
	}
	for _, call := range r.rt.CallsOf("Release") {
		if call.Released.Claim == token {
			n++
		}
	}
	return n
}

func (r *trsRig) alive(key string) bool {
	r.t.Helper()
	machine, found := r.sup.Machine(r.tokens[key])
	if !found {
		r.t.Fatalf("the launcher holds no machine for %s", key)
	}
	loc := machine.Claim().Locator
	if loc == nil {
		return false
	}
	observed, err := r.rt.Probe(r.ctx, *loc)
	return err == nil && observed.Kind == runtime.Alive
}

func (r *trsRig) recordsOf(key string) map[string]string {
	t := r.t
	t.Helper()
	rows, err := r.pool.Query(r.ctx, `select c.table_name from information_schema.columns c
		join information_schema.tables t on t.table_schema = c.table_schema and t.table_name = c.table_name
		where c.table_schema = current_schema() and c.column_name = 'issue' and t.table_type = 'BASE TABLE' order by 1`)
	if err != nil {
		t.Fatalf("list the tables that name an issue: %v", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(tables) == 0 {
		t.Fatalf("list the tables that name an issue: %v, %d tables", err, len(tables))
	}
	held := map[string]string{}
	read := func(table, query string) {
		var rows string
		if err := r.pool.QueryRow(r.ctx, query, key).Scan(&rows); err != nil {
			t.Fatalf("read the %s rows of %s: %v", table, key, err)
		}
		if rows != "[]" {
			held[table] = rows
		}
	}
	for _, table := range tables {
		if table == "linger_spared" {
			continue
		}
		read(table, fmt.Sprintf(`select coalesce(jsonb_agg(to_jsonb(r) - 'tree_epoch' order by to_jsonb(r)::text), '[]')::text from %s r where r.issue = $1`, pgx.Identifier{table}.Sanitize()))
	}
	read("issues", `select coalesce(jsonb_agg(to_jsonb(r)), '[]')::text from issues r where r.key = $1`)
	return held
}

func (r *trsRig) requireRecordsKept(stage, key string, before map[string]string) {
	r.t.Helper()
	after := r.recordsOf(key)
	tables := map[string]bool{}
	for table := range before {
		tables[table] = true
	}
	for table := range after {
		tables[table] = true
	}
	for _, table := range slices.Sorted(maps.Keys(tables)) {
		if before[table] != after[table] {
			r.t.Errorf("%s: the %s rows of %s changed:\nbefore %s\nafter  %s", stage, table, key, before[table], after[table])
		}
	}
}

func (r *trsRig) shiftEpochs(stage string) {
	t := r.t
	t.Helper()
	var named bool
	if err := r.pool.QueryRow(r.ctx, `select exists (select 1 from information_schema.columns
		where table_schema = current_schema() and table_name = 'claims' and column_name = 'tree_epoch')`).Scan(&named); err != nil {
		t.Fatalf("%s: look for the claims' tree epoch: %v", stage, err)
	}
	if named {
		if _, err := r.pool.Exec(r.ctx, `update claims set tree_epoch = tree_epoch + 17`); err != nil {
			t.Fatalf("%s: shift the claims' tree epoch: %v", stage, err)
		}
	}
	if _, err := r.st.OpenTreeLifecycle(r.ctx, "legion", r.newParent, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatalf("%s: open the lifecycle of the unrelated tree of %s: %v", stage, r.newParent, err)
	}
}

// TestAFormerParentsStopEndsOnlyWhatDispatchPlacesBeneathItThroughAReplayAndTheLastRelease runs one
// story against a scratch Dispatch, with the launcher on a fake runtime. A person's writes build the
// tree: a parent P holds a staying child S, S's open grandchild G, a child C and a child M, and Q and
// a team T are roots of their own. Each of P, S, G, C, M and T runs an agent the launcher started, and
// P, G and C each hold a start queued before the stop. M and C each work on a task their own team took
// in Dispatch, with the launch Dispatch confirmed, and T holds G's task through an outside take. A
// root R waits in the line beneath an unlabelled issue N beneath M, with its chain through P recorded.
// A person then moves M under Q, which the issue worker and the stream both read, cancels C while its
// launch works and its shutdown waits in the outbox, the engine restarts, and the event that placed M
// under P arrives late through the issue worker and through the stream. A person parks P. The launcher
// runs each issue's rows on its own, the starts queued before the stop arrive, and the cancelled
// child's shutdown runs last.
func TestAFormerParentsStopEndsOnlyWhatDispatchPlacesBeneathItThroughAReplayAndTheLastRelease(t *testing.T) {
	t.Parallel()
	r := newTrsRig(t)
	assigned := r.write(r.moved, map[string]any{"parent": r.parent})
	r.seed()
	movedLaunch := r.ownLaunch(r.moved)
	cancelledLaunch := r.ownLaunch(r.cancelled)
	outsideLaunch := r.outsideLaunch()
	r.queueRoot()

	const before = "before the move"
	original := r.recordsOf(r.moved)
	for _, table := range []string{"claims", "flow_runs", "task_agent_launches"} {
		if original[table] == "" {
			t.Fatalf("premise: %s: %s holds no %s row", before, r.moved, table)
		}
	}
	movedCustody := r.custody(r.moved, movedLaunch)
	if len(movedCustody.Attempt.Launches) != 1 || movedCustody.Attempt.Launches[0].Session != "ses-"+r.moved || movedCustody.Attempt.Launches[0].EndedAt != nil || !movedCustody.Attempt.Current {
		t.Fatalf("premise: %s: Dispatch holds %s's task as %+v, want the launch it confirmed on session ses-%s", before, r.moved, movedCustody.Attempt, r.moved)
	}
	outsideCustody := r.custody(r.grandchild, outsideLaunch)
	if outsideCustody.Attempt.TeamIssue != r.team || !outsideCustody.Attempt.Current || len(outsideCustody.Attempt.Launches) != 1 {
		t.Fatalf("premise: %s: Dispatch holds %s's task as %+v, want the attempt of %s with its confirmed launch", before, r.grandchild, outsideCustody.Attempt, r.team)
	}
	for _, key := range []string{r.parent, r.sibling, r.grandchild, r.cancelled, r.moved, r.team} {
		if !r.alive(key) || r.ends(key) != 0 {
			t.Fatalf("premise: %s: %s's original agent is alive=%t with %d ends", before, key, r.alive(key), r.ends(key))
		}
	}

	movedToQ := r.write(r.moved, map[string]any{"parent": r.newParent})
	r.read(movedToQ)
	r.replayFromTheStream(movedToQ)
	const reparented = "after the move of the child to Q, read by the issue worker and the stream"
	if got := readIssue(t, r.pool, r.moved); got == nil || got.Parent == nil || *got.Parent != r.newParent {
		t.Fatalf("premise: %s: the daemon records %s as %+v, want it under %s", reparented, r.moved, got, r.newParent)
	}
	if got := readIssue(t, r.pool, r.queued); got == nil || got.Tree != r.queued || !slices.Equal(got.Ancestry, []string{r.between, r.moved, r.newParent}) {
		t.Fatalf("premise: %s: the daemon records the queued root %s as %+v, want a root of its own with the ancestry [%s %s %s]",
			reparented, r.queued, got, r.between, r.moved, r.newParent)
	}
	original["issues"] = r.recordsOf(r.moved)["issues"]
	r.requireRecordsKept(reparented, r.moved, original)
	queued := r.recordsOf(r.queued)
	closed := r.cancel()
	r.read(closed)
	const cancelled = "after the cancellation of the child"
	if row := r.row(r.cancelled); row.Status != record.DoneStatus || row.CancelledCloseSeq != closed.Revision {
		t.Fatalf("%s: Dispatch shows %s as %s with its cancelled close at %d, want done and cancelled at %d", cancelled, r.cancelled, row.Status, row.CancelledCloseSeq, closed.Revision)
	}
	cancelledCustody := r.custody(r.cancelled, cancelledLaunch)
	if cancelledCustody.Slot.Key != cancelledLaunch.Task || cancelledCustody.Attempt.ID != cancelledLaunch.Attempt {
		t.Fatalf("%s: Dispatch holds %s's task as %+v, want the task it selected, taken on attempt %s", cancelled, r.cancelled, cancelledCustody, cancelledLaunch.Attempt)
	}
	pending := r.endRows(r.cancelled)
	if len(pending) == 0 {
		t.Fatalf("%s: the launcher holds no shutdown of %s's original agent", cancelled, r.cancelled)
	}
	if !r.alive(r.cancelled) || r.ends(r.cancelled) != 0 {
		t.Fatalf("%s: %s's original agent, whose shutdown waits, is alive=%t with %d ends", cancelled, r.cancelled, r.alive(r.cancelled), r.ends(r.cancelled))
	}

	r.shiftEpochs("before the restart")
	r.restart()
	r.read(assigned)
	r.replayFromTheStream(assigned)
	const replayed = "after the move to Q, the engine's restart and the late arrival of the event that placed the child under P"
	if row := r.row(r.moved); row.Parent == nil || *row.Parent != r.newParent {
		t.Fatalf("%s: Dispatch shows %s under %v, want %s", replayed, r.moved, row.Parent, r.newParent)
	}
	children, err := r.client.ListChildren(r.ctx, r.parent)
	if err != nil {
		t.Fatalf("%s: list the children of %s: %v", replayed, r.parent, err)
	}
	if slices.ContainsFunc(children, func(child dispatch.IssueSummary) bool { return child.Key == r.moved }) {
		t.Fatalf("%s: Dispatch lists %s among the children of %s", replayed, r.moved, r.parent)
	}
	r.requireRecordsKept(replayed, r.moved, original)
	r.requireRecordsKept(replayed, r.queued, queued)
	if got := r.custody(r.moved, movedLaunch); !reflect.DeepEqual(got, movedCustody) {
		t.Errorf("%s: %s's task stands in Dispatch and the store as %+v, want it as it was: %+v", replayed, r.moved, got, movedCustody)
	}

	r.shiftEpochs("before the stop")
	parked := r.write(r.parent, map[string]any{"status": "backlog"})
	r.read(parked)
	const stopped = "after the person parked P"
	for _, key := range []string{r.sibling, r.grandchild} {
		if got := readIssue(t, r.pool, key); got == nil || got.StoppedBy != r.parent {
			t.Errorf("%s: %s, open beneath P in Dispatch, stands as %+v, want it stopped by %s", stopped, key, got, r.parent)
		}
	}
	if got := readIssue(t, r.pool, r.moved); got == nil || got.StoppedBy != "" {
		t.Errorf("%s: %s, beneath Q in Dispatch, stands as %+v, want no stop of P on it", stopped, r.moved, got)
	}
	r.requireRecordsKept(stopped, r.moved, original)
	if got := r.endRows(r.cancelled); !slices.Equal(got, pending) {
		t.Errorf("%s: the shutdown rows of the cancelled %s are %v, want the rows %v held since its cancellation, still pending", stopped, r.cancelled, got, pending)
	}
	if got := readIssue(t, r.pool, r.cancelled); got == nil || got.StoppedBy != "" {
		t.Errorf("%s: the cancelled %s stands as %+v, want it unmarked: the stop passes a closed child", stopped, r.cancelled, got)
	}

	sentBefore := r.sent.count()
	order := []string{r.grandchild, r.sibling, r.parent}
	for i, key := range order {
		r.run(key)
		ran := "after the launcher ran the stop rows of " + key
		if got := r.ends(key); got == 0 || r.alive(key) {
			t.Errorf("%s: the launcher ended %s's original agent %d times and it is alive=%t, want it ended", ran, key, got, r.alive(key))
		}
		for _, later := range order[i+1:] {
			if !r.alive(later) {
				t.Errorf("%s: %s's original agent, whose rows have not run, is not alive; want each stop row to settle on its own", ran, later)
			}
		}
	}
	r.run(r.moved)
	r.run(r.team)
	const ended = "after the launcher ran the rows of the stop"
	if got := r.ends(r.moved); got != 0 || !r.alive(r.moved) {
		t.Errorf("%s: the moved %s's original agent took %d ends and is alive=%t, want it running untouched", ended, r.moved, got, r.alive(r.moved))
	}
	if r.reached[r.grandchild] == 0 {
		t.Fatalf("%s: the suspension of %s never reached the outbox's outside release", ended, r.grandchild)
	}
	for _, request := range r.sent.since(sentBefore) {
		if strings.Contains(request, "/release/") {
			t.Errorf("%s: Dispatch received %q, want no release of %s's task from its outside team", ended, request, r.grandchild)
		}
	}
	if got := r.custody(r.grandchild, outsideLaunch); !reflect.DeepEqual(got, outsideCustody) {
		t.Errorf("%s: %s's task stands in Dispatch and the store as %+v, want the outside team's original attempt as it was: %+v", ended, r.grandchild, got, outsideCustody)
	}
	if got := r.ends(r.team); got != 0 || !r.alive(r.team) {
		t.Errorf("%s: the outside team's agent running %s's task took %d ends and is alive=%t, want it running on its original attempt", ended, r.grandchild, got, r.alive(r.team))
	}
	if got := readIssue(t, r.pool, r.team); got == nil || got.StoppedBy != "" {
		t.Errorf("%s: the outside team %s stands as %+v, want it unstopped", ended, r.team, got)
	}

	const delivered = "after the launcher took the starts queued before the stop"
	for _, key := range []string{r.parent, r.grandchild} {
		if launches := r.deliver(key); len(launches) != 0 {
			t.Errorf("%s: the start queued for %s before the stop launched %+v, want it to take no work", delivered, key, launches)
		}
	}
	if got := r.ends(r.moved); got != 0 || !r.alive(r.moved) {
		t.Errorf("%s: the moved %s's original agent took %d ends and is alive=%t, want it running untouched", delivered, r.moved, got, r.alive(r.moved))
	}
	r.requireRecordsKept(delivered, r.moved, original)
	if got := r.endRows(r.cancelled); !slices.Equal(got, pending) || !r.alive(r.cancelled) || r.ends(r.cancelled) != 0 {
		t.Errorf("%s: the cancelled %s has shutdown rows %v (want %v) and its original agent is alive=%t with %d ends; want it live until the release",
			delivered, r.cancelled, got, pending, r.alive(r.cancelled), r.ends(r.cancelled))
	}
	if row := r.row(r.cancelled); row.Status != record.DoneStatus {
		t.Errorf("%s: Dispatch shows the cancelled %s as %s, want it still done", delivered, r.cancelled, row.Status)
	}

	r.run(r.cancelled)
	const released = "after the cancelled child's held shutdown was released"
	if got := r.ends(r.cancelled); got != 1 || r.alive(r.cancelled) {
		t.Errorf("%s: the launcher ended %s's original agent %d times and it is alive=%t, want it ended once", released, r.cancelled, got, r.alive(r.cancelled))
	}
	if launches := r.deliver(r.cancelled); len(launches) != 0 {
		t.Errorf("%s: the start queued for the cancelled %s before the stop launched %+v, want it to take no work", released, r.cancelled, launches)
	}
	if got := r.ends(r.moved); got != 0 || !r.alive(r.moved) {
		t.Errorf("%s: the moved %s's original agent took %d ends and is alive=%t, want it running untouched", released, r.moved, got, r.alive(r.moved))
	}
	if got := r.custody(r.moved, movedLaunch); !reflect.DeepEqual(got, movedCustody) {
		t.Errorf("%s: %s's task stands in Dispatch and the store as %+v, want it as it was: %+v", released, r.moved, got, movedCustody)
	}
	if got := r.ends(r.team); got != 0 || !r.alive(r.team) {
		t.Errorf("%s: the outside team's agent took %d ends and is alive=%t, want it on its original attempt", released, got, r.alive(r.team))
	}
}
