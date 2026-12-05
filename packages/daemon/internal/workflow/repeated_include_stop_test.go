package workflow

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// movedOf is each issue the status rows queued for issue name as moved by their option
// (record.StatusWrite.Moved), oldest row first.
func movedOf(t *testing.T, pool *pgxpool.Pool, issue string) [][]record.MovedStatus {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select coalesce(payload->'moved', 'null') from outbox where kind = 'dispatch_status' and issue = $1 order by id", issue)
	if err != nil {
		t.Fatalf("read the status rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var named [][]record.MovedStatus
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan a status row of %s: %v", issue, err)
		}
		var moved []record.MovedStatus
		if err := json.Unmarshal(raw, &moved); err != nil {
			t.Fatalf("decode the moved issues of a status row of %s: %v", issue, err)
		}
		named = append(named, moved)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the status rows of %s: %v", issue, err)
	}
	return named
}

// The controller's backlog with children include on LEGION-208, made again while the first is
// still queued. The first counts LEGION-209, the child in work under the root, at backlog and
// queues the root's write naming it (record.StatusWrite.Moved). The second's own stop drops that
// write, which never reached Dispatch, so Dispatch still shows LEGION-209 in work and the second
// write's children include moves it: the second write keeps the child's count and names it
// (prepareCallDrops, applyCallWrite). Taken back instead, the child would come back into Legion's work,
// its claims and its task started again, under a root the record holds out of work (the
// architect's ruling (m): no member in work under a root counted out of it), until the second
// write's echoes stopped it once more.
// Negative control, run when this was written and then reverted: with the root's own count
// dropping the first write and taking back each count it put, LEGION-209 read in_progress in
// Legion's work after the second call, its task running and its implementer's start queued.
func TestTheControllersSecondStopWithChildrenIncludeKeepsTheChildItsFirstCountedOut(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := refusedRoot(t, pool, engine)
	child := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
	child.DispatchStatus = "in_progress"
	seedIssue(t, pool, child)
	seedStepsPlan(t, pool, child.Key, child.Generation, "implementer", "tester")
	move(t, pool, engine, child.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	seedPhaseWorker(t, pool, child.Key, claim.RoleImplementer, "")
	assertWalksAt(t, pool, engine, child.Key, phase.Implementing, record.TaskPlace{Kind: record.PlaceStep, Position: 1})
	apply := applyFacts(t, pool, engine)
	stop := intake.StatusCall{Op: intake.SetStatusCall, Issues: []intake.StatusCallIssue{{Key: root.Key, Status: "backlog", Children: intake.IncludeArgument}}}

	if result := apply("first-backlog", stop); result.Refusal != nil {
		t.Fatalf("the controller's first backlog was refused: %+v", result.Refusal)
	}
	first := issueOf(t, pool, engine, child.Key)
	if record.InLegionsWork(first) || first.Status != "backlog" {
		t.Fatalf("premise: %s after the first backlog reads %s in %s, want it counted out of Legion's work at backlog", child.Key, first.Status, first.Phase)
	}
	if moved := movedOf(t, pool, root.Key); len(moved) != 1 || len(moved[0]) != 1 || moved[0][0] != (record.MovedStatus{Issue: child.Key, Status: "backlog"}) {
		t.Fatalf("premise: the status rows of %s after the first backlog name as moved %+v, want one row naming %s at backlog", root.Key, moved, child.Key)
	}
	// A start of a phase worker takes the place of the one the issue already holds
	// (Store.EnqueueStart), so a start the second backlog queued shows as a changed row.
	starts := superviseRowsOf(t, pool, child.Key, "start")

	if result := apply("second-backlog", stop); result.Refusal != nil {
		t.Fatalf("the controller's second backlog was refused: %+v", result.Refusal)
	}

	got := issueOf(t, pool, engine, child.Key)
	t.Logf("%s after the second backlog: phase %s status %s dispatch %s in work %t", child.Key, got.Phase, got.Status, got.DispatchStatus, record.InLegionsWork(got))
	if record.InLegionsWork(got) || got.Status != "backlog" {
		t.Errorf("%s after the second backlog reads %s in %s, in Legion's work %t: want it still counted out of work at backlog, under a root the record holds out of work",
			child.Key, got.Status, got.Phase, record.InLegionsWork(got))
	}
	if later := superviseRowsOf(t, pool, child.Key, "start"); !reflect.DeepEqual(later, starts) {
		t.Errorf("the starts of %s after the second backlog = %+v, want those the first left, %+v: the second queues no start of it", child.Key, later, starts)
	}
	if task := taskOf(t, pool, engine, child.Key); task.State != record.TaskStopped {
		t.Errorf("task a of %s after the second backlog is %s, want it stopped as the first backlog left it", child.Key, task.State)
	}
	if writes := statusWritesOf(t, pool, root.Key); len(writes) != 1 || writes[0] != "backlog" {
		t.Errorf("the status rows of %s after the second backlog = %v, want the second backlog's alone", root.Key, writes)
	}
	if moved := movedOf(t, pool, root.Key); len(moved) != 1 || len(moved[0]) != 1 || moved[0][0] != (record.MovedStatus{Issue: child.Key, Status: "backlog"}) {
		t.Errorf("the status row of %s after the second backlog names as moved %+v, want %s at backlog, which its write moves in Dispatch", root.Key, moved, child.Key)
	}
}
