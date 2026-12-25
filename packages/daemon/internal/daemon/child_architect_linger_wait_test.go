package daemon

import (
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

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
	rig.written("release", childAt("todo", 2))
	parkTheRoot(rig)
}

func parkTheRoot(rig *childArchitectRig) {
	rig.t.Helper()
	rig.apply("root-parked", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "backlog", HandedOver: true,
		Title: "root", Rank: "U"})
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
	rig.apply("root-todo", intake.DispatchIssue{Key: doorRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", HandedOver: true,
		Title: "root", Rank: "U"})
	if got := readIssue(rig.t, rig.pool, doorChild); got.Phase != phase.Planning || got.Tree != doorRoot {
		rig.t.Fatalf("the child after the root's reopen = %s in the tree of %s, want planning in the tree of %s", got.Phase, got.Tree, doorRoot)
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
