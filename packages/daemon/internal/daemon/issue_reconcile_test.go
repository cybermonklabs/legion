package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The board of the issue reconcile's tests (reconcileIssues): reconcileRunning is a root at work in
// implementing, its tree open and the project's one admission slot its own, and reconcileWaiting a
// labelled todo root waiting in the line behind it. Both records stand at Dispatch sequence 1, as
// the stand-in Dispatch shows them, until a test moves one.
const reconcileRunning, reconcileWaiting = "CAPTURE-960", "CAPTURE-961"

// aPerson and aSession are the authors of the stand-in Dispatch's moves: a Dispatch user, and a
// session that is not the daemon's own.
var (
	aPerson  = dispatch.Actor{Kind: "user", ID: "a-person"}
	aSession = dispatch.Actor{Kind: "session", ID: "ses_worker"}
)

// droppingDispatch is the stand-in Dispatch of the reconcile's tests: the project's issues as its
// listing and its rows show them, and each issue's event log (eventLogDispatch), which moveBy
// changes as Dispatch does, appending the move's event to the issue's log and showing the issue at
// that event's sequence. A test then hands the daemon that event down the path every Dispatch event
// takes (issueReconcileRig.deliver), or drops it, as the intake's give-up or a consumer created past
// a gap drops one. Every read is under mu, since the refresher reads it on a goroutine of its own;
// listings counts the listings it served and rowReads each issue's row reads. logDelay is how long
// each read of a log takes, and onLog, where set, runs once at the first read of a log, after the
// read and outside mu.
type droppingDispatch struct {
	eventLogDispatch
	mu       sync.Mutex
	listings int
	rowReads map[string]int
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

// IssueRow answers key's row as the listing shows the issue.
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
		Labels: summary.Labels, HandedOver: summary.HandedOver, LastSeq: summary.LastSeq, ResolvedRepo: summary.ResolvedRepo}, nil
}

// EventsAfter answers the events of key's log after after, as Dispatch's events route does, or
// fails with the error logErrs holds for key.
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

func (d *droppingDispatch) DeliveryRank(_ context.Context, project string, returned, starting, holding, waiting []string) (dispatch.DeliveryRankAnswer, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return rankFromListing(project, returned, starting, holding, waiting, d.listed), nil
}

// reads is how many listings the stand-in served, each issue's row reads and each issue's reads of
// its event log.
func (d *droppingDispatch) reads() (int, map[string]int, map[string]int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.listings, maps.Clone(d.rowReads), maps.Clone(d.logReads)
}

// move is a person's edit of key (moveBy).
func (d *droppingDispatch) move(t *testing.T, key, changed string, change func(*dispatch.IssueSummary)) intake.DispatchIssue {
	t.Helper()
	return d.moveBy(t, key, changed, aPerson, change)
}

// moveBy is by's edit of key in Dispatch, naming changed as the field it changed: change edits the
// issue's summary, which Dispatch then shows at the issue's next sequence, and the issue's log gains
// the edit's issue.updated event there. It answers that event as the Dispatch consumer decodes it,
// for the test to deliver or to drop.
func (d *droppingDispatch) moveBy(t *testing.T, key, changed string, by dispatch.Actor, change func(*dispatch.IssueSummary)) intake.DispatchIssue {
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
	payload := map[string]any{"key": key, "status": summary.Status, "title": summary.Title, "rank": summary.Rank, "labels": labels,
		"resolved_repo": summary.ResolvedRepo, "external_links": []any{}, "changed": []string{changed}}
	if summary.Parent != nil {
		payload["parent"] = *summary.Parent
	}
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

// assertNoWrite holds the stand-in Dispatch to no write made in the pass itself: the reconcile
// calls no write of the client. A write the path queues through the outbox, a session's set-back
// among them, is the delivered event's own, and the rig runs no outbox, so no row of one reaches
// this stand-in (the reconcile's own doc says so).
func (d *droppingDispatch) assertNoWrite(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.statuses) != 0 || len(d.handOvers) != 0 || len(d.messages) != 0 || len(d.acceptanceWrites) != 0 || len(d.markedWrites) != 0 {
		t.Fatalf("the daemon wrote to Dispatch: statuses %v, hand-overs %v, messages %v, acceptance writes %v, marked writes %v",
			d.statuses, d.handOvers, d.messages, d.acceptanceWrites, d.markedWrites)
	}
}

