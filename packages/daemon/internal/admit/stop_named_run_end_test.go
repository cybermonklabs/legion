package admit

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// namedStopRun is one row of flow_runs. Step runs are rows of step_starts, which a leave can end
// while this row stays open; run_end_test.go reads only step_starts.
type namedStopRun struct {
	id      int64
	beganBy string
	endedAt *time.Time
	endedBy string
}

func namedStopRuns(t *testing.T, pool *pgxpool.Pool, key string) []namedStopRun {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select id, began_by, ended_at, coalesce(ended_by, '')
		from flow_runs where project = $1 and issue = $2 order by id`, testProject, key)
	if err != nil {
		t.Fatalf("read the flow runs of %s: %v", key, err)
	}
	defer rows.Close()
	var runs []namedStopRun
	for rows.Next() {
		var run namedStopRun
		if err := rows.Scan(&run.id, &run.beganBy, &run.endedAt, &run.endedBy); err != nil {
			t.Fatalf("scan a flow run of %s: %v", key, err)
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the flow runs of %s: %v", key, err)
	}
	return runs
}

func namedStopRunByID(t *testing.T, pool *pgxpool.Pool, key string, id int64) namedStopRun {
	t.Helper()
	for _, run := range namedStopRuns(t, pool, key) {
		if run.id == id {
			return run
		}
	}
	t.Fatalf("the flow runs of %s hold no run %d", key, id)
	return namedStopRun{}
}

func namedStopOpenRuns(t *testing.T, pool *pgxpool.Pool, key string) []namedStopRun {
	t.Helper()
	var open []namedStopRun
	for _, run := range namedStopRuns(t, pool, key) {
		if run.endedAt == nil {
			open = append(open, run)
		}
	}
	return open
}

func seedNamedStopRun(t *testing.T, pool *pgxpool.Pool, key string) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
		values ($1, $2, $3, 'admission') returning id`, testProject, key, fixedNow.Add(-time.Hour)).Scan(&id); err != nil {
		t.Fatalf("seed the open flow run of %s: %v", key, err)
	}
	return id
}

func (r *ownerRig) namedStopOwnTodo(key string) {
	r.t.Helper()
	recorded := issue(r.t, r.pool, key)
	seq := r.nextSeq(key)
	r.applyEvent(fmt.Sprintf("%s-%d-own-todo", key, seq), intake.DispatchIssue{Key: key, ResolvedRepo: recorded.Repo, Seq: seq,
		Type: "issue.updated", Status: "todo", Title: recorded.Title, Rank: recorded.Rank, Parent: deref(recorded.Parent),
		PersonActor: "smoke", StatusChanged: true})
}

// admitReadChild runs an admission pass with what Dispatch's workflow read shows of a child: its
// todo bound to its parent's task, read at its recorded sequence. The daemon reads that before each
// pass (daemon/owed_pass.go, daemon/task_admission.go), and this rig reads nothing. Without the
// read, the admission holds a todo child that is not handed over at its first phase until a read
// names its parent (the LineFirstPhase read in promoteHolds), so the child never takes a slot.
func (r *ownerRig) admitReadChild(key string) {
	r.t.Helper()
	recorded := issue(r.t, r.pool, key)
	ctx := context.WithValue(r.t.Context(), taskAdmissionReadKey{}, map[string]taskAdmissionRead{
		key: {parent: deref(recorded.Parent), revision: recorded.LastDispatchSeq, status: recorded.Status,
			facts: dispatch.WorkflowAdmission{Eligible: true}},
	})
	id := fmt.Sprintf("%s-%d-admission-read", key, recorded.LastDispatchSeq)
	if result, err := applyRankedFact(r.t, ctx, r.pool, "controller", id, intake.ControllerTick{}, r.engine, r.admission); err != nil || result.Refusal != nil {
		r.t.Fatalf("apply the admission pass that reads %s: refusal %+v, error %v", key, result.Refusal, err)
	}
}

