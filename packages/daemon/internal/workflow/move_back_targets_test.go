package workflow

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The news of an issue in accepting names the phases a move back from the acceptance the task
// stands at reaches, each once, by the engine's rule (MoveBackTargetsOf over Walk.backwardPlace):
// only the phases of the steps before that acceptance, so a first acceptance names only the earlier
// phases. A phase that stands at more than one place before the acceptance is named once, at the
// nearest earlier place a move back from the acceptance reaches, and only step is left out, at two
// places, since a move back to it names no one place. So for `implementer:a reviewer implementer:a
// acceptance:owner` the news names implementing, which a move back from the acceptance reaches at
// the second implementer step, and reviewing, not reviewing alone; for `implementer acceptance:owner
// reviewer acceptance:owner` it names implementing, accepting and reviewing, the accepting being the
// first acceptance a move back from the second reaches; and for `implementer:a implementer:a
// acceptance:owner` it names implementing and does not error, which would abort the holder's news
// and the root's summary. An acceptance with no step before it, a line that holds no acceptance,
// and no line at all are each an error, so no answer names no move back.
func TestMoveBackTargetsReachEachPhaseBeforeTheAcceptance(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		steps   []string
		at      int
		want    []phase.Phase
		wantErr bool
	}{
		{name: "a phase that stands twice before the acceptance", steps: []string{"implementer:a", "reviewer", "implementer:a", "acceptance:owner"}, at: 4,
			want: []phase.Phase{phase.Implementing, phase.Reviewing}},
		{name: "every step before the acceptance is the implementer", steps: []string{"implementer:a", "implementer:a", "acceptance:owner"}, at: 3,
			want: []phase.Phase{phase.Implementing}},
		{name: "the second acceptance", steps: []string{"implementer", "acceptance:owner", "reviewer", "acceptance:owner"}, at: 4,
			want: []phase.Phase{phase.Implementing, phase.Accepting, phase.Reviewing}},
		{name: "the default steps", steps: []string{"planner", "implementer", "tester", "reviewer", "acceptance:owner"}, at: 5,
			want: []phase.Phase{phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing}},
		{name: "implementer reviewer acceptance:owner", steps: []string{"implementer", "reviewer", "acceptance:owner"}, at: 3,
			want: []phase.Phase{phase.Implementing, phase.Reviewing}},
		{name: "implementer acceptance:owner tester", steps: []string{"implementer", "acceptance:owner", "tester"}, at: 2,
			want: []phase.Phase{phase.Implementing}},
		{name: "implementer checker linter acceptance:owner", steps: []string{"implementer", "checker", "linter", "acceptance:owner"}, at: 4,
			want: []phase.Phase{phase.Implementing}},
		{name: "implementer checker acceptance:owner linter", steps: []string{"implementer", "checker", "acceptance:owner", "linter"}, at: 3,
			want: []phase.Phase{phase.Implementing, phase.Step}},
		{name: "an acceptance with no step before it", steps: []string{"acceptance:owner", "tester"}, at: 1, wantErr: true},
		{name: "a line with no acceptance", steps: []string{"implementer", "reviewer"}, wantErr: true},
		{name: "no line", wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			root := stepRoot(t, pool, phase.Accepting)
			if tc.at > 0 {
				seedStepsAt(t, pool, root.Key, root.Generation, tc.at, map[string]string{"checker": "testing", "linter": "testing"}, tc.steps...)
			} else {
				seedStepsPlan(t, pool, root.Key, root.Generation, tc.steps...)
			}
			var got []phase.Phase
			var gotErr error
			seedRecord(t, pool, func(tx pgx.Tx) error {
				store := record.NewStore()
				issue, err := store.Issue(t.Context(), tx, root.Key)
				if err != nil {
					return err
				}
				got, gotErr = MoveBackTargetsOf(t.Context(), store, tx, *issue)
				return nil
			})
			if tc.wantErr {
				if gotErr == nil {
					t.Fatalf("MoveBackTargetsOf(%v) = %v, want an error", tc.steps, got)
				}
				return
			}
			if gotErr != nil || !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("MoveBackTargetsOf(%v) standing at %d = %v, %v; want %v", tc.steps, tc.at, got, gotErr, tc.want)
			}
		})
	}
}
