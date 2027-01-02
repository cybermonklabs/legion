package admit

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

func TestAFactReadsAsManyRowsWhateverNumberOfFinishedRecordsTheProjectKeeps(t *testing.T) {
	t.Parallel()
	const finishedTrees, recordsPerTree = 2000, 5
	const root, rootRevision = "LEGION-1000", 5
	type event struct {
		name, source string
		fact         intake.Fact
	}
	facts := []event{
		{"running-root", "dispatch", intake.DispatchIssue{Key: root, Seq: rootRevision, Type: "issue.updated",
			Status: "in_progress", Title: "updated running issue", Rank: "A", HandedOver: true, ResolvedRepo: "acme/widgets"}},
		{"unlabelled-todo", "dispatch", unlabelledTodo("LEGION-9")},
		{"controller-tick", "controller", intake.ControllerTick{}},
	}
	type cost struct{ statements, rows int64 }
	measure := func(t *testing.T, trees int) func(*testing.T, event) cost {
		t.Helper()
		pool := migratedPool(t)
		seedSlotted(t, pool, root, "A")
		if trees > 0 {
			tag, err := pool.Exec(t.Context(), `with finished as (
				select $1::text || '-' || (20000 + tree_no * $3::int + member_no) as key,
				       $1::text || '-' || (20000 + tree_no * $3::int) as tree
				from generate_series(0, $2::int - 1) as trees(tree_no)
				cross join generate_series(0, $3::int - 1) as members(member_no)
			)
			insert into issues (key, tree, parent, project, title, phase, issue_state, generation,
				status, dispatch_status, rank, last_dispatch_seq, handed_over, repo, default_branch, github_repo)
			select key, tree, nullif(tree, key), $1, key, 'done', 'done', 1, 'done', 'done', 'B', 1,
				true, 'acme/widgets', 'main', 'acme/widgets' from finished`, testProject, trees, recordsPerTree)
			if want := int64(trees * recordsPerTree); err != nil || tag.RowsAffected() != want {
				t.Fatalf("seed finished issues: inserted %d, want %d, error %v", tag.RowsAffected(), want, err)
			}
		}
		counter := new(statementCounter)
		counted := testpg.ForProject(countedPool(t, pool, counter))
		admission, reads := passCounted(t, 2)
		admission.UseTaskAdmission(func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
			return dispatch.WorkflowSnapshot{Issue: root, Project: testProject, Revision: rootRevision,
				Status: "in_progress", Open: true, Labeled: true, Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
		}, func(string) {})
		handlers := Handlers(record.NewStore(), testProject, admission.engine, admission)
		return func(t *testing.T, tc event) cost {
			t.Helper()
			ctx := t.Context()
			counter.sent.Store(0)
			counter.rows.Store(0)
			reads.live = 0
			result, err := intake.ApplyFact(ctx, counted, tc.source, tc.name, tc.fact, handlers...)
			if err != nil || result.Refusal != nil || result.Duplicate || result.Unspent {
				t.Fatalf("apply %s: %+v, %v", tc.name, result, err)
			}
			if owed, paid, last := admission.OwedPasses(); owed > paid {
				ctx = admission.ReadTaskAdmission(ctx, []string{root})
				if err := store.TransactAdmission(ctx, counted, func(ctx context.Context, tx pgx.Tx) error {
					_, err := admission.Apply(ctx, tx, intake.OwedPass{Since: last.Began})
					return err
				}); err != nil {
					t.Fatalf("pay the admission pass for %s: %v", tc.name, err)
				}
			}
			got := cost{statements: counter.sent.Load(), rows: counter.rows.Load()}
			if reads.live == 0 || got.statements == 0 || got.rows == 0 {
				t.Fatalf("%s with %d finished issues: %d live reads, %d SQL statements, %d returned rows",
					tc.name, trees*recordsPerTree, reads.live, got.statements, got.rows)
			}
			return got
		}
	}

	withoutHistory, withHistory := measure(t, 0), measure(t, finishedTrees)
	for _, tc := range facts {
		t.Run(tc.name, func(t *testing.T) {
			without, with := withoutHistory(t, tc), withHistory(t, tc)
			if with.statements != without.statements {
				t.Errorf("SQL statements with %d finished issues = %d, want %d as with none", finishedTrees*recordsPerTree, with.statements, without.statements)
			}
			if with.rows != without.rows {
				t.Errorf("returned rows with %d finished issues = %d, want %d as with none", finishedTrees*recordsPerTree, with.rows, without.rows)
			}
		})
	}
}
