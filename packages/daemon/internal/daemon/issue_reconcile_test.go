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
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/admit"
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
	// workflowErrs refuses the task workflow's reads (WorkflowSnapshot) of an issue; workflowReads
	// counts them.
	workflowErrs  map[string]error
	workflowReads map[string]int
	logDelay      time.Duration
	onLog         func(key string)
	onRow         func(key string)
}

func (d *droppingDispatch) readWorkflow(key string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.workflowReads == nil {
		d.workflowReads = map[string]int{}
	}
	d.workflowReads[key]++
	return d.workflowErrs[key]
}

func (d *droppingDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listings++
	return slices.Clone(d.listed), nil
}

func (d *droppingDispatch) IssueRow(ctx context.Context, key string) (dispatch.Issue, error) {
	row, err := d.issueRow(key)
	d.mu.Lock()
	hook := d.onRow
	d.onRow = nil
	d.mu.Unlock()
	if hook != nil {
		hook(key)
	}
	return row, err
}

func (d *droppingDispatch) issueRow(key string) (dispatch.Issue, error) {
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

func (d *droppingDispatch) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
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
	select {
	case <-time.After(delay):
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if hook != nil {
		hook(key)
	}
	return events, nil
}

// EventsPage serves the task workflow's history reads (intake.ReadUnobservedTaskClose) from the
// same log, delay and refusals as EventsAfter, in one page as Dispatch's client pages a short log.
func (d *droppingDispatch) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	events, err := d.EventsAfter(ctx, key, after)
	if err != nil {
		return dispatch.EventPage{}, err
	}
	last := after
	for _, raw := range events {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return dispatch.EventPage{}, err
		}
		last = event.Seq
	}
	return dispatch.EventPage{Events: events, Last: last}, nil
}

func (d *droppingDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return storedEvent(d.logs[key], key, id)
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
	d.mu.Lock()
	defer d.mu.Unlock()
	at := slices.IndexFunc(d.listed, func(summary dispatch.IssueSummary) bool { return summary.Key == key })
	if at < 0 {
		t.Fatalf("the stand-in Dispatch shows no %s", key)
	}
	summary := d.listed[at]
	labelled := summary.HandedOver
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
	if labelled && !summary.HandedOver {
		payload["legion_label_change"] = "removed"
	}
	eventType := "issue.updated"
	if changed == "status" && summary.Status == record.DoneStatus {
		eventType = "issue.closed"
		payload["closed_at"] = time.Date(2026, 10, 23, 17, 0, int(summary.LastSeq), 0, time.UTC)
	}
	raw := issueEvent(key, summary.LastSeq, eventType, by, payload)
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
	tasks  reconcileTasks
	logs   *syncBuffer
	stream jetstream.JetStream
}

// reconcileTasks is the task workflow's Dispatch client in the issue reconcile's rig. It answers the
// workflow of each issue from the stand-in Dispatch's listing, with a selected plan that holds no
// task, so an issue at work needs no default plan (taskgraph.Decide's SelectDefault) and launches
// nothing. The embedded client is nil, so a task call the rig does not serve fails the test with a
// panic that names it.
type reconcileTasks struct {
	dispatch.TaskIssueClient
	listed func() []dispatch.IssueSummary
	read   func(key string) error
}

func (c reconcileTasks) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	if c.read != nil {
		if err := c.read(key); err != nil {
			return dispatch.WorkflowSnapshot{}, err
		}
	}
	listed := c.listed()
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
		Labeled: summary.HandedOver, Parent: parent, Plan: &dispatch.WorkflowPlan{ID: "plan-" + key, Source: "default"},
		Admission: dispatch.WorkflowAdmission{Rank: &rank,
			Eligible: open && summary.HandedOver && !dispatch.Parked(summary.Status) && summary.Status != "triage"}}, nil
}

func (reconcileTasks) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (reconcileTasks) PutTaskPlan(_ context.Context, issue, _ string, _ dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "the stand-in Dispatch selects no plan for " + issue}
}

