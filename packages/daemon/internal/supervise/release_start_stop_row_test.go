package supervise

import "testing"

// A release restart skips the spawn's check of a person's stop, so ReleaseStart.Holds is the only fence: a restart
// whose outbox row is at or before the stop's row starts nothing of the stopped root architect, though the row is
// after the claim's last start row. The control's stop is before the row, and the same restart starts it.
func TestAReleaseRestartWhoseRowIsNotAfterAPersonsStopStartsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stopRow int64
		starts  bool
	}{
		{name: "the stop's row is after the restart's row", stopRow: 20},
		{name: "the stop's row is the restart's row", stopRow: 15},
		{name: "control: the stop's row is before the restart's row", stopRow: 10, starts: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessOf(t, rootClaim())
			h.reach(StateIdle)
			h.must(RequestEnd{Claim: h.token, ProjectRelease: true})
			stopped := h.store.load(h.token)
			stopped.LastStartRow, stopped.StoppedStartRow = 3, tc.stopRow
			if _, err := h.store.PutClaim(h.ctx, stopped); err != nil {
				t.Fatal(err)
			}
			h.restart()
			before := h.claim()
			if !before.ProjectReleased() || !before.StopHolds() || before.LastStartRow != 3 || before.StoppedStartRow != tc.stopRow {
				t.Fatalf("fixture: the claim is %+v, want it released with start row 3 and a person's stop at row %d holding", before, tc.stopRow)
			}
			starts := h.starts(h.token)
			start := ReleaseStart{Generation: before.Generation, Row: 15}
			if err := h.handle(RequestSpawn{Claim: h.token, ReleaseStart: &start}); err != nil {
				t.Fatalf("the release restart of row %d answered %v, want it handled", start.Row, err)
			}
			stored, dropped := h.store.load(h.token), h.records.of(releaseStartDroppedLine)
			if tc.starts {
				if got := h.starts(h.token) - starts; got != 1 || stored.Generation != before.Generation+1 || stored.LastStartRow != start.Row || len(dropped) != 0 {
					t.Fatalf("the restart of row %d after the stop at row %d started %d processes and left generation %d at start row %d with %d drops; want one start, generation %d, start row %d, no drop",
						start.Row, tc.stopRow, got, stored.Generation, stored.LastStartRow, len(dropped), before.Generation+1, start.Row)
				}
				return
			}
			if got := h.starts(h.token) - starts; got != 0 {
				t.Fatalf("the release restart of row %d started the root architect %d times though a person's stop at row %d holds, want no start",
					start.Row, got, tc.stopRow)
			}
			if !stored.ProjectReleased() || stored.Generation != before.Generation || stored.LastStartRow != 3 ||
				stored.StoppedStartRow != tc.stopRow || !stored.StopHolds() || len(dropped) != 1 {
				t.Fatalf("the release restart of row %d left %+v with %d drops, want the claim released at generation %d, start row 3, the stop at row %d holding, and one drop",
					start.Row, stored, len(dropped), before.Generation, tc.stopRow)
			}
		})
	}
}
