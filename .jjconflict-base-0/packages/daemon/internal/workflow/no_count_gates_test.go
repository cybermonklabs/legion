package workflow

import (
	"context"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

const noGateMoves = 30

func startWriteMark(t *testing.T, pool *pgxpool.Pool, id int64) int64 {
	t.Helper()
	var mark int64
	if err := pool.QueryRow(context.Background(), "select write_mark from outbox where id = $1", id).Scan(&mark); err != nil {
		t.Fatalf("read the write mark of start row %d: %v", id, err)
	}
	return mark
}

func TestNoCountGatesTheWork(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(Hook{Name: "work-back", On: HookEventWorkBack, Every: 3,
		Roles:  []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer},
		Prompt: saySoFar})
	now := engine.now()
	seedWorkBackIssue(t, pool, headOne)
	seedSlot(t, pool, record.Slot{Issue: "LEGION-208", Index: 0, AdmittedAt: now})

	mark := int64(0)
	for move := 1; move <= noGateMoves; move++ {
		var kind string
		var to phase.Phase
		switch move % 5 {
		case 1:
			kind, to = "a tester's fail", phase.Implementing
			testerFails(t, pool, engine, strconv.Itoa(move))
		case 2:
			kind, to = "a review's request for changes", phase.Implementing
			reviewerRequestsChanges(t, pool, engine, strconv.Itoa(move), headOne)
		case 3:
			kind, to = "the architect's move back to testing", phase.Testing
			architectMovesBack(t, pool, engine, phase.Testing)
		case 4:
			kind, to = "the architect's move back to the plan", phase.Planning
			architectMovesBack(t, pool, engine, phase.Planning)
		case 0:
			kind, to = "the merger's own move back to the reviewer", phase.Reviewing
			mergerMovesBack(t, pool, engine)
		}

		switch got := issuePhase(t, pool); {
		case got == phase.Held:
			t.Fatalf("move %d, %s, left the issue held: no count the daemon keeps holds an issue, and this is move %d of %d", move, kind, move, noGateMoves)
		case got != to:
			t.Fatalf("move %d, %s, left the issue in %s, want %s: the move hands the work on whatever the counts read", move, kind, got, to)
		}
		starts := oneStartRowsOf(t, pool, "LEGION-208", now)
		if len(starts) != 1 {
			t.Fatalf("after move %d, %s, the issue holds %d start rows, want the one this move wrote: %+v", move, kind, len(starts), starts)
		}
		start := starts[0]
		written := startWriteMark(t, pool, start.id)
		if written <= mark {
			t.Fatalf("move %d, %s, wrote no start of its own: the row the outbox would deliver is still the one written before this move (write mark %d, and the move before it wrote %d), so this move handed the work to nobody",
				move, kind, written, mark)
		}
		mark = written
		if start.role != recordtest.LineRole(to) || start.stands != to || start.task == "" {
			t.Fatalf("move %d, %s, wrote the start %+v, want the %s's, carrying a task and naming the %s phase it is for", move, kind, start, recordtest.LineRole(to), to)
		}
		if !start.claimable {
			t.Fatalf("move %d, %s, wrote a start no lane may run: %+v. The issue holds its admission slot, so there is nothing left for its start to wait for",
				move, kind, start)
		}
		deliveredToCore(t, pool, engine, "LEGION-208")
	}

	if pass := implementerPass(t, pool); pass != noGateMoves {
		t.Fatalf("the implementer's row counts %d passes, want the %d moves back this proof drove: every move back raises the pass, whatever kind it is", pass, noGateMoves)
	}
	if posted := firingMessages(t, pool); len(posted) != noGateMoves/3 {
		t.Fatalf("the hook fired %d times over %d moves back, want %d: it fires every 3, and the firings are no gate either", len(posted), noGateMoves, noGateMoves/3)
	}
}
