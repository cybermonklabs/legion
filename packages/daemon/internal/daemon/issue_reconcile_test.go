package daemon

import (
	"context"
	"encoding/json"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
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
)

// The board of the issue reconcile's tests (reconcileIssues): reconcileRunning is a root at work in
// implementing, its tree open and the project's one admission slot its own, and reconcileWaiting a
// labelled todo root waiting in the line behind it. Both records stand at Dispatch sequence 1, as
// the stand-in Dispatch lists them, until a test moves one.
const reconcileRunning, reconcileWaiting = "CAPTURE-960", "CAPTURE-961"

// aPerson and aSession are the authors of the stand-in Dispatch's moves: a Dispatch user, and a
// session that is not the daemon's own.
var (
	aPerson  = dispatch.Actor{Kind: "user", ID: "a-person"}
	aSession = dispatch.Actor{Kind: "session", ID: "ses_worker"}
)

// droppingDispatch is the stand-in Dispatch of the reconcile's tests: the project's listing and
// each issue's event log (eventLogDispatch), which moveBy changes as Dispatch does, appending the
// move's event to the issue's log and listing the issue at that event's sequence. A test then hands
// the daemon that event down the path every Dispatch event takes (issueReconcileRig.deliver), or
// drops it, as the intake's give-up, a durable consumer made fresh or the stream's 72-hour age
// drops one. Every read is under mu, since the refresher reads it on a goroutine of its own;
// listings counts the listings it served. logDelay is how long each read of a log takes, and
// onLog, where set, runs once at the first read of a log, after the read and outside mu.
type droppingDispatch struct {
	eventLogDispatch
	mu       sync.Mutex
	listings int
	logDelay time.Duration
	onLog    func(key string)
}

func (d *droppingDispatch) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.listings++
	return slices.Clone(d.listed), nil
}

// EventsAfter answers the events of key's log after after, as Dispatch's events route does.
func (d *droppingDispatch) EventsAfter(_ context.Context, key string, after int64) ([]json.RawMessage, error) {
	d.mu.Lock()
	if d.logReads == nil {
		d.logReads = map[string]int{}
	}
	d.logReads[key]++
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

// reads is how many listings the stand-in served and each issue's reads of its event log.
func (d *droppingDispatch) reads() (int, map[string]int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.listings, maps.Clone(d.logReads)
}

// move is a person's edit of key (moveBy).
func (d *droppingDispatch) move(t *testing.T, key, changed string, change func(*dispatch.IssueSummary)) intake.DispatchIssue {
	t.Helper()
	return d.moveBy(t, key, changed, aPerson, change)
}

// moveBy is by's edit of key in Dispatch, naming changed as the field it changed: change edits the
// issue's summary, which Dispatch then lists at the issue's next sequence, and the issue's log gains
// the edit's issue.updated event there. It answers that event as the Dispatch consumer decodes it,
// for the test to deliver or to drop.
func (d *droppingDispatch) moveBy(t *testing.T, key, changed string, by dispatch.Actor, change func(*dispatch.IssueSummary)) intake.DispatchIssue {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	at := slices.IndexFunc(d.listed, func(summary dispatch.IssueSummary) bool { return summary.Key == key })
	if at < 0 {
		t.Fatalf("the stand-in Dispatch lists no %s", key)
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

// assertNoWrite holds the stand-in Dispatch to no write at all: the reconcile only reads.
func (d *droppingDispatch) assertNoWrite(t *testing.T) {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.statuses) != 0 || len(d.handOvers) != 0 || len(d.messages) != 0 || len(d.acceptanceWrites) != 0 || len(d.markedWrites) != 0 {
		t.Fatalf("the daemon wrote to Dispatch: statuses %v, hand-overs %v, messages %v, acceptance writes %v, marked writes %v",
			d.statuses, d.handOvers, d.messages, d.acceptanceWrites, d.markedWrites)
	}
}

// issueReconcileRig is a daemon over the board and its stand-in Dispatch, logging JSON to logs,
// whose refresher (refreshRepositories) runs the reconcile every every; asked is each wait the
// refresher asked of its clock (recheckAfter).
type issueReconcileRig struct {
	w      *workflowRuntime
	client *droppingDispatch
	logs   *syncBuffer
	mu     sync.Mutex
	asked  []time.Duration
}

func newIssueReconcileRig(t *testing.T, every time.Duration) *issueReconcileRig {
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
		log: logger, consumers: consumers, installs: &installations{},
		issueReconcileEvery: every, issueReconcileWake: make(chan struct{}, 1),
	}}
}

