package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const reconcileRunning, reconcileWaiting = "CAPTURE-960", "CAPTURE-961"

var (
	aPerson  = dispatch.Actor{Kind: "user", ID: "a-person"}
	aSession = dispatch.Actor{Kind: "session", ID: "ses_worker"}
)

type droppingDispatch struct {
	eventLogDispatch
	mu       sync.Mutex
	listings int
	rowReads map[string]int
	links    map[string][]dispatch.IssueLink
	rowErrs  map[string]error
	logDelay time.Duration
	onLog    func(key string)
}

func (d *droppingDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listings++
	return slices.Clone(d.listed), nil
}

func (d *droppingDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.rowReads == nil {
		d.rowReads = map[string]int{}
	}
	d.rowReads[key]++
	if err := d.rowErrs[key]; err != nil {
		return dispatch.Issue{}, err
	}
	at := slices.IndexFunc(d.listed, func(summary dispatch.IssueSummary) bool { return summary.Key == key })
	if at < 0 {
		return dispatch.Issue{}, &dispatch.Error{Status: 404, Code: "NOT_FOUND", Message: "no issue " + key}
	}
	summary := d.listed[at]
	return dispatch.Issue{Key: summary.Key, Project: "CAPTURE", Title: summary.Title, Status: summary.Status, Parent: summary.Parent, Rank: summary.Rank,
		Labels: summary.Labels, HandedOver: summary.HandedOver, LastSeq: summary.LastSeq, ResolvedRepo: summary.ResolvedRepo,
		Links: slices.Clone(d.links[key]), LinksKnown: true}, nil
}

func (d *droppingDispatch) EventsAfter(_ context.Context, key string, after int64) ([]json.RawMessage, error) {
	d.mu.Lock()
	if d.logReads == nil {
		d.logReads = map[string]int{}
	}
	d.logReads[key]++
	if err := d.logErrs[key]; err != nil {
		d.mu.Unlock()
		return nil, err
	}
	var events []json.RawMessage
	for _, raw := range d.logs[key] {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			d.mu.Unlock()
			return nil, err
		}
		if event.Seq > after {
			events = append(events, raw)
		}
	}
	delay, hook := d.logDelay, d.onLog
	d.onLog = nil
	d.mu.Unlock()
	time.Sleep(delay)
	if hook != nil {
		hook(key)
	}
	return events, nil
}

func (d *droppingDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return storedEvent(d.logs[key], key, id)
}

// ListChildren answers the children of parent from the stand-in's listing, as Dispatch's read of an
// issue's children does: the issue worker's stop walks them (workflow.StopWalk).
func (d *droppingDispatch) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var children []dispatch.IssueSummary
	for _, summary := range d.listed {
		if summary.Parent != nil && *summary.Parent == parent {
			children = append(children, summary)
		}
	}
	return children, nil
}

func (d *droppingDispatch) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return rankFromListing(project, returned, starting, holding, waiting, d.listed), nil
}

func (d *droppingDispatch) reads() (int, map[string]int, map[string]int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.listings, maps.Clone(d.rowReads), maps.Clone(d.logReads)
}

func (d *droppingDispatch) move(t *testing.T, key, changed string, change func(*dispatch.IssueSummary)) intake.DispatchIssue {
	t.Helper()
	return d.moveBy(t, key, changed, aPerson, change)
}

func (d *droppingDispatch) moveBy(t *testing.T, key, changed string, by dispatch.Actor, change func(*dispatch.IssueSummary)) intake.DispatchIssue {
	t.Helper()
	return d.moveWith(t, key, changed, by, nil, change)
}

func (d *droppingDispatch) moveWith(t *testing.T, key, changed string, by dispatch.Actor, extra map[string]any, change func(*dispatch.IssueSummary)) intake.DispatchIssue {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	at := slices.IndexFunc(d.listed, func(summary dispatch.IssueSummary) bool { return summary.Key == key })
	if at < 0 {
		t.Fatalf("the stand-in Dispatch shows no %s", key)
	}
	summary := d.listed[at]
	change(&summary)
	summary.LastSeq++
	d.listed[at] = summary
	labels := []string{}
	if summary.HandedOver {
		labels = []string{dispatch.LegionLabel}
	}
	externalLinks := []any{}
	for _, link := range d.links[key] {
		externalLinks = append(externalLinks, map[string]any{"url": link.URL, "kind": link.Kind})
	}
	payload := map[string]any{"key": key, "status": summary.Status, "title": summary.Title, "rank": summary.Rank, "labels": labels,
		"resolved_repo": summary.ResolvedRepo, "external_links": externalLinks, "changed": []string{changed}}
	if summary.Parent != nil {
		payload["parent"] = *summary.Parent
	}
	maps.Copy(payload, extra)
	raw := issueEvent(key, summary.LastSeq, "issue.updated", by, payload)
	if d.logs == nil {
		d.logs = map[string][]json.RawMessage{}
	}
	d.logs[key] = append(d.logs[key], raw)
	fact, _, err := intake.DecodeDispatchEvent("CAPTURE", key, raw)
	if err != nil {
		t.Fatalf("decode the event of %s's move: %v", key, err)
	}
	issue, ok := fact.(intake.DispatchIssue)
	if !ok {
		t.Fatalf("the event of %s's move decodes to %T, want an issue fact", key, fact)
	}
	return issue
}

func (d *droppingDispatch) assertNoWrite(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.statuses) != 0 || len(d.handOvers) != 0 || len(d.messages) != 0 {
		t.Fatalf("the daemon wrote to Dispatch: statuses %v, hand-overs %v, messages %v", d.statuses, d.handOvers, d.messages)
	}
}

type issueReconcileRig struct {
	w      *workflowRuntime
	client *droppingDispatch
	logs   *syncBuffer
	stream jetstream.JetStream
}

func newIssueReconcileRig(t *testing.T) *issueReconcileRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	consumers, stream := bootClaimConsumersOn(t, pool)
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: reconcileRunning, Tree: reconcileRunning, Project: "CAPTURE", Title: reconcileRunning,
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true,
		LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	putOutboxIssue(t, pool, records, record.Issue{Key: reconcileWaiting, Tree: reconcileWaiting, Project: "CAPTURE", Title: reconcileWaiting,
		Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true,
		LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: reconcileRunning, Index: 0, AdmittedAt: catchUpClock()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "CAPTURE", reconcileRunning)
	})
	client := &droppingDispatch{}
	client.listed = []dispatch.IssueSummary{
		{Key: reconcileRunning, ResolvedRepo: "acme/widgets", Title: reconcileRunning, Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1},
		{Key: reconcileWaiting, ResolvedRepo: "acme/widgets", Title: reconcileWaiting, Status: "todo", Rank: "B", HandedOver: true, LastSeq: 1},
	}
	repos := newRepositories("CAPTURE", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, logger, workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", logger)
	return &issueReconcileRig{client: client, logs: logs, stream: stream, w: &workflowRuntime{
		pool: pool, records: records, admission: admission, engine: engine, handlers: []intake.Handler{engine, admission},
		repositories: repos, defaultBranches: branches, dispatch: client, dispatchProject: "CAPTURE", bootID: "reconcile-boot",
		log: logger, consumers: consumers, installs: &installations{}, issueReconcileWake: make(chan struct{}, 1),
	}}
}

