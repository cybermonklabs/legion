package daemon

import (
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coredaemon "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The tests of this file hold the whole daemon to the points of the obligations the composed step
// opens (each a core_point row of the outbox, record.CorePoint): once an obligation's work point is
// due on the daemon's clock, the daemon's outbox runs its row, while it runs and at its next boot,
// and the obligation's owner is told (record.CoreObligationOwnerNotice). The obligation is the step
// obligation the planner's completion opens for the implementer's owed task, through the daemon's
// own completion route and its runner (openWorkflow). The implementer's starts, the rows that tell
// the core the task reached its claim (the outbox's owedDelivered), are held (overrides.holdOutbox),
// so the obligation stays open as it does when a start cannot deliver. The daemon's clock is an
// hourClock, which the test moves past the work point, or the real clock where the case measures
// how soon after its due time a point is delivered; the points are due on the runner's time, which
// is that clock, and the outbox's core-point lane reads the same clock (workflowRuntime.newOutbox).

// obligationOutboxSweep is how often the daemon of a case that moves its clock past a work point
// sweeps its outbox lanes (overrides.outboxSweep, outboxLease in production): the point's lane
// timer waits on the wall clock, so the row runs at the next sweep, which wakes the lane of every
// row the outbox holds.
const obligationOutboxSweep = time.Second

// obligationSweepWait is how long a running daemon has to deliver a work point once a moved clock
// is past it: the outbox's sweep interval (obligationOutboxSweep), which wakes the point's lane
// where the clock jumped past the lane's timer, and a minute for that sweep's transactions on a
// loaded machine.
const obligationSweepWait = time.Minute + obligationOutboxSweep

// shortDeliverLimits are the composed step's default limits with the deliver work limit cut from
// two minutes to twenty seconds (overrides.coreLimits), so the work point the planner's completion
// puts on the implementer's owed task comes due inside a case that waits for it on the real clock.
// Every other limit is the default, the runner's allowance (runnerAllowance) among them.
var shortDeliverLimits = func() coredaemon.Limits {
	limits := coredaemon.DefaultLimits()
	limits.WorkDeliver = 20_000
	return limits
}()

// bootOnlySweepPeriod is the entry sweep's period (overrides.entrySweep) in the cases that measure
// against the runner's allowance: far past the test's own run, so no fact that tick applies can
// stand in for the point's delivery.
const bootOnlySweepPeriod = 24 * time.Hour

// runnerAllowance is the runner's allowance r (the composed step's Limits.Runner, which the
// production runner steps under): each point is delivered within r of its due time.
var runnerAllowance = time.Duration(coredaemon.DefaultLimits().Runner) * time.Millisecond

// obligationSweepRig is the walk of stepRecordsRig up to the planner's completion, with the
// implementer's starts held and every outbox row the database writes recorded (recordOutboxWrites),
// so a notice the outbox has run and deleted is still read. clock is the daemon's clock where the
// test moves it, and nil where the daemon runs on the real clock.
type obligationSweepRig struct {
	*stepRecordsRig
	clock *hourClock
}

// obligationWorkPoint is the work point of one obligation, as its core_point row carries it.
type obligationWorkPoint struct {
	ref record.ObligationRef
	due time.Time
}

// newObligationSweepRig walks the rig's issue to the planner's completion on a daemon whose clock is
// clock and whose entry sweep runs every entrySweep, the production period where entrySweep is 0;
// tune, where set, changes each boot's overrides further.
func newObligationSweepRig(t *testing.T, entrySweep time.Duration, clock supervise.Clock, tune func(*overrides)) *obligationSweepRig {
	t.Helper()
	r := newStepRecordsRigSeeded(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1,
		func(r *stepRecordsRig, created createdIssue, spec string) bool {
			key := r.key
			r.clock = clock
			r.tune = func(o *overrides) {
				o.holdOutbox = func(row record.OutboxRow) bool { return implementerStartOf(row, key) }
				o.entrySweep = entrySweep
				if tune != nil {
					tune(o)
				}
			}
			r.seed(created.Rank, created.LastSeq, spec)
			return true
		})
	recordOutboxWrites(t, r.st.Pool())
	r.plan()
	hours, _ := clock.(*hourClock)
	rig := &obligationSweepRig{stepRecordsRig: r, clock: hours}
	testwait.Eventually(t, "the first boot to apply its boot fact", func() bool { return len(rig.bootFacts()) == 1 })
	return rig
}

// bootFacts is the event id of each boot fact of the rig's project the daemon has recorded.
func (r *obligationSweepRig) bootFacts() []string {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), `select event_id from processed_events where source = 'daemon' and event_id like $1`,
		"boot:"+r.cfg.Project+":%")
	if err != nil {
		r.t.Fatalf("read the boot facts of %s: %v", r.cfg.Project, err)
	}
	facts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		r.t.Fatalf("read the boot facts of %s: %v", r.cfg.Project, err)
	}
	return facts
}

