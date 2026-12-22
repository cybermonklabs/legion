package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func makeQueuedReleaseStartUnreadable(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, retroRun string) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update outbox set payload = payload || '{"crit":["probe-unknown"]}'::jsonb
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'role' = $2
		  and coalesce(payload->>'retroRun', '') = $3`, issue, string(role), retroRun)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make %s's queued %s start unreadable: %d rows, %v; want one", issue, role, tag.RowsAffected(), err)
	}
}

func TestTheBootKeepsTheQueuedStartOfAReleaseStoppedClaim(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		look, unreadable bool
	}{
		{name: "ordinary readable"},
		{name: "ordinary unreadable", unreadable: true},
		{name: "look readable", look: true},
		{name: "look unreadable", look: true, unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, pool := t.Context(), migratedPool(t)
			const root = "LEGION-208"
			const role = claim.RoleTester
			engine := testEngine(config.DesignGateRootIssues, nil)
			seedIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
				Tree: root, Project: "LEGION", Title: "root", Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "U", HandedOver: true})
			seedSlot(t, pool, record.Slot{Issue: root, Index: 0})
			issue := root
			start := record.ReleaseStoppedStart(root, role, "", 1)
			if tc.look {
				issue = "LEGION-212"
				seedIssue(t, pool, record.Issue{Key: issue, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
					Tree: root, Project: "LEGION", Title: "closed", Phase: phase.Done, Generation: 1, Status: "done", Rank: "V"})
				opened := engine.now().Add(-time.Hour)
				const lookID = "LOOKIDOFLEGION212LOOKTWO00"
				putProductionCheck(t, pool, record.ProductionCheck{
					Issue: issue, Project: "LEGION", Tree: root, Repo: "acme/widgets", Number: 12, MergeSHA: "merge-12",
					OpenedAt: opened, BoundAt: opened.Add(24 * time.Hour), Role: role, Looks: 2, LookOpen: true,
					LookWakeAt: &opened, LastWakeKind: wakeMerge, LastWakeDetail: "merge-12", LastWakeAt: &opened,
					LookID: lookID, LookIDLook: 2, LookIDOpenedAt: opened,
				})
				start.CheckLook, start.CheckOpenedAt, start.LookID = 2, opened, lookID
			}
			seedReleaseStopped(t, pool, issue, role, 0)
			seedRecord(t, pool, func(tx pgx.Tx) error {
				row, err := record.NewOutboxRow(issue, start, time.Now())
				if err != nil {
					return err
				}
				return record.NewStore().Enqueue(ctx, tx, row)
			})
			if tc.unreadable {
				makeQueuedReleaseStartUnreadable(t, pool, issue, role, "")
			}
			if _, err := intake.ApplyFact(ctx, testpg.ForProject(pool), "daemon", "boot:LEGION:1", intake.DaemonBooted{Boot: 1}, engine, admissionStub{}); err != nil {
				t.Fatalf("apply the boot: %v", err)
			}
			if n := len(roleStartsOf(t, pool, issue, role)); n != 1 {
				t.Errorf("the boot left %d tester start rows, want 1: the queued start covers the claim", n)
			}
		})
	}
}

// The project release stops the architect of a closed tree's root while a retro after a close in
// that tree is open, a finding of which woke it (retroWake). The next boot starts it again while
// its tree still takes a retro's wake (OutOfWorkflowStartOf, RetroWakeOf): one start of the
// architect of the wake's kind, marked RetroWake and ruleResume, with no task, since the
// architect kept the task of the wake it was serving. It starts none once the tree's last retro
// ended over an hour ago, nor in a tree that ran no retro after a close.
func TestTheBootStartsTheRootArchitectOfAClosedTreeTheProjectReleaseStoppedWhileItTakesARetrosWake(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// started runs the child into implementing before its close, so the close opens its
		// retro, and the root's close opens the root's own, whose run started with the child's.
		started bool
		// ended, when not zero, reports both retros and moves the clock that far past them.
		ended              time.Duration
		queued, unreadable bool
		starts             bool
	}{
		{name: "a retro after a close of the tree is open", started: true, starts: true},
		{name: "the release held a readable start of the architect's wake", started: true, queued: true},
		{name: "the release held an unreadable start of the architect's wake", started: true, queued: true, unreadable: true},
		{name: "the tree's last retro ended over an hour ago", started: true, ended: time.Hour + time.Minute},
		{name: "no retro after a close in the tree"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRetroRig(t)
			r.root(t, phase.Implementing)
			r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
			if tc.started {
				r.runTo(t, "LEGION-209", phase.Implementing)
			}
			r.person(t, "LEGION-209", "done")
			r.person(t, "LEGION-208", "done")
			lingering(t, r.pool, "LEGION-208")
			if tc.ended != 0 {
				for _, retro := range []struct {
					key string
					run uint64
				}{{"LEGION-209", 3}, {"LEGION-208", 1}} {
					if result := r.report(t, retro.key, retro.run); result.Refusal != nil {
						t.Fatalf("the report of %s's retro was refused: %+v", retro.key, result.Refusal)
					}
				}
				r.at(tc.ended)
			}
			seedRunClaim(t, r.pool, "LEGION-208", claim.RoleArchitect, 1, "suspended", "project_release", "session-architect")
			if tc.queued {
				root := *issueRecord(t, r.pool, "LEGION-208")
				wake := wakeRow(root, claim.RoleArchitect, pods.WakeRoleMessage, treeRoleToken(t, root.Key, claim.RoleArchitect), 0, "")
				wake.RetroWake, wake.RuleResume = true, true
				seedRecord(t, r.pool, func(tx pgx.Tx) error {
					row, err := record.NewOutboxRow(root.Key, wake, r.clock.now)
					if err != nil {
						return err
					}
					return record.NewStore().Enqueue(t.Context(), tx, row)
				})
				if tc.unreadable {
					makeQueuedReleaseStartUnreadable(t, r.pool, root.Key, claim.RoleArchitect, "")
				}
			}

			mark := r.mark(t)
			r.apply("boot:LEGION:1", intake.DaemonBooted{Boot: 1})
			starts := startsSince(t, r.pool, "LEGION-208", mark)
			if !tc.starts {
				if len(starts) != 0 {
					t.Fatalf("the boot's starts of the closed root = %+v, want none", starts)
				}
				return
			}
			token := treeRoleToken(t, "LEGION-208", claim.RoleArchitect)
			if len(starts) != 1 {
				t.Fatalf("the boot's starts of the closed root = %+v, want the one start of its architect for the retro's wake", starts)
			}
			if start := starts[0]; start.Role != claim.RoleArchitect || !start.RetroWake || start.WakeKind != pods.WakeRoleMessage ||
				start.WakeDetail != token || start.Task != "" || !start.RuleResume || start.Phase != "" || start.RetroRun != 0 ||
				start.Entry != 0 || start.Generation != 1 || start.Tree != "LEGION-208" {
				t.Fatalf("the boot's start of the root architect = %+v, want its start at generation 1 marked RetroWake and ruleResume, of kind %s naming %s, with no task, phase, run or entry",
					start, pods.WakeRoleMessage, token)
			}
		})
	}
}
