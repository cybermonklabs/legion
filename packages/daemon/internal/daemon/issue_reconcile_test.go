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
	mu               sync.Mutex
	listings         int
	rowReads         map[string]int
	historyAfterRows map[string][]int
	links            map[string][]dispatch.IssueLink
	statusesByIssue  map[string]dispatch.WorkflowStatus
	plansByIssue     map[string]*dispatch.WorkflowPlan
	eventIDs         map[reconcileEventRevision]int64
	nextEventID      int64
	native           bool
	rowErrs          map[string]error
	logDelay         time.Duration
	onLog            func(key string)
}

type reconcileEventRevision struct {
	key string
	seq int64
}

func (d *droppingDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listings++
	return slices.Clone(d.listed), nil
}

func (d *droppingDispatch) ListChildren(ctx context.Context, parent string) ([]dispatch.IssueSummary, error) {
	if !d.native {
		return d.eventLogDispatch.ListChildren(ctx, parent)
	}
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
	if d.historyAfterRows == nil {
		d.historyAfterRows = make(map[string][]int)
	}
	d.historyAfterRows[key] = append(d.historyAfterRows[key], d.rowReads[key])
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

func (d *droppingDispatch) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	events, err := d.EventsAfter(ctx, key, after)
	if err != nil {
		return dispatch.EventPage{}, err
	}
	page := dispatch.EventPage{Events: events, Last: after}
	if len(events) != 0 {
		var last struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(events[len(events)-1], &last); err != nil {
			return dispatch.EventPage{}, err
		}
		page.Last = last.Seq
	}
	return page, nil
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
	wasLabeled := summary.HandedOver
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
	kind := "issue.updated"
	id := d.recordEventNumber(key, summary.LastSeq)
	atTime := time.Date(2026, 10, 23, 17, 0, int(summary.LastSeq), 0, time.UTC)
	if d.native {
		if wasLabeled && !summary.HandedOver {
			payload["legion_label_change"] = "removed"
		}
		if changed == "status" && summary.Status == record.DoneStatus {
			kind = "issue.closed"
			payload["closed_at"] = atTime
		}
		if changed == "status" {
			status := dispatch.WorkflowStatus{Value: summary.Status, IssueRevision: summary.LastSeq,
				Changed: &dispatch.WorkflowPeopleSource{EventID: id, Sequence: summary.LastSeq, Actor: by, At: atTime}}
			if role, ok := extra["status_role"].(string); ok {
				status.WriterRole = &role
			}
			d.statusesByIssue[key] = status
		}
	}
	raw := issueEvent(key, summary.LastSeq, kind, by, payload)
	if d.native {
		raw = (busEvent{ID: id, Key: key, Seq: summary.LastSeq, Type: kind, At: atTime,
			Actor: map[string]any{"kind": by.Kind, "id": by.ID}, Payload: payload}).raw()
	}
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

func (d *droppingDispatch) eventNumber(key string, seq int64) int64 {
	if !d.native {
		return 1000 + seq
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.eventIDs[reconcileEventRevision{key, seq}]
}

// Dispatch orders historical membership across issues by event ID. Allocate IDs in
// commit order, while each individual issue still has its own revision sequence.
func (d *droppingDispatch) recordEventNumber(key string, seq int64) int64 {
	if !d.native {
		return 1000 + seq
	}
	d.nextEventID++
	d.eventIDs[reconcileEventRevision{key, seq}] = d.nextEventID
	return d.nextEventID
}

func (d *droppingDispatch) assertScopedBacklogReads(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.listings != 0 || !maps.Equal(d.rowReads, map[string]int{reconcileRunning: 2}) {
		t.Fatalf("the give-up read %d listings and the rows %v, want no listing and only %s twice", d.listings, d.rowReads, reconcileRunning)
	}
	if history := d.historyAfterRows[reconcileRunning]; !slices.Contains(history, 1) {
		t.Fatalf("the give-up read %s's history after these row counts: %v, want history between the initial read and its revalidation",
			reconcileRunning, history)
	}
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

type reconcileTaskWorkflows struct {
	dispatch.TaskIssueClient
	board *droppingDispatch
}

func (c reconcileTaskWorkflows) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	c.board.mu.Lock()
	defer c.board.mu.Unlock()
	at := slices.IndexFunc(c.board.listed, func(summary dispatch.IssueSummary) bool { return summary.Key == key })
	if at < 0 {
		return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no issue " + key}
	}
	summary := c.board.listed[at]
	open := summary.Status != record.DoneStatus
	snapshot := dispatch.WorkflowSnapshot{
		Issue: key, Project: "CAPTURE", Open: open, Labeled: summary.HandedOver,
		Status: summary.Status, Revision: summary.LastSeq, Repository: &summary.ResolvedRepo,
		Admission: dispatch.WorkflowAdmission{Rank: &summary.Rank,
			Eligible: open && (summary.HandedOver || summary.Parent != nil) && !dispatch.Parked(summary.Status) && summary.Status != "triage"},
	}
	snapshot.Plan = c.board.plansByIssue[key]
	if summary.Parent != nil {
		snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: *summary.Parent}
	}
	if status, ok := c.board.statusesByIssue[key]; ok {
		status.IssueRevision = summary.LastSeq
		snapshot.People = &dispatch.WorkflowPeople{Status: status}
	}
	return snapshot, nil
}

func (reconcileTaskWorkflows) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (reconcileTaskWorkflows) PutTaskPlan(_ context.Context, issue, _ string, _ dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no selected plan for " + issue}
}

func newNativeIssueReconcileRig(t *testing.T) *issueReconcileRig {
	t.Helper()
	r := newIssueReconcileRig(t)
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(r.logs.String())
		}
	})
	r.client.native = true
	r.client.statusesByIssue = make(map[string]dispatch.WorkflowStatus)
	r.client.eventIDs = make(map[reconcileEventRevision]int64)
	r.client.nextEventID = 1000
	r.client.logs = make(map[string][]json.RawMessage)
	for _, summary := range r.client.listed {
		r.client.seedHistory(summary)
	}
	w := r.w
	w.life = t.Context()
	w.bootStore = openOutboxStore(t, w.pool)
	tasks := reconcileTaskWorkflows{board: r.client}
	queue, err := newTaskIssueQueue(w, tasks, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		if err := w.recordEventPriorities(ctx, snapshot, hint); err != nil {
			return err
		}
		return w.applyTaskSnapshot(ctx, snapshot, tasks, nil)
	})
	if err != nil {
		t.Fatalf("open the task issue queue: %v", err)
	}
	w.handlers = admit.Handlers(w.records, w.dispatchProject, w.engine, w.admission)
	queue.lifecycleHandlers = w.handlers
	queue.life = w.life
	w.taskIssues = queue
	w.admission.UseTaskReader(w.readAdmittedTask)
	w.admission.UseTaskAdmission(tasks.WorkflowSnapshot, w.wakeIssueReconcile)
	w.admission.UseTaskWorkReadiness(w.taskWorkNeedsSlot)
	w.admission.UseTaskWaitOwnership(w.ownsStandingAdmissionWait)
	return r
}