func (r *ownerRig) approveStopRootDesign() {
	r.t.Helper()
	for _, step := range []struct {
		id   string
		fact intake.Fact
	}{
		{id: "root-register", fact: intake.GateRegistered{Issue: ownerRoot, ArtifactID: "artifact-root", Version: 1}},
		{id: "root-approved", fact: intake.DispatchArtifact{Key: ownerRoot, ArtifactID: "artifact-root", Kind: intake.DispatchArtifactApproved, Version: 1, Actor: alice}},
	} {
		if result, err := applyRankedFact(r.t, r.t.Context(), r.pool, "api", step.id, step.fact, r.admission.engine, r.admission); err != nil || result.Refusal != nil {
			r.t.Fatalf("%s = %+v, %v", step.id, result.Refusal, err)
		}
	}
	settleOwedPasses(r.t, r.pool, r.admission)
}

func (r *ownerRig) startStopPlanning(key string) {
	r.t.Helper()
	entry, found := lineEntryOf(r.t, r.pool, key)
	if !found || entry.Kind != record.LineFirstPhase || !entry.Holds {
		r.t.Fatalf("%s after admission = %+v (present %t), want a first-phase candidate with a slot", key, entry, found)
	}
	startFirstPhase(r.t, r.pool, r.engine, r.admission, key)
}