// issueReconcileRig is a daemon over the board and its stand-in Dispatch, logging JSON to logs.
type issueReconcileRig struct {
	w      *workflowRuntime
	client *droppingDispatch
	logs   *syncBuffer
}

func newIssueReconcileRig(t *testing.T) *issueReconcileRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	consumers := bootClaimConsumers(t, pool)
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
	engine := workflow.New(records, workflow.Config{Project: "CAPTURE", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, logger)
	admission := admit.New(records, engine, 1, "CAPTURE", logger)
	return &issueReconcileRig{client: client, logs: logs, w: &workflowRuntime{
		pool: pool, records: records, admission: admission, engine: engine, handlers: []intake.Handler{engine, admission},
		repositories: repos, defaultBranches: branches, dispatch: client, dispatchProject: "CAPTURE", bootID: "reconcile-boot",
		log: logger, consumers: consumers, installs: &installations{}, issueReconcileWake: make(chan struct{}, 1),
	}}
}

// refresh runs the refresher over the rig's daemon until the stop it answers, which waits for the
// refresher to end; the test's end stops it too.
func (r *issueReconcileRig) refresh(t *testing.T) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.w.refreshRepositories(ctx)
	}()
	stop = sync.OnceFunc(func() {
		cancel()
		<-done
	})
	t.Cleanup(stop)
	return stop
}

// deliver applies event down the path every Dispatch event takes (intake.ApplyFact over the
// daemon's handlers), then the admission passes it owes and the rank they ask, as the daemon's
// owed-pass timer and rank reader would.
func (r *issueReconcileRig) deliver(t *testing.T, id string, event intake.DispatchIssue) {
	t.Helper()
	if _, err := intake.ApplyFact(context.Background(), r.w.pool, "dispatch", id, event, r.w.handlers...); err != nil {
		t.Fatalf("deliver %s: %v", id, err)
	}
	settleOwedPasses(t, r.w.pool, r.w.handlers...)
	drainFixtureRank(t, r.w.pool, r.w.admission, r.w.dispatch, r.w.handlers...)
}

// repairsLogged is each repair line the rig's daemon wrote, decoded.
func (r *issueReconcileRig) repairsLogged(t *testing.T) []map[string]any {
	t.Helper()
	return loggedMessages(t, r.logs.String(), issueRepairedLine)
}

// repaired says whether the rig's daemon has logged the repair of key's field.
func (r *issueReconcileRig) repaired(t *testing.T, key, field string) bool {
	t.Helper()
	return slices.ContainsFunc(r.repairsLogged(t), func(line map[string]any) bool { return line["issue"] == key && line["field"] == field })
}

// assertRepaired holds the rig to repairs of keys alone, each logged with the count it brought the
// total to and counted, one of them of key's field from recorded to now.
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

// reconcileView is what the reconcile's tests read of an issue: where its record stands, the
// Dispatch status and sequence it last took, its label, whether it lingers and whether it holds
// an admission slot.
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

// eventPath runs path, which hands a rig's daemon its events down the event path, on a rig of its
// own in a subtest named name, and answers the view of key it leaves there. The subtest is a test
// of its own, so its rig takes a NATS server of its own (testnats gives each test one).
func eventPath(t *testing.T, name, key string, path func(t *testing.T, rig *issueReconcileRig)) reconcileView {
	t.Helper()
	var view reconcileView
	if !t.Run(name, func(t *testing.T) {
		rig := newIssueReconcileRig(t)
		path(t, rig)
		view = viewOf(t, rig.w.pool, key)
	}) {
		t.FailNow()
	}
	return view
}

// A person's backlog of a running root whose event the intake gave up stops the root at once: the
// give-up's wake has the refresher read that issue alone from Dispatch, and the root leaves the
// workflow and gives back its slot, exactly as the delivered event leaves it, the repair logged
// naming the issue and the field, and counted. The other issue is not read, nor is the listing.
func TestALostBacklogMoveStopsTheIssueWhenTheIntakeGivesUpItsEvent(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }

	want := eventPath(t, "the delivered backlog", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "backlog", delivered.client.move(t, reconcileRunning, "status", backlog))
	})
	if want.Slot || want.DispatchStatus != "backlog" || want.Phase == phase.Implementing {
		t.Fatalf("the delivered backlog leaves %s at %+v, want it out of implementing with Dispatch's backlog and no slot", reconcileRunning, want)
	}

	rig := newIssueReconcileRig(t)
	rig.client.move(t, reconcileRunning, "status", backlog)
	stop := rig.refresh(t)
	rig.w.wakeIssueReconcile(reconcileRunning)
	testwait.Eventually(t, "the reconcile's repair of "+reconcileRunning, func() bool { return rig.repaired(t, reconcileRunning, "status") })
	stop()
	if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
		t.Fatalf("%s after the reconcile = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
	}
	if listings, rows, _ := rig.client.reads(); listings != 0 || !maps.Equal(rows, map[string]int{reconcileRunning: 1}) {
		t.Fatalf("the give-up's pass read %d listings and the rows %v, want no listing and %s's row once", listings, rows, reconcileRunning)
	}
	rig.assertRepaired(t, reconcileRunning, "status", "in_progress", "backlog")
	rig.client.assertNoWrite(t)
}

