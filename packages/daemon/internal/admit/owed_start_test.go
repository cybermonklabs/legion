package admit

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type midPhaseStart struct {
	role      claim.Role
	task      string
	needsSlot bool
	claimable bool
	news      bool
}

func startsOf(t *testing.T, pool *pgxpool.Pool, issue string) []midPhaseStart {
	t.Helper()
	return startsOfForProject(t, pool, testProject, issue)
}

func startsOfForProject(t *testing.T, pool *pgxpool.Pool, project, issue string) []midPhaseStart {
	t.Helper()
	var rows []midPhaseStart
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		due, err := record.NewStore().DueRows(ctx, tx, project, issue, []record.OutboxKind{record.OutboxKindSupervise}, fixedNow)
		if err != nil {
			t.Fatalf("list what a lane may run for %s: %v", issue, err)
		}
		runnable := make(map[int64]struct{}, len(due))
		for _, row := range due {
			runnable[row.ID] = struct{}{}
		}
		all, err := tx.Query(ctx, `select id, coalesce(payload->>'role', ''), coalesce(payload->>'task', ''),
			coalesce(payload->>'needsSlot', '') = 'true', coalesce(payload->>'news', '') = 'true'
			from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issue)
		if err != nil {
			t.Fatalf("list the starts of %s: %v", issue, err)
		}
		defer all.Close()
		for all.Next() {
			var id int64
			var row midPhaseStart
			if err := all.Scan(&id, &row.role, &row.task, &row.needsSlot, &row.news); err != nil {
				t.Fatalf("scan a start of %s: %v", issue, err)
			}
			_, row.claimable = runnable[id]
			rows = append(rows, row)
		}
		if err := all.Err(); err != nil {
			t.Fatalf("read the starts of %s: %v", issue, err)
		}
	})
	return rows
}

func runBranchRows(t *testing.T, pool *pgxpool.Pool, issues ...string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx := context.Background()
		rows, err := tx.Query(ctx, `select id from outbox where kind = 'issue_branch' and issue = any($1) order by id`, issues)
		if err != nil {
			t.Fatalf("list the branch rows of %v: %v", issues, err)
		}
		var ids []int64
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				t.Fatalf("scan a branch row: %v", err)
			}
			ids = append(ids, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			t.Fatalf("read the branch rows of %v: %v", issues, err)
		}
		if len(ids) != len(issues) {
			t.Fatalf("the branch rows of %v are %v, want one each: every member past admitted gets one", issues, ids)
		}
		for _, id := range ids {
			if err := record.NewStore().FinishOutbox(ctx, tx, id, ""); err != nil {
				t.Fatalf("finish the branch row %d: %v", id, err)
			}
		}
	})
}

func midPhaseChild(t *testing.T, pool *pgxpool.Pool, root, key string, stands phase.Phase, status string) claim.Token {
	t.Helper()
	parent := root
	putIssue(t, pool, record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: key, Tree: root, Parent: &parent, Phase: stands, Generation: 1, Status: status, DispatchStatus: status, Rank: key, LastDispatchSeq: 1})
	role := recordtest.LineRole(stands)
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, key, role)
	if err != nil {
		t.Fatal(err)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().PutPhase(context.Background(), tx, record.PhaseRow{Issue: key, Role: role, Claim: token}); err != nil {
			t.Fatalf("seed the %s's row of %s: %v", role, key, err)
		}
	})
	putClaimRow(t, pool, root, key, "", role, 1, "suspended")
	return token
}

func TestAReadmittedTreesMidPhaseChildrenEachWaitForTheirOwnSlot(t *testing.T) {
	t.Parallel()
	const root, testing_, retro = "LEGION-208", "LEGION-209", "LEGION-211"
	pool := migratedPool(t)
	admission := newAdmission(t, 1, nil)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Linger: time.Hour,
		Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	putIssue(t, pool, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: "root", Tree: root, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "A", LastDispatchSeq: 1})
	confirmNeverMerged(t, pool, root)
	tester := midPhaseChild(t, pool, root, testing_, phase.Testing, "in_progress")
	implementer := midPhaseChild(t, pool, root, retro, phase.Retro, "retro")

	apply(t, pool, admission, "readmit", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: "root", Rank: "A", HandedOver: handed}, engine)

	if again := issue(t, pool, root); again.Generation != 2 || again.Phase != phase.Admitted || again.Status != "in_progress" {
		t.Fatalf("the re-admitted root = %#v, want generation 2 at admitted, in_progress", again)
	}
	var written string
	if err := pool.QueryRow(context.Background(), `select coalesce((select payload->>'status' from outbox
		where kind = 'dispatch_status' and issue = $1 order by id desc limit 1), '')`, root).Scan(&written); err != nil {
		t.Fatalf("read the root's Dispatch status write: %v", err)
	}
	if written != "in_progress" {
		t.Fatalf("the root's Dispatch status write says %q, want in_progress", written)
	}
	if !holdsSlot(t, pool, root) || holdsSlot(t, pool, testing_) || holdsSlot(t, pool, retro) {
		t.Fatalf("the slots are %#v, want the root's alone while the cap is one", slots(t, pool))
	}
	runBranchRows(t, pool, testing_, retro)
	for child, want := range map[string]struct {
		role  claim.Role
		phase phase.Phase
		waits bool
	}{testing_: {role: claim.RoleTester, phase: phase.Testing, waits: true}, retro: {role: claim.RoleImplementer, phase: phase.Retro}} {
		if stands := issue(t, pool, child); stands.Phase != want.phase || stands.Generation != 1 {
			t.Fatalf("%s stands at %s on generation %d, want its own phase on its own generation", child, stands.Phase, stands.Generation)
		}
		entry, work := entryOf(t, pool, child, want.role)
		if entry != 1 || work == "" {
			t.Fatalf("the %s's row of %s is at entry %d naming the work %q, want the first entry of this run carrying the task its start hands the role",
				want.role, child, entry, work)
		}
		starts := startsOf(t, pool, child)
		if len(starts) != 1 || starts[0].role != want.role || starts[0].task == "" {
			t.Fatalf("the starts of %s = %+v, want the %s one, carrying its resume task: the only role of it that has run is the one whose phase it stands in",
				child, starts, want.role)
		}
		if starts[0].needsSlot != want.waits || starts[0].claimable == want.waits {
			t.Fatalf("the start of %s = %+v, want it marked for a slot = %t and claimable = %t: a start waits for the row its phase keeps, and runs at once where its phase keeps none",
				child, starts[0], want.waits, !want.waits)
		}
	}
	for token, state := range claimStates(t, pool) {
		if state != string(supervise.StateSuspended) {
			t.Fatalf("the claim %s is %s, want it as the tree's close left it: the promotion resumes nothing itself, its start rows do", token, state)
		}
	}
	var pending int
	if err := pool.QueryRow(context.Background(), "select count(*) from pending_task_deliveries").Scan(&pending); err != nil {
		t.Fatalf("count the pending deliveries: %v", err)
	}
	if pending != 0 {
		t.Fatalf("%d deliveries are pending, want none: each child's task waits in the outbox", pending)
	}
	assertMidPhaseChildrenAreNotStranded(t, pool, root, map[string]claim.Token{testing_: tester, retro: implementer})

	takeSlot(t, pool, testing_)
	for _, row := range startsOf(t, pool, testing_) {
		if !row.claimable {
			t.Fatalf("the start %+v of %s is still held, want its slot to have freed it", row, testing_)
		}
	}
}

func assertMidPhaseChildrenAreNotStranded(t *testing.T, pool *pgxpool.Pool, root string, workers map[string]claim.Token) {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	var claims []supervise.Claim
	for child, token := range workers {
		stands := issue(t, pool, child)
		c := supervise.Claim{Token: token, Project: project, Tree: root, Issue: child, Role: recordtest.LineRole(stands.Phase),
			Generation: 1, State: supervise.StateSuspended}
		claims = append(claims, c)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		stranded, err := workflow.Stranded(context.Background(), tx, record.NewStore(), testProject, nil, claims, nil, fixedNow)
		if err != nil {
			t.Fatalf("read the stranded claims: %v", err)
		}
		if len(stranded) != 0 {
			t.Fatalf("Stranded names %+v, want nothing: each start is queued, held for its issue's slot", stranded)
		}
	})
}

func entryOf(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role) (int64, string) {
	t.Helper()
	if role == claim.RoleArchitect {
		row := phaseRow(t, pool, issue, role)
		return row.Entry, row.EntryTask
	}
	run := entryRun(t, pool, issue, role)
	return run.Entry.Entry, run.Entry.Task
}
