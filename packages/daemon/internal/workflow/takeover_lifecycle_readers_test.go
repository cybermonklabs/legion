package workflow

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const takeoverReaderOld, takeoverReaderManager, takeoverReaderMember = "LEGION-207", "LEGION-208", "LEGION-209"

// The member still has its old environment. The manager row is what changes which root runs it.
func seedTakeoverReader(t *testing.T, pool *pgxpool.Pool, engine *Engine, oldStatus, managerStatus string, moved bool) {
	t.Helper()
	for _, root := range []struct {
		key, status string
		slot        int
	}{
		{takeoverReaderOld, oldStatus, 0},
		{takeoverReaderManager, managerStatus, 1},
	} {
		if root.status == "in_progress" {
			liveRootOf(t, pool, root.key, root.slot)
			continue
		}
		stopped := repairIssue(root.key, root.key, phase.Done, root.status, root.status)
		stopped.LingerUntil = new(engine.now().Add(-time.Hour))
		seedIssue(t, pool, stopped)
	}
	member := repairIssue(takeoverReaderMember, takeoverReaderOld, phase.Implementing, "in_progress", "todo")
	member.Parent = record.ParentOf(takeoverReaderOld)
	if moved {
		member.Parent = record.ParentOf(takeoverReaderManager)
	}
	seedAt(t, pool, member, phase.Implementing)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().PutIssueManager(t.Context(), tx, member.Key, record.Manager{
			Tree: takeoverReaderManager, ManagedAway: moved, Operation: "5878f31e-1c86-4a86-ba55-63e510dd78e4",
		})
	})
}

func TestTakeoverRepairsDispatchStatusWhileTheGoverningTreeRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, oldStatus, managerStatus string
		moved, repair                  bool
	}{
		{"live", "backlog", "in_progress", true, true},
		{"parked", "in_progress", "backlog", true, false},
		{"closed", "in_progress", "done", true, false},
		{"kept parent", "in_progress", "backlog", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			seedTakeoverReader(t, pool, engine, tc.oldStatus, tc.managerStatus, tc.moved)

			applyRefusingNothing(t, pool, engine, intake.ControllerTick{})

			if tc.repair {
				assertQueuedStatusWrites(t, pool, statusRow{takeoverReaderMember, "in_progress", "todo"})
			} else {
				assertQueuedStatusWrites(t, pool)
			}
			if got := issueRecord(t, pool, takeoverReaderMember); got.Tree != takeoverReaderOld || got.Generation != 1 {
				t.Fatalf("repair changed the member's environment to %s at generation %d", got.Tree, got.Generation)
			}
		})
	}
}

func TestTakeoverRelaysAnAskDecisionToTheGoverningTree(t *testing.T) {
	t.Parallel()
	const ask = "takeover-question"
	const ref = "dispatch://" + takeoverReaderMember + "/ask/" + ask
	for _, tc := range []struct {
		name, oldStatus, managerStatus string
		moved, toArchitect, toControl  bool
		actor                          dispatch.Actor
	}{
		{"live", "backlog", "in_progress", true, true, false, askPerson},
		{"parked", "in_progress", "backlog", true, false, true, askPerson},
		{"closed", "in_progress", "done", true, false, true, askPerson},
		{"kept parent", "in_progress", "backlog", false, false, false, askPerson},
		{"session answer", "backlog", "in_progress", true, false, false, askOutsider},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			seedTakeoverReader(t, pool, engine, tc.oldStatus, tc.managerStatus, tc.moved)
			if tc.managerStatus == "in_progress" {
				seedIdleOwner(t, pool, takeoverReaderManager, takeoverReaderManager)
			}
			apply := applyFacts(t, pool, engine)
			opened := intake.DispatchAskOpened{Key: takeoverReaderMember, Ask: ask, Kind: record.AskQuestion, Mark: askSeq(2)}
			answered := intake.DispatchAskClosed{Key: takeoverReaderMember, Ask: ask, Kind: record.AskQuestion,
				State: "answered", Actor: tc.actor, Mark: askSeq(3)}
			for _, result := range []intake.Result{apply("opened", opened), apply("answered", answered), apply("answered", answered)} {
				if result.Refusal != nil {
					t.Fatalf("ask fact refused: %+v", result.Refusal)
				}
			}

			var controller []record.ControllerNotice
			for _, payload := range noticeRows(t, pool) {
				if notice, ok := payload.(record.ControllerNotice); ok && notice.Kind == record.ParkedDecisionNotice {
					controller = append(controller, notice)
				}
			}
			if tc.toControl {
				if len(controller) != 1 || controller[0].Root != takeoverReaderManager || controller[0].Ref != ref ||
					controller[0].Actor != "user:alice" || controller[0].Decision != record.DecisionAskAnswered {
					t.Errorf("controller notices = %+v, want one answer on %s naming %s", controller, ref, takeoverReaderManager)
				}
			} else if len(controller) != 0 {
				t.Errorf("controller notices = %+v, want no parked decision", controller)
			}

			notices := noticesOf(t, pool, takeoverReaderManager, "catch-up")
			if tc.toArchitect {
				if len(notices) != 1 || notices[0].CatchUp == nil || notices[0].CatchUp.Launch != 1 ||
					!notices[0].PacedAt.IsZero() || !strings.Contains(notices[0].CatchUp.Decided, ref) {
					t.Errorf("architect notices = %+v, want an immediate catch-up about %s for the running architect of %s", notices, ref, takeoverReaderManager)
				}
			} else if len(notices) != 0 {
				t.Errorf("architect notices = %+v, want no catch-up", notices)
			}
		})
	}
}