// refresh runs the refresher over the rig's daemon, each wait it asks seen through its clock,
// until the stop it answers, which waits for the refresher to end; the test's end stops it too.
func (r *issueReconcileRig) refresh(t *testing.T) (stop func()) {
	t.Helper()
	r.w.recheckAfter = func(d time.Duration) <-chan time.Time {
		r.mu.Lock()
		r.asked = append(r.asked, d)
		r.mu.Unlock()
		return time.After(d)
	}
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

// waits is each wait the refresher asked of its clock.
func (r *issueReconcileRig) waits() []time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.asked)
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

// assertRepaired holds the rig to repairs of key alone, each logged with the count it brought the
// total to and counted, one of them of field from recorded to now.
func (r *issueReconcileRig) assertRepaired(t *testing.T, key, field, recorded, now string) {
	t.Helper()
	lines := r.repairsLogged(t)
	found := false
	for i, line := range lines {
		if line["issue"] != key || line["repairs_total"] != float64(i+1) {
			t.Fatalf("repair line %d = %v, want one of %s counting %d:\n%s", i, line, key, i+1, r.logs.String())
		}
		found = found || line["field"] == field && line["recorded"] == recorded && line["now"] == now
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
		rig := newIssueReconcileRig(t, time.Hour)
		path(t, rig)
		view = viewOf(t, rig.w.pool, key)
	}) {
		t.FailNow()
	}
	return view
}

// A person's backlog of a running root whose event the stand-in Dispatch drops stops the root at
// the reconcile's next pass, which the refresher arms one interval (the bound) after it starts: the
// root leaves the workflow and gives back its slot, exactly as the delivered event leaves it, and
// the repair is logged naming the issue and the field, and counted. Without the reconcile the root
// works on in the daemon's record until its next edit or the next boot.
func TestALostBacklogMoveStopsTheIssueWithinTheReconcileBound(t *testing.T) {
	t.Parallel()
	const every = 50 * time.Millisecond
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }

	want := eventPath(t, "the delivered backlog", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "backlog", delivered.client.move(t, reconcileRunning, "status", backlog))
	})
	if want.Slot || want.DispatchStatus != "backlog" || want.Phase == phase.Implementing {
		t.Fatalf("the delivered backlog leaves %s at %+v, want it out of implementing with Dispatch's backlog and no slot", reconcileRunning, want)
	}

	rig := newIssueReconcileRig(t, every)
	rig.client.move(t, reconcileRunning, "status", backlog)
	if got := viewOf(t, rig.w.pool, reconcileRunning); got.Phase != phase.Implementing || !got.Slot {
		t.Fatalf("%s before the reconcile = %+v, want it still at work in implementing with its slot: the event was dropped", reconcileRunning, got)
	}
	stop := rig.refresh(t)
	testwait.Eventually(t, "the reconcile's repair of "+reconcileRunning, func() bool { return rig.repaired(t, reconcileRunning, "status") })
	stop()
	if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
		t.Fatalf("%s after the reconcile = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
	}
	if waits := rig.waits(); len(waits) == 0 || waits[0] > every {
		t.Fatalf("the refresher asked its clock for %v, want its first wait at most the reconcile's interval %s: the pass runs at most one interval after the refresher starts", waits, every)
	}
	rig.assertRepaired(t, reconcileRunning, "status", "in_progress", "backlog")
	rig.client.assertNoWrite(t)
}

