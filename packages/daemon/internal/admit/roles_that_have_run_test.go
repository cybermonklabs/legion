package admit

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// A re-admitted tree brings back the roles of its members that have run, and no others. The claim
// row is what says a role has run: a re-admission clears the generation's facts and never a claim
// (workflow.Engine.ClearTreeGeneration touches pull_requests, phases and design_gates), and a
// claim's token carries no generation (claim.NewToken), so the row outlives the generation that
// wrote it — which is why every state here asserts that the rows it seeded are still there after
// the re-admission. A role that holds none has never run, and a session started for it would hold
// no transcript and no task, so nothing but a message could ever wake it: it is not started at all.
//
// The five states are the member mid-phase, the member in a phase with no worker of its own, the
// re-admitted root itself, the member whose phase worker never ran, and the member waiting in
// awaiting_children, of which no role is brought back whatever has run.
//
// What the old behaviour was: the first two states' assertion that a role holding no claim row has
// no start row at all ("want no start row at all"). Before this rule, startMidPhaseMembers
// enqueued a task-less start for every role of every mid-phase member with no claim test at all,
// so each of those states found rows for the reviewer, the merger and the member's own
// sub-architect too. The third state passed then as it does now, because the pass over members
// already skips one standing at admitted, and the fourth exercises the owner's branch, which this
// rule leaves gated by workflow.StartFor alone.
func TestAReAdmissionStartsOnlyRolesThatHaveRun(t *testing.T) {
	t.Parallel()
	const root, member = "LEGION-208", "LEGION-209"
	readmission := intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "A", HandedOver: handed}

	seedTree := func(t *testing.T, pool *pgxpool.Pool, stands phase.Phase, status string) {
		t.Helper()
		putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
			Title: "root", Tree: root, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A", LastDispatchSeq: 1})
		confirmNeverMerged(t, pool, root)
		if stands == "" {
			return
		}
		parent := root
		putIssue(t, pool, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
			Title: "member", Tree: root, Parent: &parent, Phase: stands, Generation: 1, Status: status, DispatchStatus: status,
			Rank: "B", LastDispatchSeq: 1})
	}

	hasRun := func(t *testing.T, pool *pgxpool.Pool, key string, roles ...claim.Role) []claim.Token {
		t.Helper()
		tokens := make([]claim.Token, 0, len(roles))
		for _, role := range roles {
			tokens = append(tokens, putWorkerClaim(t, pool, root, key, role, 1, supervise.StateSuspended, supervise.SuspendedByDaemon))
		}
		return tokens
	}

	survived := func(t *testing.T, pool *pgxpool.Pool, tokens []claim.Token) {
		t.Helper()
		states := claimStates(t, pool)
		for _, token := range tokens {
			state, kept := states[string(token)]
			if !kept || state != string(supervise.StateSuspended) {
				t.Fatalf("the claim %s reads %q, kept=%v after the re-admission; want the suspended row seeded before it, which no generation clears", token, state, kept)
			}
		}
	}

	startRows := func(t *testing.T, pool *pgxpool.Pool, key string) map[claim.Role]midPhaseStart {
		t.Helper()
		rows := make(map[claim.Role]midPhaseStart)
		for _, row := range startsOf(t, pool, key) {
			if _, twice := rows[row.role]; twice {
				t.Fatalf("%s holds more than one start row for its %s: %+v", key, row.role, startsOf(t, pool, key))
			}
			rows[row.role] = row
		}
		return rows
	}

	assertBroughtBack := func(t *testing.T, rows map[claim.Role]midPhaseStart, roles ...claim.Role) {
		t.Helper()
		for _, role := range roles {
			row, started := rows[role]
			if !started || row.task != "" || row.needsSlot || !row.claimable {
				t.Fatalf("the %s of %s was started with %+v (started=%v), want one start carrying no task and claimable at once", role, member, row, started)
			}
		}
	}

	assertNeverStarted := func(t *testing.T, rows map[claim.Role]midPhaseStart, roles ...claim.Role) {
		t.Helper()
		for _, role := range roles {
			if row, started := rows[role]; started {
				t.Fatalf("the %s of %s was started with %+v, want no start row at all: it holds no claim row, so it has never run", role, member, row)
			}
		}
	}

	assertCarriesThePhase := func(t *testing.T, rows map[claim.Role]midPhaseStart, role claim.Role) {
		t.Helper()
		row, started := rows[role]
		if !started || row.task == "" || !row.needsSlot || row.claimable {
			t.Fatalf("the %s of %s was started with %+v (started=%v), want its resume task on the one row that waits for the slot", role, member, row, started)
		}
	}

	assertArchitectStarted := func(t *testing.T, pool *pgxpool.Pool, want string) {
		t.Helper()
		rows := startRows(t, pool, root)
		architect, started := rows[claim.RoleArchitect]
		if len(rows) != 1 || !started || architect.task != want || architect.needsSlot {
			t.Fatalf("the re-admitted root's starts are %+v, want the architect's alone, carrying %q and waiting for no slot", rows, want)
		}
	}

	newEngine := func() *workflow.Engine {
		return workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	}

	t.Run("a mid-phase member brings back the roles that have run", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		seedTree(t, pool, phase.Testing, "in_progress")
		tokens := hasRun(t, pool, member, claim.RoleTester, claim.RolePlanner, claim.RoleImplementer)

		apply(t, pool, admission, "readmit", readmission, newEngine())

		runBranchRows(t, pool, member)
		rows := startRows(t, pool, member)
		assertBroughtBack(t, rows, claim.RolePlanner, claim.RoleImplementer)
		assertNeverStarted(t, rows, claim.RoleReviewer, claim.RoleMerger, claim.RoleArchitect)
		assertCarriesThePhase(t, rows, claim.RoleTester)
		assertArchitectStarted(t, pool, architectStart(t, pool, admission, root, ""))
		survived(t, pool, tokens)
	})

	t.Run("a member in a phase with no worker of its own", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		seedTree(t, pool, phase.Accepting, "needs_review")
		tokens := hasRun(t, pool, member, claim.RoleTester, claim.RolePlanner, claim.RoleImplementer)

		apply(t, pool, admission, "readmit", readmission, newEngine())

		runBranchRows(t, pool, member)
		rows := startRows(t, pool, member)
		assertBroughtBack(t, rows, claim.RoleTester, claim.RolePlanner, claim.RoleImplementer)
		assertNeverStarted(t, rows, claim.RoleReviewer, claim.RoleMerger, claim.RoleArchitect)
		if len(rows) != 3 {
			t.Fatalf("the member's starts in accepting are %+v, want the three roles that have run and nothing waiting for a slot", rows)
		}
		assertArchitectStarted(t, pool, architectStart(t, pool, admission, root, ""))
		survived(t, pool, tokens)
	})

	t.Run("the re-admitted root standing at admitted", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		seedTree(t, pool, "", "")
		tokens := hasRun(t, pool, root, claim.Roles...)

		apply(t, pool, admission, "readmit", readmission, newEngine())

		if again := issue(t, pool, root); again.Generation != 2 || again.Phase != phase.Admitted {
			t.Fatalf("the re-admitted root = %#v, want generation 2 standing at admitted", again)
		}
		assertArchitectStarted(t, pool, architectStart(t, pool, admission, root, ""))
		survived(t, pool, tokens)
	})

	t.Run("a member whose phase worker has never run", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		seedTree(t, pool, phase.Testing, "in_progress")
		tokens := hasRun(t, pool, member, claim.RolePlanner)

		apply(t, pool, admission, "readmit", readmission, newEngine())

		runBranchRows(t, pool, member)
		rows := startRows(t, pool, member)
		assertCarriesThePhase(t, rows, claim.RoleTester)
		assertBroughtBack(t, rows, claim.RolePlanner)
		assertArchitectStarted(t, pool, architectStart(t, pool, admission, root, ""))
		survived(t, pool, tokens)
	})

	t.Run("a member waiting on its children", func(t *testing.T) {
		pool := migratedPool(t)
		admission := newAdmission(t, 1, nil)
		seedTree(t, pool, "", "")
		parent, waited := root, fixedNow.Add(-2*time.Hour)
		held := record.ChildrenWait{Start: phase.Implementing, Task: "Continue member. Issue: LEGION-209. Phase: implementing.",
			Reason: "a review asked for changes, while these Dispatch children of LEGION-209 were open: LEGION-210 (backlog)", Since: waited}
		putIssue(t, pool, record.Issue{Key: member, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
			Title: "member", Tree: root, Parent: &parent, Phase: phase.AwaitingChildren, Generation: 1, Status: "in_progress",
			DispatchStatus: "in_progress", Rank: "B", LastDispatchSeq: 1, ChildrenWait: &held, ChildrenWaitedAt: &waited})
		seedMirrorChild(t, pool, "LEGION-210", "backlog", member)
		tokens := hasRun(t, pool, member, claim.Roles...)

		apply(t, pool, admission, "readmit", readmission, newEngine())

		runBranchRows(t, pool, member)
		if rows := startRows(t, pool, member); len(rows) != 0 {
			t.Fatalf("the starts of %s = %+v, want none: no role of a waiting parent is brought back", member, rows)
		}
		if got := issue(t, pool, member); got.Phase != phase.AwaitingChildren || got.ChildrenWait == nil || got.ChildrenWait.Task != held.Task {
			t.Fatalf("%s after the re-admission = phase %s, held start %+v; want it waiting still with the start it held", member, got.Phase, got.ChildrenWait)
		}
		assertArchitectStarted(t, pool, architectStart(t, pool, admission, root, ""))
		survived(t, pool, tokens)
	})
}
