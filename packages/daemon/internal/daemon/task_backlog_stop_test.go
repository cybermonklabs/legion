package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The backlog stop of the task workflow (R36), held to the event Dispatch delivers: a session's
// backlog stops work as a person's does and keeps who made it, a read after a lost notification takes
// the stop the event would have taken (R53), and only those R35 and R36 let clear a stop clear it.

const backlogStopRoot, backlogStopWaiting = "CAPTURE-970", "CAPTURE-971"

var (
	backlogStopPerson  = dispatch.Actor{Kind: "user", ID: "a-person"}
	backlogStopSession = dispatch.Actor{Kind: "session", ID: "ses_worker"}
)

type backlogStopDispatch struct {
	eventLogDispatch
	mu                sync.Mutex
	rowReads          map[string]int
	staleStatusSource map[string]*dispatch.WorkflowPeopleSource
}

func (d *backlogStopDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.listed), nil
}

func (d *backlogStopDispatch) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.rowReads == nil {
		d.rowReads = map[string]int{}
	}
	d.rowReads[key]++
	at := slices.IndexFunc(d.listed, func(summary dispatch.IssueSummary) bool { return summary.Key == key })
	if at < 0 {
		return dispatch.Issue{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "no issue " + key}
	}
	summary := d.listed[at]
	return dispatch.Issue{Key: summary.Key, Project: "CAPTURE", Title: summary.Title, Status: summary.Status, Parent: summary.Parent, Rank: summary.Rank,
		Labels: summary.Labels, HandedOver: summary.HandedOver, LastSeq: summary.LastSeq, ResolvedRepo: summary.ResolvedRepo, LinksKnown: true}, nil
}

func (d *backlogStopDispatch) EventsAfter(_ context.Context, key string, after int64) ([]json.RawMessage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	var events []json.RawMessage
	for _, raw := range d.logs[key] {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			return nil, err
		}
		if event.Seq > after {
			events = append(events, raw)
		}
	}
	return events, nil
}

func (d *backlogStopDispatch) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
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

func (d *backlogStopDispatch) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return storedEvent(d.logs[key], key, id)
}

func (d *backlogStopDispatch) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return rankFromListing(project, returned, starting, holding, waiting, d.listed), nil
}

// noWrites fails the test if the daemon wrote to the stand-in Dispatch: a read sets no status back.
func (d *backlogStopDispatch) noWrites(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.statuses) != 0 || len(d.handOvers) != 0 || len(d.messages) != 0 {
		t.Fatalf("the daemon wrote to Dispatch: statuses %v, hand-overs %v, messages %v", d.statuses, d.handOvers, d.messages)
	}
}

