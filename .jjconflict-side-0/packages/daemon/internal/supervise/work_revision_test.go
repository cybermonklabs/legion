package supervise

import (
	"errors"
	"math"
	"testing"
)

func TestWorkAdvanceAppliesOnlyTheUncommittedSuffix(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		advance   WorkAdvance
		current   WorkRevision
		last      string
		proposed  WorkRevision
		want      WorkRevision
		operation string
		changed   bool
		wantErr   error
	}{
		{name: "no operations", current: 2, last: "old", want: 2, operation: "old"},
		{name: "new", advance: WorkAdvance{IDs: []string{"first", "second"}}, proposed: 2, want: 2, operation: "second", changed: true},
		{name: "committed prefix", advance: WorkAdvance{IDs: []string{"first", "second"}}, current: 1, last: "first", proposed: 2, want: 2, operation: "second", changed: true},
		{name: "whole retry", advance: WorkAdvance{IDs: []string{"first", "second"}}, current: 2, last: "second", proposed: 2, want: 2, operation: "second"},
		{name: "wrong revision", advance: WorkAdvance{IDs: []string{"first"}}, current: 1, proposed: 1, wantErr: ErrWorkAdvanceInvalid},
		{name: "wrong proposed", advance: WorkAdvance{IDs: []string{"first"}}, proposed: 2, wantErr: ErrWorkAdvanceInvalid},
		{name: "empty operation", advance: WorkAdvance{IDs: []string{""}}, proposed: 1, wantErr: ErrWorkAdvanceInvalid},
		{name: "duplicate operation", advance: WorkAdvance{IDs: []string{"first", "first"}}, proposed: 2, wantErr: ErrWorkAdvanceInvalid},
		{name: "overflow", advance: WorkAdvance{Base: WorkRevision(math.MaxInt64), IDs: []string{"first"}}, proposed: WorkRevision(math.MaxInt64) + 1, wantErr: ErrWorkAdvanceTooLarge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, op, changed, err := tc.advance.Apply(tc.current, tc.last, tc.proposed)
			if !errors.Is(err, tc.wantErr) || (err == nil && (got != tc.want || op != tc.operation || changed != tc.changed)) {
				t.Fatalf("Apply = %d, %q, %v, %v; want %d, %q, %v, %v", got, op, changed, err, tc.want, tc.operation, tc.changed, tc.wantErr)
			}
		})
	}
}