// A person's removal of the legion label from a root waiting in the line, whose event the stand-in
// Dispatch drops, stops the root at the reconcile's next pass: its record loses the label as the
// delivered event leaves it, so the slot the running root then frees does not start it. The
// control, with the label in place, starts it there, so the check can fail.
func TestALostLabelRemovalStopsTheWaitingRoot(t *testing.T) {
	t.Parallel()
	const every = 50 * time.Millisecond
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

	rig := newIssueReconcileRig(t, every)
	rig.client.move(t, reconcileWaiting, "labels", unlabel)
	stop := rig.refresh(t)
	testwait.Eventually(t, "the reconcile's repair of "+reconcileWaiting, func() bool { return rig.repaired(t, reconcileWaiting, "label") })
	stop()
	if got := viewOf(t, rig.w.pool, reconcileWaiting); got != want {
		t.Fatalf("%s after the reconcile = %+v, want it as the delivered event leaves it, %+v", reconcileWaiting, got, want)
	}
	rig.assertRepaired(t, reconcileWaiting, "label", "true", "false")

	rig.deliver(t, "done", rig.client.move(t, reconcileRunning, "status", done))
	if got := viewOf(t, rig.w.pool, reconcileWaiting); got.Slot || got.Phase != phase.Admitted {
		t.Fatalf("%s once %s closed = %+v, want it left unstarted, with no slot: its label is off", reconcileWaiting, reconcileRunning, got)
	}
	rig.client.assertNoWrite(t)
}

// A person's done of a running root whose event the stand-in Dispatch drops closes the root in the
// daemon's record at the reconcile's next pass: done, out of the workflow, its slot given back, as
// the delivered event leaves it, the repair logged and counted.
func TestALostDoneClosesTheIssueInTheDaemonsRecord(t *testing.T) {
	t.Parallel()
	const every = 50 * time.Millisecond
	done := func(summary *dispatch.IssueSummary) { summary.Status = record.DoneStatus }

	want := eventPath(t, "the delivered done", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "done", delivered.client.move(t, reconcileRunning, "status", done))
	})
	if want.Phase != phase.Done || want.Status != record.DoneStatus || want.DispatchStatus != record.DoneStatus || want.Slot {
		t.Fatalf("the delivered done leaves %s at %+v, want it done, with Dispatch's done and no slot", reconcileRunning, want)
	}

	rig := newIssueReconcileRig(t, every)
	rig.client.move(t, reconcileRunning, "status", done)
	stop := rig.refresh(t)
	testwait.Eventually(t, "the reconcile's repair of "+reconcileRunning, func() bool { return rig.repaired(t, reconcileRunning, "status") })
	stop()
	if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
		t.Fatalf("%s after the reconcile = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
	}
	rig.assertRepaired(t, reconcileRunning, "status", "in_progress", record.DoneStatus)
	rig.client.assertNoWrite(t)
}

// A reconcile whose listing shows each recorded issue as its record holds it applies nothing: two
// passes read the listing, and neither reads an event log, writes a record or an outbox row, or
// logs or counts a repair.
func TestAReconcileWithNothingChangedAppliesNothing(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t, 20*time.Millisecond)
	before := map[string]*record.Issue{reconcileRunning: readIssue(t, rig.w.pool, reconcileRunning), reconcileWaiting: readIssue(t, rig.w.pool, reconcileWaiting)}
	rows := outboxRows(t, rig.w.pool)
	stop := rig.refresh(t)
	testwait.Eventually(t, "two passes of the reconcile", func() bool {
		listings, _ := rig.client.reads()
		return listings >= 2
	})
	stop()
	for key, was := range before {
		if now := readIssue(t, rig.w.pool, key); !reflect.DeepEqual(now, was) {
			t.Fatalf("%s after two passes = %+v, want it as it stood, %+v", key, now, was)
		}
	}
	if _, logReads := rig.client.reads(); len(logReads) != 0 {
		t.Fatalf("the passes read the event logs %v, want none", logReads)
	}
	if now := outboxRows(t, rig.w.pool); now != rows {
		t.Fatalf("the passes left %d outbox rows, want the %d before them", now, rows)
	}
	if lines := rig.repairsLogged(t); len(lines) != 0 || rig.w.issueRepairs.Load() != 0 {
		t.Fatalf("the passes logged repairs %v and counted %d, want none", lines, rig.w.issueRepairs.Load())
	}
	rig.client.assertNoWrite(t)
}

