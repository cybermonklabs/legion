package admit

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// retroAdmission is the engine and the admission the tests of the retro after a close drive, on
// the clock now points at: the default steps with the design gate off and the tester as the role
// of the production check.
func retroAdmission(now *time.Time) (*workflow.Engine, *Admission) {
	clock := func() time.Time { return *now }
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateOff.Steps(),
		ReviewRoundCap: 3, ProductionCheckRole: claim.RoleTester, Clock: clock}, nil)
	admission := New(record.NewStore(), engine, 3, testProject, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admission.now = clock
	return engine, admission
}

// startFirstPhase starts key's first phase as the admission's promotion does, in a fact of its
// own, inside the fact's transaction and settle (Admission.OpenFact and SettleFact are the
// engine's), over key's Dispatch chain as the copy holds it: the start of the issue's run, and of
// the run of each issue above it on that chain.
func startFirstPhase(t *testing.T, pool *pgxpool.Pool, engine *workflow.Engine, admission *Admission, key string) {
	t.Helper()
	stored := issue(t, pool, key)
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		ctx = admission.OpenFact(ctx)
		chains, err := record.ReadChainsOf(ctx, tx, record.NewStore(), stored.Project, []string{stored.Key})
		if err != nil {
			return err
		}
		if err := engine.StartFirstPhase(ctx, tx, stored, chains, nil); err != nil {
			return err
		}
		return admission.SettleFact(ctx, tx)
	}); err != nil {
		t.Fatalf("start the first phase of %s: %v", key, err)
	}
	if got := issue(t, pool, key); got.Phase != phase.Planning {
		t.Fatalf("%s after its first phase started stands in %s, want planning", key, got.Phase)
	}
}

// roleToken is the claim token of role on key in the test project.
func roleToken(t *testing.T, key string, role claim.Role) claim.Token {
	t.Helper()
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", testProject, err)
	}
	token, err := claim.NewToken(project, key, role)
	if err != nil {
		t.Fatalf("%s token of %s: %v", role, key, err)
	}
	return token
}

// seedWokenArchitect records key's architect claim working at generation 1, as the start of a
// retro's wake leaves it once it has relaunched the architect the issue's close retired: nothing
// of the wake is queued any longer.
func seedWokenArchitect(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		suspended_by, serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'legion', $2, $2, 'architect', 1, 'ses-architect', '', 'working', '', 1, 0, 0, 0, 0)
		on conflict (token) do update set state = excluded.state, suspended_by = excluded.suspended_by`,
		string(roleToken(t, key, claim.RoleArchitect)), key); err != nil {
		t.Fatalf("seed the woken architect of %s: %v", key, err)
	}
}

// outboxMark is the id of the newest outbox row, 0 for none: every row a later fact writes is
// newer.
func outboxMark(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from outbox`).Scan(&id); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	return id
}

// claimStopsSince is the supervise rows newer than mark that stop a claim of key, a suspend or an
// issue close, each as its op and role.
func claimStopsSince(t *testing.T, pool *pgxpool.Pool, key string, mark int64) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select payload->>'op' || ' ' || (payload->>'role') from outbox
		where issue = $1 and id > $2 and kind = $3 and payload->>'op' in ('suspend', 'issue_close') order by id`,
		key, mark, string(record.OutboxKindSupervise))
	if err != nil {
		t.Fatalf("read the claim stops of %s: %v", key, err)
	}
	stops, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the claim stops of %s: %v", key, err)
	}
	return stops
}

// retroEnd is how the retro after the close of key's run generation ended, as run_retros holds it:
// when (nil while it is open), with what outcome and by what.
func retroEnd(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) (ended *time.Time, outcome record.RetroOutcome, endedBy record.RetroEndCause) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select ended_at, outcome, ended_by from run_retros
		where issue = $1 and generation = $2 and opened_at is not null`, key, int64(generation)).Scan(&ended, &outcome, &endedBy); err != nil {
		t.Fatalf("read the retro after the close of %s run %d: %v", key, generation, err)
	}
	return ended, outcome, endedBy
}

// retroStepEnds is the step writes of key newer than the first before of them that end a retro
// step, and those that rate a plan.
func retroStepEnds(t *testing.T, pool *pgxpool.Pool, key string, before int) (ends, rated []record.StepRecord) {
	t.Helper()
	for _, write := range stepWrites(t, pool, key)[before:] {
		switch {
		case write.PlanRating != nil:
			rated = append(rated, write)
		case write.Kind == "retro" && write.EndedAt != nil:
			ends = append(ends, write)
		}
	}
	return ends, rated
}

