package daemon

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// This test fails on main and is kept failing on purpose.
// It fails at "the lingering tree's child got an architect claim". Its helpers parkTheRoot and
// reopenTheRoot send root status moves with no actor and no StatusChanged mark, so the rig does not
// deliver them through the task issue queue, and the daemon applies neither: the root stays
// in_progress at its first revision, is never parked, and the child's architect starts at once.
// Making them a person's moves is no repair: a person's backlog of the root is a stop that reaches
// the child, and the child then stays held after the root's reopen until its own todo, as
// TestAPersonsStopOfTheParentHoldsAChildItsArchitectParkedUntilTheChildsOwnTodo checks. The test
// needs a park that lets the tree linger with no stop of the child. It also expects the child at
// planning after the reopen, but since dispatch://INFRA-3570 admission leaves a first-phase child in
// the admitted phase. dispatch://INFRA-10356 and INFRA-9179 hold the details.
// In one run with both helpers made a person's moves (scratch ref 493aaf00), the child read done
// after the root's reopen.
func TestAChildsArchitectFirstStartWaitsForItsTreeToRunAgain(t *testing.T) {
	t.Parallel()
	t.Run("a reopen inside the linger", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		parkTheRootBeforeTheChildsRowsRun(rig)

		called := len(rig.rt.Calls())
		reopenTheRoot(rig)
		wantTheWaitingStartToAct(rig, token, called)
	})

	t.Run("a linger that has run out", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
		rig.apply("root-closed", rootMove(rig, "issue.closed", "done"))
		root := readIssue(t, rig.pool, doorRoot)
		if root == nil || !root.Lingers() {
			t.Fatalf("the parked root = %+v, want its tree lingering", root)
		}
		expired := time.Now().Add(-time.Minute)
		root.LingerUntil = &expired
		if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			return recordtest.WriteIssue(ctx, tx, rig.records, *root)
		}); err != nil {
			t.Fatalf("expire the root's linger without moving its tasks: %v", err)
		}
		rig.drain()
		if attempts := architectStartAttempts(rig); attempts == 0 {
			t.Fatal("the outbox never tried the start of the child's architect after the linger ran out")
		}
		if _, found := rig.sup.Machine(token); found {
			t.Fatal("the child got an architect claim while its tree lingers past its deadline, want its start waiting with no claim created")
		}

		called := len(rig.rt.Calls())
		reopenTheRoot(rig)
		wantTheWaitingStartToAct(rig, token, called)
	})

	t.Run("a re-admitted root waiting for its slot", func(t *testing.T) {
		rig := newChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		parkTheRootBeforeTheChildsRowsRun(rig)

		var held int
		if err := rig.pool.QueryRow(rig.ctx, `select count(*) from slots`).Scan(&held); err != nil || held != 0 {
			t.Fatalf("the parked tree holds %d slots (%v), want the park to have given back every one", held, err)
		}
		others, ranks := []string{"LEGION-20", "LEGION-21", "LEGION-22"}, []string{"W", "X", "Y"}
		for i, key := range others {
			rig.put(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: key,
				Title: key, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: ranks[i], HandedOver: true, LastDispatchSeq: 1})
			openTree(t, rig.pool, "LEGION", key)
		}
		holdSlot(t, rig.pool, others...)

		called := len(rig.rt.Calls())
		rig.apply("root-todo", rootMove(rig, "issue.updated", "todo"))
		if root := readIssue(t, rig.pool, doorRoot); root.Lingers() || root.Status != "todo" || root.Phase != phase.Admitted {
			t.Fatalf("the root after its todo under a full cap = %s at %s lingering until %v, want it re-admitted and waiting in the line at admitted in todo",
				root.Status, root.Phase, root.LingerUntil)
		}
		before := architectStartAttempts(rig)
		testwait.Eventually(t, "another attempt of the waiting start of the child's architect while its root waits for a slot", func() bool {
			rig.drain()
			return architectStartAttempts(rig) > before
		})
		if _, found := rig.sup.Machine(token); found {
			t.Fatal("the child got an architect claim while its re-admitted root waits for a slot, want its start waiting until the tree is opened")
		}
		if launches := launchesSince(rig.rt, token, called); len(launches) != 0 {
			t.Fatalf("the child's architect was launched %+v while its root waits for a slot, want no launch", launches)
		}

		rig.apply("other-parked", intake.DispatchIssue{Key: others[0], ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", HandedOver: true,
			Title: others[0], Rank: "W", PersonActor: "a-person", StatusChanged: true})
		if root := readIssue(t, rig.pool, doorRoot); root.Status != "in_progress" {
			t.Fatalf("the root after a slot came free stands %s at %s, want it promoted in_progress", root.Status, root.Phase)
		}
		wantTheWaitingStartToAct(rig, token, called)
	})
}