// useTaskWorkflow wires the runtime's task workflow as configureTaskWorkflow does: a task issue queue
// that applies each snapshot with applyTaskSnapshot, the lifecycle handlers, the retained roster of
// slotted issues, and admission's reads of the task workflow. It leaves out the grant fence
// (CheckIssueAdmission), so admission takes a free slot without Dispatch's check.
func useTaskWorkflow(t *testing.T, w *workflowRuntime, tasks reconcileTasks) {
	t.Helper()
	life, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	w.life = life
	if w.bootStore == nil {
		w.bootStore = openOutboxStore(t, w.pool)
	}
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

// settleTaskWorkflow waits until the task queue has run each reconcile offered to it, the issue
// reconcile owes no read and admission owes no pass. It runs the owed reads itself, as
// runIssueReconciliation would, and pays each owed admission pass with the daemon's own
// applyOwedAdmissionPass, as wakeForOwedPasses would; that pass applies the retained listings.
func settleTaskWorkflow(t *testing.T, w *workflowRuntime) {
	t.Helper()
	idle := func() bool {
		q := w.taskIssues
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.issues) == 0 && len(q.retryReads) == 0 && !q.retryRoster
	}
	testwait.Eventually(t, "the task queue, the issue reconcile and admission's owed passes to settle", func() bool {
		if !idle() {
			w.taskIssues.retry(t.Context())
			return false
		}
		if w.owesIssueReconcile() {
			w.reconcileOwed(t.Context())
			return false
		}
		if owed, paid, last := w.admission.OwedPasses(); owed > paid {
			id := fmt.Sprintf("owed-pass:reconcile:%d", owedPassDelivery.Add(1))
			if _, err := w.applyOwedAdmissionPass(pg.Worker(t.Context(), pg.ClassSupervise), id, intake.OwedPass{Since: last.Began}); err != nil {
				t.Logf("the owed admission pass %s: %v", id, err)
			}
			return false
		}
		return idle() && !w.owesIssueReconcile()
	})
}

// logWarningsOnFailure prints each distinct warning and error the daemon logged when the test fails,
// with its count, since a failed task reconcile or owed read leaves its cause only in the log.
func logWarningsOnFailure(t *testing.T, logs *syncBuffer) {
	t.Helper()
	t.Cleanup(func() {
		if !t.Failed() {
			return
		}
		counts := map[string]int{}
		var order []string
		for line := range strings.Lines(logs.String()) {
			at := strings.Index(line, `"level":"`)
			if at < 0 {
				at = strings.Index(line, "level=")
			}
			if at < 0 || !slices.ContainsFunc([]string{`"level":"WARN"`, `"level":"ERROR"`, "level=WARN", "level=ERROR"}, func(level string) bool {
				return strings.HasPrefix(line[at:], level)
			}) {
				continue
			}
			key := strings.TrimSpace(line[at:])
			if counts[key] == 0 {
				order = append(order, key)
			}
			counts[key]++
		}
		for _, key := range order {
			t.Logf("logged %d times: %s", counts[key], key)
		}
	})
}

// newIssueReconcileRig opens the daemon's workflow runtime with its task workflow (useTaskWorkflow)
// over a stand-in Dispatch that drops notifications: a running root and a waiting root.
func newIssueReconcileRig(t *testing.T) *issueReconcileRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	consumers, stream := bootClaimConsumersOn(t, pool)
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
	logWarningsOnFailure(t, logs)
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
	w := &workflowRuntime{
		pool: pool, records: records, admission: admission, engine: engine, handlers: []intake.Handler{engine, admission},
		repositories: repos, defaultBranches: branches, dispatch: client, dispatchProject: "CAPTURE", bootID: "reconcile-boot",
		log: logger, consumers: consumers, installs: &installations{}, issueReconcileWake: make(chan struct{}, 1),
	}
	tasks := reconcileTasks{listed: func() []dispatch.IssueSummary {
		client.mu.Lock()
		defer client.mu.Unlock()
		return slices.Clone(client.listed)
	}, read: client.readWorkflow}
	useTaskWorkflow(t, w, tasks)
	return &issueReconcileRig{client: client, tasks: tasks, logs: logs, stream: stream, w: w}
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

func (r *issueReconcileRig) deliver(t *testing.T, id string, event intake.DispatchIssue) {
	t.Helper()
	if _, err := intake.ApplyFact(context.Background(), r.w.pool, "dispatch", id, event, r.w.handlers...); err != nil {
		t.Fatalf("deliver %s: %v", id, err)
	}
	settleOwedPasses(t, r.w.pool, r.w.handlers...)
	drainFixtureRank(t, r.w.pool, r.w.admission, r.w.dispatch, r.w.handlers...)
}

