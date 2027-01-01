package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/consumernames"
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
	listings          int
	logReads          map[string]int
	logErr            error
	logDelay          time.Duration
	snapshotReads     map[string]int
	rowReads          map[string]int
	rootPlan          *dispatch.WorkflowPlan
	staleStatusSource map[string]*dispatch.WorkflowPeopleSource
}

func (d *backlogStopDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listings++
	return slices.Clone(d.listed), nil
}

func (d *backlogStopDispatch) reads() (int, map[string]int, map[string]int, map[string]int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.listings, maps.Clone(d.rowReads), maps.Clone(d.logReads), maps.Clone(d.snapshotReads)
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

func (d *backlogStopDispatch) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	d.mu.Lock()
	if d.logReads == nil {
		d.logReads = map[string]int{}
	}
	d.logReads[key]++
	err, delay, log := d.logErr, d.logDelay, slices.Clone(d.logs[key])
	d.mu.Unlock()
	if err != nil {
		return nil, err
	}
	if delay != 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
	var events []json.RawMessage
	for _, raw := range log {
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
	if d.logErr != nil {
		return nil, false, d.logErr
	}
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
	return d.moveWithStatusRole(t, key, changed, by, "", change)
}

func (d *backlogStopDispatch) moveWithStatusRole(t *testing.T, key, changed string, by dispatch.Actor, role string, change func(*dispatch.IssueSummary)) intake.DispatchIssue {
	t.Helper()
	return d.moveWith(t, 0, key, changed, by, role, change)
}

func (d *backlogStopDispatch) moveWithEventID(t *testing.T, id int64, key, changed string, by dispatch.Actor, change func(*dispatch.IssueSummary)) intake.DispatchIssue {
	t.Helper()
	return d.moveWith(t, id, key, changed, by, "", change)
}

func (d *backlogStopDispatch) moveWith(t *testing.T, id int64, key, changed string, by dispatch.Actor, role string, change func(*dispatch.IssueSummary)) intake.DispatchIssue {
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
		"resolved_repo": summary.ResolvedRepo, "external_links": []any{}, "changed": strings.Fields(changed)}
	if summary.Parent != nil {
		payload["parent"] = *summary.Parent
	}
	if role != "" {
		payload["status_role"] = role
	}
	if labelled && !summary.HandedOver {
		payload["legion_label_change"] = "removed"
	}
	eventType := "issue.updated"
	if changed == "status" && summary.Status == record.DoneStatus {
		eventType = "issue.closed"
		payload["closed_at"] = time.Date(2026, 10, 23, 17, 0, int(summary.LastSeq), 0, time.UTC)
	}
	if id == 0 {
		id = 1000 + summary.LastSeq
	}
	raw := issueEventWithID(id, key, summary.LastSeq, eventType, by, payload)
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
	if c.client.snapshotReads == nil {
		c.client.snapshotReads = map[string]int{}
	}
	c.client.snapshotReads[key]++
	listed := slices.Clone(c.client.listed)
	rootPlan := c.client.rootPlan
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
	if key == backlogStopRoot {
		snapshot.Plan = rootPlan
	}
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
	w             *workflowRuntime
	client        *backlogStopDispatch
	stream        jetstream.JetStream
	logs          *syncBuffer
	privateEvents bool
}

// newBacklogStopRig opens the workflow runtime with its task workflow wired as configureTaskWorkflow
// wires it (a task issue queue that applies each snapshot with applyTaskSnapshot, the lifecycle
// handlers, the retained roster of slotted issues, admission's task reads) over a stand-in Dispatch
// that drops notifications: a running root with a slot and a waiting root.
func newBacklogStopRig(t *testing.T, people bool) *backlogStopRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	consumers, stream := bootClaimConsumersOn(t, pool)
	logs := &syncBuffer{}
	logger := slog.New(slog.NewJSONHandler(logs, nil))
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
	queue, err := newTaskIssueQueue(w, tasks, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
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
	return &backlogStopRig{w: w, client: client, stream: stream, logs: logs}
}

