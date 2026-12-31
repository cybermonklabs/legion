package daemon

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testrank"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

type sweptStart struct {
	id    int64
	role  claim.Role
	task  string
	entry int64
}

func sweptStarts(t *testing.T, pool *store.Pool, issue string) []sweptStart {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select id, coalesce(payload->>'role', ''), coalesce(payload->>'task', ''),
		coalesce((payload->>'entry')::bigint, 0) from outbox
		where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' order by id`, issue)
	if err != nil {
		t.Fatalf("list the start rows of %s: %v", issue, err)
	}
	defer rows.Close()
	var starts []sweptStart
	for rows.Next() {
		var start sweptStart
		var role string
		if err := rows.Scan(&start.id, &role, &start.task, &start.entry); err != nil {
			t.Fatalf("read a start row of %s: %v", issue, err)
		}
		start.role = claim.Role(role)
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("list the start rows of %s: %v", issue, err)
	}
	return starts
}

func applyFactPass(t *testing.T, pool store.TxPool, issue, eventID string, handlers ...intake.Handler) {
	t.Helper()
	applyFact(t, pool, "catch-up", eventID, intake.CatchUpApplied{Issue: issue}, handlers...)
}

// applyPlannedFactPass applies a fact's pass with Dispatch's plan answer read first for every issue of the project,
// as the daemon reads them before its owed pass (owed_pass.go, readOwedTaskAdmission): a missing worker's retained
// entry is repaired only on a pass that holds its issue's plan answer. Each answer names the tasks, the version and
// the artifact of the issue's open runs, so it is the plan those runs were started under.
func applyPlannedFactPass(t *testing.T, pool *store.Pool, admission *admit.Admission, project, issue, eventID string, handlers ...intake.Handler) {
	t.Helper()
	ctx := context.Background()
	views, err := store.ReadOnly(ctx, pool, "read the plans of the project's issues", func(ctx context.Context, tx pgx.Tx) (map[string]dispatch.WorkflowSnapshot, error) {
		rows, err := tx.Query(ctx, `select key from issues where project = $1 order by key`, project)
		if err != nil {
			return nil, err
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return nil, err
		}
		records := record.NewStore()
		runs, err := records.OpenRuns(ctx, tx, keys)
		if err != nil {
			return nil, err
		}
		views := make(map[string]dispatch.WorkflowSnapshot, len(keys))
		for _, key := range keys {
			stored, err := records.Issue(ctx, tx, key)
			if err != nil || stored == nil {
				return nil, err
			}
			plan := &dispatch.WorkflowPlan{ID: workflow.PlanID(key, stored.Generation), Generation: int64(stored.Generation),
				Source: record.PlanSourceDefault, Tasks: []dispatch.WorkflowTask{{ID: "default"}}}
			for _, run := range runs {
				if run.Ref.Issue() != key || run.Ref.Generation() != stored.Generation {
					continue
				}
				if task := run.Ref.Task().String(); !slices.ContainsFunc(plan.Tasks, func(t dispatch.WorkflowTask) bool { return t.ID == task }) {
					plan.Tasks = append(plan.Tasks, dispatch.WorkflowTask{ID: task})
				}
				if run.PlanVersion != 0 {
					plan.Version = new(run.PlanVersion)
				}
				if run.PlanArtifact != "" {
					plan.ArtifactID = new(run.PlanArtifact)
				}
			}
			views[key] = dispatch.WorkflowSnapshot{Issue: key, Project: project, Open: true, Status: stored.Status,
				Revision: stored.LastDispatchSeq, Labeled: stored.HandedOver, Plan: plan}
		}
		return views, nil
	})
	if err != nil {
		t.Fatalf("read the plans of the project's issues: %v", err)
	}
	admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		return views[key], nil
	}, func(string) {})
	ctx = admission.ReadTaskAdmission(ctx, slices.Sorted(maps.Keys(views)))
	result, err := intake.ApplyFact(ctx, pool, "catch-up", eventID, intake.CatchUpApplied{Issue: issue}, handlers...)
	if err != nil || result.Refusal != nil {
		t.Fatalf("apply %s = %+v, %v; want it accepted", eventID, result.Refusal, err)
	}
	settleOwedPasses(t, pool, handlers...)
	testrank.Drain(t, pool, handlers...)
}

