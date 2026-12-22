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
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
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
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
		Labels: summary.Labels, HandedOver: summary.HandedOver, LastSeq: summary.LastSeq, ResolvedRepo: summary.ResolvedRepo,
		Links: slices.Clone(d.links[key]), LinksKnown: true, AncestorInBacklog: summary.AncestorInBacklog}, nil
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
	externalLinks := []any{}
	for _, link := range d.links[key] {
		externalLinks = append(externalLinks, map[string]any{"url": link.URL, "kind": link.Kind})
	}
	payload := map[string]any{"key": key, "status": summary.Status, "title": summary.Title, "rank": summary.Rank, "labels": labels,
		"resolved_repo": summary.ResolvedRepo, "external_links": externalLinks, "changed": []string{changed}}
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
// stream is its NATS server's JetStream, for a test that leaves a message on the Dispatch
// consumer's subjects that no consumer has read, so the consumer stands behind its target.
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
// Dispatch status and sequence it last took, its label, whether it lingers, whether it holds an
// admission slot, whether a Dispatch backlog parks it (record.Issue.BacklogAt), and how many
// backlog stops (record.BacklogStop) the outbox holds for it.
type reconcileView struct {
	Phase           phase.Phase
	Status          string
	DispatchStatus  string
	LastDispatchSeq int64
	OwnState        record.IssueState
	HandedOver      bool
	Lingers         bool
	Slot            bool
	Parked          bool
	BacklogStops    int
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
			OwnState: issue.OwnState, HandedOver: issue.HandedOver, Lingers: issue.LingerUntil != nil, Parked: issue.BacklogAt != nil}
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			return err
		}
		view.Slot = slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == key })
		return tx.QueryRow(ctx, `select count(*) from outbox where issue = $1 and kind = $2`, key, string(record.OutboxKindBacklogStop)).Scan(&view.BacklogStops)
	})
	return view
}

// runOrSkip runs f as the subtest name of t and answers t.Run's result. A subtest that skipped, as
// a database subtest does with no test database (testpg's skip), left nothing for t to hold, so t
// skips too, naming it, with without saying what t is left without, rather than fail on what
// nothing wrote.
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

// eventPath runs path, which hands a rig's daemon its events down the event path, on a rig of its
// own in a subtest named name, and answers the view of key it leaves there. The subtest is a test
// of its own, so its rig takes a NATS server of its own (testnats gives each test one). Where the
// subtest skipped, the caller skips (runOrSkip).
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