func (r *issueReconcileRig) settleNativeAdmission(t *testing.T) {
	t.Helper()
	if err := runFixtureOwedPasses(pg.Worker(t.Context(), pg.ClassSupervise), r.w.admission, r.w.applyOwedAdmissionPass); err != nil {
		t.Fatalf("settle admission: %v\n%s", err, r.logs.String())
	}
}

func (d *droppingDispatch) seedHistory(summary dispatch.IssueSummary) {
	payload := map[string]any{"key": summary.Key, "status": summary.Status, "title": summary.Title, "rank": summary.Rank, "resolved_repo": summary.ResolvedRepo}
	if summary.HandedOver {
		payload["labels"] = []string{dispatch.LegionLabel}
	}
	if summary.Parent != nil {
		payload["parent"] = *summary.Parent
	}
	d.logs[summary.Key] = []json.RawMessage{(busEvent{
		ID: d.recordEventNumber(summary.Key, summary.LastSeq), Key: summary.Key, Seq: summary.LastSeq, Type: "issue.created",
		Actor: map[string]any{"kind": aPerson.Kind, "id": aPerson.ID}, Payload: payload,
		At: time.Date(2026, 10, 23, 17, 0, int(summary.LastSeq), 0, time.UTC),
	}).raw()}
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
	if r.client.native {
		r.consume(t, event)
		return
	}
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
	return reconcileEventPath(t, name, key, newIssueReconcileRig, path)
}