// receive hands the notification of a stored Dispatch event to the task workflow's issue worker, as
// the intake's handoff does, and waits for the work it offers.
func (r *issueReconcileRig) receive(t *testing.T, event intake.DispatchIssue) {
	t.Helper()
	hint := r.hintOf(t, event)
	if err := r.w.taskIssues.reconcile(t.Context(), hint); err != nil {
		t.Fatalf("the issue worker's reconcile of %+v: %v", hint, err)
	}
	r.settle(t)
}

// receiveThenPass is the delivered path held to what the reads leave. Each read it is compared
// with ends on an admission pass, and a pass releases the slot of a lingering root
// (admit/pass_record.go:56); the delivered event runs none until the next one. So after the event
// it runs the pass the give-up's read runs.
func (r *issueReconcileRig) receiveThenPass(t *testing.T, event intake.DispatchIssue) {
	t.Helper()
	r.receive(t, event)
	r.w.wakeIssueReconcile(event.Key)
	r.settle(t)
}

// hintOf is the hint the intake hands the issue worker for a stored Dispatch event
// (intake/task_issue.go taskIssueHint and canChangeWork).
func (r *issueReconcileRig) hintOf(t *testing.T, event intake.DispatchIssue) intake.IssueHint {
	t.Helper()
	r.client.mu.Lock()
	raw, found, err := storedEvent(r.client.logs[event.Key], event.Key, 1000+event.Seq)
	r.client.mu.Unlock()
	if err != nil || !found {
		t.Fatalf("the stand-in Dispatch stores no event at %d of %s (%v), so there is nothing to receive", event.Seq, event.Key, err)
	}
	var stored struct {
		Type    string `json:"type"`
		Payload struct {
			Status            string   `json:"status"`
			Changed           []string `json:"changed"`
			LegionLabelChange string   `json:"legion_label_change"`
		} `json:"payload"`
	}
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	moved := slices.Contains(stored.Payload.Changed, "status")
	return intake.IssueHint{Issue: event.Key, Event: 1000 + event.Seq, Revision: event.Seq, Kind: stored.Type,
		Lifecycle: stored.Type == "issue.updated" && (stored.Payload.LegionLabelChange == "removed" ||
			moved && (dispatch.Parked(stored.Payload.Status) || stored.Payload.Status == "triage" || stored.Payload.Status == "todo"))}
}

// settle waits for the task workflow (settleTaskWorkflow), then answers admission's open rank asks
// from the stand-in Dispatch's listing, as the daemon's rank worker does, and waits again for the
// work the answers wake.
func (r *issueReconcileRig) settle(t *testing.T) {
	t.Helper()
	settleTaskWorkflow(t, r.w)
	drainFixtureRank(t, r.w.pool, r.w.admission, r.w.dispatch, r.w.handlers...)
	settleTaskWorkflow(t, r.w)
}

// rosterRead is the task workflow's read after a consumer gap (configureIntake sets DispatchGap to
// requestRoster): it reads the roster, offers each issue to the task queue, and waits for that work.
func (r *issueReconcileRig) rosterRead(t *testing.T) {
	t.Helper()
	if err := r.w.taskIssues.readRoster(t.Context()); err != nil {
		t.Fatalf("the gap's roster read: %v", err)
	}
	r.settle(t)
}