func (r *issueReconcileRig) refresh(t *testing.T) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.w.refreshRepositories(ctx)
	}()
	stop = func() {
		cancel()
		testwait.Receive(t, "the refresher to end", done)
	}
	t.Cleanup(stop)
	return stop
}

// resumeAsTheIssueWorker is the issue worker's custody write ahead of a todo of the stopped key: it
// clears the stop before the workflow applies the move.
func resumeAsTheIssueWorker(t *testing.T, pool *store.Pool, key string) {
	t.Helper()
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		_, err := records.ResumeStopped(ctx, tx, key)
		return err
	})
}

// deliver applies event as the issue worker applies it: for a root that has run, with the read of
// its event log since its record, which found no close, and, for a todo the record has not passed
// that moves a stopped issue back, after the custody write that clears the stop.
func (r *issueReconcileRig) deliver(t *testing.T, id string, event intake.DispatchIssue) {
	t.Helper()
	if recorded := readIssue(t, r.w.pool, event.Key); recorded != nil {
		if recorded.TaskRootNeedsHistory(event.Seq) {
			event.TaskRootHistory = &intake.TaskRootHistoryRead{After: recorded.LastDispatchSeq, Through: event.Seq}
		}
		if recorded.StoppedBy != "" && recorded.Behind(event.Seq) && workflow.TodoMoveClearsStop(*recorded, event) &&
			(recorded.StopSeq == 0 || recorded.TodoClearsHold(event.Seq)) {
			resumeAsTheIssueWorker(t, r.w.pool, event.Key)
		}
	}
	if _, err := intake.ApplyFact(context.Background(), r.w.pool, "dispatch", id, event, r.w.handlers...); err != nil {
		t.Fatalf("deliver %s: %v", id, err)
	}
	settleOwedPasses(t, r.w.pool, r.w.handlers...)
	drainFixtureRank(t, r.w.pool, r.w.admission, r.w.dispatch, r.w.handlers...)
}

func (r *issueReconcileRig) repairsLogged(t *testing.T) []map[string]any {
	t.Helper()
	return loggedMessages(t, r.logs.String(), issueRepairedLine)
}

func (r *issueReconcileRig) repaired(t *testing.T, key, field string) bool {
	t.Helper()
	return slices.ContainsFunc(r.repairsLogged(t), func(line map[string]any) bool { return line["issue"] == key && line["field"] == field })
}

func (r *issueReconcileRig) assertRepaired(t *testing.T, key, field, recorded, now string, keys ...string) {
	t.Helper()
	keys = append(keys, key)
	lines := r.repairsLogged(t)
	found := false
	for i, line := range lines {
		issue, _ := line["issue"].(string)
		if !slices.Contains(keys, issue) || line["repairs_total"] != float64(i+1) {
			t.Fatalf("repair line %d = %v, want one of %v counting %d:\n%s", i, line, keys, i+1, r.logs.String())
		}
		found = found || issue == key && line["field"] == field && line["recorded"] == recorded && line["now"] == now
	}
	if !found {
		t.Fatalf("the repair lines = %v, want one of %s's %s from %q to %q:\n%s", lines, key, field, recorded, now, r.logs.String())
	}
	if got := r.w.issueRepairs.Load(); got != uint64(len(lines)) {
		t.Fatalf("the reconcile counted %d repairs, want the %d it logged", got, len(lines))
	}
}

// pagedEventsDispatch is the rig's stand-in Dispatch with the paged read of an issue's event log
// that the issue worker makes. It serves the log as EventsAfter does, with that read's count,
// failure, delay and hook, one page for each read.
type pagedEventsDispatch struct{ *droppingDispatch }

func (d pagedEventsDispatch) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	events, err := d.EventsAfter(ctx, key, after)
	if err != nil {
		return dispatch.EventPage{}, err
	}
	return storedEventsPage(key, after, events)
}

// reconcileTasks answers the workflow of each issue from the stand-in Dispatch's listing, as
// Dispatch's workflow read does (backlogStopTasks, without its people block).
type reconcileTasks struct {
	dispatch.TaskIssueClient
	client *droppingDispatch
}

func (c reconcileTasks) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	c.client.mu.Lock()
	listed := slices.Clone(c.client.listed)
	c.client.mu.Unlock()
	at := slices.IndexFunc(listed, func(summary dispatch.IssueSummary) bool { return summary.Key == key })
	if at < 0 {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no issue " + key}
	}
	summary := listed[at]
	open := summary.Status != record.DoneStatus
	var parent *dispatch.WorkflowTaskReference
	if summary.Parent != nil {
		parent = &dispatch.WorkflowTaskReference{Issue: *summary.Parent}
	}
	rank := summary.Rank
	return dispatch.WorkflowSnapshot{Issue: key, Project: "CAPTURE", Revision: summary.LastSeq, Open: open, Status: summary.Status,
		Labeled: summary.HandedOver, Parent: parent, Admission: dispatch.WorkflowAdmission{Rank: &rank,
			Eligible: open && summary.HandedOver && !dispatch.Parked(summary.Status) && summary.Status != "triage"}}, nil
}

func (reconcileTasks) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (reconcileTasks) PutTaskPlan(_ context.Context, issue, _ string, _ dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "the stand-in Dispatch selects no plan for " + issue}
}

// onTheTaskPath wires the rig's task workflow as configureTaskWorkflow wires every daemon's: a task
// issue queue that applies each snapshot with applyTaskSnapshot, the lifecycle handlers, the retained
// roster of slotted issues and admission's task reads (newBacklogStopRig wires the same). The
// reconcile and the boot then take their listings down the task admission's path, as in production.
func (r *issueReconcileRig) onTheTaskPath(t *testing.T) {
	t.Helper()
	w := r.w
	w.dispatch = pagedEventsDispatch{r.client}
	tasks := reconcileTasks{client: r.client}
	life, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	w.life = life
	w.bootStore = openOutboxStore(t, w.pool)
	queue, err := newTaskIssueQueue(w, tasks, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
		return w.applyTaskSnapshot(ctx, snapshot, tasks, nil)
	})
	if err != nil {
		t.Fatalf("open the task issue queue: %v", err)
	}
	queue.lifecycleHandlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
	queue.retained = func(ctx context.Context, project string) ([]string, error) {
		return store.ReadOnly(ctx, w.pool, "read the project's admitted task issues", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
			rows, err := tx.Query(ctx, `select s.issue from slots s join issues i on i.key = s.issue
				where i.project = $1 order by s.index, s.issue`, project)
			if err != nil {
				return nil, err
			}
			return pgx.CollectRows(rows, pgx.RowTo[string])
		})
	}
	queue.life = life
	w.taskIssues = queue
	w.admission.UseTaskReader(w.readAdmittedTask)
	w.admission.UseTaskAdmission(tasks.WorkflowSnapshot, w.wakeIssueReconcile)
	w.admission.UseTaskWorkReadiness(w.taskWorkNeedsSlot)
	w.admission.UseTaskWaitOwnership(w.ownsStandingAdmissionWait)
}