// implementerStartOf says whether row is a supervise row of issue for its implementer: each start
// that could give the implementer the task the planner's completion owed it.
func implementerStartOf(row record.OutboxRow, issue string) bool {
	if row.Issue != issue || row.Kind != record.OutboxKindSupervise {
		return false
	}
	decoded, err := record.DecodeOutboxPayload(row)
	request, ok := decoded.(record.SuperviseRequest)
	return err == nil && ok && request.Role == claim.RoleImplementer
}

// workPointsOf is every work point the composed step queued on issue, as the core_point rows the
// database recorded carry them (recordOutboxWrites), whatever became of each row since, in the
// order they were queued.
func workPointsOf(r *stepRecordsRig, issue string) []obligationWorkPoint {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), `select payload from outbox_written
		where issue = $1 and kind = $2 and payload->>'core' = $3 and payload->>'point' = 'work' order by id`,
		issue, string(record.OutboxKindCorePoint), workflowcore.Name)
	if err != nil {
		r.t.Fatalf("read the work points of %s: %v", issue, err)
	}
	payloads, err := pgx.CollectRows(rows, pgx.RowTo[[]byte])
	if err != nil {
		r.t.Fatalf("read the work points of %s: %v", issue, err)
	}
	var points []obligationWorkPoint
	for _, payload := range payloads {
		var point record.CorePoint
		if err := json.Unmarshal(payload, &point); err != nil {
			r.t.Fatalf("decode a work point of %s: %v", issue, err)
		}
		points = append(points, obligationWorkPoint{ref: point.Obligation, due: time.UnixMilli(point.Due)})
	}
	return points
}

// implementerWorkPoint is the one work point the planner's completion scheduled on the walk's issue:
// the implementer's owed task's step obligation, owned by the issue's architect.
func implementerWorkPoint(r *stepRecordsRig) obligationWorkPoint {
	r.t.Helper()
	points := workPointsOf(r, r.key)
	if len(points) != 1 || points[0].ref.Kind != "step" || !strings.HasPrefix(points[0].ref.Subject, r.key+"/") ||
		!strings.Contains(points[0].ref.Subject, "/implementer/") {
		r.t.Fatalf("the work points of %s after the planner's completion = %+v, want the one step obligation of the implementer's owed task: the case's own premise",
			r.key, points)
	}
	return points[0]
}

// passTo moves the daemon's clock to at, which is later than the clock reads now.
func (r *obligationSweepRig) passTo(at time.Time) {
	r.t.Helper()
	if r.clock == nil {
		r.t.Fatalf("the daemon runs on the real clock, which the test does not move: the case's own premise")
	}
	ahead := at.Sub(r.clock.Now())
	if ahead <= 0 {
		r.t.Fatalf("the clock reads %s, already at or past %s: the case's own premise", r.clock.Now(), at)
	}
	r.clock.pass(ahead)
}

// ownerNotices is every owner notice written for the issue, oldest first.
func (r *obligationSweepRig) ownerNotices() []record.Notice {
	r.t.Helper()
	return writtenNotices(r.t, r.st.Pool(), r.key, record.CoreObligationOwnerNotice)
}

// requireOwnerTold fails the test unless the notices written are one owner notice, to the issue's
// architect, naming the obligation of point.
func (r *obligationSweepRig) requireOwnerTold(point obligationWorkPoint, notices []record.Notice) {
	r.t.Helper()
	architect := r.token(claim.RoleArchitect)
	if len(notices) != 1 || notices[0].Claim != architect || notices[0].Obligation == nil || *notices[0].Obligation != point.ref {
		r.t.Fatalf("owner notices = %+v, want one to %s naming %+v", notices, architect, point.ref)
	}
}