func TestANewsOnlyStartOfAChildsArchitectWithNoClaimFinishesWhileItsTreeDoesNotRun(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		root       func(*record.Issue)
		readmitted bool
		says       string
	}{
		{"a lingering tree", func(root *record.Issue) {
			until := time.Now().Add(time.Hour)
			root.Phase, root.Status, root.LingerUntil = phase.Done, "backlog", &until
		}, false, "outbox start of a member of a lingering tree; finished without acting"},
		{"a re-admitted root waiting in the line", func(root *record.Issue) {
			root.Phase, root.Status = phase.Admitted, "todo"
		}, true, "outbox news-only start reaches no claim; finished without acting"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newChildArchitectRig(t)
			var logged testlog.Buffer
			rig.runner.log, rig.runner.gatedSteps = slog.New(slog.NewTextHandler(&logged, nil)), config.DesignGateRootIssues.Steps()
			root := readIssue(t, rig.pool, doorRoot)
			tc.root(root)
			rig.put(*root, rig.member(doorChild, doorRoot, phase.Accepting, "needs_review", "V"))
			if tc.readmitted {
				if _, err := rig.pool.Exec(rig.ctx, `delete from design_gates where issue = $1`, doorRoot); err != nil {
					t.Fatalf("clear the design gate of the re-admitted %s: %v", doorRoot, err)
				}
				if !record.QueuedRoot(*root, treelifecycle.Lifecycle{}, record.TreeGate{Steps: rig.runner.gatedSteps}) {
					t.Fatalf("the re-admitted root %+v with no gate does not wait in the line, want it waiting (record.QueuedRoot)", root)
				}
			}
			row, err := record.NewOutboxRow(doorChild, record.SuperviseRequest{Op: "start", Tree: doorRoot, Role: claim.RoleArchitect,
				Generation: 1, News: true}, time.Now())
			if err != nil {
				t.Fatalf("build the news-only start of %s's architect: %v", doorChild, err)
			}

			if err := rig.runner.execute(rig.ctx, row); err != nil {
				t.Fatalf("the news-only start of %s's architect, with no claim, under %s = %v, want it finished without acting", doorChild, tc.name, err)
			}
			if _, found := rig.sup.Machine(mustClaimToken(t, doorChild, claim.RoleArchitect)); found {
				t.Fatalf("the news-only start of %s's architect created its claim, want none created", doorChild)
			}
			if !strings.Contains(logged.String(), tc.says) {
				t.Fatalf("the outbox logged %q, want %q", logged.String(), tc.says)
			}
		})
	}
}

func parkTheRootBeforeTheChildsRowsRun(rig *childArchitectRig) {
	rig.t.Helper()
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	parkTheRoot(rig)
}

// rootMove is a person's move of the root, which Dispatch numbers after every event on the root's log.
func rootMove(rig *childArchitectRig, kind, status string) intake.DispatchIssue {
	return intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: rig.board.revision(doorRoot) + 1, Type: kind, Status: status,
		HandedOver: true, Title: "root", Rank: "U", PersonActor: "a-person", StatusChanged: true}
}

func parkTheRoot(rig *childArchitectRig) {
	rig.t.Helper()
	rig.apply("root-closed", rootMove(rig, "issue.closed", "done"))
	if root := readIssue(rig.t, rig.pool, doorRoot); root == nil || !root.Lingers() {
		rig.t.Fatalf("the closed root = %+v, want its tree lingering", root)
	}
	if child := readIssue(rig.t, rig.pool, doorChild); child.StoppedBy != "" {
		rig.t.Fatalf("the child after its root's close is stopped by %q, want no stop", child.StoppedBy)
	}
	rig.drain()
	if _, found := rig.sup.Machine(mustClaimToken(rig.t, doorChild, claim.RoleArchitect)); found {
		rig.t.Fatal("the lingering tree's child got an architect claim, want its start waiting with no claim created")
	}
	if starts := rig.architectStarts(doorChild); starts != 1 {
		rig.t.Fatalf("the lingering tree's outbox left %d starts of the child's architect queued, want its first start waiting", starts)
	}
}

func reopenTheRoot(rig *childArchitectRig) {
	rig.t.Helper()
	rig.apply("root-todo", rootMove(rig, "issue.updated", "todo"))
	if got := readIssue(rig.t, rig.pool, doorChild); got.Phase != phase.Admitted || got.Tree != doorRoot || got.StoppedBy != "" {
		rig.t.Fatalf("the child after the root's reopen = %s in the tree of %s stopped by %q, want admitted in the tree of %s with no stop",
			got.Phase, got.Tree, got.StoppedBy, doorRoot)
	}
}

func wantTheWaitingStartToAct(rig *childArchitectRig, token claim.Token, called int) {
	rig.t.Helper()
	testwait.Eventually(rig.t, "the waiting start of the child's architect to run once the tree runs again", func() bool {
		rig.drain()
		return rig.architectStarts(doorChild) == 0
	})
	launches := launchesSince(rig.rt, token, called)
	if len(launches) != 1 || launches[0].Method != "Spawn" {
		rig.t.Fatalf("the tree running again launched the child's architect %+v, want one spawn of a fresh claim", launches)
	}
	rig.wantChildsArchitectToldItsIssues([]string{doorChild})
}

func architectStartAttempts(rig *childArchitectRig) int {
	rig.t.Helper()
	var attempts int
	if err := rig.pool.QueryRow(rig.ctx, `select attempts from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'role' = 'architect'`, doorChild).Scan(&attempts); err != nil {
		rig.t.Fatalf("read the attempts of the queued start of %s's architect, want one start waiting: %v", doorChild, err)
	}
	return attempts
}