func TestAFactsPassStartsAMissingRoleBehindItsEntry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	records := record.NewStore()
	const sweepProject = "CAPTURE"
	root := record.Issue{Key: "CAPTURE-800", Tree: "CAPTURE-800", Project: sweepProject, Title: "the root",
		Phase: phase.Accepting, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review",
		Rank: "CAPTURE-800", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	parent := root.Key
	member := record.Issue{Key: "CAPTURE-801", Tree: root.Key, Parent: &parent, Project: sweepProject,
		Title: "the member", Phase: phase.Testing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "CAPTURE-801", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	project, err := claim.ProjectToken(sweepProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, member.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	const entry = 2
	task := "Continue the member. Issue: " + member.Key + ". Phase: testing."
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, member, member.Phase); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: member.Key, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		if err := openTreeTx(ctx, tx, sweepProject, root.Key); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: member.Key, Role: claim.RoleTester, Claim: token})
	}); err != nil {
		t.Fatalf("seed the member behind its entry: %v", err)
	}
	seedEntryRun(t, pool, member.Key, claim.RoleTester, record.RunEntry{Entry: entry, Task: task}, time.Time{})
	if starts := sweptStarts(t, pool, member.Key); len(starts) != 0 {
		t.Fatalf("the start rows of %s before the pass = %+v, want none: the row's own premise", member.Key, starts)
	}

	engine := workflow.New(records, workflow.Config{Project: sweepProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, sweepProject, log)
	applyPlannedFactPass(t, pool, admission, sweepProject, member.Key, "first-pass", engine, admission)
	starts := sweptStarts(t, pool, member.Key)
	if len(starts) != 1 {
		t.Fatalf("the start rows of %s after a fact's pass = %+v, want the one start of the work of its entry: its tester has no claim",
			member.Key, starts)
	}
	first := starts[0]
	for i := range 3 {
		applyPlannedFactPass(t, pool, admission, sweepProject, member.Key, fmt.Sprintf("later-pass-%d", i), engine, admission)
	}

	want := sweptStart{id: first.id, role: claim.RoleTester, task: task, entry: entry}
	if first != want {
		t.Fatalf("the start the pass wrote for %s = %+v, want %+v: the pass sends the work the role's run names, at that entry",
			member.Key, first, want)
	}
	if starts := sweptStarts(t, pool, member.Key); len(starts) != 1 || starts[0] != first {
		t.Fatalf("the start rows of %s after three more passes = %+v, want the one row %+v the first pass wrote: a later pass reads the entry that row carries and writes nothing",
			member.Key, starts, first)
	}
}