// A person's removal of the legion label from a root waiting in the line, whose event the Dispatch
// consumer created past a gap never delivered, stops the root once the gap's wake has the refresher
// read every issue: its record loses the label as the delivered event leaves it, so the slot the
// running root then frees does not start it. The control, with the label in place, starts it there,
// so the check can fail.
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

// A person's done of a running root whose event the intake gave up closes the root in the daemon's
// record at once: done, out of the workflow, its slot given back, as the delivered event leaves it,
// the repair logged and counted.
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

// A read of every issue whose listing shows each record as it stands applies nothing: it reads the
// listing once, and reads no event log, writes no record and no outbox row, and logs and counts no
// repair.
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

// A give-up's wake reads only the issue whose event was given up: with both issues' moves dropped,
// the wake for the running root repairs it and leaves the waiting root's record as it stood, and
// the gap's wake, which owes every issue, repairs the waiting root with one listing. The boot's own
// listing covers a gap its consumers' open found: after it, nothing is owed.
func TestEachWakeReadsWhatItsLossOwes(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
	rig.client.move(t, reconcileWaiting, "labels", func(summary *dispatch.IssueSummary) { summary.HandedOver = false })
	stop := rig.refresh(t)

	rig.w.wakeIssueReconcile(reconcileRunning)
	testwait.Eventually(t, "the give-up's repair of "+reconcileRunning, func() bool { return rig.repaired(t, reconcileRunning, "status") })
	if got := viewOf(t, rig.w.pool, reconcileWaiting); !got.HandedOver || got.LastDispatchSeq != 1 {
		t.Fatalf("%s after the give-up of %s's event = %+v, want it as it stood: the give-up owes its issue alone", reconcileWaiting, reconcileRunning, got)
	}

	rig.w.wakeIssueRelist()
	testwait.Eventually(t, "the gap's repair of "+reconcileWaiting, func() bool { return rig.repaired(t, reconcileWaiting, "label") })
	stop()
	if listings, rows, _ := rig.client.reads(); listings != 1 || !maps.Equal(rows, map[string]int{reconcileRunning: 1}) {
		t.Fatalf("the passes read %d listings and the rows %v, want one listing, the gap's, and %s's row once, the give-up's", listings, rows, reconcileRunning)
	}

	rig.w.wakeIssueRelist()
	if err := rig.w.reconcile(t.Context()); err != nil {
		t.Fatalf("the boot's listing: %v", err)
	}
	if rig.w.owesIssueReconcile() {
		t.Fatal("the reconcile owes a read after the boot's own listing, want none: that listing covers the gap")
	}
}

// A person's todo on a running root, whose event the daemon lost, is recorded once by the listing,
// the boot's and the reconcile's alike: the record takes Dispatch's todo and its sequence and keeps
// its running status, phase and slot, so a later read finds it level and reads the issue's log no
// more.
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
		}
		kept(t, viewOf(t, rig.w.pool, reconcileRunning))
		if _, _, logReads := rig.client.reads(); logReads[reconcileRunning] != 1 {
			t.Fatalf("three passes read %s's log %d times, want once: the first records what Dispatch shows", reconcileRunning, logReads[reconcileRunning])
		}
		rig.assertRepaired(t, reconcileRunning, "status", "in_progress", "todo")
	})
	t.Run("the boot", func(t *testing.T) {
		rig := newIssueReconcileRig(t)
		rig.client.move(t, reconcileRunning, "status", todo)
		if err := rig.w.reconcile(t.Context()); err != nil {
			t.Fatalf("the boot's listing: %v", err)
		}
		kept(t, viewOf(t, rig.w.pool, reconcileRunning))
	})
}