// The intake's give-up of a Dispatch event wakes the reconcile at once (wakeIssueReconcile), so a
// move whose event it gave up is applied without waiting out the interval: here an hour.
func TestAGiveUpWakesTheIssueReconcileAtOnce(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t, time.Hour)
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
	stop := rig.refresh(t)
	rig.w.wakeIssueReconcile()
	testwait.Eventually(t, "the woken reconcile's repair of "+reconcileRunning, func() bool { return rig.repaired(t, reconcileRunning, "status") })
	stop()
	rig.assertRepaired(t, reconcileRunning, "status", "in_progress", "backlog")
}

// A person's todo on a running root, whose event the stand-in Dispatch drops, is recorded once by
// the listing, the boot's and the reconcile's alike: the record takes Dispatch's todo and its
// sequence and keeps its running status, phase and slot, so the next passes find it level with the
// listing and read the issue's log no more.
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
		rig := newIssueReconcileRig(t, time.Hour)
		rig.client.move(t, reconcileRunning, "status", todo)
		for range 3 {
			rig.w.reconcileIssues(t.Context(), issueReconcileOnInterval)
		}
		kept(t, viewOf(t, rig.w.pool, reconcileRunning))
		if _, logReads := rig.client.reads(); logReads[reconcileRunning] != 1 {
			t.Fatalf("three passes read %s's log %d times, want once: the first records what the listing shows", reconcileRunning, logReads[reconcileRunning])
		}
		rig.assertRepaired(t, reconcileRunning, "status", "in_progress", "todo")
	})
	t.Run("the boot", func(t *testing.T) {
		rig := newIssueReconcileRig(t, time.Hour)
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

	w.reconcileIssues(t.Context(), issueReconcileOnInterval)

	got := readIssue(t, w.pool, writeChild)
	if got == nil || got.Phase != phase.Done || got.Status != "testing" || got.DispatchStatus != "testing" || got.LastDispatchSeq != 4 {
		t.Fatalf("%s after the reconcile = %+v, want the person's testing applied at 4", writeChild, got)
	}
	if reads := client.logReads[writeChild]; reads != 1 {
		t.Fatalf("the reconcile read %s's log %d times, want once", writeChild, reads)
	}
}

// A session's backlog of a running root, whose event the stand-in Dispatch drops, is set back by
// the reconcile as its delivered event is (workflow's sessionStatusWrite): the root keeps working,
// where a person's backlog would stop it.
func TestALostSessionBacklogIsSetBackAsItsEventIs(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }
	want := eventPath(t, "the delivered backlog", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "backlog", delivered.client.moveBy(t, reconcileRunning, "status", aSession, backlog))
	})
	if want.Phase != phase.Implementing || want.Status != "in_progress" || !want.Slot {
		t.Fatalf("the delivered session's backlog leaves %s at %+v, want it set back, at work in implementing with its slot", reconcileRunning, want)
	}

	rig := newIssueReconcileRig(t, time.Hour)
	rig.client.moveBy(t, reconcileRunning, "status", aSession, backlog)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnInterval)
	if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
		t.Fatalf("%s after the reconcile = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
	}
}

// The reconcile's attempt bound bounds its listing alone: a pass whose reads of the stale issues'
// logs take longer than that bound together still reads each and commits its repair.
func TestASlowLogReadDoesNotStarveTheReconcile(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t, time.Hour)
	bounds := productionAppCalls()
	bounds.attempt = 50 * time.Millisecond
	rig.w.appCalls = &bounds
	rig.client.logDelay = 3 * bounds.attempt
	rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })

	rig.w.reconcileIssues(t.Context(), issueReconcileOnInterval)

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
	rig := newIssueReconcileRig(t, time.Hour)
	event := rig.client.move(t, reconcileRunning, "status", func(summary *dispatch.IssueSummary) { summary.Status = "backlog" })
	rig.client.onLog = func(key string) {
		if key == reconcileRunning {
			rig.deliver(t, "backlog", event)
		}
	}

	rig.w.reconcileIssues(t.Context(), issueReconcileOnInterval)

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
