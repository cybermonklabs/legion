package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const architectEffectsReceiver = "LEGION-300"

func seedArchitectEffectsManager(t *testing.T, pool *pgxpool.Pool, key string, changedParent bool) {
	t.Helper()
	seedRecord(t, pool, func(tx pgx.Tx) error {
		if changedParent {
			if _, err := tx.Exec(t.Context(), `update issues set parent = $2 where key = $1`, key, architectEffectsReceiver); err != nil {
				return err
			}
		}
		return record.NewStore().PutIssueManager(t.Context(), tx, key, record.Manager{
			Tree: architectEffectsReceiver, ManagedAway: changedParent, Operation: "93af00d3-8a34-4c44-824b-2bc51f38c536",
		})
	})
}

func TestArchitectStartCountsMembersOfItsLifecycle(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		moved                 bool
		wantOld, wantReceiver bool
	}{
		{name: "same parent", wantOld: true},
		{name: "changed parent", moved: true, wantReceiver: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			old := architectEntryRoot()
			receiver := old
			receiver.Key, receiver.Tree = architectEffectsReceiver, architectEffectsReceiver
			seedIssue(t, pool, old)
			seedIssue(t, pool, receiver)
			member := reviveIssue(reviveChild, phase.Planning, "in_progress")
			seedAt(t, pool, member, phase.Planning)
			seedArchitectEffectsManager(t, pool, member.Key, tc.moved)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				for _, c := range []struct {
					root record.Issue
					want bool
				}{{old, tc.wantOld}, {receiver, tc.wantReceiver}} {
					start, err := ArchitectStartOf(t.Context(), tx, record.NewStore(), ghrepo.Renames{}, specGated, c.root)
					if err != nil {
						return err
					}
					if start.MembersRun != c.want {
						t.Errorf("%s starts with a running lifecycle member = %t, want %t", c.root.Key, start.MembersRun, c.want)
					}
				}
				return nil
			})
		})
	}
}

func TestArchitectSweepDoesNotServeASupersededRoot(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		managing    string
		moved, want bool
	}{
		{name: "ordinary root", want: true},
		{name: "same parent", managing: architectEffectsReceiver},
		{name: "changed parent", managing: architectEffectsReceiver, moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := architectEntryRoot()
			root.Managing, root.ManagedAway = tc.managing, tc.moved
			got, err := ArchitectAtWork(t.Context(), nil, nil, root, record.PhaseEntry{}, record.RoleRun{})
			if err != nil || got != tc.want {
				t.Fatalf("sweep serves the root = %t (%v), want %t", got, err, tc.want)
			}
		})
	}
}

func TestPromotedRootDoesNotStartItsFormerArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		taken, moved bool
		wantStarts   int
	}{
		{name: "ordinary root", wantStarts: 1},
		{name: "same parent", taken: true},
		{name: "changed parent", taken: true, moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := architectEntryRoot()
			seedIssue(t, pool, root)
			if tc.taken {
				recordedAt(t, pool, architectEffectsReceiver, architectEffectsReceiver)
				seedArchitectEffectsManager(t, pool, root.Key, tc.moved)
			}
			engine := testEngine(config.DesignGateRootIssues, nil)
			onStored(t, pool, engine, root.Key, engine.StartPromotedArchitect)
			starts := architectStartsOf(t, pool, root.Key)
			if len(starts) != tc.wantStarts {
				t.Fatalf("root promotion queued %+v architect starts, want %d", starts, tc.wantStarts)
			}
			if tc.wantStarts != 0 && (starts[0].Tree != root.Tree || starts[0].Generation != root.Generation) {
				t.Fatalf("root promotion's architect start = %+v, want the same environment and generation", starts[0])
			}
		})
	}
}