// settle waits until the task queue has run each reconcile offered to it and the issue reconcile owes
// no read; it runs the owed reads itself, as runIssueReconciliation would.
func (r *backlogStopRig) settle(t *testing.T) {
	t.Helper()
	q := r.w.taskIssues
	idle := func() bool {
		q.mu.Lock()
		defer q.mu.Unlock()
		return len(q.issues) == 0 && len(q.retryReads) == 0 && len(q.retryAdmissions) == 0 && len(q.retryReplays) == 0 && !q.retryRoster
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

func (r *backlogStopRig) settleAdmission(t *testing.T) {
	t.Helper()
	for range 3 {
		owed, paid, last := r.w.admission.OwedPasses()
		if owed <= paid {
			return
		}
		if _, err := r.w.applyOwedAdmissionPass(t.Context(), fmt.Sprintf("backlog-test-pass:%d", owed), intake.OwedPass{Since: last.Began}); err != nil {
			t.Fatalf("pay the native admission pass owed at %d: %v", owed, err)
		}
	}
	if owed, paid, _ := r.w.admission.OwedPasses(); owed > paid {
		t.Fatalf("native admission passes did not settle: owed %d, paid %d", owed, paid)
	}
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

func (r *backlogStopRig) storeGiveUp(t *testing.T, fact intake.DispatchIssue, seq uint64) record.IntakeFailure {
	t.Helper()
	id := 1000 + fact.Seq
	raw, found, err := r.client.IssueEvent(t.Context(), fact.Key, id)
	if err != nil || !found {
		t.Fatalf("read the event of %s at %d: found %t, error %v", fact.Key, fact.Seq, found, err)
	}
	var event struct{ Type string }
	if err := json.Unmarshal(raw, &event); err != nil {
		t.Fatal(err)
	}
	subject := "notifications.dispatch.issue." + fact.Key + "." + event.Type
	consumer := consumernames.DaemonConsumerName("CAPTURE", consumernames.DaemonDispatch)
	if r.privateEvents {
		subject = "private.CAPTURE." + subject
		consumer = consumernames.DaemonConsumerName("CAPTURE", consumernames.DaemonPrivateDispatch)
	}
	eventID := intake.DispatchEventID(id)
	envelope, err := json.Marshal(map[string]any{
		"event_id": eventID, "source": "dispatch", "source_event_id": fmt.Sprint(id), "topic": subject,
		"dedupe_key": eventID, "issued_at": 1, "payload_summary": fact.Key + " " + event.Type,
		"payload": string(raw), "trace_id": eventID,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	message := record.IntakeMessage{Project: "CAPTURE", Consumer: consumer, Subject: subject,
		StreamSeq: seq, StoredAt: now.Add(-3 * time.Hour), Payload: envelope, EventSource: "dispatch", EventID: eventID}
	var given record.IntakeFailure
	records := record.NewStore()
	if err := store.Transact(t.Context(), r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		failure, err := records.NoteFailure(ctx, tx, message, 21, "the handler failed", now.Add(-2*time.Hour))
		if err != nil {
			return err
		}
		given, _, err = records.GiveUpIntakeMessage(ctx, tx, "CAPTURE", failure.ID, record.GiveUpBound, "the handler failed", now.Add(-time.Hour))
		return err
	}); err != nil || given.ID == 0 {
		t.Fatalf("record the give-up of %s: id %d, error %v", eventID, given.ID, err)
	}
	return given
}

func (r *backlogStopRig) operatorGiveUps(t *testing.T, held bool) *intake.GiveUps {
	t.Helper()
	records := r.w.consumers.Records()
	records.Spec.Logger = r.w.log
	records.Spec.ReadDispatchEvent = r.client.IssueEvent
	records.Spec.PrepareRepository = r.w.prepareRepository
	r.w.taskIssues.configureIntake(&records.Spec)
	if held {
		records.Held = r.w.admission.HoldsIssue
	}
	giveUps, err := intake.NewGiveUps(records, r.w.handlers...)
	if err != nil {
		t.Fatal(err)
	}
	return giveUps
}

func checkNativeOperatorReplayAppliesCurrentBacklog(t *testing.T, private bool) {
	t.Helper()
	rig := newBacklogStopRig(t, true)
	rig.privateEvents = private
	backlog := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
	given := rig.storeGiveUp(t, backlog, 11)
	operator := rig.operatorGiveUps(t, true)
	selector := record.IntakeSelector{ID: given.ID}
	answer, err := operator.Replay(t.Context(), selector, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayApplied || answer.Remaining != 0 {
		t.Fatalf("operator replay of %d = %+v, error %v, want one applied and none left", given.ID, answer, err)
	}
	got := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
	if got.Phase == phase.Implementing || got.StoppedBy != backlogStopRoot || got.DispatchStatus != "backlog" ||
		got.LastDispatchSeq != backlog.Seq {
		t.Fatalf("operator replay of the current backlog leaves %s at %+v, want it stopped at revision %d", backlogStopRoot, got, backlog.Seq)
	}
	applied, err := intake.Applied(t.Context(), rig.w.pool, "dispatch", []string{given.EventID})
	if err != nil || !applied[given.EventID] {
		t.Fatalf("read the processed receipt of %s: %v, error %v", given.EventID, applied, err)
	}
	actor := backlogStopActor(t, rig.w.pool, backlogStopRoot)
	if actor != "user:a-person" {
		t.Fatalf("the replayed stop keeps actor %q, want user:a-person", actor)
	}
	var closed *record.IntakeGiveUpClosedError
	if _, err := operator.Replay(t.Context(), selector, "operator"); !errors.As(err, &closed) ||
		closed.ID != given.ID || closed.How != record.IntakeApplied {
		t.Fatalf("retry the replay after losing its answer: %v, want the same give-up closed as applied", err)
	}
	rig.pass(t)
	if after := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); after.Slot || after.StoppedBy != got.StoppedBy ||
		after.LastDispatchSeq != got.LastDispatchSeq {
		t.Fatalf("%s after the replay retry = %+v, want the same stop and a free slot", backlogStopRoot, after)
	}
	rig.client.noWrites(t)
}

func TestANativeOperatorReplayClosesAnUnstoredGiveUp(t *testing.T) {
	t.Parallel()
	rig := newBacklogStopRig(t, true)
	event := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
	given := rig.storeGiveUp(t, event, 11)
	before := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
	rig.client.mu.Lock()
	delete(rig.client.logs, backlogStopRoot)
	rig.client.mu.Unlock()

	operator := rig.operatorGiveUps(t, true)
	selector := record.IntakeSelector{ID: given.ID}
	answer, err := operator.Replay(t.Context(), selector, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayNoFact || answer.Remaining != 0 {
		t.Fatalf("replay of an unstored event = %+v (%v), want no fact and no open give-up", answer, err)
	}
	var closed *record.IntakeGiveUpClosedError
	if _, err := operator.Replay(t.Context(), selector, "operator"); !errors.As(err, &closed) ||
		closed.ID != given.ID || closed.How != record.IntakeNoFact {
		t.Fatalf("retry the missing event's replay: %v, want the same give-up closed as no fact", err)
	}
	if applied, err := intake.Applied(t.Context(), rig.w.pool, "dispatch", []string{given.EventID}); err != nil || applied[given.EventID] {
		t.Fatalf("read the unstored event's receipt: %v (error %v), want no receipt", applied, err)
	}
	if after := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); after != before {
		t.Fatalf("the missing event's replay changed %s from %+v to %+v", backlogStopRoot, before, after)
	}
	if lines := loggedMessages(t, rig.logs.String(), intake.DispatchEventNotStoredLine); len(lines) != 1 ||
		lines[0]["replay"] != float64(given.ID) || lines[0]["event_id"] != given.EventID {
		t.Fatalf("the missing-event warning = %v, want one warning for replay %d of %s", lines, given.ID, given.EventID)
	}
}

func TestANativeOperatorReplayKeepsAnUnsettledGiveUp(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"the stored event read fails", "worker preparation fails", "the issue queue is full"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, true)
			event := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
			given := rig.storeGiveUp(t, event, 11)
			before := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
			var wantError string
			switch fault {
			case "the stored event read fails":
				wantError = "Dispatch could not answer the event read"
				rig.client.mu.Lock()
				rig.client.logErr = errors.New(wantError)
				rig.client.mu.Unlock()
			case "worker preparation fails":
				wantError = "repository preparation failed"
				rig.w.taskIssues.prepare = func(context.Context, string) error { return errors.New(wantError) }
			case "the issue queue is full":
				rig.w.taskIssues.ready = make(chan struct{})
				for range 2 {
					if !rig.w.taskIssues.offer(t.Context(), intake.IssueHint{Issue: backlogStopRoot}, nil) {
						t.Fatal("could not fill the issue queue")
					}
				}
				wantError = "the issue worker could not queue"
			}
			selector := record.IntakeSelector{ID: given.ID}
			answer, err := rig.operatorGiveUps(t, true).Replay(t.Context(), selector, "operator")
			if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayFailed ||
				answer.Remaining != 1 || !strings.Contains(answer.Replayed[0].Error, wantError) {
				t.Fatalf("operator replay of %d = %+v, error %v, want a failure containing %q and one give-up left", given.ID, answer, err, wantError)
			}
			records, err := store.ReadOnly(t.Context(), rig.w.pool, "read the replay's give-up", record.NewStore().IntakeRecords)
			if err != nil || !slices.ContainsFunc(records, func(row record.IntakeFailure) bool {
				return row.ID == given.ID && row.ClosedAt.IsZero() && row.ReplayClaimedAt.IsZero()
			}) {
				t.Fatalf("read the failed replay's record: error %v, want give-up %d open and unclaimed", err, given.ID)
			}
			if applied, err := intake.Applied(t.Context(), rig.w.pool, "dispatch", []string{given.EventID}); err != nil || applied[given.EventID] {
				t.Fatalf("read the failed replay's receipt: %v (error %v), want no receipt", applied, err)
			}
			if after := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); after != before {
				t.Fatalf("failed replay changed %s from %+v to %+v", backlogStopRoot, before, after)
			}
		})
	}
	t.Run("the worker fails after committing the stop", func(t *testing.T) {
		t.Parallel()
		rig := newBacklogStopRig(t, true)
		event := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog"))
		given := rig.storeGiveUp(t, event, 11)
		operator := rig.operatorGiveUps(t, true)
		selector := record.IntakeSelector{ID: given.ID}
		apply := rig.w.taskIssues.apply
		const cause = "the task snapshot could not be applied"
		rig.w.taskIssues.apply = func(context.Context, dispatch.WorkflowSnapshot) error { return errors.New(cause) }
		answer, err := operator.Replay(t.Context(), selector, "operator")
		if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayFailed ||
			answer.Remaining != 1 || !strings.Contains(answer.Replayed[0].Error, cause) {
			t.Fatalf("replay after the worker's partial apply = %+v (%v), want the task snapshot error and one give-up left", answer, err)
		}
		stopped := backlogStopViewOf(t, rig.w.pool, backlogStopRoot)
		if stopped.StoppedBy != backlogStopRoot || stopped.DispatchStatus != "backlog" || stopped.LastDispatchSeq != event.Seq {
			t.Fatalf("the partially applied replay left %s at %+v, want the Backlog stop committed", backlogStopRoot, stopped)
		}
		rows := outboxRows(t, rig.w.pool)
		rig.w.taskIssues.apply = apply
		answer, err = operator.Replay(t.Context(), selector, "operator")
		if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayAlreadyApplied || answer.Remaining != 0 {
			t.Fatalf("replay retry = %+v (%v), want the original stop already applied and the give-up closed", answer, err)
		}
		if after, newRows := backlogStopViewOf(t, rig.w.pool, backlogStopRoot), outboxRows(t, rig.w.pool); after != stopped || newRows != rows {
			t.Fatalf("retry changed the stopped root from %+v to %+v or the outbox from %d to %d rows", stopped, after, rows, newRows)
		}
	})
}