// queuedWorkPoints is how many core_point rows of the issue's work points the outbox still holds.
func (r *obligationSweepRig) queuedWorkPoints() int {
	r.t.Helper()
	var n int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'point' = 'work'`,
		r.key, string(record.OutboxKindCorePoint)).Scan(&n); err != nil {
		r.t.Fatalf("count the queued work points of %s: %v", r.key, err)
	}
	return n
}

// pointLane runs the core-point lane of r's issue once, as the daemon's outbox runs it
// (outbox.drain over record.LaneCorePoint's kinds), through an outbox built as openWorkflow builds
// the daemon's own (workflowRuntime.newOutbox) on a runtime whose one clock reads now: the
// engine's, the workflow core runner's and the outbox's core-point lane's.
func pointLane(r *stepRecordsRig, now func() time.Time) {
	r.t.Helper()
	w := &workflowRuntime{pool: r.st.Pool(), records: r.records, dispatchProject: r.cfg.Project,
		stateDir: r.t.TempDir(), log: quietLogger(), now: now}
	w.engine = workflow.New(r.records, workflow.Config{Project: r.cfg.Project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: now}, quietLogger(), w.workflowCore)
	out := w.newOutbox(nil, nil, nil, nil, false)
	if drained, _ := out.drain(r.t.Context(), r.key, record.LaneKinds(record.LaneCorePoint)); !drained {
		r.t.Fatalf("the core-point lane of %s did not drain", r.key)
	}
}

// A running daemon delivers an obligation's work point once its clock is past it, with no fact,
// completion or restart to prompt it: the owner the obligation names is told the obligation is
// still open. The daemon's outbox runs the point's row on the daemon's own clock, at the outbox's
// next sweep (obligationOutboxSweep).
func TestADueWorkPointTellsTheOwnerInARunningDaemon(t *testing.T) {
	t.Parallel()
	r := newObligationSweepRig(t, 0, &hourClock{}, func(o *overrides) { o.outboxSweep = obligationOutboxSweep })
	point := implementerWorkPoint(r.stepRecordsRig)
	r.passTo(point.due.Add(time.Second))

	if !testwait.Holds(obligationSweepWait, 100*time.Millisecond, func() bool { return len(r.ownerNotices()) > 0 }) {
		t.Fatalf("no owner notice for %+v within %s of the daemon's clock passing its work point (%s): the running daemon's outbox runs no due point on the daemon's clock",
			point.ref, obligationSweepWait, point.due)
	}
	r.requireOwnerTold(point, r.ownerNotices())
}

// A work point that comes due while the daemon is stopped is delivered within the runner's
// allowance (runnerAllowance) of the restarted daemon's start, measured from the outbox's first
// sweep: that sweep wakes the lane of
// every row the outbox holds, the point's among them, and the lane runs the row now due. The moment
// of the first sweep is the first lane the restarted outbox runs (overrides.outboxLaneCount, which
// the lanes' permits call as each lane starts), and the entry sweep's tick waits a day
// (bootOnlySweepPeriod), so no fact of that tick stands in for the delivery.
func TestAWorkPointDueAcrossARestartTellsTheOwnerWithinRAfterTheOutboxsFirstSweep(t *testing.T) {
	t.Parallel()
	var armed atomic.Bool
	var firstSweep atomic.Pointer[time.Time]
	r := newObligationSweepRig(t, bootOnlySweepPeriod, &hourClock{}, func(o *overrides) {
		o.outboxLaneCount = func(int) {
			if armed.Load() {
				now := time.Now()
				firstSweep.CompareAndSwap(nil, &now)
			}
		}
	})
	point := implementerWorkPoint(r.stepRecordsRig)
	if before := r.bootFacts(); len(before) != 1 {
		t.Fatalf("boot facts recorded before the restart = %v, want the first boot's: the case's own premise", before)
	}
	r.d.stop()
	if notices := r.ownerNotices(); len(notices) != 0 {
		t.Fatalf("owner notices before the work point of %+v (%s) = %+v, want none: the case's own premise", point.ref, point.due, notices)
	}
	r.passTo(point.due.Add(time.Second))
	armed.Store(true)
	r.reboot()

	told := testwait.Until(t, "the restarted daemon to tell the owner", func() (time.Time, bool) {
		return time.Now(), len(r.ownerNotices()) > 0
	})
	swept := firstSweep.Load()
	if swept == nil {
		t.Fatalf("the restarted daemon told the owner of %+v with no lane of its outbox run: the case's own premise", point.ref)
	}
	if after := told.Sub(*swept); after > runnerAllowance {
		t.Fatalf("the restarted daemon told the owner of %+v, due since before it started (%s), %s after its outbox's first sweep; want within the runner's allowance of %s",
			point.ref, point.due, after, runnerAllowance)
	}
	r.requireOwnerTold(point, r.ownerNotices())
}

// A running daemon delivers a work point within the runner's allowance (runnerAllowance) of its due
// time, on the real clock: the planner's completion puts the work point of the implementer's owed
// task twenty seconds on (shortDeliverLimits; two minutes in production), and the owner is told
// after that point and no later than r after it. The entry sweep's tick waits a day
// (bootOnlySweepPeriod) and the outbox's sweep an hour, so neither can stand in for the point's
// lane timer, armed for the row's own due time.
func TestADueWorkPointTellsTheOwnerWithinTheRunnersAllowance(t *testing.T) {
	t.Parallel()
	r := newObligationSweepRig(t, bootOnlySweepPeriod, supervise.RealClock{}, func(o *overrides) {
		o.coreLimits = shortDeliverLimits
		o.outboxSweep = time.Hour
	})
	point := implementerWorkPoint(r.stepRecordsRig)
	ahead := time.Until(point.due) - time.Second
	if ahead <= 0 {
		t.Fatalf("the walk passed a second before the work point of %+v (%s) before the case could watch it come due: the case's own premise", point.ref, point.due)
	}
	time.Sleep(ahead)
	if notices := r.ownerNotices(); len(notices) != 0 {
		t.Fatalf("owner notices a second before the work point of %+v (%s) = %+v, want none", point.ref, point.due, notices)
	}
	var written time.Time
	testwait.Holds(time.Until(point.due.Add(runnerAllowance)), 50*time.Millisecond, func() bool {
		written = r.firstOwnerNoticeWrite()
		return !written.IsZero()
	})
	if !workPointNoticeOnTime(point.due, written) {
		t.Fatalf("owner notice for %+v (due %s) written at %s; want it by %s",
			point.ref, point.due, written, point.due.Add(runnerAllowance))
	}
	r.requireOwnerTold(point, r.ownerNotices())
}

func workPointNoticeOnTime(due, observed time.Time) bool {
	return !observed.IsZero() && !observed.Before(due) && !observed.After(due.Add(runnerAllowance))
}

func (r *obligationSweepRig) firstOwnerNoticeWrite() time.Time {
	r.t.Helper()
	var written *time.Time
	if err := r.st.Pool().QueryRow(r.t.Context(), `select min(written_at) from outbox_written
		where issue = $1 and kind = $2 and payload->>'kind' = $3`,
		r.key, string(record.OutboxKindNotice), string(record.CoreObligationOwnerNotice)).Scan(&written); err != nil {
		r.t.Fatalf("read the first owner notice write: %v", err)
	}
	if written == nil {
		return time.Time{}
	}
	return *written
}

func TestADueWorkPointAfterTheRunnersAllowanceFailsTheTimingCheck(t *testing.T) {
	t.Parallel()
	var released atomic.Bool
	r := newObligationSweepRig(t, bootOnlySweepPeriod, supervise.RealClock{}, func(o *overrides) {
		o.coreLimits = shortDeliverLimits
		o.outboxSweep = time.Hour
		holdStart := o.holdOutbox
		o.holdOutbox = func(row record.OutboxRow) bool {
			return holdStart(row) || row.Kind == record.OutboxKindCorePoint && !released.Load()
		}
	})
	point := implementerWorkPoint(r.stepRecordsRig)
	time.Sleep(time.Until(point.due.Add(runnerAllowance)) + time.Millisecond)
	if written := r.firstOwnerNoticeWrite(); !written.IsZero() {
		t.Fatalf("the held point already wrote a notice at %s", written)
	}
	released.Store(true)
	written := testwait.Until(t, "the live lane to write the released late notice", func() (time.Time, bool) {
		at := r.firstOwnerNoticeWrite()
		return at, !at.IsZero()
	})
	r.requireOwnerTold(point, r.ownerNotices())
	if !written.After(point.due.Add(runnerAllowance)) {
		t.Fatalf("control did not write a notice after the allowance: %s", written)
	}
	if workPointNoticeOnTime(point.due, written) {
		t.Fatalf("the timing check accepted the late notice written at %s", written)
	}
	cutoff := point.due.Add(runnerAllowance)
	if !workPointNoticeOnTime(point.due, cutoff) || workPointNoticeOnTime(point.due, cutoff.Add(time.Nanosecond)) {
		t.Fatal("the timing check must accept the exact cutoff and reject a notice one nanosecond later")
	}
}

// The control of the tests above, on the same walk: the core-point lane of the issue, run as the
// daemon's outbox runs it on the daemon's clock (pointLane), leaves the work point's row queued and
// tells no one while the clock is short of the work point, and writes the owner notice they wait
// for once the clock is past it. So the notice they read is the one the point's row writes, and the
// work point is the moment it comes due.
func TestThePointLaneTellsTheOwnerAtTheWorkPointAndNotBefore(t *testing.T) {
	t.Parallel()
	r := newObligationSweepRig(t, 0, &hourClock{}, nil)
	point := implementerWorkPoint(r.stepRecordsRig)

	r.passTo(point.due.Add(-30 * time.Second))
	pointLane(r.stepRecordsRig, r.clock.Now)
	if queued := r.queuedWorkPoints(); queued != 1 {
		t.Fatalf("queued work points after the lane ran half a minute short of the work point = %d, want its one row", queued)
	}
	if notices := r.ownerNotices(); len(notices) != 0 {
		t.Fatalf("owner notices with the clock short of the work point = %+v, want none", notices)
	}

	r.passTo(point.due.Add(time.Second))
	pointLane(r.stepRecordsRig, r.clock.Now)
	notices := r.ownerNotices()
	if len(notices) == 0 {
		t.Fatalf("the lane past the work point wrote no owner notice for %+v", point.ref)
	}
	r.requireOwnerTold(point, notices)
}
