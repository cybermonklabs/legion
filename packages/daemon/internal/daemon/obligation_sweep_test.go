package daemon

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The tests of this file hold the whole daemon to the points of the obligations the composed step
// opens (core_obligation_points): once an obligation's work point is due on the daemon's clock,
// the daemon delivers it, while it runs and at its next boot, and the obligation's owner is told
// (record.CoreObligationOwnerNotice). The obligation is the step obligation the planner's
// completion opens for the implementer's owed task, through the daemon's own completion route and
// its runner (openWorkflow). The implementer's starts, the rows that tell the core the task reached
// its claim (the outbox's owedDelivered), are held (overrides.holdOutbox), so the obligation stays
// open as it does when a start cannot deliver. The daemon's clock is an hourClock, which the test
// moves past the work point; the points are due on the runner's time, which is that clock.

// obligationSweepWait is how long a running daemon has to deliver a work point once the clock is
// past it: a minute, the longest period the daemon may sweep the points at, and half a minute for
// that sweep's transactions on a loaded machine.
const obligationSweepWait = time.Minute + 30*time.Second

// bootOnlySweepPeriod is the entry sweep's period (overrides.entrySweep) in the boots of the
// restart's case: far past the test's own run, so no sweep the daemon makes on that tick can write
// the owner notice the case reads, and only the boot's sweep can.
const bootOnlySweepPeriod = 24 * time.Hour

// obligationSweepRig is the walk of stepRecordsRig up to the planner's completion, on a clock the
// test moves, with the implementer's starts held and every outbox row the database writes recorded
// (recordOutboxWrites), so a notice the outbox has run and deleted is still read.
type obligationSweepRig struct {
	*stepRecordsRig
	clock *hourClock
}

// obligationWorkPoint is the work point of one obligation, as core_obligation_points holds it.
type obligationWorkPoint struct {
	ref record.ObligationRef
	due time.Time
}