// settle runs, as the daemon's own loops run them, what the task path left owed: each reconcile the
// task queue took on (backlogStopRig.settle) and each admission pass (payOwedAsTheDaemon).
func (r *issueReconcileRig) settle(t *testing.T, id string) {
	t.Helper()
	q := r.w.taskIssues
	testwait.Eventually(t, "the task queue to settle", func() bool {
		q.mu.Lock()
		idle := len(q.issues) == 0 && len(q.retryReads) == 0 && !q.retryRoster
		q.mu.Unlock()
		if !idle {
			q.retry(t.Context())
		}
		return idle
	})
	r.payOwedAsTheDaemon(t, id)
}

// payOwedAsTheDaemon pays each admission pass the rig owes as the daemon's owed-pass loop pays it
// (wakeForOwedPasses, applyOwedAdmissionPass): that pass settles the retained listing that holds the
// listed status of an issue whose record shows another.
func (r *issueReconcileRig) payOwedAsTheDaemon(t *testing.T, id string) {
	t.Helper()
	ctx := pg.Worker(t.Context(), pg.ClassSupervise)
	for paid := 0; ; paid++ {
		owed, settled, last := r.w.admission.OwedPasses()
		if owed <= settled {
			return
		}
		if paid == 3 {
			t.Fatalf("the owed passes after %s did not settle: owed %d, paid %d", id, owed, settled)
		}
		if _, err := r.w.applyOwedAdmissionPass(ctx, fmt.Sprintf("owed-pass:%s:%d", id, paid), intake.OwedPass{Since: last.Began}); err != nil {
			t.Fatalf("pay the owed pass %d after %s: %v", paid, id, err)
		}
	}
}

// receive hands the notification of a stored Dispatch event to the issue worker, as the intake hands
// every Dispatch issue notification over on the task path (intake/task_issue.go handoffIssue): the
// worker reads the workflow Dispatch shows now and takes the event's lifecycle change at its own
// event (taskIssueQueue.reconcile). It then settles what the worker left owed.
func (r *issueReconcileRig) receive(t *testing.T, event intake.DispatchIssue) {
	t.Helper()
	r.client.mu.Lock()
	raw, found, err := storedEvent(r.client.logs[event.Key], event.Key, 1000+event.Seq)
	r.client.mu.Unlock()
	if err != nil || !found {
		t.Fatalf("the stand-in Dispatch stores no event at %d of %s (%v), so there is nothing to hand to the issue worker", event.Seq, event.Key, err)
	}
	hint := notificationHint(t, event, raw)
	if err := r.w.taskIssues.reconcile(t.Context(), hint); err != nil {
		t.Fatalf("the issue worker's reconcile of %+v: %v", hint, err)
	}
	r.settle(t, deliveredID(event))
}

// receiveStopNotice stores the notice Dispatch writes into the log of each open descendant of a parked
// issue (stop.reached, by the parked issue at its status event bySeq), then hands it to the issue
// worker as its notification. The worker's custody write holds the descendant at that event
// (applyStopReached, HoldStopSeq), and only a todo after it clears the stop (record.TodoClearsHold).
func (r *issueReconcileRig) receiveStopNotice(t *testing.T, key, by string, bySeq int64) {
	t.Helper()
	r.client.mu.Lock()
	at := slices.IndexFunc(r.client.listed, func(summary dispatch.IssueSummary) bool { return summary.Key == key })
	if at < 0 {
		r.client.mu.Unlock()
		t.Fatalf("the stand-in Dispatch shows no %s", key)
	}
	r.client.listed[at].LastSeq++
	seq := r.client.listed[at].LastSeq
	if r.client.logs == nil {
		r.client.logs = map[string][]json.RawMessage{}
	}
	r.client.logs[key] = append(r.client.logs[key], issueEvent(key, seq, intake.StopReachedEventType, aPerson,
		map[string]any{"by": by, "by_seq": bySeq, "cause": "backlog"}))
	r.client.mu.Unlock()
	hint := intake.IssueHint{Issue: key, Kind: intake.StopReachedEventType, Event: 1000 + seq, Revision: seq}
	if err := r.w.taskIssues.reconcile(t.Context(), hint); err != nil {
		t.Fatalf("the issue worker's reconcile of the stop notice %+v: %v", hint, err)
	}
	r.settle(t, fmt.Sprintf("stop-notice:%s:%d", key, seq))
}

type reconcileView struct {
	Phase           phase.Phase
	Status          string
	DispatchStatus  string
	LastDispatchSeq int64
	OwnState        record.IssueState
	HandedOver      bool
	Lingers         bool
	Slot            bool
}

func viewOf(t *testing.T, pool *store.Pool, key string) reconcileView {
	t.Helper()
	var view reconcileView
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		view = reconcileView{Phase: issue.Phase, Status: issue.Status, DispatchStatus: issue.DispatchStatus, LastDispatchSeq: issue.LastDispatchSeq,
			OwnState: issue.OwnState, HandedOver: issue.HandedOver, Lingers: issue.LingerUntil != nil}
		slots, err := records.Slots(ctx, tx)
		view.Slot = slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == key })
		return err
	})
	return view
}

func runOrSkip(t *testing.T, name, without string, f func(t *testing.T)) bool {
	t.Helper()
	var skipped bool
	passed := t.Run(name, func(t *testing.T) {
		defer func() { skipped = t.Skipped() }()
		f(t)
	})
	if passed && skipped {
		t.Skipf("the subtest %q skipped, its reason on its own line, so %s", name, without)
	}
	return passed
}

func eventPath(t *testing.T, name, key string, path func(t *testing.T, rig *issueReconcileRig)) reconcileView {
	t.Helper()
	var view reconcileView
	if !runOrSkip(t, name, "there is no view of "+key+" to hold this test to", func(t *testing.T) {
		rig := newIssueReconcileRig(t)
		path(t, rig)
		view = viewOf(t, rig.w.pool, key)
	}) {
		t.FailNow()
	}
	return view
}

func TestALostBacklogMoveStopsTheIssueWhenTheIntakeGivesUpItsEvent(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }

	want := eventPath(t, "the delivered backlog", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "backlog", delivered.client.move(t, reconcileRunning, "status", backlog))
	})
	if want.Slot || want.DispatchStatus != "backlog" || want.Phase == phase.Implementing {
		t.Fatalf("the delivered backlog leaves %s at %+v, want it out of implementing with Dispatch's backlog and no slot", reconcileRunning, want)
	}

	// The give-up's read takes the backlog down the daemon's task path (applyUnseenListedStatus), which
	// stops the issue as the delivered event does and logs no repair line. It reads the issue's row
	// twice: the give-up's own read, and the stop's check after its read of the root's log that Dispatch
	// still shows the root at that status and revision (recoverVerifiedCloseBeforeTaskStop).
	rig := newIssueReconcileRig(t)
	rig.onTheTaskPath(t)
	rig.client.move(t, reconcileRunning, "status", backlog)
	stop := rig.refresh(t)
	rig.w.wakeIssueReconcile(reconcileRunning)
	testwait.Eventually(t, "the reconcile's stop of "+reconcileRunning, func() bool { return viewOf(t, rig.w.pool, reconcileRunning).DispatchStatus == "backlog" })
	stop()
	rig.settle(t, "backlog")
	if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
		t.Fatalf("%s after the reconcile = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
	}
	if listings, rows, _ := rig.client.reads(); listings != 0 || !maps.Equal(rows, map[string]int{reconcileRunning: 2}) {
		t.Fatalf("the give-up's pass read %d listings and the rows %v, want no listing and %s's row twice, the give-up's and its stop's", listings, rows, reconcileRunning)
	}
	rig.client.assertNoWrite(t)
}

