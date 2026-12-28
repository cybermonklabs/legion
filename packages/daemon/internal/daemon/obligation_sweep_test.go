package daemon

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const obligationOutboxSweep = time.Second

const obligationSweepWait = time.Minute + obligationOutboxSweep

const bootOnlySweepPeriod = 24 * time.Hour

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

func TestAWorkPointDueAcrossARestartTellsTheOwnerWithinRAfterTheOutboxsFirstSweep(t *testing.T) {
	t.Parallel()
	r := newObligationSweepRig(t, bootOnlySweepPeriod, &hourClock{}, func(o *overrides) { o.outboxSweep = time.Hour })
	point := implementerWorkPoint(r.stepRecordsRig)
	if before := r.bootFacts(); len(before) != 1 {
		t.Fatalf("boot facts recorded before the restart = %v, want the first boot's: the case's own premise", before)
	}
	r.d.stop()
	if notices := r.ownerNotices(); len(notices) != 0 {
		t.Fatalf("owner notices before the work point of %+v (%s) = %+v, want none: the case's own premise", point.ref, point.due, notices)
	}
	r.passTo(point.due.Add(time.Second))
	r.reboot()

	testwait.Eventually(t, "the restarted daemon's first outbox sweep to tell the owner", func() bool { return len(r.ownerNotices()) > 0 })
	r.requireOwnerTold(point, r.ownerNotices())
}

func TestADueWorkPointTellsTheOwnerWithinTheRunnersAllowance(t *testing.T) {
	t.Parallel()
	clock := &heldClock{}
	r := newObligationSweepRig(t, bootOnlySweepPeriod, clock, func(o *overrides) { o.outboxSweep = time.Hour })
	point := implementerWorkPoint(r.stepRecordsRig)
	testwait.Eventually(t, "the point's lane to arm its timer on the daemon's clock for the work point", func() bool { return clock.liveAt(corePointLaneTimer, point.due) == 1 })
	clock.advance(0)
	ahead := point.due.Add(-time.Second).Sub(clock.Now())
	if ahead <= 0 {
		t.Fatalf("the walk passed a second before the work point of %+v (%s) before the case could hold the clock short of it: the case's own premise", point.ref, point.due)
	}
	clock.advance(ahead)
	if notices := r.ownerNotices(); len(notices) != 0 {
		t.Fatalf("owner notices a second before the work point of %+v (%s) = %+v, want none", point.ref, point.due, notices)
	}
	clock.advance(time.Second)
	if fired := clock.fireKind(corePointLaneTimer); fired != 1 {
		t.Fatalf("the daemon's clock fired %d timers armed for the work point of %+v (%s), want the point's lane's one", fired, point.ref, point.due)
	}
	testwait.Eventually(t, "the point's lane to tell the owner once its timer fired", func() bool { return len(r.ownerNotices()) > 0 })
	r.requireOwnerTold(point, r.ownerNotices())
}

func (c *heldClock) liveAt(kind supervise.TimerKind, at time.Time) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	live := 0
	for _, timer := range c.timers {
		if !timer.done && timer.kind == kind && timer.moment.Equal(at) {
			live++
		}
	}
	return live
}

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