// closeRunning delivers the running root's close and ends the linger in which the task workflow
// keeps its slot, with the linger expiry the outbox applies at its deadline (outbox.linger), so the
// slot it held is free for the waiting root.
func (r *issueReconcileRig) closeRunning(t *testing.T) {
	t.Helper()
	r.receive(t, r.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = record.DoneStatus }))
	closed := readIssue(t, r.w.pool, reconcileRunning)
	if closed == nil || !closed.Lingers() {
		t.Fatalf("%s after its close = %+v, want it lingering, so this case decides nothing", reconcileRunning, closed)
	}
	if _, err := intake.ApplyFact(t.Context(), r.w.pool, "outbox", workflow.LingerEventID(reconcileRunning, closed.Generation),
		intake.LingerExpired{Issue: reconcileRunning, Generation: closed.Generation}, r.w.handlers...); err != nil {
		t.Fatalf("end the linger of %s: %v", reconcileRunning, err)
	}
	settleOwedPasses(t, r.w.pool, r.w.handlers...)
	r.settle(t)
	if got := viewOf(t, r.w.pool, reconcileRunning); got.Phase != phase.Done || got.Slot {
		t.Fatalf("%s after its close and linger = %+v, want it done with its slot freed, so this case decides nothing", reconcileRunning, got)
	}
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
	StoppedBy       string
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
			OwnState: issue.OwnState, HandedOver: issue.HandedOver, Lingers: issue.LingerUntil != nil, StoppedBy: issue.StoppedBy}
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

	var deliveredRows map[string]int
	want := eventPath(t, "the delivered backlog", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.receiveThenPass(t, delivered.client.move(t, reconcileRunning, "status", backlog))
		_, deliveredRows, _ = delivered.client.reads()
	})
	if want.DispatchStatus != "backlog" || want.Phase == phase.Implementing || want.StoppedBy != reconcileRunning {
		t.Fatalf("the delivered backlog leaves %s at %+v, want it stopped by its own backlog, out of implementing with Dispatch's backlog",
			reconcileRunning, want)
	}

	t.Run("the give-up's read", func(t *testing.T) {
		rig := newIssueReconcileRig(t)
		rig.client.move(t, reconcileRunning, "status", backlog)
		rig.w.wakeIssueReconcile(reconcileRunning)
		rig.settle(t)
		if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
			t.Fatalf("%s after the give-up's read = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
		}
		// The stop frees the root's slot, so the pass reads the rows the delivered backlog's own path reads
		// (the waiting root's admission, R72): the give-up's read reads no listing and no row beyond those.
		listings, rows, _ := rig.client.reads()
		beyond := maps.Clone(rows)
		maps.DeleteFunc(beyond, func(key string, _ int) bool { return deliveredRows[key] != 0 })
		if listings != 0 || rows[reconcileRunning] == 0 || len(beyond) != 0 {
			t.Fatalf("the give-up's pass read %d listings and the rows %v, want no listing, %s's row, and no row the delivered backlog's path does not read (it read %v)",
				listings, rows, reconcileRunning, deliveredRows)
		}
		rig.client.assertNoWrite(t)
	})
	t.Run("the gap's roster read", func(t *testing.T) {
		rig := newIssueReconcileRig(t)
		rig.client.move(t, reconcileRunning, "status", backlog)
		rig.rosterRead(t)
		if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
			t.Fatalf("%s after the gap's roster read = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
		}
		rig.client.assertNoWrite(t)
	})
}

func TestALostLabelRemovalStopsTheWaitingRootOnTheConsumerGapsRead(t *testing.T) {
	t.Parallel()
	unlabel := func(summary *dispatch.IssueSummary) { summary.HandedOver = false }

	if got := eventPath(t, "the control, its label in place", reconcileWaiting, func(t *testing.T, control *issueReconcileRig) {
		control.closeRunning(t)
	}); !got.Slot {
		t.Fatalf("%s with its label, once %s closed and freed its slot = %+v, want it started on the freed slot: the control cannot fail", reconcileWaiting, reconcileRunning, got)
	}

	want := eventPath(t, "the delivered label removal", reconcileWaiting, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.receiveThenPass(t, delivered.client.move(t, reconcileWaiting, "labels", unlabel))
	})
	if want.HandedOver || want.LastDispatchSeq != 2 || want.StoppedBy != reconcileWaiting {
		t.Fatalf("the delivered label removal leaves %s at %+v, want it stopped by its own label removal, without the label at sequence 2", reconcileWaiting, want)
	}

	rig := newIssueReconcileRig(t)
	rig.client.move(t, reconcileWaiting, "labels", unlabel)
	rig.rosterRead(t)
	if got := viewOf(t, rig.w.pool, reconcileWaiting); got != want {
		t.Fatalf("%s after the gap's roster read = %+v, want it as the delivered event leaves it, %+v", reconcileWaiting, got, want)
	}
	if listings, _, _ := rig.client.reads(); listings != 1 {
		t.Fatalf("the gap's read read %d listings, want one", listings)
	}

	rig.closeRunning(t)
	if got := viewOf(t, rig.w.pool, reconcileWaiting); got.Slot || got.Phase != phase.Admitted {
		t.Fatalf("%s once %s closed and freed its slot = %+v, want it left unstarted, with no slot: its label is off", reconcileWaiting, reconcileRunning, got)
	}
	rig.client.assertNoWrite(t)
}

func TestALostDoneClosesTheIssueInTheDaemonsRecord(t *testing.T) {
	t.Parallel()
	done := func(summary *dispatch.IssueSummary) { summary.Status = record.DoneStatus }

	want := eventPath(t, "the delivered done", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.receiveThenPass(t, delivered.client.move(t, reconcileRunning, "status", done))
	})
	if want.Phase != phase.Done || want.Status != record.DoneStatus || want.DispatchStatus != record.DoneStatus {
		t.Fatalf("the delivered done leaves %s at %+v, want it done, with Dispatch's done", reconcileRunning, want)
	}

	rig := newIssueReconcileRig(t)
	rig.client.move(t, reconcileRunning, "status", done)
	rig.w.wakeIssueReconcile(reconcileRunning)
	rig.settle(t)
	if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
		t.Fatalf("%s after the give-up's read = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
	}
	rig.client.assertNoWrite(t)
}