func TestALostLabelRemovalStopsTheWaitingRootOnTheConsumerGapsRead(t *testing.T) {
	t.Parallel()
	unlabel := func(summary *dispatch.IssueSummary) { summary.HandedOver = false }
	done := func(summary *dispatch.IssueSummary) { summary.Status = record.DoneStatus }

	if got := eventPath(t, "the control, its label in place", reconcileWaiting, func(t *testing.T, control *issueReconcileRig) {
		control.deliver(t, "done", control.client.move(t, reconcileRunning, "status", done))
	}); !got.Slot {
		t.Fatalf("%s with its label, once %s closed = %+v, want it started on the freed slot: the control cannot fail", reconcileWaiting, reconcileRunning, got)
	}

	want := eventPath(t, "the delivered label removal", reconcileWaiting, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "unlabel", delivered.client.move(t, reconcileWaiting, "labels", unlabel))
	})
	if want.HandedOver || want.LastDispatchSeq != 2 {
		t.Fatalf("the delivered label removal leaves %s at %+v, want it without the label at sequence 2", reconcileWaiting, want)
	}

	rig := newIssueReconcileRig(t)
	rig.client.move(t, reconcileWaiting, "labels", unlabel)
	stop := rig.refresh(t)
	rig.w.wakeIssueRelist()
	testwait.Eventually(t, "the reconcile's repair of "+reconcileWaiting, func() bool { return rig.repaired(t, reconcileWaiting, "label") })
	stop()
	if got := viewOf(t, rig.w.pool, reconcileWaiting); got != want {
		t.Fatalf("%s after the reconcile = %+v, want it as the delivered event leaves it, %+v", reconcileWaiting, got, want)
	}
	if listings, _, _ := rig.client.reads(); listings != 1 {
		t.Fatalf("the gap's pass read %d listings, want one", listings)
	}
	rig.assertRepaired(t, reconcileWaiting, "label", "true", "false")

	rig.deliver(t, "done", rig.client.move(t, reconcileRunning, "status", done))
	if got := viewOf(t, rig.w.pool, reconcileWaiting); got.Slot || got.Phase != phase.Admitted {
		t.Fatalf("%s once %s closed = %+v, want it left unstarted, with no slot: its label is off", reconcileWaiting, reconcileRunning, got)
	}
	rig.client.assertNoWrite(t)
}

func TestALostDoneClosesTheIssueInTheDaemonsRecord(t *testing.T) {
	t.Parallel()
	done := func(summary *dispatch.IssueSummary) { summary.Status = record.DoneStatus }

	want := eventPath(t, "the delivered done", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "done", delivered.client.move(t, reconcileRunning, "status", done))
	})
	if want.Phase != phase.Done || want.Status != record.DoneStatus || want.DispatchStatus != record.DoneStatus || want.Slot {
		t.Fatalf("the delivered done leaves %s at %+v, want it done, with Dispatch's done and no slot", reconcileRunning, want)
	}

	rig := newIssueReconcileRig(t)
	rig.client.move(t, reconcileRunning, "status", done)
	stop := rig.refresh(t)
	rig.w.wakeIssueReconcile(reconcileRunning)
	testwait.Eventually(t, "the reconcile's repair of "+reconcileRunning, func() bool { return rig.repaired(t, reconcileRunning, "status") })
	stop()
	if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
		t.Fatalf("%s after the reconcile = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
	}
	rig.assertRepaired(t, reconcileRunning, "status", "in_progress", record.DoneStatus)
	rig.client.assertNoWrite(t)
}

func TestAReconcileWithNothingChangedAppliesNothing(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	before := map[string]*record.Issue{reconcileRunning: readIssue(t, rig.w.pool, reconcileRunning), reconcileWaiting: readIssue(t, rig.w.pool, reconcileWaiting)}
	rows := outboxRows(t, rig.w.pool)

	if left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil); left.all || len(left.issues) != 0 {
		t.Fatalf("the pass left %+v owed, want nothing", left)
	}

	if listings, _, logReads := rig.client.reads(); listings != 1 || len(logReads) != 0 {
		t.Fatalf("the pass read %d listings and the event logs %v, want the listing once and no log", listings, logReads)
	}
	for key, was := range before {
		if now := readIssue(t, rig.w.pool, key); !reflect.DeepEqual(now, was) {
			t.Fatalf("%s after the pass = %+v, want it as it stood, %+v", key, now, was)
		}
	}
	if now := outboxRows(t, rig.w.pool); now != rows {
		t.Fatalf("the pass left %d outbox rows, want the %d before it", now, rows)
	}
	if lines := rig.repairsLogged(t); len(lines) != 0 || rig.w.issueRepairs.Load() != 0 {
		t.Fatalf("the pass logged repairs %v and counted %d, want none", lines, rig.w.issueRepairs.Load())
	}
	rig.client.assertNoWrite(t)
}

// TestEachWakeReadsWhatItsLossOwes holds the daemon's task path to its reads: a give-up reads its own
// issue's row, and its stop reads that row again after its read of the root's log
// (recoverVerifiedCloseBeforeTaskStop); a consumer gap reads the listing, whose statuses the task
// admission takes with Dispatch's workflow read (applyUnseenListedStatus) rather than a row read of
// each issue.
func TestEachWakeReadsWhatItsLossOwes(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.onTheTaskPath(t)
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
	rig.client.move(t, reconcileWaiting, "labels", func(summary *dispatch.IssueSummary) { summary.HandedOver = false })
	stop := rig.refresh(t)

	rig.w.wakeIssueReconcile(reconcileRunning)
	testwait.Eventually(t, "the give-up's stop of "+reconcileRunning, func() bool { return viewOf(t, rig.w.pool, reconcileRunning).DispatchStatus == "backlog" })
	if got := viewOf(t, rig.w.pool, reconcileWaiting); !got.HandedOver || got.LastDispatchSeq != 1 {
		t.Fatalf("%s after the give-up of %s's event = %+v, want it as it stood: the give-up owes its issue alone", reconcileWaiting, reconcileRunning, got)
	}

	rig.w.wakeIssueRelist()
	testwait.Eventually(t, "the gap's label removal of "+reconcileWaiting, func() bool { return !viewOf(t, rig.w.pool, reconcileWaiting).HandedOver })
	stop()
	if listings, rows, _ := rig.client.reads(); listings != 1 || !maps.Equal(rows, map[string]int{reconcileRunning: 2}) {
		t.Fatalf("the passes read %d listings and the rows %v, want one listing, the gap's, and %s's row twice, the give-up's and its stop's",
			listings, rows, reconcileRunning)
	}
}