// newObligationSweepRig walks the rig's issue to the planner's completion on a daemon whose entry
// sweep runs every entrySweep, the production period where entrySweep is 0.
func newObligationSweepRig(t *testing.T, entrySweep time.Duration) *obligationSweepRig {
	t.Helper()
	clock := &hourClock{}
	r := newStepRecordsRigSeeded(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1,
		func(r *stepRecordsRig, created createdIssue, spec string) bool {
			key := r.key
			r.clock = clock
			r.tune = func(o *overrides) {
				o.holdOutbox = func(row record.OutboxRow) bool { return implementerStartOf(row, key) }
				o.entrySweep = entrySweep
			}
			r.seed(created.Rank, created.LastSeq, spec)
			return true
		})
	recordOutboxWrites(t, r.st.Pool())
	r.plan()
	rig := &obligationSweepRig{stepRecordsRig: r, clock: clock}
	// The boot fact applies beside the serving API, so a boot that sweeps could otherwise sweep
	// after the test moves the clock and stand in for the sweep a running daemon makes.
	testwait.Eventually(t, "the first boot to apply its boot fact", func() bool { return rig.bootsApplied() == 1 })
	return rig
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

// workPointsOf is every work point the composed step scheduled on issue, as core_obligation_points
// holds them, in the order they were made.
func workPointsOf(r *stepRecordsRig, issue string) []obligationWorkPoint {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), `select kind, subject, episode, due from core_obligation_points
		where core = $1 and issue = $2 and point = 'work' order by id`, workflowcore.Name, issue)
	if err != nil {
		r.t.Fatalf("read the work points of %s: %v", issue, err)
	}
	defer rows.Close()
	var points []obligationWorkPoint
	for rows.Next() {
		var point obligationWorkPoint
		var due int64
		if err := rows.Scan(&point.ref.Kind, &point.ref.Subject, &point.ref.Episode, &due); err != nil {
			r.t.Fatalf("scan a work point of %s: %v", issue, err)
		}
		point.due = time.UnixMilli(due)
		points = append(points, point)
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the work points of %s: %v", issue, err)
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

// coreSweep runs the workflow core's Sweep on r's database at the time now reads, through a runner
// built as openWorkflow builds the daemon's own, and answers how many points and deadlines it
// delivered.
func coreSweep(r *stepRecordsRig, now func() time.Time) int {
	r.t.Helper()
	engine := workflow.New(r.records, workflow.Config{Project: r.cfg.Project, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps(), Clock: now}, quietLogger())
	runner := workflowcore.Runner(r.st.Pool(), workflowcore.New(r.records, engine)).WithClock(engine)
	delivered, err := runner.Sweep(r.t.Context())
	if err != nil {
		r.t.Fatalf("the workflow core's Sweep = %d, %v; want no error", delivered, err)
	}
	return delivered
}

// bootsApplied is how many boot facts of the rig's project the daemon has applied
// (workflowRuntime.booted, under its bootFact).
func (r *obligationSweepRig) bootsApplied() int {
	r.t.Helper()
	var applied int
	if err := r.st.Pool().QueryRow(r.t.Context(), `select count(*) from processed_events where source = 'daemon' and event_id like $1`,
		"boot:"+r.cfg.Project+":%").Scan(&applied); err != nil {
		r.t.Fatalf("count the boot facts of %s: %v", r.cfg.Project, err)
	}
	return applied
}

// A running daemon delivers an obligation's work point once its clock is past it, with no fact,
// completion or restart to prompt it: the owner the obligation names is told the obligation is
// still open. The daemon sweeps the points itself, at most a minute apart.
func TestADueWorkPointTellsTheOwnerInARunningDaemon(t *testing.T) {
	t.Parallel()
	r := newObligationSweepRig(t, 0)
	point := implementerWorkPoint(r.stepRecordsRig)
	r.passTo(point.due.Add(time.Second))

	if !testwait.Holds(obligationSweepWait, 100*time.Millisecond, func() bool { return len(r.ownerNotices()) > 0 }) {
		t.Fatalf("no owner notice for %+v within %s of the daemon's clock passing its work point (%s): the running daemon delivers no due obligation point, since nothing in it runs the workflow core's Sweep",
			point.ref, obligationSweepWait, point.due)
	}
	r.requireOwnerTold(point, r.ownerNotices())
}

// A work point that comes due while the daemon is stopped is delivered by the next daemon's boot,
// before the boot's fact applies: the boot sweeps right after it restarts the workflow core, so by
// the time its fact is recorded the owner has been told. The entry sweep's tick waits a day
// (bootOnlySweepPeriod), so the notice is the boot's own.
func TestAWorkPointDueAcrossARestartTellsTheOwnerAtBoot(t *testing.T) {
	t.Parallel()
	r := newObligationSweepRig(t, bootOnlySweepPeriod)
	point := implementerWorkPoint(r.stepRecordsRig)
	if booted := r.bootsApplied(); booted != 1 {
		t.Fatalf("boot facts applied before the restart = %d, want the first boot's: the case's own premise", booted)
	}
	r.d.stop()
	r.passTo(point.due.Add(time.Second))
	r.reboot()

	testwait.Eventually(t, "the second boot to apply its boot fact", func() bool { return r.bootsApplied() == 2 })
	if notices := r.ownerNotices(); len(notices) == 0 {
		t.Fatalf("the restarted daemon applied its boot fact with the work point of %+v due since before it started (%s), and no owner notice was written: its boot delivers no due obligation point, since nothing at boot runs the workflow core's Sweep",
			point.ref, point.due)
	}
	r.requireOwnerTold(point, r.ownerNotices())
}

// The controls of the two tests above, on the same walk: the workflow core's own Sweep, run as the
// daemon's wiring would run it, delivers nothing while the clock is short of the work point, and
// writes the owner notice they wait for once the clock is past it. So the notice they read is the
// one a sweep writes, and the work point is the moment it comes due.
func TestTheCoresSweepTellsTheOwnerAtTheWorkPointAndNotBefore(t *testing.T) {
	t.Parallel()
	r := newObligationSweepRig(t, 0)
	point := implementerWorkPoint(r.stepRecordsRig)

	r.passTo(point.due.Add(-30 * time.Second))
	if delivered := coreSweep(r.stepRecordsRig, r.clock.Now); delivered != 0 {
		t.Fatalf("Sweep with the clock half a minute short of the work point delivered %d, want 0", delivered)
	}
	if notices := r.ownerNotices(); len(notices) != 0 {
		t.Fatalf("owner notices with the clock short of the work point = %+v, want none", notices)
	}

	r.passTo(point.due.Add(time.Second))
	delivered := coreSweep(r.stepRecordsRig, r.clock.Now)
	notices := r.ownerNotices()
	if len(notices) == 0 {
		t.Fatalf("Sweep past the work point delivered %d and wrote no owner notice for %+v", delivered, point.ref)
	}
	r.requireOwnerTold(point, notices)
}

// stopSweepAhead is how far past a stop the case of the stop's notice sweeps: a day, past every
// point an obligation opened at the stop could have under the composed step's limits
// (core/daemon DefaultLimits), the stop notice's work point among them, 15 minutes after it.
const stopSweepAhead = 24 * time.Hour

// stopNoticeRig is the whole daemon over a deployment whose settings define checker
// (deploymentRolesRig), with every outbox row the database writes recorded, and two issues. The
// first, stopped, is given the plan `checker implementer`: its checker's failing report at step 1
// has no earlier step of the type implementation to return the work to, so the composed step stops
// task a, and the stop's notice goes to the issue's architect. The second, owing, walks the default
// steps to the planner's completion, which owes the implementer its task; its implementer's starts
// are held, so that step obligation stays open past its work point.
type stopNoticeRig struct {
	*deploymentRolesRig
	stopped, owing string
}

func newStopNoticeRig(t *testing.T) *stopNoticeRig {
	t.Helper()
	r := newDeploymentRolesRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), deploymentRoles(t),
		[]string{"Widget audit halts early", "Gadget plan owes work"})
	recordOutboxWrites(t, r.st.Pool())
	stopped, owing := r.issues[0].key, r.issues[1].key
	// newDeploymentRolesRig boots the daemon itself, so the daemon boots again to take the hold.
	r.tune = func(o *overrides) {
		o.holdOutbox = func(row record.OutboxRow) bool { return implementerStartOf(row, owing) }
	}
	r.restart()
	return &stopNoticeRig{deploymentRolesRig: r, stopped: stopped, owing: owing}
}