type backlogReplayChildBoard struct {
	*backlogStopDispatch
	child dispatch.IssueSummary
}

func (d backlogReplayChildBoard) ListChildren(_ context.Context, parent string) ([]dispatch.IssueSummary, error) {
	if parent == backlogStopRoot {
		return []dispatch.IssueSummary{d.child}, nil
	}
	return nil, nil
}

func TestANativeOperatorReplayWakesTheChildItsBacklogStopped(t *testing.T) {
	t.Parallel()
	rig := newBacklogStopRig(t, true)
	const child = "CAPTURE-972"
	parent := backlogStopRoot
	putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: child, Parent: &parent, Tree: parent,
		Project: "CAPTURE", Title: child, Phase: phase.Implementing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: "C", HandedOver: true, LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	shown := dispatch.IssueSummary{Key: child, Parent: &parent, ResolvedRepo: "acme/widgets", Title: child,
		Status: "in_progress", Rank: "C", HandedOver: true, LastSeq: 1}
	rig.client.mu.Lock()
	rig.client.listed = append(rig.client.listed, shown)
	rig.client.logs = map[string][]json.RawMessage{
		child: {issueEvent(child, 1, "issue.created", backlogStopPerson, map[string]any{"key": child, "parent": parent})},
	}
	rig.client.mu.Unlock()
	rig.w.dispatch = backlogReplayChildBoard{backlogStopDispatch: rig.client, child: shown}
	worker := rig.w.taskIssues
	apply := worker.apply
	parentReplayed := make(chan struct{})
	var failOnce sync.Once
	childRead := make(chan error, 1)
	worker.apply = func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		if snapshot.Issue != child {
			return apply(ctx, snapshot)
		}
		first := false
		failOnce.Do(func() { first = true })
		if first {
			select {
			case <-parentReplayed:
				return errors.New("the child's first workflow read failed")
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		err := apply(ctx, snapshot)
		select {
		case childRead <- err:
		default:
		}
		return err
	}

	event := rig.client.move(t, parent, "status", backlogStopPerson, backlogStopTo("backlog"))
	given := rig.storeGiveUp(t, event, 11)
	answer, err := rig.operatorGiveUps(t, true).Replay(t.Context(), record.IntakeSelector{ID: given.ID}, "operator")
	if err != nil || len(answer.Replayed) != 1 || answer.Replayed[0].Outcome != intake.ReplayApplied || answer.Remaining != 0 {
		t.Fatalf("replay the parent's Backlog: %+v (%v), want it applied", answer, err)
	}
	if got := backlogStopViewOf(t, rig.w.pool, child); got.StoppedBy != parent {
		t.Fatalf("the parent's replay left child %s at %+v, want the parent's stop", child, got)
	}
	worker.mu.Lock()
	_, deferred := worker.retryReads[child]
	worker.mu.Unlock()
	if deferred {
		t.Fatalf("the replay deferred the stopped child's workflow read, want its ordinary worker wake accepted")
	}
	close(parentReplayed)
	testwait.WithinPolling(t, 3*time.Second, testwait.Poll, "the failed child read to be owed after the parent replay returned", func() bool {
		worker.mu.Lock()
		defer worker.mu.Unlock()
		return maps.Equal(worker.retryReads, map[string]int64{child: 0})
	})
	worker.retry(t.Context())
	if err := testwait.ReceiveWithin(t, 3*time.Second, "the stopped child's workflow read", "its wake uses the daemon context", childRead); err != nil {
		t.Fatalf("read the stopped child's workflow: %v", err)
	}
}

func (r *backlogStopRig) leaveUnread(t *testing.T) {
	t.Helper()
	if _, err := r.stream.Publish(t.Context(), "notifications.dispatch.issue.CAPTURE-999.issue.updated",
		[]byte(`{"seq":1,"type":"issue.updated","payload":{"status":"todo"}}`)); err != nil {
		t.Fatalf("publish the unread event: %v", err)
	}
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

func backlogStopUnlabel(summary *dispatch.IssueSummary) { summary.HandedOver = false }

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

func (*backlogStopEvent) IssueRow(_ context.Context, key string) (dispatch.Issue, error) {
	return dispatch.Issue{Key: key, Status: "in_progress", HandedOver: true}, nil
}

func (*backlogStopEvent) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

// Cause 3: with a session's backlog a stop, the stop keeps its actor, and a todo clears it only where
// R35 and R36 allow: a session clears only its own stop of a child; a person's, the controller's, a
// read's, another session's, an ancestor's stop and a stopped root stay stopped. A move between two
// parked statuses of an issue the record holds parked is no stop (Dispatch's stopCauseOf): it keeps
// the stop that holds the issue, with its actor and stop sequence, and marks no child its managing
// parent parked and left unmarked (R35).
func TestBacklogStopATodoClearsOnlyAStopItsWriterMayClear(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-976", "LEGION-977"
	session := map[string]any{"kind": "session", "id": "ses_parent"}
	person := map[string]any{"kind": "user", "id": "a-person"}
	for _, tc := range []struct {
		name               string
		key                string
		recorded           string
		stoppedBy, actor   string
		mover              map[string]any
		status, statusRole string
		wantBy, wantActor  string
		wantSeq            int64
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
		{name: "a person's move between parked statuses keeps a session's stop of a child", key: child, recorded: "backlog",
			stoppedBy: child, actor: "session:ses_parent", mover: person, status: "icebox", wantBy: child, wantActor: "session:ses_parent", wantSeq: 14},
		{name: "a session's move between parked statuses keeps a person's stop of a child", key: child, recorded: "icebox",
			stoppedBy: child, actor: "user:a-person", mover: session, status: "triage", wantBy: child, wantActor: "user:a-person", wantSeq: 14},
		{name: "a person's move between parked statuses keeps a session's stop of a root", key: root, recorded: "triage",
			stoppedBy: root, actor: "session:ses_parent", mover: person, status: "backlog", wantBy: root, wantActor: "session:ses_parent", wantSeq: 14},
		{name: "a move between parked statuses marks no child its managing parent parked", key: child, recorded: "backlog",
			mover: person, status: "icebox"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := openOutboxStore(t, isolatedOutboxPool(t))
			rootBy, rootActor := "", ""
			if tc.stoppedBy == root {
				rootBy, rootActor = root, tc.actor
			}
			recorded, at := "in_progress", "implementing"
			if tc.recorded != "" {
				recorded, at = tc.recorded, "done"
			}
			rootStatus, rootAt := "in_progress", "implementing"
			if tc.key == root {
				rootStatus, rootAt = recorded, at
			}
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq, stopped_by, stop_actor, stop_seq)
				values ($1, $1, 'LEGION', 'Root', $5, 1, $4, $4, 'B', 14, $2, $3, case when $2 <> '' then 14 else 0 end)`, root, rootBy, rootActor, rootStatus, rootAt); err != nil {
				t.Fatal(err)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: tc.key, Project: "LEGION", Open: true, Labeled: true, Status: tc.status, Revision: 15}
			payload := map[string]any{"key": tc.key, "title": "Ready", "status": tc.status, "rank": "B",
				"labels": []string{"legion"}, "changed": []string{"status"}}
			if tc.statusRole != "" {
				payload["status_role"] = tc.statusRole
			}
			if tc.key == child {
				if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, parent, project, title, phase, generation, status, dispatch_status, rank, last_dispatch_seq, stopped_by, stop_actor, stop_seq)
					values ($1, $2, $2, 'LEGION', 'Child', $6, 1, $5, $5, 'B', 14, $3, $4, case when $3 <> '' then 14 else 0 end)`,
					child, root, tc.stoppedBy, tc.actor, recorded, at); err != nil {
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
			var seq int64
			if err := st.Pool().QueryRow(ctx, `select stopped_by, stop_actor, stop_seq from issues where key = $1`, tc.key).Scan(&by, &actor, &seq); err != nil {
				t.Fatal(err)
			}
			if by != tc.wantBy || by != "" && actor != tc.wantActor {
				t.Fatalf("%s left %s stopped by %q (actor %q), want %q (actor %q)", tc.name, tc.key, by, actor, tc.wantBy, tc.wantActor)
			}
			if tc.wantSeq != 0 && seq != tc.wantSeq {
				t.Fatalf("%s left the stop of %s at sequence %d, want %d, the event of the park that made it", tc.name, tc.key, seq, tc.wantSeq)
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
		then    func(*dispatch.IssueSummary)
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
		{name: "a person's removal of the label", changed: "labels", by: backlogStopPerson, change: backlogStopUnlabel, actor: "user:a-person",
			check: func(t *testing.T, want backlogStopView) {
				if want.HandedOver || want.Phase != phase.Done || want.StoppedBy != backlogStopRoot || want.Slot {
					t.Fatalf("the delivered removal leaves %s at %+v, want its run ended: the control cannot fail", backlogStopRoot, want)
				}
			}},
		{name: "a person's removal of the label, then a backlog", changed: "labels", by: backlogStopPerson, change: backlogStopUnlabel, then: backlogStopTo("backlog"),
			actor: "user:a-person",
			check: func(t *testing.T, want backlogStopView) {
				if want.HandedOver || want.DispatchStatus != "backlog" || want.Phase != phase.Done || want.StoppedBy != backlogStopRoot || want.Slot {
					t.Fatalf("the delivered removal and backlog leave %s at %+v, want its run ended: the control cannot fail", backlogStopRoot, want)
				}
			}},
		{name: "a person's removal of the label, then a done", changed: "labels", by: backlogStopPerson, change: backlogStopUnlabel, then: backlogStopTo(record.DoneStatus),
			actor: "user:a-person",
			check: func(t *testing.T, want backlogStopView) {
				if want.HandedOver || want.DispatchStatus != record.DoneStatus || want.Phase != phase.Done || want.StoppedBy != backlogStopRoot || want.Slot {
					t.Fatalf("the delivered removal and done leave %s at %+v, want it closed and held: the control cannot fail", backlogStopRoot, want)
				}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			want, wantActor := backlogStopPath(t, "the control, the event delivered", backlogStopRoot, true, func(t *testing.T, rig *backlogStopRig) {
				rig.receive(t, rig.client.move(t, backlogStopRoot, tc.changed, tc.by, tc.change))
				if tc.then != nil {
					rig.receive(t, rig.client.move(t, backlogStopRoot, "status", tc.by, tc.then))
				}
				rig.pass(t)
			})
			tc.check(t, want)
			got, actor := backlogStopPath(t, "the give-up's read", backlogStopRoot, !tc.unnamed, func(t *testing.T, rig *backlogStopRig) {
				rig.client.move(t, backlogStopRoot, tc.changed, tc.by, tc.change)
				if tc.then != nil {
					rig.client.move(t, backlogStopRoot, "status", tc.by, tc.then)
				}
				rig.giveUp(t, backlogStopRoot)
				if rows := outboxRowsOfKind(t, rig.w.pool, backlogStopRoot, record.OutboxKindDispatchStatus); rows != 0 {
					t.Fatalf("the give-up read queued %d Dispatch status writes, want none", rows)
				}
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

type backlogStopHold struct {
	by, actor string
	seq       int64
	seen      string
}

func backlogStopHoldOf(t *testing.T, pool *store.Pool, key string) backlogStopHold {
	t.Helper()
	var hold backlogStopHold
	if err := pool.QueryRow(t.Context(), `select i.stopped_by, i.stop_actor, i.stop_seq,
			coalesce((select string_agg(s.by_key || '@' || s.by_seq, ',' order by s.by_key) from issue_stops_seen s where s.issue = i.key), '')
		from issues i where i.key = $1`, key).Scan(&hold.by, &hold.actor, &hold.seq, &hold.seen); err != nil {
		t.Fatalf("read the stop that holds %s: %v", key, err)
	}
	return hold
}

// TestBacklogStopAMoveBetweenParkedStatusesKeepsTheStopItFinds drives a park of the running root
// through the native route, delivered, then a move of it to another parked status, delivered.
// Dispatch stops work only at a move into a parked status from a status outside them (api/core
// issue_stop_fanout.go stopCauseOf), so the second move is no stop: the root keeps the stop, actor,
// stop sequence and stops seen the park recorded, and its record follows Dispatch to the new status.
// A person's retitle at the parked status is the control. With both moves missed, the gap's roster
// read takes the park at its own event with its own actor (R53), and the move after it changes
// nothing of that stop.
func TestBacklogStopAMoveBetweenParkedStatusesKeepsTheStopItFinds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		parks, moves dispatch.Actor
		from, to     string
		changed      string
		actor        string
	}{
		{name: "a person's icebox after a session's backlog", parks: backlogStopSession, moves: backlogStopPerson,
			from: "backlog", to: "icebox", changed: "status", actor: "session:ses_worker"},
		{name: "a session's triage after a person's icebox", parks: backlogStopPerson, moves: backlogStopSession,
			from: "icebox", to: "triage", changed: "status", actor: "user:a-person"},
		{name: "a person's backlog after a session's triage", parks: backlogStopSession, moves: backlogStopPerson,
			from: "triage", to: "backlog", changed: "status", actor: "session:ses_worker"},
		{name: "control: a person's retitle after a session's backlog", parks: backlogStopSession, moves: backlogStopPerson,
			from: "backlog", to: "backlog", changed: "title", actor: "session:ses_worker"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", tc.parks, backlogStopTo(tc.from)))
			parked := backlogStopHoldOf(t, rig.w.pool, backlogStopRoot)
			if parked.by != backlogStopRoot || parked.actor != tc.actor || parked.seq != 2 {
				t.Fatalf("premise: %s after its delivered %s is held %+v, want its own stop by %s at 2", backlogStopRoot, tc.from, parked, tc.actor)
			}
			change := backlogStopTo(tc.to)
			if tc.changed == "title" {
				change = func(summary *dispatch.IssueSummary) { summary.Title = "retitled" }
			}
			rig.receive(t, rig.client.move(t, backlogStopRoot, tc.changed, tc.moves, change))
			if got := backlogStopHoldOf(t, rig.w.pool, backlogStopRoot); got != parked {
				t.Errorf("%s after the delivered %s by %s %s is held %+v, want the stop its park made, %+v",
					backlogStopRoot, tc.changed, tc.moves.Kind, tc.moves.ID, got, parked)
			}
			if view := backlogStopViewOf(t, rig.w.pool, backlogStopRoot); view.DispatchStatus != tc.to || tc.changed == "status" && view.LastDispatchSeq != 3 {
				t.Errorf("%s after the delivered move = %+v, want its record at %s at 3", backlogStopRoot, view, tc.to)
			}
		})
	}
	t.Run("control: both moves missed, then the gap's roster read", func(t *testing.T) {
		t.Parallel()
		rig := newBacklogStopRig(t, false)
		rig.client.move(t, backlogStopRoot, "status", backlogStopSession, backlogStopTo("backlog"))
		rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("icebox"))
		rig.rosterRead(t)
		rig.client.noWrites(t)
		if got := backlogStopHoldOf(t, rig.w.pool, backlogStopRoot); got.by != backlogStopRoot || got.actor != "session:ses_worker" || got.seq != 2 {
			t.Errorf("%s after the gap's roster read is held %+v, want the session's park taken at its own event, 2", backlogStopRoot, got)
		}
	})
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
		// held is the 1-based number of the stop whose actor and sequence hold the child; zero is the last.
		// Dispatch stops work only at a move into backlog, icebox or triage from a status outside them
		// (api/core issue_stop_fanout.go stopCauseOf), so a person's icebox after a session's backlog
		// makes no new stop: the session's stop holds, and the session's todo clears it. A move between
		// parked statuses taken as a fresh stop is the fault this case must catch.
		for _, order := range []struct {
			name  string
			stops []stop
			held  int
			actor string
			todo  afterTodo
		}{
			{name: "a session's backlog alone", stops: []stop{session}, actor: "session:ses_worker", todo: todoClearsTheStop},
			{name: "a person's icebox alone", stops: []stop{person}, actor: "user:a-person", todo: todoKeepsTheStop},
			{name: "a session's backlog, then a person's icebox", stops: []stop{session, person}, held: 1, actor: "session:ses_worker", todo: todoClearsTheStop},
			{name: "a person's icebox, then a session's backlog", stops: []stop{person, session}, todo: todoKeepsTheStop},
			{name: "a session's backlog, then a person's removal of the label", stops: []stop{session, unlabel}, todo: todoUnchecked},
		} {
			t.Run(read.name+"/"+order.name, func(t *testing.T) {
				t.Parallel()
				var stopped, after end
				var lastSeq, heldSeq int64
				if !t.Run("the control, each event delivered", func(t *testing.T) {
					rig := newRig(t)
					for i, s := range order.stops {
						fact := rig.client.move(t, child, s.changed, s.by, s.change)
						rig.receive(t, fact)
						lastSeq = fact.Seq
						if order.held == 0 || i+1 == order.held {
							heldSeq = fact.Seq
						}
					}
					stopped = endOf(t, rig)
					rig.receive(t, rig.client.move(t, child, "status", backlogStopSession, backlogStopTo("todo")))
					after = endOf(t, rig)
				}) {
					t.FailNow()
				}
				t.Logf("delivered, the stops leave %s at %+v; the todo then leaves it at %+v", child, stopped, after)
				if stopped.view.StoppedBy != child || stopped.view.LastDispatchSeq != lastSeq ||
					order.actor != "" && (stopped.actor != order.actor || stopped.stopSeq != heldSeq) {
					t.Fatalf("the delivered stops leave %s at %+v, want it stopped at revision %d (by %q at %d when named): the control cannot fail",
						child, stopped, lastSeq, order.actor, heldSeq)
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

func TestBacklogStopAStopThatOnlyARootTakesLeavesAChildAsItStands(t *testing.T) {
	t.Parallel()
	const child = "CAPTURE-972"
	type step struct {
		by      dispatch.Actor
		changed string
		change  func(*dispatch.IssueSummary)
	}
	closes := step{by: backlogStopPerson, changed: "status", change: backlogStopTo(record.DoneStatus)}
	unlabels := step{by: backlogStopPerson, changed: "labels", change: func(summary *dispatch.IssueSummary) { summary.HandedOver = false }}
	parks := step{by: backlogStopSession, changed: "status", change: backlogStopTo("backlog")}
	resumes := step{by: backlogStopSession, changed: "status", change: backlogStopTo("todo")}
	type end struct {
		stoppedBy  string
		stopSeq    int64
		generation uint64
		closed     bool
	}
	after := func(t *testing.T, read string, steps ...step) end {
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
		var last intake.DispatchIssue
		for _, step := range steps {
			last = rig.client.move(t, child, step.changed, step.by, step.change)
			if read == "events" {
				rig.receive(t, last)
			}
		}
		switch read {
		case "reload":
			if err := rig.w.taskIssues.reconcile(t.Context(), intake.IssueHint{Issue: child, Revision: last.Seq, Reload: true}); err != nil {
				t.Fatalf("the reload of %s at %d: %v", child, last.Seq, err)
			}
			rig.settle(t)
		case "listing":
			rig.pass(t)
		}
		got := readIssue(t, rig.w.pool, child)
		return end{stoppedBy: got.StoppedBy, stopSeq: got.StopSeq, generation: got.Generation,
			closed: got.Status == record.DoneStatus}
	}
	for _, tc := range []struct {
		name, read string
		steps      []step
		want       end
	}{
		{name: "its label is removed after its close", read: "events", steps: []step{closes, unlabels}, want: end{generation: 1}},
		{name: "a listing shows it closed without its label", read: "listing", steps: []step{closes, unlabels}, want: end{generation: 1, closed: true}},
		{name: "a reload shows it closed without its label", read: "reload", steps: []step{unlabels, closes}, want: end{generation: 1}},
		{name: "the todo that ends a session's own park is lost", read: "reload", steps: []step{parks, resumes},
			want: end{stoppedBy: child, stopSeq: 2, generation: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := after(t, tc.read, tc.steps...); got != tc.want {
				t.Errorf("the child ends at\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

func TestBacklogStopAnIssueThatLosesItsLabelWithNoRunOfItsOwnLeavesTheWorkflow(t *testing.T) {
	t.Parallel()
	const child = "CAPTURE-972"
	type step struct {
		changed string
		change  func(*dispatch.IssueSummary)
	}
	unlinks := step{changed: "parent", change: func(summary *dispatch.IssueSummary) { summary.Parent = nil }}
	unlabels := step{changed: "labels", change: func(summary *dispatch.IssueSummary) { summary.HandedOver = false }}
	parksAndUnlabels := step{changed: "status labels", change: func(summary *dispatch.IssueSummary) {
		summary.Status, summary.HandedOver = "backlog", false
	}}
	todo := step{changed: "status", change: backlogStopTo("todo")}
	labelsWithTodo := step{changed: "status labels", change: func(summary *dispatch.IssueSummary) {
		summary.Status, summary.HandedOver = "todo", true
	}}
	type end struct {
		phase            phase.Phase
		lingers, stopped bool
		generation       uint64
	}
	left := end{phase: phase.Done, lingers: true, stopped: true, generation: 1}
	leftWithNoTree := end{phase: phase.Done, stopped: true, generation: 1}
	for _, tc := range []struct {
		name, key string
		steps     []step
		want      end
	}{
		{name: "a child that lost its parent", key: child, steps: []step{unlinks, unlabels}, want: leftWithNoTree},
		{name: "a child that lost its parent, parked by the same event", key: child, steps: []step{unlinks, parksAndUnlabels}, want: leftWithNoTree},
		{name: "a child that lost its parent, and its label with a todo", key: child, steps: []step{unlinks, unlabels, labelsWithTodo},
			want: end{phase: phase.Admitted, generation: 2}},
		{name: "a root that waits", key: backlogStopWaiting, steps: []step{unlabels}, want: left},
		{name: "a root that waits, parked by the same event", key: backlogStopWaiting, steps: []step{parksAndUnlabels}, want: left},
		{name: "a root that waits, and a todo without the label", key: backlogStopWaiting, steps: []step{parksAndUnlabels, todo},
			want: end{phase: phase.Done, lingers: true, generation: 1}},
		{name: "a root that waits, and its label with a todo", key: backlogStopWaiting, steps: []step{parksAndUnlabels, labelsWithTodo},
			want: end{phase: phase.Admitted, generation: 2}},
	} {
		for _, read := range []string{"events", "listings"} {
			t.Run(tc.name+", by "+read, func(t *testing.T) {
				t.Parallel()
				rig := newBacklogStopRig(t, true)
				parent := backlogStopRoot
				putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: child, Tree: backlogStopRoot, Parent: &parent, Project: "CAPTURE", Title: child,
					Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C", HandedOver: true,
					LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
				rig.client.mu.Lock()
				rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: child, Parent: &parent, ResolvedRepo: "acme/widgets", Title: child,
					Status: "in_progress", Rank: "C", HandedOver: true, LastSeq: 1})
				rig.client.mu.Unlock()
				for _, step := range tc.steps {
					moved := rig.client.move(t, tc.key, step.changed, backlogStopPerson, step.change)
					if read == "events" {
						rig.receive(t, moved)
					} else {
						rig.pass(t)
					}
				}
				got := readIssue(t, rig.w.pool, tc.key)
				if ends := (end{phase: got.Phase, lingers: got.Lingers(), stopped: got.StoppedBy == tc.key, generation: got.Generation}); ends != tc.want {
					t.Errorf("%s ends at %+v, want %+v, stopped by %q", tc.key, ends, tc.want, got.StoppedBy)
				}
			})
		}
	}
}

// TestBacklogStopAReadTakesTheTodoALaterMovePassed: a person's backlog, delivered, stops the running
// root. The daemon misses the todo that follows and a person's later in_progress, so each read shows the
// root at in_progress. A person's todo resumes the root at the todo's own event, as the delivered events
// do. A session's todo does not (R36): that root stays stopped on both paths.
func TestBacklogStopAReadTakesTheTodoALaterMovePassed(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		todo    dispatch.Actor
		resumed bool
	}{
		{name: "a person's todo", todo: backlogStopPerson, resumed: true},
		{name: "a session's todo", todo: backlogStopSession},
	} {
		stoppedThenMissed := func(t *testing.T, rig *backlogStopRig) (todo, later intake.DispatchIssue) {
			t.Helper()
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("backlog")))
			if got := readIssue(t, rig.w.pool, backlogStopRoot); got.StoppedBy != backlogStopRoot || got.Generation != 1 {
				t.Fatalf("premise: the delivered backlog leaves %s at generation %d stopped by %q, want generation 1 stopped by itself",
					backlogStopRoot, got.Generation, got.StoppedBy)
			}
			todo = rig.client.move(t, backlogStopRoot, "status", tc.todo, backlogStopTo("todo"))
			later = rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo("in_progress"))
			return todo, later
		}
		for _, read := range []struct {
			name string
			take func(t *testing.T, rig *backlogStopRig, todo, later intake.DispatchIssue)
		}{
			{name: "the control, both events delivered", take: func(t *testing.T, rig *backlogStopRig, todo, later intake.DispatchIssue) {
				rig.receive(t, todo)
				rig.receive(t, later)
			}},
			{name: "the gap's roster read", take: func(t *testing.T, rig *backlogStopRig, _, _ intake.DispatchIssue) { rig.rosterRead(t) }},
			{name: "the later event alone", take: func(t *testing.T, rig *backlogStopRig, _, later intake.DispatchIssue) { rig.receive(t, later) }},
		} {
			t.Run(tc.name+", "+read.name, func(t *testing.T) {
				t.Parallel()
				rig := newBacklogStopRig(t, true)
				todo, later := stoppedThenMissed(t, rig)
				read.take(t, rig, todo, later)
				got, generation := readIssue(t, rig.w.pool, backlogStopRoot), uint64(1)
				if tc.resumed {
					generation = 2
				}
				if (got.StoppedBy == "") != tc.resumed || uint64(got.Generation) != generation {
					t.Fatalf("%s left %s at %s/%s generation %d stopped by %q, want generation %d and no stop: %t",
						read.name, backlogStopRoot, got.Phase, got.Status, got.Generation, got.StoppedBy, generation, tc.resumed)
				}
			})
		}
	}
}

func (r *backlogStopRig) walk(t *testing.T) {
	t.Helper()
	snapshot, err := backlogStopTasks{client: r.client}.WorkflowSnapshot(t.Context(), backlogStopRoot)
	if err != nil {
		t.Fatalf("read the workflow of %s: %v", backlogStopRoot, err)
	}
	var scan missedStopScan
	if err := r.w.taskIssues.recoverMissedTaskStop(t.Context(), snapshot, snapshot.Revision, 0, &scan, fromScanEnd); err != nil {
		t.Fatalf("the issue worker's walk of the events of %s it missed: %v", backlogStopRoot, err)
	}
}

func (r *backlogStopRig) listing(t *testing.T) {
	t.Helper()
	summaries, err := r.client.ListIssues(t.Context(), "CAPTURE", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := r.w.reconcileListing(t.Context(), summaries, func(_ map[string]*record.Issue, summary dispatch.IssueSummary) bool {
		return summary.Key == backlogStopRoot
	}, false, nil); err != nil {
		t.Fatalf("the listing of %s: %v", backlogStopRoot, err)
	}
}

// TestBacklogStopAParkAfterAMoveOutOfTheParkedStatusesIsANewStop: a session's backlog of the running
// root, delivered, holds it at 2. A move to todo at 3 ends that park in Dispatch, so a person's park
// at 4 is a new stop (api/core issue_stop_fanout.go stopCauseOf): it holds the root with the person's
// name at 4, though the record missed the todo and its copy of Dispatch's status still shows the
// first park. The daemon reads the status before the person's park from the event log on each route:
// the delivered park, the issue worker's walk of the events it missed, and the listing. With no move
// out of the parked statuses between the two parks, the second keeps the session's stop at 2: the
// control on each route.
func TestBacklogStopAParkAfterAMoveOutOfTheParkedStatusesIsANewStop(t *testing.T) {
	t.Parallel()
	fresh := backlogStopHold{by: backlogStopRoot, actor: "user:a-person", seq: 4}
	kept := backlogStopHold{by: backlogStopRoot, actor: "session:ses_worker", seq: 2}
	for _, tc := range []struct {
		name  string
		todo  *dispatch.Actor
		park  string
		route string
		want  backlogStopHold
	}{
		{name: "delivered: a person's icebox after a session's todo the worker missed", todo: &backlogStopSession, park: "icebox", route: "delivered", want: fresh},
		{name: "delivered: a person's icebox after a person's todo the worker missed", todo: &backlogStopPerson, park: "icebox", route: "delivered", want: fresh},
		{name: "delivered: a person's backlog after a session's todo the worker missed", todo: &backlogStopSession, park: "backlog", route: "delivered", want: fresh},
		{name: "control: delivered: a person's icebox with no move between", park: "icebox", route: "delivered", want: kept},
		{name: "walk: a session's todo and a person's icebox, both missed", todo: &backlogStopSession, park: "icebox", route: "walk", want: fresh},
		{name: "walk: a person's todo and a person's icebox, both missed", todo: &backlogStopPerson, park: "icebox", route: "walk", want: fresh},
		{name: "control: walk: a person's icebox alone, missed", park: "icebox", route: "walk", want: kept},
		{name: "listing: a session's todo and a person's icebox, both missed", todo: &backlogStopSession, park: "icebox", route: "listing", want: fresh},
		{name: "listing: a session's todo and a person's backlog, both missed", todo: &backlogStopSession, park: "backlog", route: "listing", want: fresh},
		{name: "control: listing: a person's icebox alone, missed", park: "icebox", route: "listing", want: kept},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopSession, backlogStopTo("backlog")))
			if got := backlogStopHoldOf(t, rig.w.pool, backlogStopRoot); got.by != kept.by || got.actor != kept.actor || got.seq != kept.seq {
				t.Fatalf("premise: %s after the session's delivered backlog is held %+v, want %+v", backlogStopRoot, got, kept)
			}
			if tc.todo != nil {
				rig.client.move(t, backlogStopRoot, "status", *tc.todo, backlogStopTo("todo"))
			}
			park := rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo(tc.park))
			switch tc.route {
			case "delivered":
				rig.receive(t, park)
			case "walk":
				rig.walk(t)
			case "listing":
				rig.listing(t)
			}
			if got := backlogStopHoldOf(t, rig.w.pool, backlogStopRoot); got.by != tc.want.by || got.actor != tc.want.actor || got.seq != tc.want.seq {
				t.Errorf("%s after the person's %s at %d (%s) is held %+v, want stopped by %s, actor %s, at %d",
					backlogStopRoot, tc.park, park.Seq, tc.route, got, tc.want.by, tc.want.actor, tc.want.seq)
			}
		})
	}
}

// TestBacklogStopAMoveBetweenParkedStatusesOfARunningRecordTakesTheParkAtItsOwnEvent: the root runs
// while its record's copy of Dispatch's status shows the park at 2, which the record took no stop
// for. A move between two parked statuses at 3 is no stop in Dispatch: the stop is the park's, so the
// issue worker takes it at the park's own event, with the park's actor and sequence read from the
// event log (R53), never at the later move. The control is a park of the running root whose copy
// shows its work: the park stops it at its own event.
func TestBacklogStopAMoveBetweenParkedStatusesOfARunningRecordTakesTheParkAtItsOwnEvent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		parks, moves dispatch.Actor
		parked, to   string
		want         backlogStopHold
	}{
		{name: "a person's icebox after a session's backlog", parks: backlogStopSession, moves: backlogStopPerson, parked: "backlog", to: "icebox",
			want: backlogStopHold{by: backlogStopRoot, actor: "session:ses_worker", seq: 2}},
		{name: "a session's triage after a person's icebox", parks: backlogStopPerson, moves: backlogStopSession, parked: "icebox", to: "triage",
			want: backlogStopHold{by: backlogStopRoot, actor: "user:a-person", seq: 2}},
		{name: "control: a person's icebox of a root whose copy shows its work", moves: backlogStopPerson, to: "icebox",
			want: backlogStopHold{by: backlogStopRoot, actor: "user:a-person", seq: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			if tc.parked != "" {
				park := rig.client.move(t, backlogStopRoot, "status", tc.parks, backlogStopTo(tc.parked))
				if _, err := rig.w.pool.Exec(t.Context(), `update issues set dispatch_status = $2, last_dispatch_seq = $3 where key = $1`,
					backlogStopRoot, tc.parked, park.Seq); err != nil {
					t.Fatal(err)
				}
			}
			move := rig.client.move(t, backlogStopRoot, "status", tc.moves, backlogStopTo(tc.to))
			rig.receive(t, move)
			if got := backlogStopHoldOf(t, rig.w.pool, backlogStopRoot); got.by != tc.want.by || got.actor != tc.want.actor || got.seq != tc.want.seq {
				t.Errorf("%s after the delivered %s at %d is held %+v, want stopped by %s, actor %s, at %d",
					backlogStopRoot, tc.to, move.Seq, got, tc.want.by, tc.want.actor, tc.want.seq)
			}
		})
	}
}

// TestBacklogStopAListingTakesASessionsParkAtItsOwnSequence: the boot's listing is the only route
// that shows the running child's park at 2 (a task root's listing waits for its history read, so the
// child is the case). A session's park that Dispatch accepted stops work as a person's does (R36), so
// the listing holds the child with the session's name at the park's own sequence, which the event log
// names; a person's park is the control.
func TestBacklogStopAListingTakesASessionsParkAtItsOwnSequence(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, by, actor string
	}{
		{name: "a session's backlog", by: "session", actor: "session:ses_worker"},
		{name: "control: a person's backlog", by: "person", actor: "user:a-person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _, _ := writeBoard(t, "backlog", 2, []json.RawMessage{writeEvent(2, tc.by, "backlog")}, nil)
			if err := w.reconcile(t.Context()); err != nil {
				t.Fatalf("the boot's listing: %v", err)
			}
			if got := backlogStopHoldOf(t, w.pool, writeChild); got.by != writeChild || got.actor != tc.actor || got.seq != 2 {
				t.Errorf("%s after its listing at backlog is held %+v, want stopped by itself, actor %s, at 2", writeChild, got, tc.actor)
			}
		})
	}
}

// TestBacklogStopAListingTakesTheManagingParentsParkAsItsEventDoes: Dispatch commits the park it
// verified for the child's managing parent with status_role managing_parent (R35). The delivered
// event spares the child, which its managing parent may resume (workflow managingParentPark), so the
// boot's listing of that park spares it too: the child follows Dispatch to backlog at 2 with no mark.
// The same session's backlog with no status role is the control: it holds the child with the
// session's name at 2.
func TestBacklogStopAListingTakesTheManagingParentsParkAsItsEventDoes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, role string
		want       backlogStopHold
	}{
		{name: "the managing parent's backlog", role: "managing_parent"},
		{name: "control: the same session's backlog with no status role", want: backlogStopHold{by: writeChild, actor: "session:ses_architect", seq: 2}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := map[string]any{"key": writeChild, "status": "backlog", "title": writeChild, "external_links": []any{}, "changed": []string{"status"}}
			if tc.role != "" {
				payload["status_role"] = tc.role
			}
			park, err := json.Marshal(map[string]any{"id": 2, "issue_key": writeChild, "seq": 2, "type": "issue.updated", "notify": true,
				"actor": map[string]string{"kind": "session", "id": "ses_architect"}, "payload": payload})
			if err != nil {
				t.Fatal(err)
			}
			w, _, _ := writeBoard(t, "backlog", 2, []json.RawMessage{park}, nil)
			if err := w.reconcile(t.Context()); err != nil {
				t.Fatalf("the boot's listing: %v", err)
			}
			if got := backlogStopHoldOf(t, w.pool, writeChild); got.by != tc.want.by || got.actor != tc.want.actor || got.seq != tc.want.seq {
				t.Errorf("%s after its listing at backlog is held %+v, want %+v", writeChild, got, tc.want)
			}
			if child := readIssue(t, w.pool, writeChild); child == nil || child.DispatchStatus != "backlog" || child.LastDispatchSeq != 2 {
				t.Errorf("after the listing of the backlog at 2, %s = %+v, want it at backlog, sequence 2", writeChild, child)
			}
		})
	}
}