func reconcileEventPath(t *testing.T, name, key string, makeRig func(*testing.T) *issueReconcileRig, path func(*testing.T, *issueReconcileRig)) reconcileView {
	t.Helper()
	var view reconcileView
	if !runOrSkip(t, name, "there is no view of "+key+" to hold this test to", func(t *testing.T) {
		rig := makeRig(t)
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

	want := reconcileEventPath(t, "the delivered backlog", reconcileRunning, newNativeIssueReconcileRig, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "backlog", delivered.client.move(t, reconcileRunning, "status", backlog))
	})
	if want.Slot || want.DispatchStatus != "backlog" || want.Phase == phase.Implementing {
		t.Fatalf("the delivered backlog leaves %s at %+v, want it out of implementing with Dispatch's backlog and no slot", reconcileRunning, want)
	}

	rig := newNativeIssueReconcileRig(t)
	rig.client.move(t, reconcileRunning, "status", backlog)
	stop := rig.refresh(t)
	rig.w.wakeIssueReconcile(reconcileRunning)
	testwait.Eventually(t, "the reconcile to stop "+reconcileRunning, func() bool {
		got := viewOf(t, rig.w.pool, reconcileRunning)
		return got.DispatchStatus == "backlog" && got.Phase != phase.Implementing && !got.Slot
	})
	stop()
	if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
		t.Fatalf("%s after the reconcile = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
	}
	rig.client.assertScopedBacklogReads(t)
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

func TestEachWakeReadsWhatItsLossOwes(t *testing.T) {
	t.Parallel()
	rig := newNativeIssueReconcileRig(t)
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
	rig.client.move(t, reconcileWaiting, "labels", func(summary *dispatch.IssueSummary) { summary.HandedOver = false })
	stop := rig.refresh(t)

	rig.w.wakeIssueReconcile(reconcileRunning)
	testwait.Eventually(t, "the give-up to stop "+reconcileRunning, func() bool {
		got := viewOf(t, rig.w.pool, reconcileRunning)
		return got.DispatchStatus == "backlog" && got.Phase != phase.Implementing && !got.Slot
	})
	if got := viewOf(t, rig.w.pool, reconcileWaiting); !got.HandedOver || got.LastDispatchSeq != 1 {
		t.Fatalf("%s after the give-up of %s's event = %+v, want it as it stood: the give-up owes its issue alone", reconcileWaiting, reconcileRunning, got)
	}
	rig.client.assertScopedBacklogReads(t)

	rig.w.wakeIssueRelist()
	testwait.Eventually(t, "the gap to remove the label of "+reconcileWaiting, func() bool {
		got := viewOf(t, rig.w.pool, reconcileWaiting)
		return !got.HandedOver && got.LastDispatchSeq == 2
	})
	stop()
	if listings, rows, _ := rig.client.reads(); listings != 1 || !maps.Equal(rows, map[string]int{reconcileRunning: 2, reconcileWaiting: 1}) {
		t.Fatalf("the passes read %d listings and the rows %v, want one listing, %s's scoped read and revalidation, and one gap read of %s",
			listings, rows, reconcileRunning, reconcileWaiting)
	}

	rig.w.wakeIssueRelist()
	if err := rig.w.reconcile(t.Context()); err != nil {
		t.Fatalf("the boot's listing: %v", err)
	}
	if rig.w.owesIssueReconcile() {
		t.Fatal("the reconcile owes a read after the boot's own listing, want none: that listing covers the gap")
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
		rig := newNativeIssueReconcileRig(t)
		rig.client.move(t, reconcileRunning, "status", todo)
		for range 3 {
			rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
			rig.settleNativeAdmission(t)
		}
		kept(t, viewOf(t, rig.w.pool, reconcileRunning))
		if _, _, logReads := rig.client.reads(); logReads[reconcileRunning] != 1 {
			t.Fatalf("three passes read %s's log %d times, want once: the first records what Dispatch shows", reconcileRunning, logReads[reconcileRunning])
		}
	})
	t.Run("the boot", func(t *testing.T) {
		rig := newNativeIssueReconcileRig(t)
		rig.client.move(t, reconcileRunning, "status", todo)
		if err := rig.w.reconcileTaskAdmissionAtBoot(t.Context()); err != nil {
			t.Fatalf("the boot's listing: %v", err)
		}
		rig.settleNativeAdmission(t)
		kept(t, viewOf(t, rig.w.pool, reconcileRunning))
	})
}