func TestAReconcileWithNothingChangedAppliesNothing(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	before := map[string]*record.Issue{reconcileRunning: readIssue(t, rig.w.pool, reconcileRunning), reconcileWaiting: readIssue(t, rig.w.pool, reconcileWaiting)}
	rows := outboxRows(t, rig.w.pool)

	rig.rosterRead(t)
	if rig.w.owesIssueReconcile() || rig.w.taskIssues.owesRetry() {
		t.Fatal("the gap's read left a read owed, want none")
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
	rig.client.assertNoWrite(t)
}

func TestEachWakeReadsWhatItsLossOwes(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
	rig.client.move(t, reconcileWaiting, "labels", func(summary *dispatch.IssueSummary) { summary.HandedOver = false })

	rig.w.wakeIssueReconcile(reconcileRunning)
	rig.settle(t)
	if listings, rows, _ := rig.client.reads(); listings != 0 || len(rows) != 1 || rows[reconcileRunning] == 0 {
		t.Fatalf("the give-up's pass read %d listings and the rows %v, want no listing and %s's row alone: the give-up owes its issue alone",
			listings, rows, reconcileRunning)
	}
	if got := viewOf(t, rig.w.pool, reconcileWaiting); !got.HandedOver || got.LastDispatchSeq != 1 {
		t.Fatalf("%s after the give-up of %s's event = %+v, want it as it stood: the give-up owes its issue alone", reconcileWaiting, reconcileRunning, got)
	}

	rig.rosterRead(t)
	if listings, _, _ := rig.client.reads(); listings != 1 {
		t.Fatalf("the passes read %d listings, want one, the gap's", listings)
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
	t.Run("the reconcile", func(t *testing.T) {
		rig := newIssueReconcileRig(t)
		rig.client.move(t, reconcileRunning, "status", todo)
		for range 3 {
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
			rig.settle(t)
		}
		kept(t, viewOf(t, rig.w.pool, reconcileRunning))
		if _, _, logReads := rig.client.reads(); logReads[reconcileRunning] != 1 {
			t.Fatalf("three passes read %s's log %d times, want once: the first records what Dispatch shows", reconcileRunning, logReads[reconcileRunning])
		}
		if rig.w.owesIssueReconcile() || rig.w.taskIssues.owesRetry() {
			t.Fatal("three passes left a read owed, want none: the first records what Dispatch shows")
		}
	})
	t.Run("the boot", func(t *testing.T) {
		rig := newIssueReconcileRig(t)
		rig.client.move(t, reconcileRunning, "status", todo)
		if err := rig.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
			t.Fatalf("the boot's listing: %v", err)
		}
		rig.settle(t)
		kept(t, viewOf(t, rig.w.pool, reconcileRunning))
	})
}

func TestALostSessionBacklogTakesTheIssueOutAsItsEventDoes(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	want := eventPath(t, "the delivered backlog", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.receiveThenPass(t, delivered.client.moveBy(t, reconcileRunning, "status", aSession, backlog))
	})
	if want.DispatchStatus != "backlog" || want.Phase == phase.Implementing {
		t.Fatalf("the delivered session's backlog leaves %s at %+v, want it out of the workflow with Dispatch's backlog, as a person's backlog leaves it", reconcileRunning, want)
	}

	rig := newIssueReconcileRig(t)
	rig.client.moveBy(t, reconcileRunning, "status", aSession, backlog)
	rig.w.wakeIssueReconcile(reconcileRunning)
	rig.settle(t)
	if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
		t.Fatalf("%s after the give-up's read = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
	}
	if rows := outboxRowsOfKind(t, rig.w.pool, reconcileRunning, record.OutboxKindDispatchStatus); rows != 0 {
		t.Fatalf("%s holds %d status rows after the reconcile, want none: the daemon sets no status back", reconcileRunning, rows)
	}
	rig.client.assertNoWrite(t)
}