func TestALostTodoOnARunningRootIsRecordedOnceWithItsStatusKept(t *testing.T) {
	t.Parallel()
	todo := func(summary *dispatch.IssueSummary) { summary.Status = "todo" }
	kept := func(t *testing.T, got reconcileView) {
		t.Helper()
		if got.Phase != phase.Implementing || got.Status != "in_progress" || got.DispatchStatus != "todo" || got.LastDispatchSeq != 2 || !got.Slot {
			t.Fatalf("%s after the listing = %+v, want it at work in implementing with its in_progress and its slot kept, Dispatch's todo recorded at 2", reconcileRunning, got)
		}
	}
	// A todo of a root that has run applies only with the read of the root's log since its record,
	// which only the task admission makes (#13801), so both cases run on the daemon's task path.
	t.Run("the reconcile", func(t *testing.T) {
		rig := newIssueReconcileRig(t)
		rig.onTheTaskPath(t)
		rig.client.move(t, reconcileRunning, "status", todo)
		for pass := range 3 {
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
			rig.settle(t, fmt.Sprintf("reconcile-%d", pass))
		}
		kept(t, viewOf(t, rig.w.pool, reconcileRunning))
		if _, _, logReads := rig.client.reads(); logReads[reconcileRunning] != 1 {
			t.Fatalf("three passes read %s's log %d times, want once: the first records what Dispatch shows", reconcileRunning, logReads[reconcileRunning])
		}
	})
	t.Run("the boot", func(t *testing.T) {
		rig := newIssueReconcileRig(t)
		rig.onTheTaskPath(t)
		rig.client.move(t, reconcileRunning, "status", todo)
		if err := rig.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
			t.Fatalf("the boot's listing: %v", err)
		}
		rig.settle(t, "boot")
		kept(t, viewOf(t, rig.w.pool, reconcileRunning))
	})
}

func deliveredID(event intake.DispatchIssue) string {
	return intake.DispatchEventID(1000 + event.Seq)
}

// TestAStoppedRootsTodoTheReconcileReadPastALaterEditResumesItOnItsEvent holds a person's todo of a
// stopped root to the issue worker, which takes every Dispatch issue notification on the task path
// (configureTaskWorkflow, intake/task_issue.go handoffIssue). The todo resumes the root once at its
// own event, after a later retitle or in_progress as before it, and a read of the reconcile before
// the notifications changes nothing of that: the listing leaves a stopped root's todo to its own
// event (listingHoldsStoppedTodo). After a later backlog the root stays stopped: the worker takes the
// todo while Dispatch shows the root parked, which resumes nothing (applyTaskLifecycle).
func TestAStoppedRootsTodoTheReconcileReadPastALaterEditResumesItOnItsEvent(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	todo := func(summary *dispatch.IssueSummary) { summary.Status = "todo" }
	type laterEdit struct {
		name, changed string
		edit          func(*dispatch.IssueSummary)
		stopsAgain    bool
	}
	type outcome struct{ stopped, got *record.Issue }
	resume := func(name string, later laterEdit, reads int, todoFirst bool) (out outcome) {
		t.Helper()
		if !runOrSkip(t, name, "there is no record of "+reconcileRunning+" to hold this test to", func(t *testing.T) {
			rig := newIssueReconcileRig(t)
			rig.onTheTaskPath(t)
			rig.receive(t, rig.client.move(t, reconcileRunning, "status", backlog))
			out.stopped = readIssue(t, rig.w.pool, reconcileRunning)
			if out.stopped == nil || out.stopped.StoppedBy != reconcileRunning {
				t.Fatalf("premise: %s after the person's backlog = %+v, want it stopped by itself", reconcileRunning, out.stopped)
			}
			moved := rig.client.move(t, reconcileRunning, "status", todo)
			if todoFirst {
				rig.receive(t, moved)
			}
			edited := rig.client.move(t, reconcileRunning, later.changed, later.edit)
			for pass := range reads {
				rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
				rig.settle(t, fmt.Sprintf("read-%d", pass))
			}
			if !todoFirst {
				rig.receive(t, moved)
			}
			rig.receive(t, edited)
			out.got = readIssue(t, rig.w.pool, reconcileRunning)
		}) {
			t.FailNow()
		}
		return out
	}
	for _, later := range []laterEdit{
		{name: "a retitle", changed: "title", edit: func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" }},
		{name: "a person's in_progress", changed: "status", edit: func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" }},
		{name: "a person's backlog again", changed: "status", edit: backlog, stopsAgain: true},
	} {
		control := resume("the control: the todo's notification before "+later.name, later, 0, true)
		if (control.got.StoppedBy != "") != later.stopsAgain || control.got.Generation != control.stopped.Generation+1 {
			t.Fatalf("control: the person's todo taken before %s left %s generation %d stopped by %q, want generation %d stopped again: %t; "+
				"a todo the worker takes while Dispatch shows it resumes the root: the control cannot fail",
				later.name, reconcileRunning, control.got.Generation, control.got.StoppedBy, control.stopped.Generation+1, later.stopsAgain)
		}
		for _, reads := range []int{0, 1, 2} {
			what := fmt.Sprintf("the notifications of the todo and %s taken after both, with %d reads of the reconcile before them", later.name, reads)
			got := resume(what, later, reads, false)
			switch {
			case later.stopsAgain && (got.got.StoppedBy != reconcileRunning || got.got.Phase == phase.Implementing):
				t.Errorf("%s left %s at %s/%s generation %d stopped by %q; want it still stopped by itself: Dispatch showed it parked when the worker took the todo",
					what, reconcileRunning, got.got.Phase, got.got.Status, got.got.Generation, got.got.StoppedBy)
			case !later.stopsAgain && (got.got.StoppedBy != "" || got.got.Generation != got.stopped.Generation+1 ||
				got.got.Phase != control.got.Phase || got.got.Status != control.got.Status):
				t.Errorf("%s left %s at %s/%s generation %d stopped by %q; want it resumed once on its own todo, as the control leaves it, %s/%s generation %d with no stop",
					what, reconcileRunning, got.got.Phase, got.got.Status, got.got.Generation, got.got.StoppedBy,
					control.got.Phase, control.got.Status, got.stopped.Generation+1)
			}
		}
	}
}

func TestAListingOfARootWhoseAppliedTodoALaterStopHoldsRecordsDispatchsLaterStatusAndTheTodosReplayClearsNothing(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.w.handlers = admit.Handlers(rig.w.records, "CAPTURE", rig.w.engine, rig.w.admission)
	rig.deliver(t, "backlog", rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }))
	todo := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" })
	rig.deliver(t, "todo", todo)
	if got := readIssue(t, rig.w.pool, reconcileRunning); got.StoppedBy != "" || got.DispatchStatus != "todo" || got.LastDispatchSeq != todo.Seq {
		t.Fatalf("premise: %s after its person's todo = %+v, want it resumed with Dispatch's todo at %d", reconcileRunning, got, todo.Seq)
	}
	if _, err := intake.ApplyFact(context.Background(), rig.w.pool, "dispatch", "stop-of-another-project",
		intake.StopReached{Issue: reconcileRunning, By: "OTHER-1", Cause: record.StopBacklog, BySeq: 1}, rig.w.handlers...); err != nil {
		t.Fatalf("deliver the stop of another project: %v", err)
	}
	settleOwedPasses(t, rig.w.pool, rig.w.handlers...)
	if got := readIssue(t, rig.w.pool, reconcileRunning); got.StoppedBy != "OTHER-1" || got.DispatchStatus != "todo" || got.LastDispatchSeq != todo.Seq {
		t.Fatalf("premise: %s after the stop of another project = %+v, want it stopped by OTHER-1 with Dispatch's todo still at %d", reconcileRunning, got, todo.Seq)
	}
	moved := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" })

	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	if got := readIssue(t, rig.w.pool, reconcileRunning); got.StoppedBy != "OTHER-1" || got.DispatchStatus != "in_progress" || got.LastDispatchSeq != moved.Seq {
		t.Fatalf("%s after the reconcile = Dispatch's %s at %d, stopped by %q; want Dispatch's in_progress at %d recorded and the stop of OTHER-1 kept: "+
			"the todo at %d already applied, so the listing has no todo of the person to hold at",
			reconcileRunning, got.DispatchStatus, got.LastDispatchSeq, got.StoppedBy, moved.Seq, todo.Seq)
	}
	rig.deliver(t, "todo-replayed", todo)
	rig.deliver(t, "in_progress", moved)
	if got := readIssue(t, rig.w.pool, reconcileRunning); got.StoppedBy != "OTHER-1" {
		t.Fatalf("%s after the replay of its applied todo and its person's in_progress is stopped by %q, want the stop of OTHER-1 kept", reconcileRunning, got.StoppedBy)
	}
}