// The refresher sends a lost backlog move to the same effect as a delivered event: the issue keeps
// its step and slot, Dispatch's backlog parks it, and one backlog stop is queued for it.
func TestALostBacklogMoveStopsTheIssueWhenTheIntakeGivesUpItsEvent(t *testing.T) {
	t.Parallel()
	backlog := func(summary *dispatch.IssueSummary) { summary.Status = "backlog" }

	want := eventPath(t, "the delivered backlog", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "backlog", delivered.client.move(t, reconcileRunning, "status", backlog))
	})
	if !want.Slot || want.DispatchStatus != "backlog" || want.Phase != phase.Implementing || !want.Parked || want.BacklogStops != 1 {
		t.Fatalf("the delivered backlog leaves %s at %+v, want its step and slot kept until its one queued backlog stop runs", reconcileRunning, want)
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

func TestALostAncestorBacklogEventStillQueuesTheChildsStop(t *testing.T) {
	t.Parallel()
	rig := newIssueReconcileRig(t)
	queued := func() int {
		t.Helper()
		var pending int
		if err := rig.w.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'backlog_stop'`, reconcileRunning).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		return pending
	}
	if got := queued(); got != 0 {
		t.Fatalf("fixture has %d stops before any Dispatch event", got)
	}
	before := viewOf(t, rig.w.pool, reconcileRunning)
	rig.client.move(t, reconcileRunning, "ancestor_in_backlog", func(summary *dispatch.IssueSummary) {
		backlogged := true
		summary.AncestorInBacklog = &backlogged
	})
	stop := rig.refresh(t)
	rig.w.wakeIssueReconcile(reconcileRunning)
	testwait.Eventually(t, "the child's backlog stop to be queued", func() bool { return queued() == 1 })
	stop()
	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != before.DispatchStatus || got.Phase != before.Phase {
		t.Fatalf("recovered ancestry changes the stop, not the child's status or step: before %+v, after %+v", before, got)
	}
	if listings, rows, _ := rig.client.reads(); listings != 0 || !maps.Equal(rows, map[string]int{reconcileRunning: 1}) {
		t.Fatalf("the child recovery read %d listings and rows %v, want only the child's row", listings, rows)
	}
}

// The ancestor bit of an issue in the workflow is compared at the record's own sequence too: an
// event the engine consumes before it observes the backlog (ownNextChangeWrite,
// rejectStaleHandover) moves the record's sequence without the bit, so a record level with the
// reading by sequence can still lack it, and the reconcile applies such a reading (owesApply). A
// reading older than the record changes nothing of it, a closed issue takes no stop, and a reading
// that names the bit the record holds, or no bit, is level.
func TestIssueStaleComparesTheAncestorBitAtTheRecordsOwnSequence(t *testing.T) {
	t.Parallel()
	inBacklog, notInBacklog := true, false
	running := record.Issue{Key: reconcileRunning, Tree: reconcileRunning, Project: "CAPTURE", Phase: phase.Implementing,
		Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", HandedOver: true, LastDispatchSeq: 7}
	stopped := running
	stopped.AncestorInBacklog = true
	closed := running
	closed.Phase, closed.Status, closed.DispatchStatus = phase.Done, record.DoneStatus, record.DoneStatus
	reading := func(seq int64, ancestor *bool, status string) dispatch.IssueSummary {
		return dispatch.IssueSummary{Key: reconcileRunning, Title: reconcileRunning, Status: status, HandedOver: true, LastSeq: seq,
			AncestorInBacklog: ancestor}
	}
	for _, tc := range []struct {
		name           string
		recorded       record.Issue
		summary        dispatch.IssueSummary
		stale, applies bool
	}{
		{"an ancestor moved to backlog at the record's sequence", running, reading(7, &inBacklog, "in_progress"), true, true},
		{"an ancestor returned at the record's sequence", stopped, reading(7, &notInBacklog, "in_progress"), true, true},
		{"the bit the record holds, at its sequence", stopped, reading(7, &inBacklog, "in_progress"), false, false},
		{"a reading that names no bit, at the record's sequence", running, reading(7, nil, "in_progress"), false, false},
		{"a reading older than the record", running, reading(6, &inBacklog, "in_progress"), false, false},
		{"a closed issue", closed, reading(7, &inBacklog, record.DoneStatus), false, false},
		{"a level reading past the record", running, reading(8, &notInBacklog, "in_progress"), false, true},
	} {
		if got := issueStale(tc.recorded, tc.summary); got != tc.stale {
			t.Errorf("%s: issueStale = %t, want %t", tc.name, got, tc.stale)
		}
		if got := owesApply(tc.recorded, tc.summary); got != tc.applies {
			t.Errorf("%s: owesApply = %t, want %t", tc.name, got, tc.applies)
		}
	}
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
// the gap's wake, which owes every issue, repairs the waiting root with one listing and one read of
// the row of each record that listing has run past, the waiting root's. The boot's own listing
// covers a gap its consumers' open found: after it, nothing is owed.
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
	if listings, rows, _ := rig.client.reads(); listings != 1 || !maps.Equal(rows, map[string]int{reconcileRunning: 1, reconcileWaiting: 1}) {
		t.Fatalf("the passes read %d listings and the rows %v, want one listing, the gap's, %s's row once, the give-up's, and %s's row once, the gap's",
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
// moves prove the person's testing. A gap's pass reads the row of each record its listing has run
// past, so the stand-in answers the child's row as the listing shows it.
func TestALostRoundTripOfAClosedChildReachesTheListingsProof(t *testing.T) {
	t.Parallel()
	w, client, _ := writeBoard(t, noIdentity, uuid.NewString(), "testing", 4,
		[]json.RawMessage{writeEvent(3, "person", "in_progress", ""), writeEvent(4, "person", "testing", "")}, nil)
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

// A session's icebox of a running root, whose event the daemon lost, is set back by the reconcile
// as its delivered event is (workflow's sessionStatusWrite): the root keeps working, where a
// person's icebox would take it out of the workflow, and the set-back's own status write is queued
// through the outbox, as the delivered event queues it. The reconcile itself calls no write of the
// Dispatch client. (Dispatch refuses a session's backlog, and the daemon takes every backlog it
// shows as a stop: R36 of dispatch://INFRA-3570/spec.)
func TestALostSessionIceboxIsSetBackAsItsEventIs(t *testing.T) {
	t.Parallel()
	icebox := func(summary *dispatch.IssueSummary) { summary.Status = "icebox" }
	want := eventPath(t, "the delivered icebox", reconcileRunning, func(t *testing.T, delivered *issueReconcileRig) {
		delivered.deliver(t, "icebox", delivered.client.moveBy(t, reconcileRunning, "status", aSession, icebox))
	})
	if want.Phase != phase.Implementing || want.Status != "in_progress" || !want.Slot {
		t.Fatalf("the delivered session's icebox leaves %s at %+v, want it set back, at work in implementing with its slot", reconcileRunning, want)
	}

	rig := newIssueReconcileRig(t)
	rig.client.moveBy(t, reconcileRunning, "status", aSession, icebox)
	rig.w.reconcileIssues(t.Context(), issueReconcileOnGiveUp, []string{reconcileRunning})
	if got := viewOf(t, rig.w.pool, reconcileRunning); got != want {
		t.Fatalf("%s after the reconcile = %+v, want it as the delivered event leaves it, %+v", reconcileRunning, got, want)
	}
	if got, want := reassertRows(t, rig.w.pool, reconcileRunning), record.ReassertStatusWrite("in_progress", "icebox", 2); len(got) != 1 || got[0] != want {
		t.Fatalf("the re-assert rows of %s after the reconcile = %+v, want the set-back's one write of in_progress back over the icebox at 2, %+v",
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

	if got := viewOf(t, rig.w.pool, reconcileRunning); got.DispatchStatus != "backlog" || !got.Parked || got.BacklogStops != 1 {
		t.Fatalf("%s after a pass whose log read outlasted the attempt bound = %+v, want Dispatch's backlog applied: the root stopped, its one backlog stop queued", reconcileRunning, got)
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

// An issue behind its reading that the listing leaves out of admission's decision — its own event
// log read answered with a 5xx (listedWriteLeftOut) — is owed again: no fact of it reached
// admission, the given-up event is never delivered a second time, and no later read is due of its
// own. A stale issue's pass says so at Info and logs the 5xx at Error; a level issue's (a lost
// rename) logs the 5xx at Warn, since it moves nothing and the reconcile reads it again on its own
// backoff. Neither counts a repair, and the read it owes applies the row once Dispatch answers.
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
			applied: func(got reconcileView, _ *record.Issue) bool {
				return got.DispatchStatus == "backlog" && got.Parked && got.BacklogStops == 1
			}},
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