func (r *issueReconcileRig) deliveredID(event intake.DispatchIssue) string {
	return intake.DispatchEventID(r.client.eventNumber(event.Key, event.Seq))
}

func TestAStoppedRootsTodoTheReconcileReadPastALaterEditResumesItOnItsEvent(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	todo := func(summary *dispatch.IssueSummary) { summary.Status = "todo" }
	type laterEdit struct {
		name, changed string
		edit          func(*dispatch.IssueSummary)
		stopsAgain    bool
	}
	type outcome struct {
		stopped, read, got *record.Issue
		replayed           intake.ReplayOutcome
		closed             record.IntakeClosedHow
	}
	resume := func(name string, later laterEdit, reads int, givenUp, laterFirst bool) (out outcome) {
		t.Helper()
		if !runOrSkip(t, name, "there is no record of "+reconcileRunning+" to hold this test to", func(t *testing.T) {
			rig := newNativeIssueReconcileRig(t)
			rig.deliver(t, "backlog", rig.client.move(t, reconcileRunning, "status", backlog))
			out.stopped = readIssue(t, rig.w.pool, reconcileRunning)
			if out.stopped == nil || out.stopped.StoppedBy != reconcileRunning {
				t.Fatalf("premise: %s after the person's backlog = %+v, want it stopped by itself", reconcileRunning, out.stopped)
			}
			moved := rig.client.move(t, reconcileRunning, "status", todo)
			var given record.IntakeFailure
			if givenUp {
				given = rig.giveUp(t, moved, 11)
			}
			edited := rig.client.move(t, reconcileRunning, later.changed, later.edit)
			if laterFirst {
				rig.consume(t, edited)
			}
			for range reads {
				rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
				rig.settleNativeAdmission(t)
			}
			out.read = readIssue(t, rig.w.pool, reconcileRunning)
			if !givenUp {
				rig.deliver(t, rig.deliveredID(moved), moved)
			}
			if !laterFirst {
				rig.deliver(t, rig.deliveredID(edited), edited)
			}
			if givenUp {
				answer, err := rig.replayAnswer(t, given, true)
				var closed *record.IntakeGiveUpClosedError
				switch {
				case errors.As(err, &closed):
					out.closed = closed.How
				case err != nil:
					t.Fatalf("replay give-up %d: %v", given.ID, err)
				case len(answer.Replayed) != 1:
					t.Fatalf("the replay of give-up %d answered %+v, want the one record replayed", given.ID, answer)
				default:
					out.replayed = answer.Replayed[0].Outcome
				}
				if _, err := intake.ApplyFact(t.Context(), rig.w.pool, "dispatch", "todo-under-another-id", moved, rig.w.handlers...); err != nil {
					t.Fatalf("apply the old todo under another receipt ID: %v", err)
				}
			}
			out.got = readIssue(t, rig.w.pool, reconcileRunning)
		}) {
			t.FailNow()
		}
		return out
	}
	same := func(t *testing.T, what string, got, control *record.Issue) {
		t.Helper()
		if got.StoppedBy != control.StoppedBy || got.Generation != control.Generation || got.Phase != control.Phase || got.Status != control.Status ||
			got.DispatchStatus != control.DispatchStatus || got.LastDispatchSeq != control.LastDispatchSeq {
			t.Errorf("%s left %s at %s/%s generation %d, Dispatch's %s at %d, stopped by %q; "+
				"want it as the delivery of the todo and the later edit alone leaves it, %s/%s generation %d, Dispatch's %s at %d, stopped by %q",
				what, reconcileRunning, got.Phase, got.Status, got.Generation, got.DispatchStatus, got.LastDispatchSeq, got.StoppedBy,
				control.Phase, control.Status, control.Generation, control.DispatchStatus, control.LastDispatchSeq, control.StoppedBy)
		}
	}
	for _, later := range []laterEdit{
		{name: "a retitle", changed: "title", edit: func(summary *dispatch.IssueSummary) { summary.Title = "retitled in Dispatch" }},
		{name: "a person's in_progress", changed: "status", edit: func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" }},
		{name: "a person's backlog again", changed: "status", edit: backlog, stopsAgain: true},
	} {
		control := resume("the control: the todo and "+later.name+", with no read before them", later, 0, false, false)
		if (control.got.StoppedBy != "") != later.stopsAgain || control.got.Generation != control.stopped.Generation+1 {
			t.Fatalf("control: the person's todo and %s delivered alone left %s generation %d stopped by %q, want generation %d stopped again: %t",
				later.name, reconcileRunning, control.got.Generation, control.got.StoppedBy, control.stopped.Generation+1, later.stopsAgain)
		}
		for _, reads := range []int{1, 2} {
			what := fmt.Sprintf("the todo and %s delivered after %d reads of the reconcile", later.name, reads)
			got := resume(what, later, reads, false, false)
			if got.read.Generation != got.stopped.Generation+1 {
				t.Errorf("%d reads of the reconcile left %s at generation %d stopped by %q, want generation %d: the read applies the person's todo on its own event",
					reads, reconcileRunning, got.read.Generation, got.read.StoppedBy, got.stopped.Generation+1)
			}
			same(t, what, got.got, control.got)
		}
		what := fmt.Sprintf("the todo's give-up, the give-up's reconcile, %s delivered, the todo's replay and its delivery under another id", later.name)
		got := resume(what, later, 1, true, false)
		same(t, what, got.got, control.got)
		if got.replayed != intake.ReplayAlreadyApplied {
			t.Errorf("the replay of the todo's give-up after %s answered %s, want %s: the reconcile applied the todo under its own event id",
				later.name, got.replayed, intake.ReplayAlreadyApplied)
		}
		what = fmt.Sprintf("later delivery before the give-up reconcile: the todo's give-up, %s delivered, the reconcile, the todo's replay and its delivery under another id",
			later.name)
		got = resume(what, later, 1, true, true)
		same(t, what, got.got, control.got)
		if got.closed != record.IntakeApplied {
			t.Errorf("the replay of the todo's give-up after %s's delivery and the reconcile found it closed %q and answered %q; "+
				"want it closed as applied before the replay: the delivery of the later event settles the given-up todo first",
				later.name, got.closed, got.replayed)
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

func TestAControllersTodoOfAStoppedChildTheReconcileReadPastALaterStatusEditResumesItOnce(t *testing.T) {
	t.Parallel()
	const child = "CAPTURE-962"
	for _, direct := range []bool{false, true} {
		how := "through the daemon"
		if direct {
			how = "its own"
		}
		resume := func(name, key string, read bool) (stopped, got *record.Issue) {
			t.Helper()
			if !runOrSkip(t, name, "there is no record of "+key+" to hold this test to", func(t *testing.T) {
				rig := newNativeIssueReconcileRig(t)
				putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: child, Tree: reconcileRunning, Parent: new(reconcileRunning), Project: "CAPTURE",
					Title: child, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C",
					LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
				rig.client.mu.Lock()
				summary := dispatch.IssueSummary{Key: child, ResolvedRepo: "acme/widgets", Title: child,
					Status: "in_progress", Rank: "C", Parent: new(reconcileRunning), LastSeq: 1}
				rig.client.listed = append(rig.client.listed, summary)
				rig.client.seedHistory(summary)
				rig.client.mu.Unlock()
				rig.deliver(t, "root-backlog", rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }))
				if key == child {
					rig.deliver(t, "root-todo", rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "todo" }))
				}
				stopped = readIssue(t, rig.w.pool, key)
				if stopped.StoppedBy != reconcileRunning {
					t.Fatalf("premise: %s after the person's backlog of %s is stopped by %q, want %s", key, reconcileRunning, stopped.StoppedBy, reconcileRunning)
				}
				toTodo := func(summary *dispatch.IssueSummary) { summary.Status = "todo" }
				var todo intake.DispatchIssue
				if direct {
					todo = rig.client.moveWith(t, key, "status", dispatch.Actor{Kind: "session", ID: "ses-controller"}, map[string]any{"status_role": "controller"}, toTodo)
				} else {
					recordOwnWriteIn(t, rig.w.pool, record.OwnWriteAsker{Issue: key, ReadingSeq: stopped.LastDispatchSeq, Status: "todo",
						Requester: claim.RoleController, Operation: "legion:set_status:" + key + ":controller-todo"})
					todo = rig.client.moveBy(t, key, "status", dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(child)}, toTodo)
				}
				edited := rig.client.move(t, key, "status", func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" })
				if read {
					rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{key})
					rig.settleNativeAdmission(t)
				}
				rig.deliver(t, "controller-todo", todo)
				rig.deliver(t, "person-in-progress", edited)
				got = readIssue(t, rig.w.pool, key)
			}) {
				t.FailNow()
			}
			return stopped, got
		}
		stopped, control := resume("the control: a child, the controller's todo "+how+", with no read before the events", child, false)
		if control.StoppedBy != "" || control.Generation != stopped.Generation+1 {
			t.Fatalf("control: the controller's todo %s and the person's in_progress delivered alone left %s generation %d stopped by %q; want generation %d with no stop",
				how, child, control.Generation, control.StoppedBy, stopped.Generation+1)
		}
		_, got := resume("a child, the controller's todo "+how+", with the reconcile's read before the events", child, true)
		if got.StoppedBy != "" || got.Generation != control.Generation || got.Phase != control.Phase || got.Status != control.Status ||
			got.DispatchStatus != control.DispatchStatus || got.LastDispatchSeq != control.LastDispatchSeq {
			t.Fatalf("the controller's todo %s and the person's in_progress delivered after the reconcile read them left %s at %s/%s generation %d, "+
				"Dispatch's %s at %d, stopped by %q; want it resumed once, as their delivery alone leaves it: %s/%s generation %d, Dispatch's %s at %d",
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
	want := reconcileEventPath(t, "the delivered backlog", reconcileRunning, newNativeIssueReconcileRig, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "backlog", delivered.client.moveBy(t, reconcileRunning, "status", aSession, backlog))
	})
	if want.DispatchStatus != "backlog" || want.Slot {
		t.Fatalf("the delivered session's backlog leaves %s at %+v, want it out of the workflow with Dispatch's backlog, as a person's backlog leaves it", reconcileRunning, want)
	}

	rig := newNativeIssueReconcileRig(t)
	rig.client.moveBy(t, reconcileRunning, "status", aSession, backlog)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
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
	rig := newNativeIssueReconcileRig(t)
	bounds := productionAppCalls()
	bounds.attempt = 50 * time.Millisecond
	rig.w.appCalls = &bounds
	rig.client.logDelay = 3 * bounds.attempt
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })

	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)

	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "backlog" || got.Slot {
		t.Fatalf("%s after a pass whose log read outlasted the attempt bound = %+v, want Dispatch's backlog applied", reconcileRunning, got)
	}
	if _, _, reads := rig.client.reads(); reads[reconcileRunning] == 0 {
		t.Fatal("the reconcile did not make the slow history read")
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
	for _, c := range []struct {
		name    string
		change  string
		move    func(*dispatch.IssueSummary)
		level   bool
		applied func(reconcileView, *record.Issue) bool
	}{
		{name: "a stale move", change: "status", move: func(summary *dispatch.IssueSummary) { summary.Status = "backlog" },
			applied: func(got reconcileView, _ *record.Issue) bool { return got.DispatchStatus == "backlog" && !got.Slot }},
		{name: "a level rename", change: "title", move: func(summary *dispatch.IssueSummary) { summary.Title = "renamed in Dispatch" }, level: true,
			applied: func(got reconcileView, issue *record.Issue) bool {
				return issue != nil && issue.Title == "renamed in Dispatch" && got.LastDispatchSeq == 2 && got.Phase == phase.Implementing && got.Slot
			}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := newNativeIssueReconcileRig(t)
			event := rig.client.move(t, reconcileRunning, c.change, c.move)
			refused := map[string]error{reconcileRunning: &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "internal error"}}
			warning := "workflow: could not take a status the listing shows and no delivered event applied; the issue is read again"
			if c.level {
				rig.client.rowErrs = refused
				warning = "workflow: the issue reconcile could not read an issue from Dispatch; it reads it again"
			} else {
				rig.client.logErrs = refused
			}

			rig.w.wakeIssueReconcile(reconcileRunning)
			rig.w.reconcileOwed(t.Context())
			rig.w.issueReconcileMu.Lock()
			owed := rig.w.issueReconcileOwed
			rig.w.issueReconcileMu.Unlock()
			queue := rig.w.taskIssues
			queue.mu.Lock()
			retries, retryRoster := maps.Clone(queue.retryReads), queue.retryRoster
			queue.mu.Unlock()
			if c.level {
				if owed.all || !maps.Equal(owed.issues, map[string]bool{reconcileRunning: true}) || retryRoster || len(retries) != 0 {
					t.Fatalf("after the refused detail read the reconcile owes %+v and the worker owes %v, want only a scoped read of %s",
						owed, retries, reconcileRunning)
				}
			} else if owed.all || len(owed.issues) != 0 || retryRoster || !maps.Equal(retries, map[string]int64{reconcileRunning: event.Seq}) {
				t.Fatalf("after the refused history the reconcile owes %+v and the worker owes %v, want only %s at %d in the worker's retry",
					owed, retries, reconcileRunning, event.Seq)
			}
			if listings, rows, _ := rig.client.reads(); listings != 0 || !maps.Equal(rows, map[string]int{reconcileRunning: 1}) {
				t.Fatalf("the refused pass read %d listings and the rows %v, want only %s once", listings, rows, reconcileRunning)
			}
			if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "in_progress" || got.LastDispatchSeq != 1 || !got.Slot {
				t.Fatalf("%s after the left-out pass = %+v, want it as it stood: nothing applied what the listing showed", reconcileRunning, got)
			}
			if got := readIssue(t, rig.w.pool, reconcileRunning); got == nil || got.Title != reconcileRunning {
				t.Fatalf("%s after the left-out pass = %+v, want the original title", reconcileRunning, got)
			}
			if lines := rig.repairsLogged(t); len(lines) != 0 || rig.w.issueRepairs.Load() != 0 {
				t.Fatalf("the pass logged repairs %v and counted %d, want none", lines, rig.w.issueRepairs.Load())
			}
			lines := loggedMessages(t, rig.logs.String(), warning)
			if len(lines) != 1 || lines[0]["level"] != "WARN" || lines[0]["issue"] != reconcileRunning || !strings.Contains(fmt.Sprint(lines[0]["error"]), "internal error") {
				t.Fatalf("the refused pass logged %v, want one WARN %q naming %s and the refusal", lines, warning, reconcileRunning)
			}

			rig.client.rowErrs, rig.client.logErrs = nil, nil
			if c.level {
				rig.w.reconcileOwed(t.Context())
				rig.settleNativeAdmission(t)
			} else {
				queue.retry(t.Context())
			}
			testwait.Eventually(t, "the owed read to apply "+reconcileRunning, func() bool {
				return c.applied(viewOf(t, rig.w.pool, reconcileRunning), readIssue(t, rig.w.pool, reconcileRunning))
			})
			wantReads := 3
			if c.level {
				wantReads = 2
			}
			if listings, rows, _ := rig.client.reads(); listings != 0 || !maps.Equal(rows, map[string]int{reconcileRunning: wantReads}) {
				t.Fatalf("the pass and retry read %d listings and the rows %v, want only %d reads of %s", listings, rows, wantReads, reconcileRunning)
			}
			if c.level && rig.w.owesIssueReconcile() {
				t.Fatal("the scoped read is still owed after the level rename applied")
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