func TestTakeoverFirstPhaseStartsTheWorkerWithoutItsFormerArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, key, tree, lifecycle string
		taken, moved               bool
	}{
		{name: "ordinary child", key: reviveChild, tree: reviveRoot, lifecycle: reviveRoot},
		{name: "child kept its parent", key: reviveChild, tree: reviveRoot, lifecycle: reviveRoot, taken: true},
		{name: "former root kept its parent", key: reviveChild, tree: reviveChild, lifecycle: reviveChild, taken: true},
		{name: "former root changed its parent", key: reviveChild, tree: reviveChild, lifecycle: architectEffectsReceiver, taken: true, moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, reviveIssue(reviveRoot, phase.Implementing, "in_progress"), phase.Implementing)
			recordedAt(t, pool, architectEffectsReceiver, architectEffectsReceiver)
			recordedAt(t, pool, tc.key, tc.tree)
			if tc.taken {
				seedArchitectEffectsManager(t, pool, tc.key, tc.moved)
			}
			engine := testEngine(config.DesignGateRootIssues, nil)
			const blocker = "LEGION-301"
			onStored(t, pool, engine, tc.key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
				return engine.StartFirstPhase(ctx, tx, issue, []string{blocker})
			})
			got := roleStartsOf(t, pool, tc.key, claim.RolePlanner)
			if len(got) != 1 || got[0].Tree != tc.tree || got[0].Generation != 1 {
				t.Fatalf("planner starts = %+v, want one at generation 1 in %s", got, tc.tree)
			}
			architect := architectStartsOf(t, pool, tc.key)
			if started := len(architect); tc.taken && started != 0 || !tc.taken && started != 1 {
				t.Errorf("architect starts = %+v, want one only for the ordinary child", architect)
			}
			finished := noticesOf(t, pool, tc.key, "phase-finished")
			notices := noticesOf(t, pool, tc.key, "child-status")
			if tc.key == tc.lifecycle {
				if len(finished) != 1 || len(notices) != 0 {
					t.Fatalf("the root that kept its lifecycle got phase-finished %+v and child-status %+v, want only phase-finished", finished, notices)
				}
				return
			}
			if len(finished) != 0 {
				t.Errorf("a child got a root-only phase-finished notice: %+v", finished)
			}
			if len(notices) != 1 {
				t.Fatalf("child-status notices = %+v, want one start notice", notices)
			}
			reason := notices[0].Reason
			if !strings.Contains(reason, "under "+tc.lifecycle) || !strings.Contains(reason, blocker) ||
				strings.Contains(reason, "Its own architect starts with it") == tc.taken {
				t.Fatalf("first phase notice = %q, want lifecycle %s and finished blocker %s, with the launch promise only for the ordinary child", reason, tc.lifecycle, blocker)
			}
		})
	}
}

func TestATakenOverChildsNextPhaseDoesNotReviveItsFormerArchitect(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"same parent", "changed parent"} {
		t.Run(name, func(t *testing.T) {
			pool := migratedPool(t)
			seedReviveTree(t, pool, phase.Implementing)
			recordedAt(t, pool, architectEffectsReceiver, architectEffectsReceiver)
			seedAt(t, pool, reviveIssue(reviveChild, phase.Planning, "in_progress"), phase.Planning)
			plannerCompletes.seed(t, pool, reviveChild)
			seedIssuesArchitect(t, pool, reviveChild, supervise.StateFailed, "")
			seedArchitectEffectsManager(t, pool, reviveChild, name == "changed parent")
			plannerCompletes.moved(t, pool, testEngine(config.DesignGateRootIssues, nil), reviveChild)
			if got := architectStartsOf(t, pool, reviveChild); len(got) != 0 {
				t.Fatalf("the worker moved on but its former architect was also started: %+v", got)
			}
		})
	}
}

func TestFormerArchitectFailurePreservesTheCurrentOwnersAcceptanceReceipt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		taken, moved bool
	}{
		{name: "ordinary owner"},
		{name: "same parent", taken: true},
		{name: "changed parent", taken: true, moved: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := acceptingRoot(t, pool)
			if tc.taken {
				recordedAt(t, pool, architectEffectsReceiver, architectEffectsReceiver)
				seedArchitectEffectsManager(t, pool, root.Key, tc.moved)
			}
			ctx, records := t.Context(), record.NewStore()
			var ref record.StepRef
			want := record.OwnerTold{Launch: 2, Session: "ses-current-owner"}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				runs, err := records.OpenRuns(ctx, tx, []string{root.Key})
				if err != nil {
					return err
				}
				if len(runs) != 1 {
					return fmt.Errorf("acceptance fixture holds %d open runs, want one", len(runs))
				}
				ref = runs[0].Ref
				return records.MarkOwnerStepTold(ctx, tx, ref, want)
			})
			applyOwned(t, pool, stepEngine(nil), "architect-failed", intake.ClaimFailed{Issue: root.Key, Role: claim.RoleArchitect, Reason: "the launch failed"})
			if !tc.taken {
				want = record.OwnerTold{}
			}
			seedRecord(t, pool, func(tx pgx.Tx) error {
				runs, err := records.OpenRuns(ctx, tx, []string{root.Key})
				if err != nil {
					return err
				}
				if len(runs) != 1 || runs[0].Ref != ref || runs[0].OwnerTold != want {
					t.Errorf("after the failure the open runs are %+v, want the same acceptance with receipt %+v", runs, want)
				}
				return nil
			})
			if got := noticesOf(t, pool, root.Key, "worker-died"); tc.taken && len(got) != 0 {
				t.Fatalf("failure of the former architect generated owner notices: %+v", got)
			}
		})
	}
}

func TestTakeoverFencesAnArchitectConflictBeforeTheReceiversLaunch(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Admitted, "in_progress", record.PullRequest{})
	confirmsConflict(t, pool, &record.BaseRules{})
	engine := readsAfter(time.Minute)
	former := treeRoleToken(t, reviveRoot, claim.RoleArchitect)
	if !conflictNoticeRowsDeliver(t, pool, engine)[former] {
		t.Fatal("the unchanged owner's queued conflict notice was not eligible before takeover")
	}
	recordedAt(t, pool, architectEffectsReceiver, architectEffectsReceiver)
	seedArchitectEffectsManager(t, pool, reviveRoot, true)
	if conflictNoticeRowsDeliver(t, pool, engine)[former] {
		t.Fatal("the former architect can still receive its queued conflict notice after takeover")
	}
}