func TestTakeoverReparentDoesNotSayTheFormerRootStillOwnsItself(t *testing.T) {
	t.Parallel()
	const source, receiver, parent = "LEGION-500", "LEGION-208", "LEGION-300"
	for _, delayed := range []bool{false, true} {
		name := "a later reparent"
		if delayed {
			name = "an earlier reparent read arrives late"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			liveRootOf(t, pool, receiver, 0)
			liveRootOf(t, pool, parent, 1)
			root := repairIssue(source, source, phase.Implementing, "in_progress", "in_progress")
			root.TakenBack, root.LastDispatchSeq = true, 1
			seedAt(t, pool, root, phase.Implementing)
			reparent := intake.DispatchIssue{Key: source, ResolvedRepo: root.Repo, Seq: 2, Type: "issue.updated", Status: "in_progress",
				Title: source, Parent: parent, Rank: "Z", HandedOver: true}
			if delayed {
				applyMirrored(t, pool, engine, "reparent", reparent)
				if got := reparentSeeds(t, pool, source); len(got) != 1 || got[0].Parent != parent {
					t.Fatalf("before takeover, reparent seeds = %+v; want a read of %s", got, parent)
				}
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				return record.NewStore().PutIssueManager(t.Context(), tx, source, record.Manager{Tree: receiver, ManagedAway: true,
					Operation: "974efef1-8884-45b5-a49a-6cbbcb0bb24c"})
			})
			if delayed {
				applyMirrored(t, pool, engine, "read-after-takeover",
					intake.ReparentRead{Issue: source, Parent: parent, Tree: parent, Ran: "it ran as a tree of its own"})
				if got := dispatchMessages(t, pool, source); len(got) != 0 {
					t.Errorf("delayed read posted %q for a former root, want no message", got)
				}
			} else {
				applyMirrored(t, pool, engine, "reparent-after-takeover", reparent)
				if got := reparentSeeds(t, pool, source); len(got) != 0 {
					t.Errorf("later reparent queued %+v for a former root, want no read", got)
				}
			}
		})
	}
}

func TestTakeoverFormerRootCannotHearTheGoverningTreesDecisions(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := testEngine(config.DesignGateRootIssues, nil)
	liveRootOf(t, pool, takeoverReaderOld, 0)
	liveRootOf(t, pool, takeoverReaderManager, 1)
	seedRecord(t, pool, func(tx pgx.Tx) error {
		ctx, store := t.Context(), record.NewStore()
		reads := func(key string, want bool) error {
			root, err := store.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			if root == nil {
				t.Fatalf("missing root %s", key)
			}
			hears, err := ArchitectHears(ctx, tx, store, *root, engine.GatedSteps())
			if err == nil && hears != want {
				t.Errorf("architect of %s hears root work = %t, want %t", key, hears, want)
			}
			return err
		}
		if err := reads(takeoverReaderOld, true); err != nil {
			return err
		}
		if err := store.PutIssueManager(ctx, tx, takeoverReaderOld, record.Manager{Tree: takeoverReaderManager, ManagedAway: true,
			Operation: "96306340-e746-4e5f-80c1-a80fddde46bb"}); err != nil {
			return err
		}
		if err := reads(takeoverReaderOld, false); err != nil {
			return err
		}
		return reads(takeoverReaderManager, true)
	})
}