// A person's todo on a root a person closed returns it to work (ReturnToWork: a person's done
// keeps the phase it stood in, R20 of dispatch://INFRA-3320), and the retro Legion runs after the
// root's close, still open, ends there (P10 of dispatch://INFRA-5602): its step row ends stopped
// with no rating, as a child's todo ends it (the workflow's TestATodoOnAClosedIssueEndsItsOpenRetro),
// and the run's record ends stopped by the todo. The root's run started at its first phase, which
// the admission's own start of it (workflow.Engine.StartFirstPhase) began, and its close owed that
// run its retro. The returned root stands in planning in the same run, generation 1.
//
// A retro's wake has brought the root's architect back, as a gate root's architect a finding
// wakes, and the retro's agent still holds its claim. The end of a retro at a todo stops nothing
// (finishRetroAfterClose): the claims and the pod the retro kept are the returned work's, so no
// suspend and no issue close of any claim of the root is queued.
func TestAReturnToWorkEndsAnOpenRetroAfterAClose(t *testing.T) {
	pool := migratedPool(t)
	now := fixedNow
	engine, admission := retroAdmission(&now)
	const root = "LEGION-1"
	seedSlotted(t, pool, root, "A")
	startFirstPhase(t, pool, engine, admission, root)
	apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done",
		Title: root, Rank: "A", HandedOver: true}, engine)
	if got := issue(t, pool, root); got.Phase != phase.Planning || got.Status != "done" {
		t.Fatalf("%s after a person's done = %s, %s; want it done, keeping its phase, planning", root, got.Phase, got.Status)
	}
	if ended, _, _ := retroEnd(t, pool, root, 1); ended != nil {
		t.Fatalf("the retro after the close of %s run 1 ended at %v at the close, want it open", root, ended)
	}
	seedWokenArchitect(t, pool, root)

	before := len(stepWrites(t, pool, root))
	mark := outboxMark(t, pool)
	apply(t, pool, admission, "root-reopened", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo",
		Title: root, Rank: "A", HandedOver: true}, engine)
	if got := issue(t, pool, root); got.Generation != 1 || got.Phase != phase.Planning || !record.InLegionsWork(got) {
		t.Fatalf("%s after a person's todo = generation %d in %s, %s; want it back in Legion's work in planning, generation 1", root, got.Generation, got.Phase, got.Status)
	}

	ends, rated := retroStepEnds(t, pool, root, before)
	if len(ends) != 1 || ends[0].Result == nil || *ends[0].Result != string(workflow.ResultStopped) || ends[0].Generation != 1 || len(rated) != 0 {
		t.Fatalf("the retro's step row at the return: ends %+v, ratings %+v; want one end of run 1, stopped, and no rating", ends, rated)
	}
	if ended, outcome, endedBy := retroEnd(t, pool, root, 1); ended == nil || outcome != record.RetroOutcomeStopped || endedBy != record.RetroEndTodo {
		t.Fatalf("the run_retros row of %s run 1 = ended %v, outcome %q, by %q; want it ended stopped by the todo", root, ended, outcome, endedBy)
	}
	if stops := claimStopsSince(t, pool, root, mark); len(stops) != 0 {
		t.Fatalf("claim stops of %s queued at the return = %v, want none: the claims the retro kept are the returned work's", root, stops)
	}
}

// A retro after a close is its own issue's (R17 of dispatch://INFRA-3320): a parent's close starts
// the parent's own retro and leaves the open retro of a child it stands above alone, stopping no
// claim of the child and ending nothing of its retro, and the child's todo, which returns the child
// to work (ReturnToWork), ends the child's retro by the todo and nothing of the parent's.
func TestAChildsTodoEndsItsOwnRetroAndNotItsParents(t *testing.T) {
	pool := migratedPool(t)
	now := fixedNow
	engine, admission := retroAdmission(&now)
	const root, child = "LEGION-1", "LEGION-2"
	seedSlotted(t, pool, root, "A")
	startFirstPhase(t, pool, engine, admission, root)
	parent := root
	putIssue(t, pool, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject,
		Title: child, Tree: root, Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "B", HandedOver: true})
	startFirstPhase(t, pool, engine, admission, child)
	apply(t, pool, admission, "child-closed", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done",
		Title: child, Parent: root, Rank: "B", HandedOver: true}, engine)
	if ended, _, _ := retroEnd(t, pool, child, 1); ended != nil {
		t.Fatalf("the retro after the close of %s run 1 ended at %v at its close, want it open", child, ended)
	}

	mark := outboxMark(t, pool)
	apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.closed", Status: "done",
		Title: root, Rank: "A", HandedOver: true}, engine)
	if ended, _, _ := retroEnd(t, pool, root, 1); ended != nil {
		t.Fatalf("the retro after the close of %s run 1 ended at %v at its close, want it open", root, ended)
	}
	if ended, _, _ := retroEnd(t, pool, child, 1); ended != nil {
		t.Fatalf("the retro after the close of %s ended at %v at its parent's close, want it still open", child, ended)
	}
	if stops := claimStopsSince(t, pool, child, mark); len(stops) != 0 {
		t.Fatalf("claim stops of %s queued at its parent's close = %v, want none: its retro holds its own claims", child, stops)
	}

	now = now.Add(10 * time.Minute)
	mark = outboxMark(t, pool)
	apply(t, pool, admission, "child-reopened", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo",
		Title: child, Parent: root, Rank: "B", HandedOver: true}, engine)
	if got := issue(t, pool, child); got.Generation != 1 || got.Phase != phase.Planning || !record.InLegionsWork(got) {
		t.Fatalf("%s after a person's todo = generation %d in %s, %s; want it back in Legion's work in planning, generation 1", child, got.Generation, got.Phase, got.Status)
	}
	if ended, outcome, endedBy := retroEnd(t, pool, child, 1); ended == nil || outcome != record.RetroOutcomeStopped || endedBy != record.RetroEndTodo {
		t.Fatalf("the child's retro after the todo = ended %v, outcome %q, by %q; want it ended stopped by the todo", ended, outcome, endedBy)
	}
	if ended, _, _ := retroEnd(t, pool, root, 1); ended != nil {
		t.Fatalf("the parent's retro ended at %v at the child's todo, want it still open", ended)
	}
	if stops := claimStopsSince(t, pool, root, mark); len(stops) != 0 {
		t.Fatalf("claim stops of %s queued at its child's todo = %v, want none", root, stops)
	}
}