func TestTakeoverRoutesOnlyTheUndeliveredArchitectConflictToTheReceiver(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		moved, delivered bool
	}{
		{name: "same parent"},
		{name: "changed parent", moved: true},
		{name: "already delivered", moved: true, delivered: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := seedConflictIssue(t, phase.Admitted, "in_progress", record.PullRequest{})
			confirmsConflict(t, pool, &record.BaseRules{})
			engine := readsAfter(time.Minute)
			if tc.delivered {
				conflictNoticeRowDelivered(t, pool, engine)
			}
			before := recordedPR(t, pool, reviveRoot).ConflictNotice
			if before == nil || before.Delivered != tc.delivered {
				t.Fatalf("original receipt = %+v, want a conflict assigned and delivered = %t", before, tc.delivered)
			}
			recordedAt(t, pool, architectEffectsReceiver, architectEffectsReceiver)
			seedArchitectClaimIn(t, pool, architectEffectsReceiver, architectEffectsReceiver, 2, supervise.StateReady, "")
			seedArchitectEffectsManager(t, pool, reviveRoot, tc.moved)
			receiver := architectEffectsReceiver
			if tc.moved && !tc.delivered {
				const sibling = "LEGION-302"
				recordedAt(t, pool, sibling, architectEffectsReceiver)
				seedArchitectClaimIn(t, pool, architectEffectsReceiver, sibling, 2, supervise.StateReady, "")
				applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: sibling, Role: claim.RoleArchitect, Launch: 2})
				if state := recordedPR(t, pool, reviveRoot).ConflictNotice; state == nil || *state != *before {
					t.Fatalf("the launch of an unrelated sub-architect changed the receipt to %+v, want %+v", state, before)
				}
				receiver = "LEGION-303"
				recordedAt(t, pool, receiver, architectEffectsReceiver)
				seedArchitectClaimIn(t, pool, architectEffectsReceiver, receiver, 2, supervise.StateReady, "")
				execSQL(t, pool, `update issues set parent = $2 where key = $1`, reviveRoot, receiver)
			}
			applyRefusingNothing(t, pool, engine, intake.ClaimReady{Issue: receiver, Role: claim.RoleArchitect, Launch: 2})
			after := recordedPR(t, pool, reviveRoot).ConflictNotice
			if tc.delivered {
				if after == nil || *after != *before || len(conflictDeliveries(t, pool)) != 0 {
					t.Fatalf("takeover changed or repeated the delivered receipt: before %+v, after %+v", before, after)
				}
				return
			}
			to := claim.Token(treeRoleToken(t, receiver, claim.RoleArchitect))
			want := *before
			want.Owner = to
			if after == nil || *after != want {
				t.Fatalf("undelivered conflict assignment = %+v, want %+v", after, want)
			}
			notices := conflictDeliveries(t, pool)
			if len(notices) != 2 || notices[1].Repo != "sjawhar/legion" || notices[1].Number != 42 ||
				notices[1].Head != conflictHead || notices[1].Generation != 1 || notices[1].Phase != phase.Admitted || notices[1].SentLaunch != 2 {
				t.Fatalf("conflict notices = %+v, want the original row and one to launch 2 for the same pull request and run", notices)
			}
			if sends := conflictNoticeRowsDeliver(t, pool, engine); sends[string(before.Owner)] || !sends[string(to)] {
				t.Fatalf("conflict notices eligible to send = %v, want only %s", sends, to)
			}
			if tc.moved {
				// A publish already in flight can return its receipt after the transfer. The new
				// row is on the same issue's lane and must not repeat that delivery.
				applyInTx(t, pool, engine, func(ctx context.Context, tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `delete from outbox where issue = $1 and payload->>'role' = $2
						and kind = 'role_message' and payload->'conflict' is not null`, reviveRoot, before.Owner); err != nil {
						return err
					}
					return ConflictNoticeEnded(ctx, engine.store, tx, reviveRoot, notices[0], before.Owner, true, 1, 0, engine.now())
				})
				if sends := conflictNoticeRowsDeliver(t, pool, engine); len(sends) != 1 || sends[string(to)] {
					t.Fatalf("after the older publish reached its recipient, deliveries = %v, want the new row to deliver nothing", sends)
				}
				received := recordedPR(t, pool, reviveRoot).ConflictNotice
				if received == nil || received.Owner != before.Owner || !received.Delivered || received.SentLaunch != 1 {
					t.Fatalf("late receipt = %+v, want the first actual delivery to %s at launch 1", received, before.Owner)
				}
			}
		})
	}
}