func TestTakeoverFormerArchitectCannotReserveAKeptDecision(t *testing.T) {
	t.Parallel()
	const ref = "dispatch://" + takeoverReaderOld + "/ask/kept-before-takeover"
	for _, tc := range []struct {
		name        string
		moved       bool
		returned    bool
		directQueue bool
	}{
		{name: "ready after a parent change", moved: true},
		{name: "ready after retaining the parent"},
		{name: "direct queue after retaining the parent", directQueue: true},
		{name: "old launch after authority returns to its environment", moved: true, returned: true},
		{name: "direct queue from the old launch after authority returns", moved: true, returned: true, directQueue: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := testEngine(config.DesignGateRootIssues, nil)
			liveRootOf(t, pool, takeoverReaderOld, 0)
			liveRootOf(t, pool, takeoverReaderManager, 1)
			seedIdleOwner(t, pool, takeoverReaderOld, takeoverReaderOld)
			seedIdleOwner(t, pool, takeoverReaderManager, takeoverReaderManager)
			var held []string
			engine.cfg.HoldCatchUp = func(_ int64, issue string) { held = append(held, issue) }
			ctx, store := t.Context(), record.NewStore()
			manager := takeoverReaderManager
			if tc.returned {
				manager = takeoverReaderOld
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				if err := store.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: takeoverReaderOld, Ref: ref,
					Decision: record.DecisionAskAnswered, Actor: "user:alice", At: engine.now()}); err != nil {
					return err
				}
				return store.PutIssueManager(ctx, tx, takeoverReaderOld, record.Manager{Tree: manager, ManagedAway: tc.moved,
					Operation: "40cc3627-8bcf-4568-8a6f-046b7b99f280", EndingSession: "ses"})
			})

			if tc.directQueue {
				former := issueRecord(t, pool, takeoverReaderOld)
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					return QueueCatchUp(ctx, tx, store, engine.GatedSteps(), *former, 1, "", engine.now())
				})
			} else {
				applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: takeoverReaderOld, Role: claim.RoleArchitect, Launch: 1, Paced: true})
			}
			if notices := noticesOf(t, pool, takeoverReaderOld, "catch-up"); len(notices) != 0 || len(held) != 0 {
				t.Errorf("former architect queued %d catch-ups and paced %v, want neither", len(notices), held)
			}
			tree := takeoverReaderOld
			if tc.moved {
				tree = manager
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				decisions, err := store.ParkedDecisions(ctx, tx, tree)
				if err == nil && (len(decisions) != 1 || decisions[0].Ref != ref || decisions[0].ClaimedBy != 0) {
					t.Errorf("decisions owed to %s = %+v, want %s unclaimed", tree, decisions, ref)
				}
				return err
			})

			const freshSession = "fresh-architect"
			const freshLaunch = 2
			wantLaunch := uint64(1)
			if tc.returned {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `update claims set session = $2, generation = $3 where token = $1`,
						treeRoleToken(t, takeoverReaderOld, claim.RoleArchitect), freshSession, freshLaunch)
					return err
				})
				wantLaunch = freshLaunch
			}
			applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: manager, Role: claim.RoleArchitect, Launch: wantLaunch})
			notices := noticesOf(t, pool, manager, "catch-up")
			if len(notices) != 1 || notices[0].CatchUp == nil || notices[0].CatchUp.Launch != wantLaunch {
				t.Fatalf("receiving architect got %+v, want one catch-up for its own launch %d", notices, wantLaunch)
			}
			if named := strings.Contains(notices[0].CatchUp.Decided, ref); named != tc.moved {
				t.Errorf("receiving architect's catch-up names %s = %t, want %t", ref, named, tc.moved)
			}
		})
	}
}

func TestTakeoverFormerRootCanReenterAtTheGoverningTreesFirstStep(t *testing.T) {
	t.Parallel()
	for _, moved := range []bool{false, true} {
		name := "kept parent"
		if moved {
			name = "changed parent"
		}
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			liveRootOf(t, pool, takeoverReaderManager, 0)
			seedIssue(t, pool, repairIssue(takeoverReaderOld, takeoverReaderOld, phase.Done, "backlog", "backlog"))
			seedRecord(t, pool, func(tx pgx.Tx) error {
				ctx, store := t.Context(), record.NewStore()
				if err := store.PutIssueManager(ctx, tx, takeoverReaderOld, record.Manager{Tree: takeoverReaderManager, ManagedAway: moved,
					Operation: "42d974cf-ff24-432e-ae8f-aa335ab51ce9"}); err != nil {
					return err
				}
				issue, err := store.Issue(ctx, tx, takeoverReaderOld)
				if err != nil {
					return err
				}
				if issue == nil || issue.Tree != takeoverReaderOld {
					t.Fatalf("former root does not still have its physical tree: %+v", issue)
				}
				first, err := record.ReentersAtFirstStep(ctx, store, tx, *issue)
				if err == nil && first != moved {
					t.Errorf("first-step reentry for %s = %t, want %t", name, first, moved)
				}
				return err
			})
		})
	}
}