// TestAControllersTodoOfAStoppedChildTheReconcileReadPastALaterStatusEditResumesItOnce holds the
// controller's todo as the controller writes it now, under its own session with the status_role
// controller Dispatch marks (operatorParkRig.operatorSets), and as the issue worker takes it on the
// task path. The daemon relays no controller's status write: it records the asker of its own write
// only for a person (outbox.ownWrite), and its own todo resumes a stop only as the write a person
// asked for (applyTaskLifecycle). The child is labelled as the root is: on the task path an
// unlabelled issue reads as a stop (taskSnapshotStops).
func TestAControllersTodoOfAStoppedChildTheReconcileReadPastALaterStatusEditResumesItOnce(t *testing.T) {
	t.Parallel()
	const child = "CAPTURE-962"
	const how = "its own"
	resume := func(name, key string, read bool) (stopped, got *record.Issue) {
		t.Helper()
		if !runOrSkip(t, name, "there is no record of "+key+" to hold this test to", func(t *testing.T) {
			rig := newIssueReconcileRig(t)
			rig.onTheTaskPath(t)
			putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: child, Tree: reconcileRunning, Parent: new(reconcileRunning), Project: "CAPTURE",
				Title: child, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C", HandedOver: true,
				LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			rig.client.mu.Lock()
			rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: child, ResolvedRepo: "acme/widgets", Title: child,
				Status: "in_progress", Rank: "C", Parent: new(reconcileRunning), HandedOver: true, LastSeq: 1})
			rig.client.mu.Unlock()
			parked := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
			rig.receive(t, parked)
			// Dispatch writes its notice of the root's stop into the open child's log; the worker holds the
			// child at that event, so only a todo after it may clear the stop.
			rig.receiveStopNotice(t, child, reconcileRunning, parked.Seq)
			if key == child {
				rig.receive(t, rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" }))
			}
			stopped = readIssue(t, rig.w.pool, key)
			if stopped == nil || stopped.StoppedBy != reconcileRunning {
				t.Fatalf("premise: %s after the person's backlog of %s = %+v, want it stopped by %s", key, reconcileRunning, stopped, reconcileRunning)
			}
			toTodo := func(summary *dispatch.IssueSummary) { summary.Status = "todo" }
			todo := rig.client.moveWith(t, key, "status", dispatch.Actor{Kind: "session", ID: "ses-controller"}, map[string]any{"status_role": "controller"}, toTodo)
			edited := rig.client.move(t, key, "status", func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" })
			if read {
				rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{key})
				rig.settle(t, "read")
			}
			rig.receive(t, todo)
			rig.receive(t, edited)
			got = readIssue(t, rig.w.pool, key)
		}) {
			t.FailNow()
		}
		return stopped, got
	}
	stopped, control := resume("the control: a child, the controller's todo "+how+", with no read before the events", child, false)
	if control.StoppedBy != "" || control.Generation != stopped.Generation+1 {
		t.Fatalf("control: the controller's todo %s and the person's in_progress taken alone left %s generation %d stopped by %q; want generation %d with no stop",
			how, child, control.Generation, control.StoppedBy, stopped.Generation+1)
	}
	_, got := resume("a child, the controller's todo "+how+", with the reconcile's read before the events", child, true)
	if got.StoppedBy != "" || got.Generation != control.Generation || got.Phase != control.Phase || got.Status != control.Status ||
		got.DispatchStatus != control.DispatchStatus || got.LastDispatchSeq != control.LastDispatchSeq {
		t.Fatalf("the controller's todo %s and the person's in_progress taken after the reconcile read them left %s at %s/%s generation %d, "+
			"Dispatch's %s at %d, stopped by %q; want it resumed once, as taking them alone leaves it: %s/%s generation %d, Dispatch's %s at %d",
			how, child, got.Phase, got.Status, got.Generation, got.DispatchStatus, got.LastDispatchSeq, got.StoppedBy,
			control.Phase, control.Status, control.Generation, control.DispatchStatus, control.LastDispatchSeq)
	}
	for _, read := range []bool{false, true} {
		stopped, root := resume(fmt.Sprintf("the root, the controller's todo %s, with a read before the events: %t", how, read), reconcileRunning, read)
		if root.StoppedBy != reconcileRunning || root.Generation != stopped.Generation {
			t.Fatalf("the controller's todo %s of the stopped root %s, read first: %t, left it at generation %d stopped by %q; want its stop kept at generation %d",
				how, reconcileRunning, read, root.Generation, root.StoppedBy, stopped.Generation)
		}
	}
}

func TestALostRoundTripOfAClosedChildReachesTheListingsProof(t *testing.T) {
	t.Parallel()
	w, client, _ := writeBoard(t, "testing", 4, []json.RawMessage{writeEvent(3, "person", "in_progress"), writeEvent(4, "person", "testing")}, nil)
	closed := closedWriteChild()
	closed.DispatchStatus, closed.LastDispatchSeq = "testing", 2
	putOutboxIssue(t, w.pool, w.records, closed)
	listed := client.listed[1]
	client.issues = map[string]dispatch.Issue{writeChild: {Key: writeChild, Project: "CAPTURE", Title: listed.Title, Status: listed.Status,
		Parent: listed.Parent, Rank: listed.Rank, LastSeq: listed.LastSeq, ResolvedRepo: listed.ResolvedRepo}}

	w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)

	got := readIssue(t, w.pool, writeChild)
	if got == nil || got.Phase != phase.Done || got.Status != "testing" || got.DispatchStatus != "testing" || got.LastDispatchSeq != 4 {
		t.Fatalf("%s after the reconcile = %+v, want the person's testing applied at 4", writeChild, got)
	}
	if reads := client.logReads[writeChild]; reads != 1 {
		t.Fatalf("the reconcile read %s's log %d times, want once", writeChild, reads)
	}
}