func TestASlowLogReadDoesNotStarveTheReconcile(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	bounds := productionAppCalls()
	bounds.attempt = 50 * time.Millisecond
	rig.w.appCalls = &bounds
	rig.client.logDelay = 3 * bounds.attempt
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" })

	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	rig.settle(t)

	if _, _, logReads := rig.client.reads(); logReads[reconcileRunning] != 1 {
		t.Fatalf("the pass read %s's log %d times, want once: the root's history read is the slow read", reconcileRunning, logReads[reconcileRunning])
	}
	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "todo" || got.LastDispatchSeq != 2 || got.Status != "in_progress" || !got.Slot {
		t.Fatalf("%s after a pass whose log read outlasted the attempt bound = %+v, want Dispatch's todo recorded at 2 with its status and slot kept", reconcileRunning, got)
	}
}

func TestRepositoryLiveReadDoesNotBlockIssueReconciliation(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.w.liveWake = make(chan struct{}, 1)
	bounds := productionAppCalls()
	bounds.attempt = 3 * taskCutoverObservation
	rig.w.appCalls = &bounds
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

func TestAnIssueTheListingLeftOutIsOwedAgain(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" })
	rig.client.logErrs = map[string]error{reconcileRunning: &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "internal error"}}

	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})

	if _, _, logReads := rig.client.reads(); logReads[reconcileRunning] != 1 {
		t.Fatalf("the pass read %s's log %d times, want once: its history read is the read Dispatch refuses", reconcileRunning, logReads[reconcileRunning])
	}
	if !rig.w.taskIssues.owesRetry() {
		t.Fatalf("the pass owes no read of %s, want it owed again: its history read failed, so admission left it out", reconcileRunning)
	}
	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "in_progress" || got.LastDispatchSeq != 1 || !got.Slot {
		t.Fatalf("%s after the left-out pass = %+v, want it as it stood: nothing applied what the listing showed", reconcileRunning, got)
	}

	rig.client.mu.Lock()
	rig.client.logErrs = nil
	rig.client.mu.Unlock()
	rig.settle(t)
	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "todo" || got.LastDispatchSeq != 2 || got.Status != "in_progress" || !got.Slot {
		t.Fatalf("%s after the owed read = %+v, want Dispatch's todo recorded at 2 with its status and slot kept", reconcileRunning, got)
	}
}

func TestAReadDispatchDoesNotAnswerStopsThePassAndOwesTheRest(t *testing.T) {
	t.Parallel()
	rename := func(summary *dispatch.IssueSummary) { summary.Title = "renamed in Dispatch" }
	for _, tc := range []struct {
		name  string
		err   error
		reads int
		read  bool
	}{
		{name: "Dispatch answers nothing", err: &dispatch.TransientError{Err: errors.New("dial tcp: connection refused")}, reads: 1},
		{name: "Dispatch refuses the read", err: &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "internal error"},
			reads: 2, read: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newIssueReconcileRig(t)
			rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
			rig.client.move(t, reconcileWaiting, "title", rename)
			rig.client.rowErrs = map[string]error{reconcileRunning: tc.err}

			left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning, reconcileWaiting})

			_, rows, _ := rig.client.reads()
			if len(rows) != tc.reads {
				t.Fatalf("the pass read the rows %v, want %d of them", rows, tc.reads)
			}
			if !left.issues[reconcileRunning] {
				t.Fatalf("the pass left %+v owed, want the issue whose read failed among them", left)
			}
			if got := readIssue(t, rig.w.pool, reconcileWaiting); got == nil || (got.Title == "renamed in Dispatch") != tc.read {
				t.Fatalf("%s after the pass = %+v, want Dispatch's title taken %t", reconcileWaiting, got, tc.read)
			}
			if owed := left.issues[reconcileWaiting]; owed == tc.read {
				t.Fatalf("the pass left %+v owed, want %s owed %t", left, reconcileWaiting, !tc.read)
			}
		})
	}
}

func TestAPassStartsAfterTheKeyTheLastPassStoppedOn(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
	rig.client.move(t, reconcileWaiting, "title", func(summary *dispatch.IssueSummary) { summary.Title = "renamed in Dispatch" })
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
	if got := readIssue(t, rig.w.pool, reconcileWaiting); got == nil || got.Title != "renamed in Dispatch" {
		t.Fatalf("%s after two passes = %+v, want Dispatch's title taken", reconcileWaiting, got)
	}
	if !rig.w.owesIssueReconcile() {
		t.Fatalf("the reconcile owes nothing after two passes, want %s still owed: its read never answers", reconcileRunning)
	}
}
