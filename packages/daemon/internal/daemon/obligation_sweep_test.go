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

const obligationOutboxSweep = time.Second

const obligationSweepWait = time.Minute + obligationOutboxSweep

var shortDeliverLimits = func() coredaemon.Limits {
	limits := coredaemon.DefaultLimits()
	limits.WorkDeliver = 20_000
	return limits
}()

const bootOnlySweepPeriod = 24 * time.Hour

var runnerAllowance = time.Duration(coredaemon.DefaultLimits().Runner) * time.Millisecond

type obligationSweepRig struct {
	*stepRecordsRig
	clock *hourClock
}

type obligationWorkPoint struct {
	ref record.ObligationRef
	due time.Time
}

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

func implementerStartOf(row record.OutboxRow, issue string) bool {
	if row.Issue != issue || row.Kind != record.OutboxKindSupervise {
		return false
	}
	decoded, err := record.DecodeOutboxPayload(row)
	request, ok := decoded.(record.SuperviseRequest)
	return err == nil && ok && request.Role == claim.RoleImplementer
}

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

func (r *obligationSweepRig) ownerNotices() []record.Notice {
	r.t.Helper()
	return writtenNotices(r.t, r.st.Pool(), r.key, record.CoreObligationOwnerNotice)
}

func (r *obligationSweepRig) requireOwnerTold(point obligationWorkPoint, notices []record.Notice) {
	r.t.Helper()
	architect := r.token(claim.RoleArchitect)
	if len(notices) != 1 || notices[0].Claim != architect || notices[0].Obligation == nil || *notices[0].Obligation != point.ref {
		r.t.Fatalf("owner notices = %+v, want one to %s naming %+v", notices, architect, point.ref)
	}
}

func (r *obligationSweepRig) queuedWorkPoints() int {
	r.t.Helper()
	var n int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'point' = 'work'`,
		r.key, string(record.OutboxKindCorePoint)).Scan(&n); err != nil {
		r.t.Fatalf("count the queued work points of %s: %v", r.key, err)
	}
	return n
}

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
	if !testwait.Holds(time.Until(point.due.Add(runnerAllowance)), 50*time.Millisecond, func() bool { return len(r.ownerNotices()) > 0 }) {
		t.Fatalf("no owner notice for %+v by %s, the runner's allowance of %s past its work point (%s): the running daemon delivers no point when it comes due",
			point.ref, point.due.Add(runnerAllowance), runnerAllowance, point.due)
	}
	r.requireOwnerTold(point, r.ownerNotices())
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
