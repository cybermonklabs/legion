package workflow

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const (
	namedStopRoot   = "LEGION-208"
	namedStopMember = "LEGION-209"
	namedStopSource = "OTHER-1"
)

// flowRunRow is one row of flow_runs, the issue's own run that the flow readings count. The
// task's step runs are rows of step_starts, a separate table: a leave can end the step run there
// and still leave this row open, so each is read on its own.
type flowRunRow struct {
	id      int64
	beganAt time.Time
	beganBy string
	endedAt *time.Time
	endedBy string
}

func seedOpenFlowRun(t *testing.T, pool *pgxpool.Pool, key string, began time.Time) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
		values ('LEGION', $1, $2, 'admission') returning id`, key, began).Scan(&id); err != nil {
		t.Fatalf("seed the open flow run of %s: %v", key, err)
	}
	return id
}

func flowRunsOf(t *testing.T, pool *pgxpool.Pool, key string) []flowRunRow {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select id, began_at, began_by, ended_at, coalesce(ended_by, '')
		from flow_runs where project = 'LEGION' and issue = $1 order by id`, key)
	if err != nil {
		t.Fatalf("read the flow runs of %s: %v", key, err)
	}
	defer rows.Close()
	var runs []flowRunRow
	for rows.Next() {
		var run flowRunRow
		if err := rows.Scan(&run.id, &run.beganAt, &run.beganBy, &run.endedAt, &run.endedBy); err != nil {
			t.Fatalf("scan a flow run of %s: %v", key, err)
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the flow runs of %s: %v", key, err)
	}
	return runs
}

func flowRunOf(t *testing.T, pool *pgxpool.Pool, key string, id int64) flowRunRow {
	t.Helper()
	for _, run := range flowRunsOf(t, pool, key) {
		if run.id == id {
			return run
		}
	}
	t.Fatalf("the flow runs of %s hold no run %d", key, id)
	return flowRunRow{}
}

func openFlowRunsOf(t *testing.T, pool *pgxpool.Pool, key string) []flowRunRow {
	t.Helper()
	var open []flowRunRow
	for _, run := range flowRunsOf(t, pool, key) {
		if run.endedAt == nil {
			open = append(open, run)
		}
	}
	return open
}

