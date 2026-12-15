package workflowcore_test

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// The owner's acceptance writes no phases row the core reads: its work is the owner's sign-off. The
// adapter reads each sign-off the record holds (step_sign_offs) afresh at the load, and where it is
// of the acceptance's place, place 5 of the task default, at the issue's generation 7, the core reads
// the acceptance's row completed at the sign-off's moment, its role the architect's, as the core
// names the role of the owner's step, and nothing else on it. With no sign-off, with one of another
// step (the reviewer's place 4), or with one of another generation (6), the core reads no row more
// than the issue's phases rows give it, so a task whose move out of accepting waits for its
// attestation keeps waiting (core/workflow's settleAttestations: a step's work stands once its row
// completed).
//
// Each case loads the issue before and after the sign-offs are written, and the rows the sign-offs
// add are compared whole, so a row read anywhere else, or a row of the phases changed, fails it too.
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
		{name: "no sign-off"},
		{name: "a sign-off of another step", signOffs: []signOff{{place: 4, generation: 7}}},
		{name: "a sign-off of another generation", signOffs: []signOff{{place: 5, generation: 6}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Accepting, nil)
			before := r.load(workflow.NewRestart(0)).Rows
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				for _, s := range tc.signOffs {
					if _, err := tx.Exec(ctx, `insert into step_sign_offs (issue, task, kind, place, generation, unproved, signed_at)
						values ($1, 'default', 'step', $2, $3, null, $4)`, issueKey, s.place, s.generation, signed); err != nil {
						return err
					}
				}
				return nil
			})
			after := r.load(workflow.NewRestart(0)).Rows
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