// A closed child whose person's round trip away from the testing it last saw and back the daemon
// lost shows that same testing at both ends, and the reconcile still takes it, as the boot's listing
// does (TestABootListingOfAClosedChildTakesTheAuthorOfItsNewestStatusChange): the record's own done
// differs from the Dispatch status it saw, so the listing's preparation reads the log, whose two
// moves prove the person's testing.
func TestALostRoundTripOfAClosedChildReachesTheListingsProof(t *testing.T) {
	t.Parallel()
	w, client, _ := writeBoard(t, noIdentity, uuid.NewString(), "testing", 4,
		[]json.RawMessage{writeEvent(3, "person", "in_progress", ""), writeEvent(4, "person", "testing", "")}, nil)
	closed := closedWriteChild()
	closed.DispatchStatus, closed.LastDispatchSeq = "testing", 2
	putOutboxIssue(t, w.pool, w.records, closed)

	w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)

	got := readIssue(t, w.pool, writeChild)
	if got == nil || got.Phase != phase.Done || got.Status != "testing" || got.DispatchStatus != "testing" || got.LastDispatchSeq != 4 {
		t.Fatalf("%s after the reconcile = %+v, want the person's testing applied at 4", writeChild, got)
	}
	if reads := client.logReads[writeChild]; reads != 1 {
		t.Fatalf("the reconcile read %s's log %d times, want once", writeChild, reads)
	}
}

// A session's backlog of a running root, whose event the daemon lost, is set back by the reconcile
// as its delivered event is (workflow's sessionStatusWrite): the root keeps working, where a
// person's backlog would stop it, and the set-back's own status write is queued through the outbox,
// as the delivered event queues it. The reconcile itself calls no write of the Dispatch client.
func TestALostSessionBacklogIsSetBackAsItsEventIs(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	want := eventPath(t, "the delivered backlog", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "backlog", delivered.client.moveBy(t, reconcileRunning, "status", aSession, backlog))
	})
	if want.Phase != phase.Implementing || want.Status != "in_progress" || !want.Slot {
		t.Fatalf("the delivered session's backlog leaves %s at %+v, want it set back, at work in implementing with its slot", reconcileRunning, want)
	}

	rig := newIssueReconcileRig(t)
	rig.client.moveBy(t, reconcileRunning, "status", aSession, backlog)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
		t.Fatalf("%s after the reconcile = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
	}
	if got, want := reassertRows(t, rig.w.pool, reconcileRunning), record.ReassertStatusWrite("in_progress", "backlog", 2); len(got) != 1 || got[0] != want {
		t.Fatalf("the re-assert rows of %s after the reconcile = %+v, want the set-back's one write of in_progress back over the backlog at 2, %+v",
			reconcileRunning, got, want)
	}
	rig.client.assertNoWrite(t)
}

