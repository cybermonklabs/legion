package workflow

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func heldRoot(t *testing.T) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	move(t, pool, engine, root.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	mustTake(t, "the owner's stop of task a", applyFacts(t, pool, engine)("stop", ownersStop(t, root, "a")))
	held := issueOf(t, pool, engine, root.Key)
	if held.Phase != phase.Held || !record.HeldFor(held, record.HoldTaskStopped) || held.Hold.From != phase.Implementing {
		t.Fatalf("the premise: %s stands in %s with hold %+v, want held from implementing for its stopped task", root.Key, held.Phase, held.Hold)
	}
	seedClaimTurn(t, pool, root.Key, claim.RoleArchitect, "last_turn_start")
	seedClaimTurn(t, pool, root.Key, claim.RoleImplementer, "")
	return pool, engine, held
}

func seedClaimTurn(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, column string) {
	t.Helper()
	token := treeRoleToken(t, issue, role)
	if _, err := pool.Exec(t.Context(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, $3, 1, '', '', 'ready', 0, 0, 0, 0) on conflict (token) do nothing`,
		token, issue, string(role)); err != nil {
		t.Fatalf("seed the %s claim of %s: %v", role, issue, err)
	}
	if column == "" {
		return
	}
	if _, err := pool.Exec(t.Context(), `update claims set `+column+` = $2 where token = $1`, token, stepClock); err != nil {
		t.Fatalf("stamp a turn of the %s claim of %s in %s: %v", role, issue, column, err)
	}
}

func branchesRead(branches ...string) *intake.BranchesRead {
	read := &intake.BranchesRead{}
	for _, branch := range branches {
		read.Branches = append(read.Branches, intake.BranchRead{Branch: branch})
	}
	return read
}

func TestAnArchitectClosesItsHeldRootWhoseWorkNeverRan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		arrange  func(t *testing.T, pool *pgxpool.Pool)
		branches []string
	}{
		{name: "its task on the issue's own branch", branches: []string{"legion/LEGION-208"}},
		{name: "its task on a branch of its own", arrange: func(t *testing.T, pool *pgxpool.Pool) {
			seedTaskBranch(t, pool, "LEGION-208", "a", "legion/LEGION-208.a")
		}, branches: []string{"legion/LEGION-208", "legion/LEGION-208.a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := heldRoot(t)
			if tc.arrange != nil {
				tc.arrange(t, pool)
			}

			mustTake(t, "the architect's close of its held root", applyFacts(t, pool, engine)("close",
				intake.CloseRoot{Issue: root.Key, Reason: "the person answered: close it", Branches: branchesRead(tc.branches...)}))

			got := issueOf(t, pool, engine, root.Key)
			if got.Phase != phase.Done || got.Status != record.DoneStatus || got.LingerUntil == nil {
				t.Fatalf("%s after the close stands in %s, status %s, linger %v; want done, parked in done, lingering", root.Key, got.Phase, got.Status, got.LingerUntil)
			}
			var write record.StatusWrite
			if err := pool.QueryRow(t.Context(), `select payload->>'kind', payload->>'status', payload->>'observedStatus', payload->>'reason',
				coalesce((payload->>'closeGeneration')::bigint, 0) from outbox where kind = 'dispatch_status'`).
				Scan(&write.Kind, &write.Status, &write.ObservedStatus, &write.Reason, &write.CloseGeneration); err != nil {
				t.Fatalf("read the close's status write: %v", err)
			}
			if want := record.CloseStatusWrite(record.DoneStatus, "in_progress", "Closed by its architect before its work ran: the person answered: close it", 1); write != want {
				t.Fatalf("the status write %+v, want %+v", write, want)
			}
			assertOutboxCount(t, pool, "linger_close", 1)
		})
	}
}

func TestAnArchitectClosesItsHeldRootWhoseWorkRanWithNoPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, pool *pgxpool.Pool)
		held    *intake.BranchesRead
	}{
		{name: "its implementer began a turn, by the supervisor's stamp", arrange: func(t *testing.T, pool *pgxpool.Pool) {
			seedClaimTurn(t, pool, "LEGION-208", claim.RoleImplementer, "last_turn_start")
		}, held: branchesRead("legion/LEGION-208")},
		{name: "its implementer began a turn, by its step record", arrange: func(t *testing.T, pool *pgxpool.Pool) {
			seedClaimTurn(t, pool, "LEGION-208", claim.RoleImplementer, "turn_started_at")
		}, held: branchesRead("legion/LEGION-208")},
		{name: "its branch holds commits whose changes main holds",
			held: &intake.BranchesRead{Branches: []intake.BranchRead{{Branch: "legion/LEGION-208", Ahead: 2, InBase: true}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := heldRoot(t)
			mirrorIssue(t, pool, root.Key, "in_progress", "legion")
			if tc.arrange != nil {
				tc.arrange(t, pool)
			}

			mustTake(t, "the architect's close of its held root", applyFacts(t, pool, engine)("close",
				intake.CloseRoot{Issue: root.Key, Reason: "no change is needed", Branches: tc.held}))

			assertClosedByItsArchitect(t, pool, engine, root.Key,
				"Closed by its architect after its work started, with no pull request ever opened: no change is needed")
		})
	}
}

func TestCloseRootRefusesAHeldRootWithWorkLeftOrUnreadBranches(t *testing.T) {
	t.Parallel()
	own := branchesRead("legion/LEGION-208")
	for _, tc := range []struct {
		name    string
		arrange func(t *testing.T, pool *pgxpool.Pool)
		held    *intake.BranchesRead
		code    string
		says    string
	}{
		{name: "its branch holds a commit main lacks",
			held: &intake.BranchesRead{Branches: []intake.BranchRead{{Branch: "legion/LEGION-208", Ahead: 1, Head: headOne}}},
			code: "CLOSE_AFTER_PHASE_STARTED", says: "its branch legion/LEGION-208 holds 1 commit its base lacks, at " + headOne + ", which the close would leave behind"},
		{name: "a pull request is open on its branch",
			held: &intake.BranchesRead{Branches: []intake.BranchRead{{Branch: "legion/LEGION-208", OpenPullRequests: []int{42}}}},
			code: "CLOSE_AFTER_PHASE_STARTED", says: "pull request #42 is open on legion/LEGION-208"},
		{name: "the record holds an open pull request of it", arrange: func(t *testing.T, pool *pgxpool.Pool) {
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
				Branch: claim.IssueBranch("LEGION-208"), HeadSHA: "head", Failing: []string{}})
		}, held: own, code: "CLOSE_AFTER_PHASE_STARTED", says: "sjawhar/legion#42 is open"},
		{name: "the route read no branch", code: "CLOSE_BRANCHES_UNREAD", says: "legion/LEGION-208"},
		{name: "the route read none of a task's own branch", arrange: func(t *testing.T, pool *pgxpool.Pool) {
			seedTaskBranch(t, pool, "LEGION-208", "a", "legion/LEGION-208.a")
		}, held: own, code: "CLOSE_BRANCHES_UNREAD", says: "legion/LEGION-208.a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := heldRoot(t)
			mirrorIssue(t, pool, root.Key, "in_progress", "legion")
			if tc.arrange != nil {
				tc.arrange(t, pool)
			}

			result := applyFacts(t, pool, engine)("close", intake.CloseRoot{Issue: root.Key, Reason: "moot", Branches: tc.held})
			if result.Refusal == nil || result.Refusal.Code != tc.code || !strings.Contains(result.Refusal.Message, tc.says) {
				t.Fatalf("the close = %+v, want refused %s saying %q", result.Refusal, tc.code, tc.says)
			}
			if got := issueOf(t, pool, engine, root.Key); got.Phase != phase.Held || got.LingerUntil != nil {
				t.Fatalf("%s after the refused close stands in %s, linger %v; want it still held", root.Key, got.Phase, got.LingerUntil)
			}
			assertOutboxCount(t, pool, "linger_close", 0)
		})
	}
}