func TestALostSessionBacklogTakesTheIssueOutAsItsEventDoes(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	want := eventPath(t, "the delivered backlog", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "backlog", delivered.client.moveBy(t, reconcileRunning, "status", aSession, backlog))
	})
	if want.DispatchStatus != "backlog" || want.Slot {
		t.Fatalf("the delivered session's backlog leaves %s at %+v, want it out of the workflow with Dispatch's backlog, as a person's backlog leaves it", reconcileRunning, want)
	}

	rig := newIssueReconcileRig(t)
	rig.onTheTaskPath(t)
	rig.client.moveBy(t, reconcileRunning, "status", aSession, backlog)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	rig.settle(t, "session-backlog")
	if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
		t.Fatalf("%s after the reconcile = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
	}
	if rows := outboxRowsOfKind(t, rig.w.pool, reconcileRunning, record.OutboxKindDispatchStatus); rows != 0 {
		t.Fatalf("%s holds %d status rows after the reconcile, want none: the daemon sets no status back", reconcileRunning, rows)
	}
	rig.client.assertNoWrite(t)
}

func TestASlowLogReadDoesNotStarveTheReconcile(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.onTheTaskPath(t)
	bounds := productionAppCalls()
	bounds.attempt = 50 * time.Millisecond
	rig.w.appCalls = &bounds
	rig.client.logDelay = 3 * bounds.attempt
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })

	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	rig.settle(t, "slow-log")

	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "backlog" || got.Slot {
		t.Fatalf("%s after a pass whose log read outlasted the attempt bound = %+v, want Dispatch's backlog applied", reconcileRunning, got)
	}
	if _, _, logReads := rig.client.reads(); logReads[reconcileRunning] == 0 {
		t.Fatalf("the pass read no log of %s, so no slow read stood in its way and this case decides nothing", reconcileRunning)
	}
}

func TestRepositoryLiveReadDoesNotBlockIssueReconciliation(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.w.liveWake = make(chan struct{}, 1)
	bounds := productionAppCalls()
	bounds.attempt = 3 * taskCutoverObservation
	rig.w.appCalls = &bounds
	rig.w.taskIssues = &taskIssueQueue{}
	refresh, stop := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		rig.w.refreshRepositories(pg.Worker(refresh, pg.ClassSupervise))
	}()
	defer func() {
		stop()
		testwait.Receive(t, "the repository and issue workers to stop", stopped)
	}()
	testwait.Eventually(t, "the repository refresher to finish startup", func() bool {
		return len(loggedMessages(t, rig.logs.String(), "legion workflow prepared the repositories its records name")) != 0
	})

	ctx, cancel := context.WithTimeout(t.Context(), bounds.attempt)
	defer cancel()
	holder, err := rig.w.pool.BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := treelock.HoldExclusiveForTests(ctx, holder, rig.w.pool.Project()); err != nil {
		t.Fatal(err)
	}
	var pid int32
	if err := holder.QueryRow(ctx, "select pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}

	rig.w.wakeLive()
	if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool {
		var waiting bool
		if err := rig.w.pool.QueryRow(ctx, `select exists (
			select 1 from pg_locks where locktype = 'advisory' and not granted and $1 = any(pg_blocking_pids(pid))
		)`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	}) {
		t.Fatal("the repository live read did not reach the planted legacy barrier")
	}
	const updatedTitle = "Ready for the next admission slot"
	rig.client.move(t, reconcileWaiting, "title", func(summary *dispatch.IssueSummary) { summary.Title = updatedTitle })
	rig.w.wakeIssueReconcile(reconcileWaiting)
	if !testwait.Holds(taskCutoverObservation, testwait.Poll, func() bool {
		return readIssue(t, rig.w.pool, reconcileWaiting).Title == updatedTitle
	}) {
		t.Fatalf("the repository live read at the legacy barrier blocked the admission update of %s", reconcileWaiting)
	}
}

func TestARepairIsCountedOnlyWhenTheReconcileChangedTheRecord(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	event := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
	rig.client.onLog = func(key string) {
		if key == reconcileRunning {
			rig.deliver(t, "backlog", event)
		}
	}

	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})

	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "backlog" {
		t.Fatalf("%s after the event and the pass = %+v, want the event's backlog", reconcileRunning, got)
	}
	if lines := rig.repairsLogged(t); len(lines) != 0 || rig.w.issueRepairs.Load() != 0 {
		t.Fatalf("the pass logged repairs %v and counted %d, want none: the event, not the pass, moved the record", lines, rig.w.issueRepairs.Load())
	}
	if lines := loggedMessages(t, rig.logs.String(), issueLeftLine); len(lines) != 1 || lines[0]["issue"] != reconcileRunning {
		t.Fatalf("the pass's lines of a record it changed nothing of = %v, want one naming %s", lines, reconcileRunning)
	}
}