// A stop of a running child that names the child ends the child's own flow run, and after the
// child's own todo the admission starts a new flow run for it. While the stopped run's row stays
// open, the admission's OpenFlowRun inserts nothing, and the resumed child carries the stopped run.
//
// The setup is that of TestAResumedRootWorksOnAndCannotCloseWhileItsStoppedChildIsOpen, up to the
// child admitted at generation 2: it opens the root's design gate on an approval, after which the
// admission asks for a read of the root's tasks (the issue worker starts the root's selected work
// from it; the admission starts no first phase of a root) and takes a child of the root that a read
// binds to it, starting the child's architect and opening its flow run. A stop from another project
// reaches the child as Dispatch's issue.stopped notice in the child's own log, which the issue
// worker applies with the notice's own sequence (ownerRig.deliverNotice, daemon applyStopNotice):
// the child's own todo after that notice ends the hold.
func TestANamedChildsStopEndsItsFlowRunAndItsOwnTodoStartsANewOne(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name string
		by   string
		stop func(rig *ownerRig)
	}{
		{name: "a person's backlog", by: ownerChild, stop: func(rig *ownerRig) { rig.personMove(ownerChild, "backlog", false) }},
		{name: "a stop from another project", by: "OTHER-1", stop: func(rig *ownerRig) { rig.deliverNotice(ownerChild, "OTHER-1", 1) }},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			rig := seedStopTree(t, nil)
			var reads []string
			rig.admission.UseTaskReader(func(key string) { reads = append(reads, key) })
			rig.mirrored = true
			for key, parent := range map[string]string{ownerChild: ownerRoot, ownerSibling: ownerRoot, ownerGrandchild: ownerChild, ownerNephew: ownerSibling} {
				seedMirrorChild(t, rig.pool, key, "in_progress", parent)
			}
			// An ended run of each issue lets the admission open the next one whether or not it reads
			// the issue as begun before flow records.
			seeded := seedNamedStopRun(t, rig.pool, ownerChild)
			seedNamedStopRun(t, rig.pool, ownerRoot)

			rig.personMove(ownerRoot, "backlog", true)
			rig.personMove(ownerRoot, "todo", true)
			settleOwedPasses(t, rig.pool, rig.admission)
			reads = nil
			rig.approveStopRootDesign()
			if root := issue(t, rig.pool, ownerRoot); root.Phase != phase.Admitted || !slices.Contains(reads, ownerRoot) {
				t.Fatalf("premise: %s once its gate opened stands at %s with task reads %v, want it admitted with a read of its tasks asked",
					ownerRoot, root.Phase, reads)
			}
			if run := namedStopRunByID(t, rig.pool, ownerChild, seeded); run.endedAt == nil {
				t.Fatalf("premise: the root's stop left the seeded flow run %d of %s open", seeded, ownerChild)
			}

			rig.startStopPlanning(ownerRoot)
			if root := issue(t, rig.pool, ownerRoot); root.Phase != phase.Planning {
				t.Fatalf("premise: %s after its first phase started stands at %s, want planning", ownerRoot, root.Phase)
			}

			rig.personMove(ownerChild, "backlog", false)
			rig.personMove(ownerChild, "todo", false)
			settleOwedPasses(t, rig.pool, rig.admission)
			rig.admitReadChild(ownerChild)
			if child := issue(t, rig.pool, ownerChild); child.StoppedBy != "" || child.Generation != 2 || child.Phase != phase.Admitted ||
				!holdsSlot(t, rig.pool, ownerChild) {
				t.Fatalf("premise: %s after its person's todo: %s at generation %d, stopped by %q, holding a slot %t; want it admitted at generation 2",
					ownerChild, child.Phase, child.Generation, child.StoppedBy, holdsSlot(t, rig.pool, ownerChild))
			}
			rig.startStopPlanning(ownerChild)
			if child := issue(t, rig.pool, ownerChild); child.StoppedBy != "" || child.Generation != 2 || child.Phase != phase.Planning ||
				!holdsSlot(t, rig.pool, ownerChild) {
				t.Fatalf("premise: %s after its first phase started: %s at generation %d, stopped by %q, holding a slot %t; want it planning at generation 2",
					ownerChild, child.Phase, child.Generation, child.StoppedBy, holdsSlot(t, rig.pool, ownerChild))
			}
			open := namedStopOpenRuns(t, rig.pool, ownerChild)
			if len(open) != 1 || open[0].id == seeded || open[0].beganBy != "admission" {
				t.Fatalf("premise: the open flow runs of %s after its admission at generation 2 = %+v, want one the admission opened", ownerChild, open)
			}
			running := open[0].id
			rootRuns := namedStopOpenRuns(t, rig.pool, ownerRoot)
			if len(rootRuns) == 0 {
				rootRuns = []namedStopRun{{id: seedNamedStopRun(t, rig.pool, ownerRoot)}}
			}
			if len(rootRuns) != 1 {
				t.Fatalf("premise: %s holds the open flow runs %+v, want one", ownerRoot, rootRuns)
			}

			route.stop(rig)

			if stopped := issue(t, rig.pool, ownerChild); stopped.StoppedBy != route.by || stopped.Phase != phase.Done {
				t.Fatalf("premise: %s after %s stands at %s, stopped by %q; want done, stopped by %s",
					ownerChild, route.name, stopped.Phase, stopped.StoppedBy, route.by)
			}
			if run := namedStopRunByID(t, rig.pool, ownerChild, running); run.endedAt == nil || run.endedBy != "backlog" {
				t.Errorf("the flow run %d of %s after %s ended at %v by %q; want it ended by backlog: a stop of the named child ends its own run",
					running, ownerChild, route.name, run.endedAt, run.endedBy)
			}
			if run := namedStopRunByID(t, rig.pool, ownerRoot, rootRuns[0].id); run.endedAt != nil {
				t.Errorf("the flow run %d of %s ended at %v by %q after %s of its child; want it open",
					rootRuns[0].id, ownerRoot, run.endedAt, run.endedBy, route.name)
			}

			rig.namedStopOwnTodo(ownerChild)
			settleOwedPasses(t, rig.pool, rig.admission)
			rig.admitReadChild(ownerChild)
			if resumed := issue(t, rig.pool, ownerChild); resumed.StoppedBy != "" || resumed.Generation != 3 || !holdsSlot(t, rig.pool, ownerChild) {
				t.Fatalf("premise: %s after its own todo: %s at generation %d, stopped by %q, holding a slot %t; want it admitted at generation 3",
					ownerChild, resumed.Phase, resumed.Generation, resumed.StoppedBy, holdsSlot(t, rig.pool, ownerChild))
			}
			open = namedStopOpenRuns(t, rig.pool, ownerChild)
			if len(open) != 1 || open[0].id == running || open[0].id == seeded || open[0].beganBy != "admission" {
				t.Errorf("the open flow runs of %s after its own todo and admission = %+v; want one new run the admission opened, not the stopped run %d",
					ownerChild, open, running)
			}
		})
	}
}