// reassertRows is each status write of issue the outbox holds that sets a status back
// (record.ReassertStatusRow), in the order the rows were written.
func reassertRows(t *testing.T, pool *store.Pool, issue string) []record.StatusWrite {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload from outbox where issue = $1 and kind = $2 and payload->>'kind' = $3 order by id`,
		issue, string(record.OutboxKindDispatchStatus), string(record.ReassertStatusRow))
	if err != nil {
		t.Fatalf("read the re-assert rows of %s: %v", issue, err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		t.Fatalf("read the re-assert rows of %s: %v", issue, err)
	}
	writes := make([]record.StatusWrite, 0, len(payloads))
	for _, payload := range payloads {
		var write record.StatusWrite
		if err := json.Unmarshal(payload, &write); err != nil {
			t.Fatalf("decode a re-assert row of %s from %s: %v", issue, payload, err)
		}
		writes = append(writes, write)
	}
	return writes
}

// The attempt bound bounds each read of what Dispatch shows alone: a pass whose reads of the stale
// issues' logs take longer than that bound together still reads each and commits its repair.
func TestASlowLogReadDoesNotStarveTheReconcile(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	bounds := productionAppCalls()
	bounds.attempt = 50 * time.Millisecond
	rig.w.appCalls = &bounds
	rig.client.logDelay = 3 * bounds.attempt
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })

	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)

	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "backlog" || got.Slot {
		t.Fatalf("%s after a pass whose log read outlasted the attempt bound = %+v, want Dispatch's backlog applied", reconcileRunning, got)
	}
	rig.assertRepaired(t, reconcileRunning, "status", "in_progress", "backlog")
}

// A repair is counted only when the listing's own transaction changed the record: where the lost
// event arrives while the reconcile reads the issue's log, the event moves the record, the
// listing's transaction changes nothing of it, and no repair is logged or counted.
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

// A stale issue the listing leaves out of admission's decision — its own event log read answered
// with a 5xx (listedWriteLeftOut) — is owed again: no fact of it reached admission, the given-up
// event is never delivered a second time, and no later read is due of its own. The pass says so at
// Info, counts no repair, and the read it owes applies the move once Dispatch answers.
func TestAStaleIssueTheListingLeftOutIsOwedAgain(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
	rig.client.logErrs = map[string]error{reconcileRunning: &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "internal error"}}

	left := rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})

	if !left.issues[reconcileRunning] || left.all {
		t.Fatalf("the pass left %+v owed, want %s alone: its listing left the issue out of admission", left, reconcileRunning)
	}
	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "in_progress" || !got.Slot {
		t.Fatalf("%s after the left-out pass = %+v, want it as it stood: nothing applied what the listing showed", reconcileRunning, got)
	}
	if lines := rig.repairsLogged(t); len(lines) != 0 || rig.w.issueRepairs.Load() != 0 {
		t.Fatalf("the pass logged repairs %v and counted %d, want none", lines, rig.w.issueRepairs.Load())
	}
	if lines := loggedMessages(t, rig.logs.String(), leftOutOfAdmissionLine); len(lines) != 1 || lines[0]["issue"] != reconcileRunning {
		t.Fatalf("the pass's lines of an issue the listing left out = %v, want one naming %s:\n%s", lines, reconcileRunning, rig.logs.String())
	}

	rig.client.logErrs = nil
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "backlog" || got.Slot {
		t.Fatalf("%s after the owed read = %+v, want Dispatch's backlog applied", reconcileRunning, got)
	}
	rig.assertRepaired(t, reconcileRunning, "status", "in_progress", "backlog")
}

// A read of one issue Dispatch does not answer at all says nothing of that issue, and every read
// after it would meet the same outage and spend a bound of the refresher's one goroutine: the pass
// stops there and owes that issue and every one after it. A read Dispatch answers with a refusal is
// about its own issue, so the pass goes on to the next and repairs it.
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

// A stale issue whose record the listing's own catch-up makes level before admission's decision —
// here the lost backlog's event arrives while the catch-up reads the issue's log for a status write
// the daemon asked for — is level, not left out: the pass neither owes it again nor says it left it
// out. Only an issue the listing kept for admission's decision and then left out is owed.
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

// A pass that stopped at a read Dispatch did not answer starts its next pass after the key it
// stopped on, so one issue whose read never answers does not keep every issue sorted after it
// unread: the second pass reads and repairs the waiting root, then stops at the running root's
// read again, which stays owed.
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

// giveUp records the give-up of event, a Dispatch event of the stand-in's log, at stream sequence
// seq on the Dispatch durable, as the intake records a message it gave up at its bound
// (record.Store.NoteFailure, then GiveUpIntakeMessage): the envelope Dispatch published, whole.
func (r *issueReconcileRig) giveUp(t *testing.T, event intake.DispatchIssue, seq uint64) record.IntakeFailure {
	t.Helper()
	id := 1000 + event.Seq
	r.client.mu.Lock()
	raw, found, err := storedEvent(r.client.logs[event.Key], event.Key, id)
	r.client.mu.Unlock()
	if err != nil || !found {
		t.Fatalf("the stand-in Dispatch stores no event %d of %s (%v), so there is nothing to give up", id, event.Key, err)
	}
	eventID := intake.DispatchEventID(id)
	envelope, err := json.Marshal(map[string]any{"event_id": eventID, "source": "dispatch", "source_event_id": strconv.FormatInt(id, 10), "topic": "issue",
		"dedupe_key": eventID, "issued_at": 1, "payload_summary": event.Key + " issue updated", "payload": string(raw), "trace_id": eventID})
	if err != nil {
		t.Fatal(err)
	}
	message := record.IntakeMessage{Project: "CAPTURE", Consumer: "legion-go-CAPTURE-dispatch", Subject: "notifications.dispatch.issue." + event.Key + ".issue.updated",
		StreamSeq: seq, StoredAt: time.Now().Add(-3 * time.Hour).UTC(), Payload: envelope, EventSource: "dispatch", EventID: eventID}
	var given record.IntakeFailure
	records := record.NewStore()
	if err := store.Transact(t.Context(), r.w.pool, func(ctx context.Context, tx pgx.Tx) error {
		noted, err := records.NoteFailure(ctx, tx, message, 21, "the handler failed", time.Now().Add(-2*time.Hour))
		if err != nil {
			return err
		}
		given, _, err = records.GiveUpIntakeMessage(ctx, tx, "CAPTURE", noted.ID, record.GiveUpBound, "the handler failed", time.Now().Add(-time.Hour))
		return err
	}); err != nil {
		t.Fatalf("give up event %d of %s: %v", id, event.Key, err)
	}
	return given
}

// replay replays the give-up given as `legion intake replay --give-up` does (intake.GiveUps.Replay,
// the daemon's own replay in daemon_api.go): the event read back from the stand-in Dispatch,
// prepared as the daemon prepares a delivered one, and applied with the rig's handler chain.
func (r *issueReconcileRig) replay(t *testing.T, given record.IntakeFailure) intake.ReplayAnswer {
	t.Helper()
	spec := intake.ConsumerSpec{Project: "CAPTURE", Logger: r.w.log, ReadDispatchEvent: r.client.IssueEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the give-up replay of the issue reconcile's tests"),
		PrepareRepository:        r.w.prepareRepository}
	giveUps, err := intake.NewGiveUps(intake.Records{Pool: r.w.pool, Spec: spec,
		Repositories: func() []ghrepo.Repository { return []ghrepo.Repository{ghrepo.MustParse("acme/widgets")} }}, r.w.handlers...)
	if err != nil {
		t.Fatalf("NewGiveUps: %v", err)
	}
	answer, err := giveUps.Replay(t.Context(), record.IntakeSelector{ID: given.ID}, "operator")
	if err != nil {
		t.Fatalf("replay give-up %d: %v", given.ID, err)
	}
	if len(answer.Replayed) != 1 {
		t.Fatalf("the replay of give-up %d answered %+v, want the one record replayed", given.ID, answer)
	}
	return answer
}

// readRunning is the view of the running root, failing the test when nothing was read: an
// empty view (no record, or a rig that read no database) says nothing of the reconcile.
func readRunning(t *testing.T, what string, got reconcileView) reconcileView {
	t.Helper()
	if got.Phase == "" {
		t.Fatalf("nothing read of %s after %s: its record is missing, so this case decides nothing", reconcileRunning, what)
	}
	return got
}

// working holds the running root at work in implementing, with its in_progress and its slot.
func working(t *testing.T, what string, got reconcileView) {
	t.Helper()
	if got := readRunning(t, what, got); got.Phase != phase.Implementing || got.Status != "in_progress" || !got.Slot {
		t.Fatalf("%s after %s = %+v, want it at work in implementing with its slot", reconcileRunning, what, got)
	}
}

// atWork holds the running root at work in implementing, with its in_progress, Dispatch's
// in_progress recorded at sequence 3 and its slot: where a person's backlog and their move back,
// at sequences 2 and 3, leave it.
func atWork(t *testing.T, what string, got reconcileView) {
	t.Helper()
	working(t, what, got)
	if got.DispatchStatus != "in_progress" || got.LastDispatchSeq != 3 {
		t.Fatalf("%s after %s = %+v, want Dispatch's in_progress recorded at 3", reconcileRunning, what, got)
	}
}

// stoppedRoot holds the running root stopped: out of implementing, at Dispatch's backlog. A root
// the backlog closed lingers, and a lingering root keeps its slot until its linger ends, so the
// slot says nothing here.
func stoppedRoot(t *testing.T, what string, got reconcileView) {
	t.Helper()
	if got := readRunning(t, what, got); got.Phase == phase.Implementing || got.DispatchStatus != "backlog" {
		t.Fatalf("%s after %s = %+v, want it stopped, out of implementing at Dispatch's backlog: the control cannot fail", reconcileRunning, what, got)
	}
}

// A person moves a running root to backlog and back to in_progress, and the intake gives up both
// events. The give-up's read finds the record level with Dispatch at sequence 3, and the record
// takes that sequence, so the later replay of the backlog's give-up (`legion intake replay`) is
// outdated and stops nothing. A record left at its old sequence lets the replay stop the root
// while Dispatch shows it in_progress. The control replays the backlog with no read before it,
// which stops the root, so the check can fail.
func TestAReplayOfAMoveALevelReadPassedStopsNothing(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	back := func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" }

	stoppedRoot(t, "the control's replay of its backlog", eventPath(t, "the control, the replay with no read before it", reconcileRunning,
		func(t *testing.T, control *issueReconcileRig) {
			given := control.giveUp(t, control.client.move(t, reconcileRunning, "status", backlog), 11)
			if answer := control.replay(t, given); answer.Replayed[0].Outcome != intake.ReplayApplied {
				t.Fatalf("the control's replay answered %+v, want the backlog applied", answer)
			}
		}))

	rig := newIssueReconcileRig(t)
	given := rig.giveUp(t, rig.client.move(t, reconcileRunning, "status", backlog), 11)
	rig.giveUp(t, rig.client.move(t, reconcileRunning, "status", back), 12)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	working(t, "the give-up's read", viewOf(t, rig.w.pool, reconcileRunning))

	rig.replay(t, given)
	atWork(t, "the replay of the backlog's give-up", viewOf(t, rig.w.pool, reconcileRunning))
	if lines := rig.repairsLogged(t); len(lines) != 0 {
		t.Fatalf("the read logged repairs %v, want none: the record was level with Dispatch", lines)
	}
	rig.client.assertNoWrite(t)
}

// A person moves a running root to backlog and back to in_progress, and a read of every issue
// (the consumer made past a gap) reads Dispatch's row before the stream holds either event. The
// read finds the record level with Dispatch at sequence 3, and the record takes that sequence, so
// the two events, delivered after it, are outdated and stop nothing. A record left at its old
// sequence lets the backlog stop the root and the move back start it again. The control delivers
// the backlog with no read before it, which stops the root, so the check can fail.
func TestAQueuedMoveALevelReadPassedStopsNothing(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	back := func(summary *dispatch.IssueSummary) { summary.Status = "in_progress" }

	stoppedRoot(t, "the control's backlog", eventPath(t, "the control, the backlog with no read before it", reconcileRunning,
		func(t *testing.T, control *issueReconcileRig) {
			control.deliver(t, "dispatch-1002", control.client.move(t, reconcileRunning, "status", backlog))
		}))

	rig := newIssueReconcileRig(t)
	toBacklog := rig.client.move(t, reconcileRunning, "status", backlog)
	moveBack := rig.client.move(t, reconcileRunning, "status", back)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGap, nil)
	working(t, "the gap's read", viewOf(t, rig.w.pool, reconcileRunning))

	rig.deliver(t, "dispatch-1002", toBacklog)
	atWork(t, "the backlog delivered after the read", viewOf(t, rig.w.pool, reconcileRunning))
	rig.deliver(t, "dispatch-1003", moveBack)
	atWork(t, "the move back delivered after the read", viewOf(t, rig.w.pool, reconcileRunning))
	rig.client.assertNoWrite(t)
}

// A person renames a running root and moves it in the line, and the intake gives up both events.
// The give-up's read finds the record's status, label and parent level with Dispatch, and the record
// takes the row's title and rank at its sequence, as the listing applies them.
func TestALevelReadTakesTheRowsTitleAndRank(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	rig.giveUp(t, rig.client.move(t, reconcileRunning, "title", func(summary *dispatch.IssueSummary) { summary.Title = "renamed in Dispatch" }), 11)
	rig.giveUp(t, rig.client.move(t, reconcileRunning, "rank", func(summary *dispatch.IssueSummary) { summary.Rank = "Z" }), 12)

	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})

	got := readIssue(t, rig.w.pool, reconcileRunning)
	if got == nil {
		t.Fatalf("nothing read of %s after the give-up's read: its record is missing, so this case decides nothing", reconcileRunning)
	}
	if got.Title != "renamed in Dispatch" || got.Rank != "Z" || got.LastDispatchSeq != 3 ||
		got.Phase != phase.Implementing || got.Status != "in_progress" || got.DispatchStatus != "in_progress" {
		t.Fatalf("%s after the give-up's read = %+v, want it at work in implementing with Dispatch's title %q and rank %q at sequence 3",
			reconcileRunning, got, "renamed in Dispatch", "Z")
	}
	if lines := rig.repairsLogged(t); len(lines) != 0 {
		t.Fatalf("the read logged repairs %v, want none: no status, label or parent changed", lines)
	}
}