// owe walks owing to the planner's completion, and answers the work point of the implementer's owed
// task.
func (r *stopNoticeRig) owe() obligationWorkPoint {
	r.t.Helper()
	r.on(r.owing)
	if first := r.openGate(); first != phase.Planning {
		r.t.Fatalf("%s, given no plan, opened its gate at %s, want planning: the case's own premise", r.key, first)
	}
	r.plan()
	return implementerWorkPoint(r.stepRecordsRig)
}

// stop has stopped's checker fail step 1 of task a through the daemon's completion route, and
// returns once the daemon holds the issue for its stopped task.
func (r *stopNoticeRig) stop() {
	r.t.Helper()
	r.on(r.stopped)
	r.givePlan(string(deploymentChecker), string(claim.RoleImplementer))
	if first := r.openGate(); first != phase.Step {
		r.t.Fatalf("%s, given `checker implementer`, opened its gate at %s, want step, its checker's: the case's own premise", r.key, first)
	}
	checker := r.worker(deploymentChecker)
	checker.take()
	if status, body := r.complete(checker, api.HandoffCompleteRequest{Summary: "a check fails", Commit: stepRecordsHead, Verdict: "fail"}); status != http.StatusOK {
		r.t.Fatalf("the checker's failing completion of %s = %d %s, want 200: the case's own premise", r.key, status, body)
	}
	checker.endTurn()
	if err := r.taskStoppedHolds(phase.Step, "step 1 (checker) failed and no earlier step of the type implementation can take the work"); err != nil {
		r.t.Fatalf("after its checker's failing report: %v: the case's own premise", err)
	}
}

// stopNoticePublishes is each publish the stand-in Envoy listener took (POST /v1/messages/publish)
// whose payload is stopped's task-stopped notice.
func (r *stopNoticeRig) stopNoticePublishes() []listenerPublish {
	r.t.Helper()
	r.notices.mu.Lock()
	taken := slices.Clone(r.notices.accepted)
	r.notices.mu.Unlock()
	var stops []listenerPublish
	for _, published := range taken {
		var notice record.Notice
		if json.Unmarshal([]byte(published.Payload), &notice) == nil && notice.Kind == record.NoticeKind(coreworkflow.NoticeTaskStopped) &&
			strings.Contains(notice.Reason, r.stopped) {
			stops = append(stops, published)
		}
	}
	return stops
}

