package workflowcore_test

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestTheOwnersSignOffIsTheAcceptanceStepsCompletion(t *testing.T) {
	t.Parallel()
	signed := epoch.Add(-time.Minute)
	type signOff struct {
		place      int
		generation int64
	}
	for _, tc := range []struct {
		name     string
		signOffs []signOff
		want     []workflow.Row
	}{
		{name: "a sign-off of the acceptance at the issue's generation", signOffs: []signOff{{place: 5, generation: 7}},
			want: []workflow.Row{{Task: "default", Place: 5, Role: "architect", Completed: ms(signed)}}},
		{name: "a sign-off of another step", signOffs: []signOff{{place: 4, generation: 7}}},
		{name: "a sign-off of another generation", signOffs: []signOff{{place: 5, generation: 6}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Accepting)
			before := r.load(workflow.Event{}).Rows
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				for _, s := range tc.signOffs {
					if _, err := tx.Exec(ctx, `insert into step_sign_offs (issue, task, kind, place, generation, unproved, signed_at)
						values ($1, 'default', 'step', $2, $3, null, $4)`, issueKey, s.place, s.generation, signed); err != nil {
						return err
					}
				}
				return nil
			})
			after := r.load(workflow.Event{}).Rows
			var added []workflow.Row
			for _, row := range after {
				if !slices.ContainsFunc(before, func(stood workflow.Row) bool { return reflect.DeepEqual(stood, row) }) {
					added = append(added, row)
				}
			}
			if len(after) != len(before)+len(added) || !reflect.DeepEqual(added, tc.want) {
				t.Fatalf("the rows the sign-offs %+v add = %+v (%d rows before, %d after); want %+v", tc.signOffs, added, len(before), len(after), tc.want)
			}
		})
	}
}
