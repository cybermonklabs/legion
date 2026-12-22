package workflowcore_test

import (
	"context"
	"math"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	engine "github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestUpgradedPlanStillAttestsItsImplementationInputs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		needs []string
	}{
		{name: "direct", needs: []string{"a", "b"}},
		{name: "through a non-implementing task", needs: []string{"n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := storeBeforePlanTaskAttests(t)
			seedPlanBeforeAttests(t, st, tc.needs)
			if _, err := st.Migrate(t.Context()); err != nil {
				t.Fatalf("upgrade the database: %v", err)
			}

			r := &rig{t: t, facts: st.Pool(), clock: clocktest.New(epoch), reads: make(chan engine.PullRequestKey, 16)}
			s := r.load(workflow.Event{})
			if !s.Attests {
				t.Fatal("task attestations are off after the upgrade")
			}
			c := slices.IndexFunc(s.Tasks, func(task workflow.Task) bool { return task.ID == "c" })
			if c < 0 {
				t.Fatal("the core did not load integration task c")
			}
			if got := s.Tasks[c].AttestationTargets; !slices.Equal(got, []string{"a", "b"}) {
				t.Errorf("c's loaded attestation targets = %q, want [a b]", got)
			}
			tester := runOf(t, s, workflow.Tester)
			report := workflow.Report{Key: "c-tester-fail", Claim: tester.Claim, Role: workflow.Tester, Task: "c",
				Generation: 7, Serving: 7, Entry: tester.Entry, Commit: "c1", Verdict: workflow.VerdictFail,
				Body: `{"head":"c1","verdict":"fail"}`, Record: "c-report", Version: 1, FailedTasks: []string{"a"}}
			event := workflow.NewReport(ms(epoch), report)
			result := r.apply(report.Key, event)
			if refusal := workflowcore.AnswerOf(result).Refusal; refusal != nil || !result.Spent {
				t.Fatalf("the upgraded tester's report naming a was not taken: spent=%t, refusal=%+v", result.Spent, refusal)
			}
			evidence := r.load(workflow.Event{}).Evidence
			for _, want := range []workflow.Attestation{
				{Task: "a", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "a1", ReadHead: "c1", Verdict: workflow.VerdictFail, Report: "c-report"},
				{Task: "b", Attester: "c", Position: 1, Entry: 1, Attempt: 1, SourceHead: "b1", ReadHead: "c1", Verdict: workflow.VerdictPass, Report: "c-report"},
			} {
				if !slices.Contains(evidence, want) {
					t.Errorf("stored attestations = %+v, want %+v among them", evidence, want)
				}
			}
		})
	}
}

func storeBeforePlanTaskAttests(t *testing.T) *store.Store {
	t.Helper()
	ctx := t.Context()
	st, err := testpg.OpenStore(ctx, testdb.Database(t, "legion_attests_upgrade"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	const version = 20261221101726
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == version })
	if at <= 0 {
		t.Fatalf("no embedded migration immediately before %d", version)
	}
	widened := false
	for _, m := range all[:at] {
		if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, m.SQL); err != nil {
				return err
			}
			if !widened && m.Version > math.MaxInt32 {
				if _, err := tx.Exec(ctx, `alter table schema_version alter column version type bigint`); err != nil {
					return err
				}
				widened = true
			}
			_, err := tx.Exec(ctx, `insert into schema_version (version) values ($1::bigint)`, m.Version)
			return err
		}); err != nil {
			t.Fatalf("apply %s: %v", m.Name, err)
		}
	}
	return st
}

func seedPlanBeforeAttests(t *testing.T, st *store.Store, needs []string) {
	t.Helper()
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("seed before the upgrade: %v\n%s", err, sql)
		}
	}
	given := epoch.Add(-time.Hour)
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
		repo, github_repo, default_branch, dispatch_status)
		values ($1, $1, 'LEGION', 'root', 'testing', 7, 'in_progress', 'U', 1, 'sjawhar/legion', 'sjawhar/legion', 'main', 'in_progress')`, issueKey)
	exec(`insert into run_retros (issue, generation, tree, started_at, task_attestations) values ($1, 7, $1, $2, true)`, issueKey, given)
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 7, 1, 'owner', 'plan', 'legion-legion-legion-208-architect', $2)`, issueKey, given)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position, passed_head, branch)
		values ($1, 7, 'a', 1, 'Build A', '{}', 'passed', 'step', 1, 'a1', 'legion/' || $1 || '.a'),
		       ($1, 7, 'b', 1, 'Build B', '{}', 'passed', 'step', 1, 'b1', 'legion/' || $1 || '.b')`, issueKey)
	joined := map[string]string{"a": "a1", "b": "b1"}
	if slices.Contains(needs, "n") {
		exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position, passed_head)
			values ($1, 7, 'n', 1, 'Check the combined work', '{a,b}', 'done', 'step', 1, 'n1')`, issueKey)
		exec(`insert into plan_steps (issue, generation, task, position, role, type, agent_key)
			values ($1, 7, 'n', 1, 'acceptance', 'review', 'owner')`, issueKey)
		joined["n"] = "n1"
	}
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position, branch,
		joined_head, joined_inputs, join_attempt)
		values ($1, 7, 'c', 1, 'Test the combined work', $2, 'running', 'step', 1, 'legion/' || $1 || '.c', 'c1', $3::jsonb, 1)`, issueKey, needs, joined)
	exec(`insert into plan_steps (issue, generation, task, position, role, type) values
		($1, 7, 'a', 1, 'implementer', 'implementation'), ($1, 7, 'b', 1, 'implementer', 'implementation'), ($1, 7, 'c', 1, 'tester', 'testing')`, issueKey)
	exec(`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, entry, entry_task, given_task, branch, role)
		values ($1, 7, 'c', 'step', 1, 1, 'legion-legion-legion-208-tester', $2, 'open', 1, 'Test the combined work',
		'Test the combined work', 'legion/' || $1 || '.c', 'tester')`, issueKey, given)
}