// ownerNoticesNaming is every owner notice written for issue whose obligation named holds, oldest
// first.
func ownerNoticesNaming(r *stepRecordsRig, issue string, named func(record.ObligationRef) bool) []record.Notice {
	r.t.Helper()
	var notices []record.Notice
	for _, notice := range writtenNotices(r.t, r.st.Pool(), issue, record.CoreObligationOwnerNotice) {
		if notice.Obligation != nil && named(*notice.Obligation) {
			notices = append(notices, notice)
		}
	}
	return notices
}

// controllerNoticesNaming is every controller notice an obligation's controller point wrote for
// issue whose obligation named holds, oldest first, whatever became of its outbox row since.
func controllerNoticesNaming(r *stepRecordsRig, issue string, named func(record.ObligationRef) bool) []record.ControllerNotice {
	r.t.Helper()
	rows, err := r.st.Pool().Query(r.t.Context(), `select payload from outbox_written where issue = $1 and kind = $2 order by id`,
		issue, string(record.OutboxKindControllerNotice))
	if err != nil {
		r.t.Fatalf("read the controller notices of %s: %v", issue, err)
	}
	defer rows.Close()
	var notices []record.ControllerNotice
	for rows.Next() {
		var payload []byte
		if err := rows.Scan(&payload); err != nil {
			r.t.Fatalf("scan a controller notice of %s: %v", issue, err)
		}
		var notice record.ControllerNotice
		if err := json.Unmarshal(payload, &notice); err != nil {
			r.t.Fatalf("decode a controller notice of %s: %v", issue, err)
		}
		if notice.Kind == record.CoreObligationControllerNotice && notice.Obligation != nil && named(*notice.Obligation) {
			notices = append(notices, notice)
		}
	}
	if err := rows.Err(); err != nil {
		r.t.Fatalf("read the controller notices of %s: %v", issue, err)
	}
	return notices
}

// A step's stop tells the issue's architect through the old outbox's notice, which the outbox
// publishes to the Envoy listener, and the composed step opens no obligation for that notice: no
// delivery event of it reaches the composed step, so an obligation of it would never end, and the
// sweep would tell its owner and its controller that a notice already published is still open.
// So a sweep past the stop notice's work point tells nobody of it. The control, in the same run,
// is the step obligation of another issue's owed task, whose start is held: the same sweep tells
// that issue's architect of it, so the sweep delivered the points that were due.
func TestAStopNoticeOpensNoObligationTheSweepEscalates(t *testing.T) {
	t.Parallel()
	r := newStopNoticeRig(t)
	owed := r.owe()
	r.stop()
	stoppedBy := time.Now()

	coreSweep(r.stepRecordsRig, func() time.Time { return stoppedBy.Add(stopSweepAhead) })
	architect := r.tokenOf(r.owing, claim.RoleArchitect)
	if told := ownerNoticesNaming(r.stepRecordsRig, r.owing, func(ref record.ObligationRef) bool { return ref == owed.ref }); len(told) != 1 || told[0].Claim != architect {
		t.Fatalf("owner notices of %+v after a sweep %s past %s's stop = %+v, want one to %s: the sweep did not deliver the points that were due",
			owed.ref, stopSweepAhead, r.stopped, told, architect)
	}
	ofStopNotice := func(ref record.ObligationRef) bool {
		return ref.Kind == coreworkflow.ObligationNotice && ref.Subject == "workflow:"+r.stopped+"/a"
	}
	owners, controllers := ownerNoticesNaming(r.stepRecordsRig, r.stopped, ofStopNotice), controllerNoticesNaming(r.stepRecordsRig, r.stopped, ofStopNotice)
	if len(owners) != 0 || len(controllers) != 0 {
		t.Fatalf("a sweep %s past %s's stop told its owner %+v and its controller %+v of the stop's notice: the composed step opened an obligation for the stop's notice, which no delivery event ends, and the sweep escalated it",
			stopSweepAhead, r.stopped, owners, controllers)
	}
	if !testwait.Holds(stepRecordsWait, 100*time.Millisecond, func() bool { return len(r.stopNoticePublishes()) > 0 }) {
		t.Fatalf("no publish of %s's stop notice reached the Envoy listener within %s: the old outbox did not carry the stop's notice to its architect",
			r.stopped, stepRecordsWait)
	}
}
