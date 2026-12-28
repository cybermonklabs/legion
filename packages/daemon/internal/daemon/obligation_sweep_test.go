package daemon

import (
	"encoding/json"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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