func TestAnIssueTheListingLeftOutIsOwedAgain(t *testing.T) {
	t.Parallel()
	// On the daemon's task path a backlog the listing shows of a root that has run stops it only with
	// the read of the root's log since its record (recoverTaskStop). A read Dispatch fails leaves the
	// issue as it stood and owes the read again to the issue worker (taskIssueQueue.deferRead).
	t.Run("a stale move", func(t *testing.T) {
		t.Parallel()
		rig := newIssueReconcileRig(t)
		rig.onTheTaskPath(t)
		rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
		rig.client.mu.Lock()
		rig.client.logErrs = map[string]error{reconcileRunning: &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "internal error"}}
		rig.client.mu.Unlock()

		if left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning}); left.all || len(left.issues) != 0 {
			t.Fatalf("the pass left %+v owed by the issue reconcile, want nothing: the issue worker owes the read", left)
		}
		if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "in_progress" || got.LastDispatchSeq != 1 || !got.Slot {
			t.Fatalf("%s after the left-out pass = %+v, want it as it stood: nothing applied what the listing showed", reconcileRunning, got)
		}
		q := rig.w.taskIssues
		q.mu.Lock()
		owed := q.retryReads[reconcileRunning]
		q.mu.Unlock()
		if owed != 2 {
			t.Fatalf("the issue worker owes the read of %s at revision %d, want 2, the revision the listing showed", reconcileRunning, owed)
		}
		const unseenLine = "workflow: could not take a status the listing shows and no delivered event applied; the issue is read again"
		if lines := loggedMessages(t, rig.logs.String(), unseenLine); len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["issue"] != reconcileRunning {
			t.Fatalf("the left-out pass logged %v, want one WARN naming %s:\n%s", lines, reconcileRunning, rig.logs.String())
		}

		rig.client.mu.Lock()
		rig.client.logErrs = nil
		rig.client.mu.Unlock()
		rig.settle(t, "owed-read")
		if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "backlog" || got.Slot {
			t.Fatalf("%s after the owed read = %+v, want Dispatch's backlog applied and its slot freed", reconcileRunning, got)
		}
	})
	for _, c := range []struct {
		name    string
		change  string
		move    func(*dispatch.IssueSummary)
		level   bool
		applied func(reconcileView, *record.Issue) bool
	}{
		{name: "a level rename", change: "title", move: func(summary *dispatch.IssueSummary) { summary.Title = "renamed in Dispatch" }, level: true,
			applied: func(got reconcileView, issue *record.Issue) bool {
				return issue != nil && issue.Title == "renamed in Dispatch" && got.LastDispatchSeq == 2 && got.Phase == phase.Implementing && got.Slot
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueReconcileRig(t)
			rig.client.move(t, reconcileRunning, c.change, c.move)
			rig.client.logErrs = map[string]error{reconcileRunning: &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "internal error"}}

			left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})

			if !left.issues[reconcileRunning] || left.all {
				t.Fatalf("the pass left %+v owed, want %s alone: its listing left the issue out of admission", left, reconcileRunning)
			}
			if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "in_progress" || got.LastDispatchSeq != 1 || !got.Slot {
				t.Fatalf("%s after the left-out pass = %+v, want it as it stood: nothing applied what the listing showed", reconcileRunning, got)
			}
			if lines := rig.repairsLogged(t); len(lines) != 0 || rig.w.issueRepairs.Load() != 0 {
				t.Fatalf("the pass logged repairs %v and counted %d, want none", lines, rig.w.issueRepairs.Load())
			}
			errorLines := loggedMessages(t, rig.logs.String(), serverErrorLine)
			warnLines := loggedMessages(t, rig.logs.String(), levelServerErrorLine)
			leftLines := loggedMessages(t, rig.logs.String(), leftOutOfAdmissionLine)
			if c.level {
				if len(errorLines) != 0 || len(warnLines) != 1 || warnLines[0]["level"] != "WARN" || warnLines[0]["issue"] != reconcileRunning || len(leftLines) != 0 {
					t.Fatalf("a level issue's left-out pass logged errors %v, warnings %v and left-out lines %v, want one WARN naming %s:\n%s",
						errorLines, warnLines, leftLines, reconcileRunning, rig.logs.String())
				}
			} else if len(errorLines) != 1 || errorLines[0]["level"] != "ERROR" || len(warnLines) != 0 || len(leftLines) != 1 || leftLines[0]["issue"] != reconcileRunning {
				t.Fatalf("a stale issue's left-out pass logged errors %v, warnings %v and left-out lines %v, want one ERROR and one left-out line naming %s:\n%s",
					errorLines, warnLines, leftLines, reconcileRunning, rig.logs.String())
			}

			rig.client.logErrs = nil
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
			if got := viewOf(t, rig.w.pool, reconcileRunning); !c.applied(got, readIssue(t, rig.w.pool, reconcileRunning)) {
				t.Fatalf("%s after the owed read = %+v, want the row applied", reconcileRunning, got)
			}
			if !c.level {
				rig.assertRepaired(t, reconcileRunning, "status", "in_progress", "backlog")
			}
		})
	}
}

func TestAReadDispatchDoesNotAnswerStopsThePassAndOwesTheRest(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	unlabel := func(summary *dispatch.IssueSummary) { summary.HandedOver = false }
	for _, tc := range []struct {
		name     string
		err      error
		reads    int
		repaired bool
	}{
		{name: "Dispatch answers nothing", err: &dispatch.TransientError{Err: errors.New("dial tcp: connection refused")}, reads: 1},
		{name: "Dispatch refuses the read", err: &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "internal error"},
			reads: 2, repaired: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueReconcileRig(t)
			rig.client.move(t, reconcileRunning, "status", backlog)
			rig.client.move(t, reconcileWaiting, "labels", unlabel)
			rig.client.rowErrs = map[string]error{reconcileRunning: tc.err}

			left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning, reconcileWaiting})

			_, rows, _ := rig.client.reads()
			if len(rows) != tc.reads {
				t.Fatalf("the pass read the rows %v, want %d of them", rows, tc.reads)
			}
			if !left.issues[reconcileRunning] {
				t.Fatalf("the pass left %+v owed, want the issue whose read failed among them", left)
			}
			if got := viewOf(t, rig.w.pool, reconcileWaiting); got.HandedOver == tc.repaired {
				t.Fatalf("%s after the pass = %+v, want its label repaired %t", reconcileWaiting, got, tc.repaired)
			}
			if owed := left.issues[reconcileWaiting]; owed == tc.repaired {
				t.Fatalf("the pass left %+v owed, want %s owed %t", left, reconcileWaiting, !tc.repaired)
			}
		})
	}
}

func TestAStaleIssueTheCatchUpMadeLevelIsNotOwedAgain(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	event := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
	recordOwnWriteIn(t, rig.w.pool, record.OwnWriteAsker{Issue: reconcileRunning, ReadingSeq: 1, Status: "in_progress", Requester: claim.RoleController,
		Operation: "legion:set_status:" + reconcileRunning + ":reconcile"})
	rig.client.onLog = func(key string) {
		if key == reconcileRunning {
			rig.deliver(t, "backlog", event)
		}
	}

	left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})

	if _, _, logReads := rig.client.reads(); logReads[reconcileRunning] == 0 {
		t.Fatalf("the pass read no log of %s, want the catch-up's read of it: the case cannot fail", reconcileRunning)
	}
	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "backlog" {
		t.Fatalf("%s after the pass = %+v, want the delivered backlog", reconcileRunning, got)
	}
	if left.issues[reconcileRunning] || left.all {
		t.Fatalf("the pass left %+v owed, want nothing: the catch-up made %s level", left, reconcileRunning)
	}
	if lines := loggedMessages(t, rig.logs.String(), leftOutOfAdmissionLine); len(lines) != 0 {
		t.Fatalf("the pass said it left out %v, want none: the record was level once the catch-up applied", lines)
	}
}

func TestAPassStartsAfterTheKeyTheLastPassStoppedOn(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
	rig.client.move(t, reconcileWaiting, "labels", func(summary *dispatch.IssueSummary) { summary.HandedOver = false })
	rig.client.rowErrs = map[string]error{reconcileRunning: &dispatch.TransientError{Err: errors.New("context deadline exceeded")}}
	rig.w.wakeIssueReconcile(reconcileRunning)
	rig.w.wakeIssueReconcile(reconcileWaiting)

	rig.w.reconcileOwed(t.Context())
	if _, rows, _ := rig.client.reads(); !maps.Equal(rows, map[string]int{reconcileRunning: 1}) {
		t.Fatalf("the first pass read the rows %v, want %s's alone: it stops at the read Dispatch did not answer", rows, reconcileRunning)
	}
	rig.w.reconcileOwed(t.Context())

	if _, rows, _ := rig.client.reads(); rows[reconcileWaiting] != 1 {
		t.Fatalf("after two passes the rows read are %v, want %s's read once: the second pass starts after %s", rows, reconcileWaiting, reconcileRunning)
	}
	if got := viewOf(t, rig.w.pool, reconcileWaiting); got.HandedOver {
		t.Fatalf("%s after two passes = %+v, want its label repaired", reconcileWaiting, got)
	}
	if !rig.w.owesIssueReconcile() {
		t.Fatalf("the reconcile owes nothing after two passes, want %s still owed: its read never answers", reconcileRunning)
	}
}
