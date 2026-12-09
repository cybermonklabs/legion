package main

// Merge-base measurement of every real reader's healthy empty-index writes. It is overlaid on a
// checkout of the merge base beside the head's byte-identical role_withdrawal_parity_test.go;
// no product file is replaced.

import "testing"

func TestMeasureEmptyIndexWritesAtTheMergeBase(t *testing.T) {
	t.Parallel()
	for _, reader := range emptyIndexWriteReaders {
		for _, state := range emptyIndexWriteStates {
			t.Run(reader+"/"+state, func(t *testing.T) {
				t.Logf("MEASURED_PARITY_BASE reader=%q state=%q writes=%#v", reader, state, emptyIndexWrites(t, reader, state))
			})
		}
	}
}