// move changes the issue in the stand-in Dispatch as actor, stores the event Dispatch writes for it,
// and returns its fact.
func (d *backlogStopDispatch) move(t *testing.T, key, changed string, by dispatch.Actor, change func(*dispatch.IssueSummary)) intake.DispatchIssue {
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
	payload := map[string]any{"key": key, "status": summary.Status, "title": summary.Title, "rank": summary.Rank, "labels": labels,
		"resolved_repo": summary.ResolvedRepo, "external_links": []any{}, "changed": []string{changed}}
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

// statusSource is who set the issue's current status, as the workflow's people block names it: the
// actor of the newest stored event that changed the status.
func (d *backlogStopDispatch) statusSource(key, status string, revision int64) *dispatch.WorkflowPeople {
	d.mu.Lock()
	defer d.mu.Unlock()
	if source := d.staleStatusSource[key]; source != nil {
		return &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{
			Value: status, IssueRevision: revision, Changed: source,
		}}
	}
	for _, raw := range slices.Backward(d.logs[key]) {
		var event struct {
			ID        int64          `json:"id"`
			Seq       int64          `json:"seq"`
			Type      string         `json:"type"`
			CreatedAt time.Time      `json:"created_at"`
			Actor     dispatch.Actor `json:"actor"`
			Payload   struct {
				Changed []string `json:"changed"`
			} `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil || event.Type != "issue.updated" && event.Type != "issue.closed" ||
			event.Type == "issue.updated" && !slices.Contains(event.Payload.Changed, "status") {
			continue
		}
		return &dispatch.WorkflowPeople{Status: dispatch.WorkflowStatus{Value: status, IssueRevision: revision,
			Changed: &dispatch.WorkflowPeopleSource{EventID: event.ID, Sequence: event.Seq, At: event.CreatedAt, Actor: event.Actor}}}
	}
	return nil
}

// backlogStopTasks answers the workflow of each issue from the stand-in Dispatch's listing. With
// people set it names who set the current status, as Dispatch's workflow read does.
type backlogStopTasks struct {
	dispatch.TaskIssueClient
	client *backlogStopDispatch
	people bool
}

func (c backlogStopTasks) WorkflowSnapshot(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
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
	snapshot := dispatch.WorkflowSnapshot{Issue: key, Project: "CAPTURE", Revision: summary.LastSeq, Open: open, Status: summary.Status,
		Labeled: summary.HandedOver, Parent: parent, Admission: dispatch.WorkflowAdmission{Rank: &rank,
			Eligible: open && summary.HandedOver && !dispatch.Parked(summary.Status) && summary.Status != "triage"}}
	if c.people {
		snapshot.People = c.client.statusSource(key, summary.Status, summary.LastSeq)
	}
	return snapshot, nil
}

func (backlogStopTasks) OutsideTaskGrants(context.Context, string) ([]dispatch.OutsideTaskGrant, error) {
	return nil, nil
}

func (backlogStopTasks) PutTaskPlan(_ context.Context, issue, _ string, _ dispatch.TaskPlanWrite) (dispatch.WorkflowPlan, error) {
	return dispatch.WorkflowPlan{}, &dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "the stand-in Dispatch selects no plan for " + issue}
}

type backlogStopRig struct {
	w      *workflowRuntime
	client *backlogStopDispatch
}

// newBacklogStopRig opens the workflow runtime with its task workflow wired as configureTaskWorkflow
// wires it (a task issue queue that applies each snapshot with applyTaskSnapshot, the lifecycle
// handlers, the retained roster of slotted issues, admission's task reads) over a stand-in Dispatch
// that drops notifications: a running root with a slot and a waiting root.
func newBacklogStopRig(t *testing.T, people bool) *backlogStopRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	consumers, _ := bootClaimConsumersOn(t, pool)
	logger := slog.New(slog.NewJSONHandler(&syncBuffer{}, nil))
	records := record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: backlogStopRoot, Tree: backlogStopRoot, Project: "CAPTURE", Title: backlogStopRoot,
		Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A", HandedOver: true,
		LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	putOutboxIssue(t, pool, records, record.Issue{Key: backlogStopWaiting, Tree: backlogStopWaiting, Project: "CAPTURE", Title: backlogStopWaiting,
		Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", HandedOver: true,
		LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: backlogStopRoot, Index: 0, AdmittedAt: catchUpClock()}); err != nil {
			return err
		}
		return openTreeTx(ctx, tx, "CAPTURE", backlogStopRoot)
	})
	client := &backlogStopDispatch{}
	client.listed = []dispatch.IssueSummary{
		{Key: backlogStopRoot, ResolvedRepo: "acme/widgets", Title: backlogStopRoot, Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1},
		{Key: backlogStopWaiting, ResolvedRepo: "acme/widgets", Title: backlogStopWaiting, Status: "todo", Rank: "B", HandedOver: true, LastSeq: 1},
	}
	repos := newRepositories("CAPTURE", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, logger, workflowtest.Core)
	admission := admit.New(records, engine, 1, "CAPTURE", logger)
	w := &workflowRuntime{
		pool: pool, records: records, admission: admission, engine: engine, handlers: []intake.Handler{engine, admission},
		repositories: repos, defaultBranches: branches, dispatch: client, dispatchProject: "CAPTURE", bootID: "backlog-stop-boot",
		log: logger, consumers: consumers, installs: &installations{}, issueReconcileWake: make(chan struct{}, 1),
	}
	tasks := backlogStopTasks{client: client, people: people}
	life, end := context.WithCancel(context.Background())
	t.Cleanup(end)
	w.life = life
	w.bootStore = openOutboxStore(t, pool)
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
	return &backlogStopRig{w: w, client: client}
}

// settle waits until the task queue has run each reconcile offered to it and the issue reconcile owes
// no read; it runs the owed reads itself, as runIssueReconciliation would.
func (r *backlogStopRig) settle(t *testing.T) {
	t.Helper()
	q := r.w.taskIssues
	idle := func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.issues) == 0 && len(q.retryReads) == 0 && !q.retryRoster
	}
	testwait.Eventually(t, "the task queue and the issue reconcile to settle", func() bool {
		if !idle() {
			q.retry(t.Context())
			return false
		}
		if r.w.owesIssueReconcile() {
			r.w.reconcileOwed(t.Context())
			return false
		}
		return idle() && !r.w.owesIssueReconcile()
	})
}

// receive hands the notification of a stored Dispatch event to the issue worker with the hint the
// intake builds for it (intake/task_issue.go taskIssueHint), and waits for the work it offers.
func (r *backlogStopRig) receive(t *testing.T, event intake.DispatchIssue) {
	t.Helper()
	r.client.mu.Lock()
	raw, found, err := storedEvent(r.client.logs[event.Key], event.Key, 1000+event.Seq)
	r.client.mu.Unlock()
	if err != nil || !found {
		t.Fatalf("the stand-in Dispatch stores no event at %d of %s (%v)", event.Seq, event.Key, err)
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
	hint := intake.IssueHint{Issue: event.Key, Event: 1000 + event.Seq, Revision: event.Seq, Kind: stored.Type,
		Lifecycle: stored.Type == "issue.updated" && (stored.Payload.LegionLabelChange == "removed" ||
			moved && (dispatch.Parked(stored.Payload.Status) || stored.Payload.Status == "triage" || stored.Payload.Status == "todo"))}
	if err := r.w.taskIssues.reconcile(t.Context(), hint); err != nil {
		t.Fatalf("the issue worker's reconcile of %+v: %v", hint, err)
	}
	r.settle(t)
}

// giveUp is the read the intake wakes when it gives up a Dispatch issue event (intake/giveup.go):
// the issue reconcile of that issue alone.
func (r *backlogStopRig) giveUp(t *testing.T, key string) {
	t.Helper()
	r.w.wakeIssueReconcile(key)
	r.settle(t)
}

// rosterRead is the read after a consumer gap (configureIntake sets DispatchGap to requestRoster).
func (r *backlogStopRig) rosterRead(t *testing.T) {
	t.Helper()
	if err := r.w.taskIssues.readRoster(t.Context()); err != nil {
		t.Fatalf("the gap's roster read: %v", err)
	}
	r.settle(t)
}

// pass runs an admission pass with nothing behind Dispatch: the issue reconcile of the whole listing.
// A read runs one; a delivered event leaves the next to whatever comes after it, and a pass releases
// the slot of a lingering root (admit releaseReason, TakenTreeLingers). The controls run one, so that
// both sides are compared after the same pass.
func (r *backlogStopRig) pass(t *testing.T) {
	t.Helper()
	r.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	r.settle(t)
}

type backlogStopView struct {
	Phase           phase.Phase
	Status          string
	DispatchStatus  string
	LastDispatchSeq int64
	OwnState        record.IssueState
	HandedOver      bool
	Lingers         bool
	Slot            bool
	StoppedBy       string
	Title           string
	Rank            string
}

func backlogStopViewOf(t *testing.T, pool *store.Pool, key string) backlogStopView {
	t.Helper()
	var view backlogStopView
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		issue, err := records.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return err
		}
		view = backlogStopView{Phase: issue.Phase, Status: issue.Status, DispatchStatus: issue.DispatchStatus, LastDispatchSeq: issue.LastDispatchSeq,
			OwnState: issue.OwnState, HandedOver: issue.HandedOver, Lingers: issue.LingerUntil != nil, StoppedBy: issue.StoppedBy,
			Title: issue.Title, Rank: issue.Rank}
		slots, err := records.Slots(ctx, tx)
		view.Slot = slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == key })
		return err
	})
	return view
}

// backlogStopActor reads who made the stop that holds key (issues.stop_actor).
func backlogStopActor(t *testing.T, pool *store.Pool, key string) string {
	t.Helper()
	var actor string
	if err := pool.QueryRow(t.Context(), `select stop_actor from issues where key = $1`, key).Scan(&actor); err != nil {
		t.Fatalf("read who stopped %s: %v", key, err)
	}
	return actor
}

func backlogStopPath(t *testing.T, name, key string, people bool, path func(t *testing.T, rig *backlogStopRig)) (backlogStopView, string) {
	t.Helper()
	var view backlogStopView
	var actor string
	if !t.Run(name, func(t *testing.T) {
		rig := newBacklogStopRig(t, people)
		path(t, rig)
		view = backlogStopViewOf(t, rig.w.pool, key)
		if view.StoppedBy != "" {
			actor = backlogStopActor(t, rig.w.pool, key)
		}
	}) {
		t.FailNow()
	}
	return view, actor
}

func backlogStopTo(status string) func(*dispatch.IssueSummary) {
	return func(summary *dispatch.IssueSummary) { summary.Status = status }
}

// Cause 3: intake/task_issue.go decoded a park as a stop only for a person or the controller, so a
// session's backlog that Dispatch accepted left the issue at work.
func TestBacklogStopASessionsBacklogStopsWorkAsAPersonsDoes(t *testing.T) {
	t.Parallel()
	person, personActor := backlogStopPath(t, "the control, a person's delivered backlog", backlogStopRoot, false, func(t *testing.T, rig *backlogStopRig) {
		rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
	})
	if person.DispatchStatus != "backlog" || person.Phase == phase.Implementing || person.StoppedBy != backlogStopRoot {
		t.Fatalf("a person's delivered backlog leaves %s at %+v, want it stopped by its own backlog, out of implementing: the control cannot fail",
			backlogStopRoot, person)
	}
	session, sessionActor := backlogStopPath(t, "a session's delivered backlog", backlogStopRoot, false, func(t *testing.T, rig *backlogStopRig) {
		rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopSession, backlogStopTo("backlog")))
	})
	if session != person {
		t.Fatalf("a session's delivered backlog leaves %s at %+v, want it stopped as a person's backlog leaves it, %+v", backlogStopRoot, session, person)
	}
	if personActor != "user:a-person" || sessionActor != "session:ses_worker" {
		t.Fatalf("the stops keep the actors %q (person) and %q (session), want %q and %q", personActor, sessionActor, "user:a-person", "session:ses_worker")
	}
}

type backlogStopEvent struct {
	dispatch.Client
	issue string
	raw   json.RawMessage
}

func (e *backlogStopEvent) IssueEvent(_ context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	if issue != e.issue || id != 401 {
		return nil, false, fmt.Errorf("unexpected Dispatch event %d for %s", id, issue)
	}
	return e.raw, true, nil
}

func (*backlogStopEvent) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

// Cause 3: with a session's backlog a stop, the stop keeps its actor, and a todo clears it only where
// R35 and R36 allow: a session clears only its own stop of a child; a person's, the controller's, a
// read's, another session's, an ancestor's stop and a stopped root stay stopped.
func TestBacklogStopATodoClearsOnlyAStopItsWriterMayClear(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-976", "LEGION-977"
	session := map[string]any{"kind": "session", "id": "ses_parent"}
	for _, tc := range []struct {
		name               string
		key                string
		stoppedBy, actor   string
		mover              map[string]any
		status, statusRole string
		wantBy, wantActor  string
	}{
		{name: "a session clears its own stop of a child", key: child, stoppedBy: child, actor: "session:ses_parent",
			mover: session, status: "todo"},
		{name: "a session does not clear a person's stop of a child", key: child, stoppedBy: child, actor: "user:a-person",
			mover: session, status: "todo", wantBy: child, wantActor: "user:a-person"},
		{name: "a session does not clear the controller's stop of a child", key: child, stoppedBy: child, actor: "controller",
			mover: session, status: "todo", wantBy: child, wantActor: "controller"},
		{name: "a session does not clear a stop taken from a read", key: child, stoppedBy: child, actor: "dispatch",
			mover: session, status: "todo", wantBy: child, wantActor: "dispatch"},
		{name: "a session does not clear a stop recorded with no actor", key: child, stoppedBy: child, actor: "",
			mover: session, status: "todo", wantBy: child},
		{name: "a session does not clear another session's stop", key: child, stoppedBy: child, actor: "session:ses_other",
			mover: session, status: "todo", wantBy: child, wantActor: "session:ses_other"},
		{name: "a session does not clear the stop of an issue above the child", key: child, stoppedBy: root, actor: "session:ses_parent",
			mover: session, status: "todo", wantBy: root, wantActor: "session:ses_parent"},
		{name: "a session does not resume a root it stopped", key: root, stoppedBy: root, actor: "session:ses_parent",
			mover: session, status: "todo", wantBy: root, wantActor: "session:ses_parent"},
		{name: "the controller clears a session's stop of a child", key: child, stoppedBy: child, actor: "session:ses_parent",
			mover: map[string]any{"kind": "session", "id": "bound-controller"}, status: "todo", statusRole: "controller"},
		{name: "a person's later park takes the session's name off its stop", key: child, stoppedBy: child, actor: "session:ses_parent",
			mover: map[string]any{"kind": "user", "id": "a-person"}, status: "icebox", wantBy: child, wantActor: "user:a-person"},
		{name: "a session's park keeps its name on a stop it made", key: child, actor: "",
			mover: session, status: "backlog", wantBy: child, wantActor: "session:ses_parent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := openOutboxStore(t, isolatedOutboxPool(t))
			rootBy, rootActor := "", ""
			if tc.stoppedBy == root {
				rootBy, rootActor = root, tc.actor
			}
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, stopped_by, stop_actor, stop_seq)
				values ($1, $1, 'LEGION', 'Root', 'implementing', 1, 'in_progress', 'B', 14, $2, $3, case when $2 <> '' then 14 else 0 end)`, root, rootBy, rootActor); err != nil {
				t.Fatal(err)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: tc.key, Project: "LEGION", Open: true, Labeled: true, Status: tc.status, Revision: 15}
			payload := map[string]any{"key": tc.key, "title": "Ready", "status": tc.status, "rank": "B",
				"labels": []string{"legion"}, "changed": []string{"status"}}
			if tc.statusRole != "" {
				payload["status_role"] = tc.statusRole
			}
			if tc.key == child {
				if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq, stopped_by, stop_actor, stop_seq)
					values ($1, $2, $2, 'LEGION', 'Child', 'implementing', 1, 'in_progress', 'B', 14, $3, $4, case when $3 <> '' then 14 else 0 end)`,
					child, root, tc.stoppedBy, tc.actor); err != nil {
					t.Fatal(err)
				}
				snapshot.Parent = &dispatch.WorkflowTaskReference{Issue: root, TaskKey: "default/child"}
				payload["parent"] = root
			}
			raw, err := json.Marshal(map[string]any{"id": 401, "issue_key": tc.key, "seq": 15, "type": "issue.updated", "notify": true,
				"created_at": time.Now().UTC(), "actor": tc.mover, "payload": payload})
			if err != nil {
				t.Fatal(err)
			}
			work := &workflowRuntime{pool: st.Pool(), dispatch: &backlogStopEvent{issue: tc.key, raw: raw}, dispatchProject: "LEGION", projectID: "legion",
				records: record.NewStore(), log: quietLogger()}
			queue := &taskIssueQueue{work: work}
			hint := intake.IssueHint{Issue: tc.key, Kind: "issue.updated", Event: 401, Revision: 15, Lifecycle: true}
			if _, err := queue.applyLifecycle(ctx, snapshot, hint, queue.work.dispatch.IssueEvent); err != nil {
				t.Fatal(err)
			}
			var by, actor string
			if err := st.Pool().QueryRow(ctx, `select stopped_by, stop_actor from issues where key = $1`, tc.key).Scan(&by, &actor); err != nil {
				t.Fatal(err)
			}
			if by != tc.wantBy || by != "" && actor != tc.wantActor {
				t.Fatalf("%s left %s stopped by %q (actor %q), want %q (actor %q)", tc.name, tc.key, by, actor, tc.wantBy, tc.wantActor)
			}
		})
	}
}

// Cause 2: the gap's roster read (DispatchGap is requestRoster) reconciled the running root as a
// reload, and no case of taskIssueQueue.reconcile applied the backlog it showed. The read takes the
// lost backlog at its own stored event (recoverMissedTaskStop), so the stop keeps the actor that event
// names, as the delivered event's stop does, whether or not the workflow names who set the status.
func TestBacklogStopTheGapsRosterReadTakesALostBacklog(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		by     dispatch.Actor
		people bool
		actor  string
	}{
		{name: "a person's backlog, its mover named by the workflow", by: backlogStopPerson, people: true, actor: "user:a-person"},
		{name: "a session's backlog, its mover named by the workflow", by: backlogStopSession, people: true, actor: "session:ses_worker"},
		{name: "a person's backlog, its mover named by its stored event alone", by: backlogStopPerson, actor: "user:a-person"},
		{name: "a session's backlog, its mover named by its stored event alone", by: backlogStopSession, actor: "session:ses_worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want, _ := backlogStopPath(t, "the control, the backlog delivered", backlogStopRoot, tc.people, func(t *testing.T, rig *backlogStopRig) {
				rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
				rig.pass(t)
			})
			if want.DispatchStatus != "backlog" || want.Phase == phase.Implementing || want.StoppedBy != backlogStopRoot {
				t.Fatalf("the delivered backlog leaves %s at %+v, want it stopped: the control cannot fail", backlogStopRoot, want)
			}
			got, actor := backlogStopPath(t, "the gap's roster read", backlogStopRoot, tc.people, func(t *testing.T, rig *backlogStopRig) {
				rig.client.move(t, backlogStopRoot, "status", tc.by, backlogStopTo("backlog"))
				rig.rosterRead(t)
				rig.client.noWrites(t)
			})
			if got != want {
				t.Fatalf("%s after the gap's roster read = %+v, want it as the delivered backlog leaves it, %+v", backlogStopRoot, got, want)
			}
			if actor != tc.actor {
				t.Fatalf("the stop the roster read took keeps the actor %q, want %q", actor, tc.actor)
			}
		})
	}
}

// Cause 1: the give-up's read (wakeIssueReconcile, reconcileIssues, reconcileTaskAdmission) took
// nothing from a listing that is not todo (task_admission.go, the !AdmissionBound branch), so a
// status a lost event set stayed unapplied. This read takes the stop (recoverTaskStop) at its own
// event in the issue's event log, so the stop keeps the mover that event names, as the delivered
// event's stop does, also where the workflow does not name who set the status.
func TestBacklogStopTheGiveUpsReadTakesTheStatusALostEventSet(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		changed string
		by      dispatch.Actor
		change  func(*dispatch.IssueSummary)
		check   func(t *testing.T, want backlogStopView)
		actor   string
		unnamed bool
	}{
		{name: "a person's backlog", changed: "status", by: backlogStopPerson, change: backlogStopTo("backlog"), actor: "user:a-person",
			check: func(t *testing.T, want backlogStopView) {
				if want.DispatchStatus != "backlog" || want.Phase == phase.Implementing || want.StoppedBy != backlogStopRoot {
					t.Fatalf("the delivered backlog leaves %s at %+v, want it stopped: the control cannot fail", backlogStopRoot, want)
				}
			}},
		{name: "a session's backlog", changed: "status", by: backlogStopSession, change: backlogStopTo("backlog"), actor: "session:ses_worker",
			check: func(t *testing.T, want backlogStopView) {
				if want.DispatchStatus != "backlog" || want.Phase == phase.Implementing || want.StoppedBy != backlogStopRoot {
					t.Fatalf("the delivered backlog leaves %s at %+v, want it stopped: the control cannot fail", backlogStopRoot, want)
				}
			}},
		{name: "a person's backlog, its mover not named by the workflow", changed: "status", by: backlogStopPerson, change: backlogStopTo("backlog"),
			actor: "user:a-person", unnamed: true,
			check: func(t *testing.T, want backlogStopView) {
				if want.DispatchStatus != "backlog" || want.Phase == phase.Implementing || want.StoppedBy != backlogStopRoot {
					t.Fatalf("the delivered backlog leaves %s at %+v, want it stopped: the control cannot fail", backlogStopRoot, want)
				}
			}},
		{name: "a person's icebox", changed: "status", by: backlogStopPerson, change: backlogStopTo("icebox"), actor: "user:a-person",
			check: func(t *testing.T, want backlogStopView) {
				if want.DispatchStatus != "icebox" || want.Phase == phase.Implementing || want.StoppedBy != backlogStopRoot {
					t.Fatalf("the delivered icebox leaves %s at %+v, want it stopped: the control cannot fail", backlogStopRoot, want)
				}
			}},
		{name: "a person's done", changed: "status", by: backlogStopPerson, change: backlogStopTo(record.DoneStatus),
			check: func(t *testing.T, want backlogStopView) {
				if want.Phase != phase.Done || want.Status != record.DoneStatus || want.DispatchStatus != record.DoneStatus {
					t.Fatalf("the delivered done leaves %s at %+v, want it done: the control cannot fail", backlogStopRoot, want)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want, wantActor := backlogStopPath(t, "the control, the event delivered", backlogStopRoot, true, func(t *testing.T, rig *backlogStopRig) {
				rig.receive(t, rig.client.move(t, backlogStopRoot, tc.changed, tc.by, tc.change))
				rig.pass(t)
			})
			tc.check(t, want)
			got, actor := backlogStopPath(t, "the give-up's read", backlogStopRoot, !tc.unnamed, func(t *testing.T, rig *backlogStopRig) {
				rig.client.move(t, backlogStopRoot, tc.changed, tc.by, tc.change)
				rig.giveUp(t, backlogStopRoot)
				rig.client.noWrites(t)
			})
			if got != want {
				t.Fatalf("%s after the give-up's read = %+v, want it as the delivered event leaves it, %+v", backlogStopRoot, got, want)
			}
			if actor != tc.actor || wantActor != tc.actor {
				t.Fatalf("the stops keep the actors %q (read) and %q (delivered), want %q for both", actor, wantActor, tc.actor)
			}
		})
	}
}

func TestBacklogStopTheGiveUpsReadDoesNotCreditAnUnprovenMover(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		mover  dispatch.Actor
		people bool
		stale  bool
		resume bool
	}{
		{name: "no mover named", mover: backlogStopPerson},
		{name: "a stale session move", mover: backlogStopPerson, people: true, stale: true},
		{name: "a fresh session move", mover: backlogStopSession, people: true, resume: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const child = "CAPTURE-3"
			parent := backlogStopRoot
			rig := newBacklogStopRig(t, tc.people)
			rig.client.mu.Lock()
			rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: child, Parent: &parent,
				ResolvedRepo: "acme/widgets", Title: child, Status: "todo", Rank: "C", HandedOver: true, LastSeq: 1})
			rig.client.mu.Unlock()
			started := rig.client.move(t, child, "status", backlogStopSession, backlogStopTo("in_progress"))
			putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: child, Tree: parent, Parent: &parent,
				Project: "CAPTURE", Title: child, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
				DispatchStatus: "in_progress", Rank: "C", HandedOver: true, LastDispatchSeq: started.Seq,
				Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
			if tc.stale {
				earlier := rig.client.statusSource(child, "in_progress", started.Seq)
				rig.client.mu.Lock()
				rig.client.staleStatusSource = map[string]*dispatch.WorkflowPeopleSource{child: earlier.Status.Changed}
				rig.client.mu.Unlock()
			}

			parked := rig.client.move(t, child, "status", tc.mover, backlogStopTo("backlog"))
			rig.giveUp(t, child)
			stopped := backlogStopViewOf(t, rig.w.pool, child)
			if stopped.LastDispatchSeq != parked.Seq || stopped.DispatchStatus != "backlog" || stopped.StoppedBy != child {
				t.Fatalf("the give-up read left %s at %+v, want its stop at revision %d", child, stopped, parked.Seq)
			}
			rig.client.noWrites(t)

			todo := rig.client.move(t, child, "status", backlogStopSession, backlogStopTo("todo"))
			rig.receive(t, todo)
			after := backlogStopViewOf(t, rig.w.pool, child)
			wantStop := child
			if tc.resume {
				wantStop = ""
			}
			if after.LastDispatchSeq != todo.Seq || after.StoppedBy != wantStop {
				t.Fatalf("the session's todo left %s at revision %d stopped by %q, want revision %d stopped by %q",
					child, after.LastDispatchSeq, after.StoppedBy, todo.Seq, wantStop)
			}
		})
	}
}

// TestBacklogStopAChildThatMissedItsStopsEndsAsTheirDeliveryLeavesIt takes a running child that missed
// one stop, two stops by two actors in either order, or a backlog and then a removal of the label. The
// daemon learns of them through the listing pass, a reload at the revision, or no read before the next
// event, a todo. After the read and after the todo, the child must equal a control where each event is
// delivered: its record, and the actor and the sequence of the stop that holds it.
func TestBacklogStopAChildThatMissedItsStopsEndsAsTheirDeliveryLeavesIt(t *testing.T) {
	t.Parallel()
	const child = "CAPTURE-972"
	type stop struct {
		by      dispatch.Actor
		changed string
		change  func(*dispatch.IssueSummary)
	}
	session := stop{by: backlogStopSession, changed: "status", change: backlogStopTo("backlog")}
	person := stop{by: backlogStopPerson, changed: "status", change: backlogStopTo("icebox")}
	unlabel := stop{by: backlogStopPerson, changed: "labels", change: func(summary *dispatch.IssueSummary) { summary.HandedOver = false }}
	type afterTodo int
	const (
		todoUnchecked afterTodo = iota
		todoKeepsTheStop
		todoClearsTheStop
	)
	type end struct {
		view    backlogStopView
		actor   string
		stopSeq int64
	}
	endOf := func(t *testing.T, rig *backlogStopRig) end {
		t.Helper()
		got := end{view: backlogStopViewOf(t, rig.w.pool, child)}
		if got.view.StoppedBy != "" {
			got.actor = backlogStopActor(t, rig.w.pool, child)
		}
		if issue := readIssue(t, rig.w.pool, child); issue != nil {
			got.stopSeq = issue.StopSeq
		}
		return got
	}
	newRig := func(t *testing.T) *backlogStopRig {
		t.Helper()
		rig := newBacklogStopRig(t, true)
		parent := backlogStopRoot
		putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: child, Tree: backlogStopRoot, Parent: &parent, Project: "CAPTURE", Title: child,
			Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C", HandedOver: true,
			LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
		rig.client.mu.Lock()
		rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: child, Parent: &parent, ResolvedRepo: "acme/widgets", Title: child,
			Status: "in_progress", Rank: "C", HandedOver: true, LastSeq: 1})
		rig.client.mu.Unlock()
		return rig
	}
	listing := func(t *testing.T, rig *backlogStopRig) {
		t.Helper()
		row, err := rig.client.IssueRow(t.Context(), child)
		if err != nil {
			t.Fatal(err)
		}
		fact := intake.ListedIssue(summaryOf(row))
		if local := readIssue(t, rig.w.pool, child); local == nil || !local.Behind(fact.Seq) || fact.AdmissionBound() {
			t.Fatalf("the listing shows %s at %d with status %s, which the listing pass does not take as a status no delivered event applied (record %+v)",
				child, fact.Seq, fact.Status, local)
		}
		if err := rig.w.applyUnseenListedStatus(t.Context(), fact); err != nil {
			t.Fatal(err)
		}
		rig.settle(t)
	}
	reload := func(t *testing.T, rig *backlogStopRig) {
		t.Helper()
		row, err := rig.client.IssueRow(t.Context(), child)
		if err != nil {
			t.Fatal(err)
		}
		if err := rig.w.taskIssues.reconcile(t.Context(), intake.IssueHint{Issue: child, Revision: row.LastSeq, Reload: true}); err != nil {
			t.Fatal(err)
		}
		rig.settle(t)
	}
	for _, read := range []struct {
		name string
		run  func(*testing.T, *backlogStopRig)
	}{
		{name: "the listing pass reads it first", run: listing},
		{name: "a reload at the revision reads it first", run: reload},
		{name: "no read before the next event"},
	} {
		for _, order := range []struct {
			name  string
			stops []stop
			actor string
			todo  afterTodo
		}{
			{name: "a session's backlog alone", stops: []stop{session}, actor: "session:ses_worker", todo: todoClearsTheStop},
			{name: "a person's icebox alone", stops: []stop{person}, actor: "user:a-person", todo: todoKeepsTheStop},
			{name: "a session's backlog, then a person's icebox", stops: []stop{session, person}, actor: "user:a-person", todo: todoKeepsTheStop},
			{name: "a person's icebox, then a session's backlog", stops: []stop{person, session}, todo: todoKeepsTheStop},
			{name: "a session's backlog, then a person's removal of the label", stops: []stop{session, unlabel}, todo: todoUnchecked},
		} {
			t.Run(read.name+"/"+order.name, func(t *testing.T) {
				t.Parallel()
				var stopped, after end
				var lastSeq int64
				if !t.Run("the control, each event delivered", func(t *testing.T) {
					rig := newRig(t)
					for _, s := range order.stops {
						fact := rig.client.move(t, child, s.changed, s.by, s.change)
						rig.receive(t, fact)
						lastSeq = fact.Seq
					}
					stopped = endOf(t, rig)
					rig.receive(t, rig.client.move(t, child, "status", backlogStopSession, backlogStopTo("todo")))
					after = endOf(t, rig)
				}) {
					t.FailNow()
				}
				t.Logf("delivered, the stops leave %s at %+v; the todo then leaves it at %+v", child, stopped, after)
				if stopped.view.StoppedBy != child || stopped.view.LastDispatchSeq != lastSeq ||
					order.actor != "" && (stopped.actor != order.actor || stopped.stopSeq != lastSeq) {
					t.Fatalf("the delivered stops leave %s at %+v, want it stopped at revision %d (by %q at %d when named): the control cannot fail",
						child, stopped, lastSeq, order.actor, lastSeq)
				}
				if order.todo == todoKeepsTheStop && after.view.StoppedBy != child || order.todo == todoClearsTheStop && after.view.StoppedBy != "" {
					t.Fatalf("the delivered todo leaves %s at %+v, want the stop kept %t: the control cannot fail", child, after, order.todo == todoKeepsTheStop)
				}
				t.Run(read.name, func(t *testing.T) {
					rig := newRig(t)
					for _, s := range order.stops {
						rig.client.move(t, child, s.changed, s.by, s.change)
					}
					if read.run != nil {
						read.run(t, rig)
						if got := endOf(t, rig); got != stopped {
							t.Errorf("after the read %s is %+v, want it as the delivered stops leave it, %+v", child, got, stopped)
						}
					}
					rig.receive(t, rig.client.move(t, child, "status", backlogStopSession, backlogStopTo("todo")))
					if got := endOf(t, rig); got != after {
						t.Errorf("after the session's todo %s is %+v, want it as after the delivered stops and the todo, %+v", child, got, after)
					}
				})
			})
		}
	}
}

func TestAListedTodoIsRecordedWithoutStartingAndDoesNotSpendThePersonsMove(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		listings int
		retitled bool
	}{
		{name: "control: no listing, the todo then a retitle", retitled: true},
		{name: "a listing at the todo's own sequence", listings: 1},
		{name: "a listing at a later retitle's sequence", listings: 1, retitled: true},
		{name: "a second listing before the events", listings: 2, retitled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			root := backlogStopRoot
			rig.receive(t, rig.client.move(t, root, "status", backlogStopPerson, backlogStopTo("backlog")))
			stopped := readIssue(t, rig.w.pool, root)
			if stopped == nil || stopped.StoppedBy != root || stopped.Phase != phase.Done {
				t.Fatalf("after the person's backlog, %s stands at %+v; want it stopped by itself with its run ended", root, stopped)
			}

			todo := rig.client.move(t, root, "status", backlogStopPerson, backlogStopTo("todo"))
			var retitle intake.DispatchIssue
			latest := todo.Seq
			if tc.retitled {
				retitle = rig.client.move(t, root, "title", backlogStopPerson, func(summary *dispatch.IssueSummary) {
					summary.Title = "Retitled"
				})
				latest = retitle.Seq
			}
			// The listing can offer the stored event to the issue worker. Keep that
			// delivery pending while observing what the listing itself committed.
			ready := make(chan struct{})
			rig.w.taskIssues.ready = ready
			beforeStarts := listedTodoStarts(t, rig.w.pool, root)
			for pass := range tc.listings {
				rig.listStoppedTodo(t, root, latest, pass)
				listed := readIssue(t, rig.w.pool, root)
				if listed.LastDispatchSeq != stopped.LastDispatchSeq || listed.DispatchStatus != stopped.DispatchStatus ||
					listed.Status != stopped.Status || listed.Phase != stopped.Phase || listed.Generation != stopped.Generation ||
					listed.StoppedBy != root || listedTodoStarts(t, rig.w.pool, root) != beforeStarts {
					t.Fatalf("listing %d left %+v; want the stopped record and cursor as they stood, %+v, with no new starts", pass+1, listed, stopped)
				}
			}
			if err := rig.w.taskIssues.reconcile(t.Context(), nativeLifecycleHint(root, todo.Seq)); err != nil {
				t.Fatalf("apply the person's todo at revision %d: %v", todo.Seq, err)
			}
			resumed := readIssue(t, rig.w.pool, root)
			if resumed.StoppedBy != "" || resumed.Generation != stopped.Generation+1 || resumed.DispatchStatus != "todo" ||
				resumed.ReadmittedSeq != todo.Seq {
				t.Fatalf("the person's todo at %d left %+v; want the next generation with no stop and its todo recorded at that event", todo.Seq, resumed)
			}
			close(ready)
			rig.settle(t)
			if tc.retitled {
				rig.receive(t, retitle)
			}
			if got := readIssue(t, rig.w.pool, root); got.StoppedBy != "" || got.Generation != stopped.Generation+1 {
				t.Fatalf("after the remaining notifications, %s stands at generation %d stopped by %q; want generation %d with no stop",
					root, got.Generation, got.StoppedBy, stopped.Generation+1)
			}
		})
	}
}

func listedTodoStarts(t *testing.T, pool *store.Pool, key string) int {
	t.Helper()
	var starts int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, key).Scan(&starts); err != nil {
		t.Fatalf("count the starts of %s: %v", key, err)
	}
	return starts
}

func (r *backlogStopRig) listStoppedTodo(t *testing.T, key string, revision int64, pass int) {
	t.Helper()
	listed, err := r.client.ListIssues(t.Context(), r.w.dispatchProject, nil)
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(listed, func(summary dispatch.IssueSummary) bool { return summary.Key == key })
	if at < 0 || listed[at].Status != "todo" || listed[at].LastSeq != revision {
		t.Fatalf("listing %d did not read %s at todo and revision %d: %+v", pass+1, key, revision, listed)
	}
	if err := r.w.reconcileTaskAdmission(t.Context(), listed, false); err != nil {
		t.Fatalf("reconcile listing %d: %v", pass+1, err)
	}
	if _, err := r.w.applyOwedAdmissionPass(t.Context(), fmt.Sprintf("held-todo-listing-%d", pass), intake.OwedPass{Since: time.Now()}); err != nil {
		t.Fatalf("apply admission after listing %d: %v", pass+1, err)
	}
}
