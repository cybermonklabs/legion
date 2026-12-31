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
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// The child's first architect start waits while its tree lingers after a person's close of the root,
// and runs once the tree runs again: at a reopen inside the linger, at a reopen after the linger ran
// out, and at the re-admitted root's promotion into a free slot.
func TestAChildsArchitectFirstStartWaitsForItsTreeToRunAgain(t *testing.T) {
	t.Parallel()
	t.Run("a reopen inside the linger", func(t *testing.T) {
		rig := newTaskNativeChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		admitChildBeforeClosingTree(rig)
		wantFirstStartHeldByLinger(rig)

		called := len(rig.rt.Calls())
		reopenTheRoot(rig)
		wantTheWaitingStartToAct(rig, token, called)
	})

	t.Run("a linger that has run out", func(t *testing.T) {
		rig := newTaskNativeChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		admitChildBeforeClosingTree(rig)
		root := readIssue(t, rig.pool, doorRoot)
		expired := time.Now().Add(-time.Minute)
		root.LingerUntil = &expired
		if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			return recordtest.WriteIssue(ctx, tx, rig.records, *root)
		}); err != nil {
			t.Fatalf("expire the root's linger without moving its tasks: %v", err)
		}
		wantFirstStartHeldByLinger(rig)
		if attempts := architectStartAttempts(rig); attempts == 0 {
			t.Fatal("the outbox never tried the start of the child's architect after the linger ran out")
		}

		called := len(rig.rt.Calls())
		reopenTheRoot(rig)
		wantTheWaitingStartToAct(rig, token, called)
	})

	t.Run("a re-admitted root waiting for its slot", func(t *testing.T) {
		rig := newTaskNativeChildArchitectRig(t)
		token := mustClaimToken(t, doorChild, claim.RoleArchitect)
		admitChildBeforeClosingTree(rig)
		wantFirstStartHeldByLinger(rig)

		var held int
		if err := rig.pool.QueryRow(rig.ctx, `select count(*) from slots`).Scan(&held); err != nil || held != 0 {
			t.Fatalf("the parked tree holds %d slots (%v), want the park to have given back every one", held, err)
		}
		others, ranks := []string{"LEGION-20", "LEGION-21", "LEGION-22"}, []string{"W", "X", "Y"}
		for i, key := range others {
			rig.put(record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: key,
				Title: key, Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: ranks[i], HandedOver: true, LastDispatchSeq: 1})
			openTree(t, rig.pool, "LEGION", key)
		}
		holdSlot(t, rig.pool, others...)

		called := len(rig.rt.Calls())
		reopenTheRoot(rig)
		if root := readIssue(t, rig.pool, doorRoot); root.Lingers() || root.Status != "todo" || root.Phase != phase.Admitted {
			t.Fatalf("the root after its todo under a full cap = %s at %s lingering until %v, want it re-admitted and waiting in the line at admitted in todo",
				root.Status, root.Phase, root.LingerUntil)
		}
		wantRootSlot(rig, false)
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

		closeRigRoot(rig, others[0], others[0], "W")
		wantRootSlot(rig, true)
		if root := readIssue(t, rig.pool, doorRoot); root.Phase != phase.Admitted || root.Status != "in_progress" {
			t.Fatalf("the root after a slot came free stands at %s/%s, want admitted/in_progress", root.Phase, root.Status)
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

// admitChildBeforeClosingTree releases the child, which admission admits through Dispatch's checked
// admission: Dispatch moves the child to in_progress as the daemon's write, so no status write of
// the daemon's stays queued. The person's close of the root follows before the outbox runs the
// first start of the child's architect.
func admitChildBeforeClosingTree(rig *childArchitectRig) {
	rig.t.Helper()
	rig.personMoves("release", childAt("todo", 2), doorRootArchitect)
	wantAdmittedChild(rig)
	admission, _, err := rig.board.latest(doorChild)
	if err != nil || admission == nil || admission.Payload.Status != "in_progress" || admission.Actor.ID != dispatch.DaemonSession(doorChild) {
		rig.t.Fatalf("Dispatch's child admission event = %+v, %v, want the daemon's in_progress from the checked admission", admission, err)
	}
	var writes int
	if err := rig.pool.QueryRow(rig.ctx, `select count(*) from outbox where issue = $1 and kind = $2`, doorChild, string(record.OutboxKindDispatchStatus)).Scan(&writes); err != nil || writes != 0 {
		rig.t.Fatalf("the child's checked admission left %d status writes queued (%v), want none", writes, err)
	}
	starts := roleStartRows(rig.t, rig.pool, doorChild, claim.RoleArchitect)
	if len(starts) != 1 || starts[0].request.Phase != "" || starts[0].request.Task != "" {
		rig.t.Fatalf("the child's admission queued %+v architect starts, want one ordinary first start", starts)
	}
	closeRigRoot(rig, doorRoot, "root", "U")
	wantAdmittedChild(rig)
}

func rootMoved(rig *childArchitectRig, key, title, rank, status string) intake.DispatchIssue {
	rig.t.Helper()
	return intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: rig.board.revision(key) + 1,
		Type: "issue.updated", Status: status, StatusChanged: true, HandedOver: true,
		Title: title, Rank: rank, PersonActor: "a-person"}
}

func closeRigRoot(rig *childArchitectRig, key, title, rank string) {
	rig.t.Helper()
	closed := rootMoved(rig, key, title, rank, "done")
	closed.Type = "issue.closed"
	rig.apply(key+"-closed", closed)
	if root := readIssue(rig.t, rig.pool, key); root == nil || !root.Lingers() || root.Status != "done" || root.StoppedBy != "" {
		rig.t.Fatalf("the manually closed root = %+v, want it lingering at done without a stop", root)
	}
}

func wantFirstStartHeldByLinger(rig *childArchitectRig) {
	rig.t.Helper()
	rig.drain()
	if _, found := rig.sup.Machine(mustClaimToken(rig.t, doorChild, claim.RoleArchitect)); found {
		rig.t.Fatal("the lingering tree's child got an architect claim, want its first start held")
	}
	if starts := rig.architectStarts(doorChild); starts != 1 {
		rig.t.Fatalf("the lingering tree's outbox left %d starts of the child's architect queued, want its first start waiting", starts)
	}
}

func reopenTheRoot(rig *childArchitectRig) {
	rig.t.Helper()
	before := readIssue(rig.t, rig.pool, doorRoot)
	rig.apply("root-todo", rootMoved(rig, doorRoot, "root", "U", "todo"))
	if root := readIssue(rig.t, rig.pool, doorRoot); root.Lingers() || root.Generation <= before.Generation {
		rig.t.Fatalf("the root after its reopen = %+v, want a new generation after %d without a linger", root, before.Generation)
	}
	wantAdmittedChild(rig)
}

func wantAdmittedChild(rig *childArchitectRig) {
	rig.t.Helper()
	if got := readIssue(rig.t, rig.pool, doorChild); got == nil || got.Phase != phase.Admitted || got.Status != "in_progress" ||
		got.Tree != doorRoot || got.StoppedBy != "" {
		rig.t.Fatalf("the child = %+v, want admitted/in_progress in the tree of %s without a stop", got, doorRoot)
	}
}

func wantRootSlot(rig *childArchitectRig, want bool) {
	rig.t.Helper()
	var got bool
	if err := rig.pool.QueryRow(rig.ctx, `select exists(select 1 from slots where issue = $1)`, doorRoot).Scan(&got); err != nil || got != want {
		rig.t.Fatalf("the slot of %s exists = %t, %v, want %t", doorRoot, got, err, want)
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