func openStepRunsOf(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	var open int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and run = 'open'`, key).Scan(&open); err != nil {
		t.Fatalf("read the open step runs of %s: %v", key, err)
	}
	return open
}

// namedStopRig is a running tree whose non-root member a stop names. The root and the member each
// hold an open flow run seeded before any fact, so a stop that ends the whole tree's runs reads
// apart from one that ends only the named member's.
type namedStopRig struct {
	t       *testing.T
	pool    *pgxpool.Pool
	engine  *Engine
	apply   func(id string, fact intake.Fact) intake.Result
	now     time.Time
	seq     int64
	rootRun int64
	ownRun  int64
}

func newNamedStopRig(t *testing.T, labelled bool) *namedStopRig {
	t.Helper()
	pool := migratedPool(t)
	now := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	liveRootOf(t, pool, namedStopRoot, 0)
	parent := namedStopRoot
	seedAt(t, pool, record.Issue{Key: namedStopMember, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
		Tree: namedStopRoot, Parent: &parent, Project: "LEGION", Title: namedStopMember, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 7, HandedOver: labelled}, phase.Implementing)
	seedWorkingClaim(t, pool, namedStopMember, namedStopRoot)
	engine := New(record.NewStore(), Config{Project: "LEGION", Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour,
		ProductionCheckRole: claim.RoleTester, ReviewAppLogin: testReviewApp, Repositories: testRepositories,
		Clock: func() time.Time { return now }}, nil, testCore)
	r := &namedStopRig{t: t, pool: pool, engine: engine, apply: applyFacts(t, pool, engine), now: now, seq: 7}
	r.rootRun = seedOpenFlowRun(t, pool, namedStopRoot, now.Add(-2*time.Hour))
	r.ownRun = seedOpenFlowRun(t, pool, namedStopMember, now.Add(-time.Hour))
	return r
}

// personMoves applies a Dispatch event of the member that a person wrote.
func (r *namedStopRig) personMoves(id string, fact intake.DispatchIssue) {
	r.t.Helper()
	r.seq++
	fact.Key, fact.ResolvedRepo, fact.Seq, fact.Type = namedStopMember, "sjawhar/legion", r.seq, "issue.updated"
	fact.Title, fact.Parent, fact.Rank, fact.PersonActor = namedStopMember, namedStopRoot, "V", "smoke"
	r.apply(id, fact)
}

// namedStopRoute is one route into the named issue's own leave. by is the stop source the route
// records; leave is the leave status, which EndFlowRun writes as the run's ended_by.
type namedStopRoute struct {
	name     string
	labelled bool
	by       string
	leave    string
	stop     func(r *namedStopRig)
}

// The three routes into the named issue's own leave: a person's status stop, a person's removal of
// the legion label, and a stop another project's issue sent. Each passes the named issue to
// stopLeaving, whose ApplyStop ends the runs of the members beneath it, not of the issue itself.
func namedStopRoutes() []namedStopRoute {
	return []namedStopRoute{
		{name: "a person's backlog", by: namedStopMember, leave: "backlog", stop: func(r *namedStopRig) {
			r.personMoves("person-backlog", intake.DispatchIssue{Status: "backlog", StatusChanged: true})
		}},
		{name: "a person's removal of the legion label", labelled: true, by: namedStopMember, leave: labelRemovedLeave, stop: func(r *namedStopRig) {
			r.personMoves("person-unlabels", intake.DispatchIssue{Status: "in_progress"})
		}},
		{name: "a stop from another project", by: namedStopSource, leave: "backlog", stop: func(r *namedStopRig) {
			r.seq++
			if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(r.pool), "dispatch", "stop-reached",
				intake.StopReached{Issue: namedStopMember, By: namedStopSource, Cause: record.StopBacklog, BySeq: 3, Seq: r.seq},
				r.engine, admissionStub{}, custodyStopNotice{r.engine.store}); err != nil {
				r.t.Fatalf("deliver the stop of %s by %s: %v", namedStopMember, namedStopSource, err)
			}
		}},
	}
}

// A stop that names a non-root issue ends that issue's own flow run, as well as its step run, and
// leaves the root's run open. The flow-run assertion is separate from the step-run assertion: the
// step run ends through endTaskWithLeave, which a leave that skips the issue's EndFlowRun still
// reaches, so only a read of flow_runs catches the run left open.
//
// The issue's own todo then lets a new flow run start: the admission's OpenFlowRun inserts nothing
// while an open row of the issue remains, so a stop that left the row open would carry the stopped
// run's start into the resumed one.
func TestAStopOfANamedNonRootIssueEndsItsOwnFlowRun(t *testing.T) {
	t.Parallel()
	for _, route := range namedStopRoutes() {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			r := newNamedStopRig(t, route.labelled)
			if open := openStepRunsOf(t, r.pool, namedStopMember); open != 1 {
				t.Fatalf("premise: %s seeded at implementing has %d open step runs, want 1", namedStopMember, open)
			}

			route.stop(r)

			got := issueRecord(t, r.pool, namedStopMember)
			if got.StoppedBy != route.by || got.Phase != phase.Done {
				t.Fatalf("premise: %s after %s stands at %s, stopped by %q; want done, stopped by %s",
					namedStopMember, route.name, got.Phase, got.StoppedBy, route.by)
			}
			if open := openStepRunsOf(t, r.pool, namedStopMember); open != 0 {
				t.Errorf("%s after %s has %d open step runs, want its task's run ended", namedStopMember, route.name, open)
			}
			if run := flowRunOf(t, r.pool, namedStopMember, r.ownRun); run.endedAt == nil || run.endedBy != route.leave {
				t.Errorf("the flow run %d of %s after %s ended at %v by %q; want it ended by %q: a stop of the named issue ends its own flow run",
					r.ownRun, namedStopMember, route.name, run.endedAt, run.endedBy, route.leave)
			}
			if run := flowRunOf(t, r.pool, namedStopRoot, r.rootRun); run.endedAt != nil {
				t.Errorf("the flow run %d of %s ended at %v by %q after %s of its child %s; want it open: the stop names a non-root issue",
					r.rootRun, namedStopRoot, run.endedAt, run.endedBy, route.name, namedStopMember)
			}

			r.personMoves("own-todo", intake.DispatchIssue{Status: "todo", StatusChanged: true})
			resumed := issueRecord(t, r.pool, namedStopMember)
			if resumed.StoppedBy != "" || resumed.Phase == phase.Done || resumed.Generation != 2 {
				t.Fatalf("premise: %s after its person's todo stands at %s, generation %d, stopped by %q; want it re-entered at generation 2 with no stop",
					namedStopMember, resumed.Phase, resumed.Generation, resumed.StoppedBy)
			}
			resumedAt := r.now.Add(time.Minute)
			seedRecord(t, r.pool, func(tx pgx.Tx) error {
				records := record.NewStore()
				member, err := records.Issue(t.Context(), tx, namedStopMember)
				if err != nil {
					return err
				}
				if member == nil {
					return errors.New("the resumed member is not recorded")
				}
				// The call the admission makes when it promotes the member (admit/flow_gate.go).
				return records.OpenFlowRun(t.Context(), tx, *member, resumedAt, "admission", false)
			})
			open := openFlowRunsOf(t, r.pool, namedStopMember)
			if len(open) != 1 || open[0].id == r.ownRun || open[0].beganBy != "admission" || !open[0].beganAt.Equal(resumedAt) {
				t.Errorf("the open flow runs of %s after its own todo and the admission's start = %+v; want one new run begun by the admission at %v, not the stopped run %d",
					namedStopMember, open, resumedAt, r.ownRun)
			}
		})
	}
}

// A root's done close takes the same branch of the leave as a non-root stop: it ends the root's
// own flow run, not the runs of the members its close leaves running for their hand-over.
func TestADoneRootEndsItsOwnFlowRunAndLeavesItsMembersRunsOpen(t *testing.T) {
	t.Parallel()
	rig := newStopRig(t, phase.Implementing, "in_progress", false)
	began := time.Date(2026, 11, 4, 3, 0, 0, 0, time.UTC)
	rootRun := seedOpenFlowRun(t, rig.pool, stopRoot, began)
	childRun := seedOpenFlowRun(t, rig.pool, stopChild, began)

	rig.move("root-done", stopRoot, record.DoneStatus, "", true, 2)

	if root := issueRecord(t, rig.pool, stopRoot); root.Phase != phase.Done {
		t.Fatalf("premise: %s after its done close stands at %s, want done", stopRoot, root.Phase)
	}
	if child := issueRecord(t, rig.pool, stopChild); !record.InWorkflow(*child) {
		t.Fatalf("premise: the root's done close took %s out of the workflow, want it kept running", stopChild)
	}
	if run := flowRunOf(t, rig.pool, stopRoot, rootRun); run.endedAt == nil || run.endedBy != record.DoneStatus {
		t.Errorf("the flow run %d of %s after its done close ended at %v by %q; want it ended by %q",
			rootRun, stopRoot, run.endedAt, run.endedBy, record.DoneStatus)
	}
	if run := flowRunOf(t, rig.pool, stopChild, childRun); run.endedAt != nil {
		t.Errorf("the flow run %d of %s ended at %v by %q at its root's done close; want it open while the member runs",
			childRun, stopChild, run.endedAt, run.endedBy)
	}
}
