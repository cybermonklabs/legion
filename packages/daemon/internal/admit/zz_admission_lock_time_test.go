package admit

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// TestMeasureStartsBesideAnAdmissionPass prints how long one admission pass holds its lock on a project with many
// running and finished issues, and how long 50 task starts at once wait for their number with and without such a pass.
func TestMeasureStartsBesideAnAdmissionPass(t *testing.T) {
	const running, finished, members, starts = 300, 2000, 5, 50
	pool := migratedPool(t)
	insert := func(from, trees int, phase, state, status string) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), `with made as (
			select $1::text || '-' || ($4::int + tree_no * $3::int + member_no) as key, $1::text || '-' || ($4::int + tree_no * $3::int) as tree
			from generate_series(0, $2::int - 1) as trees(tree_no) cross join generate_series(0, $3::int - 1) as members(member_no))
			insert into issues (key, tree, parent, project, title, phase, issue_state, generation, status, dispatch_status, rank, last_dispatch_seq,
				handed_over, repo, default_branch, github_repo)
			select key, tree, nullif(tree, key), $1, key, $5, $6, 1, $7, $7, 'B', 1, true, 'acme/widgets', 'main', 'acme/widgets' from made`,
			testProject, trees, members, from, phase, state, status); err != nil {
			t.Fatal(err)
		}
	}
	insert(20000, finished, "done", "done", "done")
	insert(5000, running, "implementing", "open", "in_progress")
	admission, _ := passCounted(t, running)
	admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		return dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 1, Status: "in_progress", Open: true, Labeled: true,
			Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
	}, func(string) {})
	project := testpg.ForProject(pool)
	st, err := store.Open(t.Context(), project)
	if err != nil {
		t.Fatal(err)
	}
	handlers := Handlers(record.NewStore(), testProject, admission.engine, admission)
	pass := func(i int) (time.Duration, error) {
		if _, err := intake.ApplyFact(t.Context(), project, "controller", fmt.Sprintf("tick-%d", i), intake.ControllerTick{}, handlers...); err != nil {
			return 0, err
		}
		_, _, last := admission.OwedPasses()
		var held time.Duration
		err := store.TransactAdmission(t.Context(), project, func(ctx context.Context, tx pgx.Tx) error {
			began := time.Now()
			_, err := admission.Apply(ctx, tx, intake.OwedPass{Since: last.Began})
			held = time.Since(began)
			return err
		})
		return held, err
	}
	place := func() []time.Duration {
		took := make([]time.Duration, starts)
		var all sync.WaitGroup
		for i := range starts {
			all.Go(func() {
				began := time.Now()
				if _, err := st.PlaceTaskStart(t.Context(), testProject, fmt.Sprintf("%s-%d", testProject, 5000+i*members)); err != nil {
					t.Error(err)
				}
				took[i] = time.Since(began)
			})
		}
		all.Wait()
		slices.Sort(took)
		return took
	}
	for i := range 5 {
		alone := place()
		heldAlone, err := pass(2 * i)
		if err != nil {
			t.Fatal(err)
		}
		done := make(chan time.Duration, 1)
		go func() {
			held, err := pass(2*i + 1)
			if err != nil {
				t.Error(err)
			}
			done <- held
		}()
		time.Sleep(2 * time.Millisecond)
		beside := place()
		t.Logf("MEASURE round %d: the pass alone %s; 50 starts alone: middle %s, longest %s; beside a pass: middle %s, longest %s; that pass %s",
			i, heldAlone, alone[starts/2], alone[starts-1], beside[starts/2], beside[starts-1], <-done)
	}
}