func TestAFactsPassSendsALiveRoleNothing(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	records := record.NewStore()
	const sweepProject = "CAPTURE"
	root := record.Issue{Key: "CAPTURE-810", Tree: "CAPTURE-810", Project: sweepProject, Title: "the root",
		Phase: phase.Accepting, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review",
		Rank: "CAPTURE-810", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	parent := root.Key
	member := record.Issue{Key: "CAPTURE-811", Tree: root.Key, Parent: &parent, Project: sweepProject,
		Title: "the member", Phase: phase.Testing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "CAPTURE-811", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	project, err := claim.ProjectToken(sweepProject)
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, member.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	const entry = 2
	task := "Continue the member. Issue: " + member.Key + ". Phase: testing."
	raise := func(at int64) {
		t.Helper()
		seedEntryRun(t, pool, member.Key, claim.RoleTester, record.RunEntry{Entry: at, Task: task}, time.Time{})
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, member, member.Phase); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: member.Key, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		if err := openTreeTx(ctx, tx, sweepProject, root.Key); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: member.Key, Role: claim.RoleTester, Claim: token}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
			serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry)
			values ($1, $2, $3, $4, 'tester', 1, 'ses', '/sessions/ses.jsonl', 'idle', 1, 0, 0, 0, 0, $5)`,
			string(token), project, root.Key, member.Key, int64(entry))
		return err
	}); err != nil {
		t.Fatalf("seed the member level with its entry: %v", err)
	}
	raise(entry)

	engine := workflow.New(records, workflow.Config{Project: sweepProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, sweepProject, log)

	for i := range 3 {
		applyFactPass(t, pool, member.Key, fmt.Sprintf("level-pass-%d", i), engine, admission)
	}
	if starts := sweptStarts(t, pool, member.Key); len(starts) != 0 {
		t.Fatalf("the start rows of %s = %+v, want none: no role is behind", member.Key, starts)
	}

	raise(entry + 1)
	applyFactPass(t, pool, member.Key, "behind-pass", engine, admission)
	if starts := sweptStarts(t, pool, member.Key); len(starts) != 0 {
		t.Fatalf("the start rows after a pass over a role behind its entry = %+v, want none: its claim is up, and the daemon sends a live agent nothing on its own",
			starts)
	}
}

func TestAFactsPassStartsNoRolePastThePhaseItsIssueStandsIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	log := quietLogger()
	records := record.NewStore()
	const sweepProject = "CAPTURE"
	root := record.Issue{Key: "CAPTURE-820", Tree: "CAPTURE-820", Project: sweepProject, Title: "the root",
		Phase: phase.Accepting, Generation: 1, Status: "needs_review", DispatchStatus: "needs_review",
		Rank: "CAPTURE-820", HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	parent := root.Key
	member := record.Issue{Key: "CAPTURE-821", Tree: root.Key, Parent: &parent, Project: sweepProject,
		Title: "the member", Phase: phase.Testing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "CAPTURE-821", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"}
	project, err := claim.ProjectToken(sweepProject)
	if err != nil {
		t.Fatal(err)
	}
	tester, err := claim.NewToken(project, member.Key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	implementer, err := claim.NewToken(project, member.Key, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	const entry = 2
	task := "Continue the member. Issue: " + member.Key + ". Phase: testing."
	testerEntry := func(at int64) {
		t.Helper()
		seedEntryRun(t, pool, member.Key, claim.RoleTester, record.RunEntry{Entry: at, Task: task}, time.Time{})
	}
	held := func(token claim.Token, role claim.Role, state supervise.ClaimState, given int64) {
		t.Helper()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
				serving_generation, launch_failures, prompt_failures, prompt_retires, uncertain_streak, given_entry)
				values ($1, $2, $3, $4, $5, 1, 'ses', '/sessions/ses.jsonl', $6, 1, 0, 0, 0, 0, $7)`,
				string(token), project, root.Key, member.Key, string(role), string(state), given)
			return err
		}); err != nil {
			t.Fatalf("record the %s's claim: %v", role, err)
		}
	}
	if err := store.Transact(pg.InClass(ctx, pg.ClassFacts), pool, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, records, root, root.Phase); err != nil {
			return err
		}
		if _, err := seedIssueAt(ctx, tx, records, member, member.Phase); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: member.Key, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		if err := openTreeTx(ctx, tx, sweepProject, root.Key); err != nil {
			return err
		}
		if err := records.PutPhase(ctx, tx, record.PhaseRow{Issue: member.Key, Role: claim.RoleImplementer, Claim: implementer}); err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: member.Key, Role: claim.RoleTester, Claim: tester})
	}); err != nil {
		t.Fatalf("seed the member with a past role behind its entry: %v", err)
	}
	seedEntryRun(t, pool, member.Key, claim.RoleImplementer, record.RunEntry{Entry: 3,
		Task: "Implement the member. Issue: " + member.Key + ". Phase: implementing."}, time.Time{})
	held(implementer, claim.RoleImplementer, supervise.StateQueued, 1)
	held(tester, claim.RoleTester, supervise.StateIdle, entry)
	testerEntry(entry)

	engine := workflow.New(records, workflow.Config{Project: sweepProject, Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, log, workflowtest.Core)
	admission := admit.New(records, engine, 1, sweepProject, log)

	for i := range 3 {
		applyFactPass(t, pool, member.Key, fmt.Sprintf("past-role-pass-%d", i), engine, admission)
	}
	if starts := sweptStarts(t, pool, member.Key); len(starts) != 0 {
		t.Fatalf("the start rows of %s = %+v, want none: the role of its phase is level and its past role is sent nothing", member.Key, starts)
	}

	testerEntry(entry + 1)
	applyFactPass(t, pool, member.Key, "behind-pass", engine, admission)
	if starts := sweptStarts(t, pool, member.Key); len(starts) != 0 {
		t.Fatalf("the start rows after a pass over the role of the issue's own phase behind its entry = %+v, want none: the tester's claim is up, and the past role is sent nothing",
			starts)
	}
}
