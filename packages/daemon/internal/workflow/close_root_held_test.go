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

// heldRoot is LEGION-208 held from implementing for its task a, which its owner stopped before
// its implementer began a turn, with no pull request: the shape of the root of
// dispatch://INFRA-3570, whose person answered "Close it". The implementer's claim stands,
// launched and never in a turn; the
// tree's architect, whose turns are the architect's and no worker's, has had one.
func heldRoot(t *testing.T, separateBranch bool) (*pgxpool.Pool, *Engine, record.Issue) {
	t.Helper()
	pool := migratedPool(t)
	engine := returnEngine()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	if separateBranch {
		// The completed prerequisite took the issue's branch. Starting a gives it its own.
		seedTasks(t, pool, root.Key, root.Generation,
			planTask{id: "base", steps: []string{"implementer:base"}, agents: []claim.Agent{"base"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "a", steps: []string{"implementer", "reviewer"}, agents: []claim.Agent{"implementer", "reviewer"}, needs: []string{"base"}, state: record.TaskWaiting})
	} else {
		seedStepsPlan(t, pool, root.Key, root.Generation, "implementer", "reviewer")
	}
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

// seedClaimTurn records the claim of role on issue, launched and ready, and where column names
// one of the two stamps of a turn's start (claims.last_turn_start, claims.turn_started_at), a turn
// of its agent began at stepClock.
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

// branchesRead is the close_root route's read of GitHub where each of branches holds no commit
// main lacks and no open pull request.
func branchesRead(branches ...string) *intake.HeldRead {
	read := &intake.HeldRead{}
	for _, branch := range branches {
		read.Branches = append(read.Branches, intake.BranchRead{Branch: branch})
	}
	return read
}

// A person decided to end a root held for a task its owner stopped before its implementer began a
// turn (dispatch://INFRA-3570: the person's "Close it", a session's done set back by the daemon,
// and the architect's close_root refused 409 CLOSE_AFTER_PHASE_STARTED). Its architect's close_root
// now ends the tree, as for a root that started no phase: no worker of the root ever began a turn,
// the route's read of GitHub shows no branch of its plan holding a commit main lacks and no open
// pull request on one, and the record holds no open pull request of it. The reason is posted as
// the close's status row, done is written over the status the record kept, and the tree lingers.
// The architect's own turns are no worker's. A task on a branch of its own is read there too.
func TestAnArchitectClosesItsHeldRootWhoseWorkNeverRan(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		separateBranch bool
		branches       []string
	}{
		{name: "its task on the issue's own branch", branches: []string{"legion/LEGION-208"}},
		{name: "its task on a branch of its own", separateBranch: true,
			branches: []string{"legion/LEGION-208", "legion/LEGION-208.a"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := heldRoot(t, tc.separateBranch)

			mustTake(t, "the architect's close of its held root", applyFacts(t, pool, engine)("close",
				intake.CloseRoot{Issue: root.Key, Reason: "the person answered: close it", Held: branchesRead(tc.branches...)}))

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

// Every other held root keeps the refusal. A worker of it began a turn, by either stamp of a
// turn's start; a branch of its plan holds a commit main lacks; a pull request is open on one, as
// GitHub lists it; or the record holds an open pull request of the root. Each such root ends
// through its workflow or a person, and close_root refuses it CLOSE_AFTER_PHASE_STARTED, naming
// what ran. A close whose route read no branch, or none of a branch the root's plan names now,
// judges nothing it read, and is refused CLOSE_BRANCHES_UNREAD for the architect to close again.
// Each refusal leaves the root held, and queues no close and no linger.
func TestCloseRootRefusesAHeldRootWhoseWorkRanOrWentUnread(t *testing.T) {
	t.Parallel()
	own := branchesRead("legion/LEGION-208")
	for _, tc := range []struct {
		name           string
		arrange        func(t *testing.T, pool *pgxpool.Pool)
		separateBranch bool
		held           *intake.HeldRead
		code           string
		says           string
	}{
		{name: "its implementer began a turn, by the supervisor's stamp", arrange: func(t *testing.T, pool *pgxpool.Pool) {
			seedClaimTurn(t, pool, "LEGION-208", claim.RoleImplementer, "last_turn_start")
		}, held: own, code: "CLOSE_AFTER_PHASE_STARTED", says: "legion-legion-legion-208-implementer began a turn"},
		{name: "its implementer began a turn, by its step record", arrange: func(t *testing.T, pool *pgxpool.Pool) {
			seedClaimTurn(t, pool, "LEGION-208", claim.RoleImplementer, "turn_started_at")
		}, held: own, code: "CLOSE_AFTER_PHASE_STARTED", says: "legion-legion-legion-208-implementer began a turn"},
		{name: "its branch holds a commit main lacks",
			held: &intake.HeldRead{Branches: []intake.BranchRead{{Branch: "legion/LEGION-208", Ahead: 1}}},
			code: "CLOSE_AFTER_PHASE_STARTED", says: "legion/LEGION-208 holds 1 commit main lacks"},
		{name: "a pull request is open on its branch",
			held: &intake.HeldRead{Branches: []intake.BranchRead{{Branch: "legion/LEGION-208", OpenPullRequests: []int{42}}}},
			code: "CLOSE_AFTER_PHASE_STARTED", says: "pull request #42 is open on legion/LEGION-208"},
		{name: "the record holds an open pull request of it", arrange: func(t *testing.T, pool *pgxpool.Pool) {
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42,
				Branch: claim.IssueBranch("LEGION-208"), HeadSHA: "head", Failing: []string{}})
		}, held: own, code: "CLOSE_AFTER_PHASE_STARTED", says: "sjawhar/legion#42 is open"},
		{name: "the route read no branch", code: "CLOSE_BRANCHES_UNREAD", says: "legion/LEGION-208"},
		{name: "the route read none of a task's own branch", separateBranch: true,
			held: own, code: "CLOSE_BRANCHES_UNREAD", says: "legion/LEGION-208.a"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine, root := heldRoot(t, tc.separateBranch)
			if tc.arrange != nil {
				tc.arrange(t, pool)
			}

			result := applyFacts(t, pool, engine)("close", intake.CloseRoot{Issue: root.Key, Reason: "moot", Held: tc.held})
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