// TestBacklogStopAHoldWithNoSequenceIsProvenAtTheMoveIntoThePark: the root holds itself with no stop
// sequence (a hold from before stop_seq existed). existingHoldOf proves the hold from the event log:
// the move into the parked statuses, never a later move between two of them, which Dispatch's stop
// rule does not count as a stop. A park after a move to todo is a new stop, so it is the hold: the
// second control.
func TestBacklogStopAHoldWithNoSequenceIsProvenAtTheMoveIntoThePark(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		after []string
		want  int64
	}{
		{name: "a person's icebox after the session's backlog", after: []string{"icebox"}, want: 2},
		{name: "a person's triage and icebox after the session's backlog", after: []string{"triage", "icebox"}, want: 2},
		{name: "control: the session's backlog alone", want: 2},
		{name: "control: a person's icebox after a move to todo", after: []string{"todo", "icebox"}, want: 4},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newBacklogStopRig(t, false)
			rig.receive(t, rig.client.move(t, backlogStopRoot, "status", backlogStopSession, backlogStopTo("backlog")))
			for _, status := range tc.after {
				rig.client.move(t, backlogStopRoot, "status", backlogStopPerson, backlogStopTo(status))
			}
			if _, err := rig.w.pool.Exec(t.Context(), `update issues set stop_seq = 0 where key = $1`, backlogStopRoot); err != nil {
				t.Fatal(err)
			}
			got, err := rig.w.taskIssues.existingHoldOf(t.Context(), backlogStopRoot)
			if err != nil || got.by != backlogStopRoot || got.seq != tc.want {
				t.Fatalf("existingHoldOf(%s) after %v = %+v, %v; want its own hold at %d", backlogStopRoot, tc.after, got, err, tc.want)
			}
		})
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
