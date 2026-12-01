package replay

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Under main, whose rule defers a confirmed conflict in testing and reviewing for the round
// (record.SlotRule.ConflictDefersForRound, cybermonklabs/legion#6233), the daemon the replay runs
// records a conflict there and asks nobody, and the replay plays it as a conflict that waits for
// merging (driver.conflictFor, waitForMerging): no refused move, no merge forward asked in the
// round, and the issue's work goes on as recorded. The test replays phaseLoopsWindow with its loop
// from testing under main at the seeds 1 to 3: ACME-1's stretch in testing draws a conflict at
// 09:30, and its recorded end, its tester's failure, moves it back to implementing at 09:30. It
// fails for a replay that counts a refused move of ACME-1, asks a merge forward of ACME-1 in
// testing, moves ACME-1 by conflict or otherwise from 09:30, or counts no conflict left to the
// merger and names no assumption 37. Under legion-v20.42.5 the same conflict moves ACME-1 back by
// conflict (TestADrawnConflictIsGivenALoopLeftFromItsPhase).
func TestAConflictInTheRoundWaitsForMergingUnderMain(t *testing.T) {
	t.Parallel()
	replayDSN(t)
	window := phaseLoopsWindow(t, true)
	for seed := int64(1); seed <= 3; seed++ {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			t.Parallel()
			result, log, moved := replayLoopWindow(t, window, "main", seed)
			for _, refused := range result.Divergence.Refused {
				if refused.Issue == "ACME-1" {
					t.Errorf("the replay refused ACME-1's move %+v, want its conflict in testing left to wait for merging", refused)
				}
			}
			asked := linesAt(log, func(line replayLine) bool {
				return line.Msg == mergeForwardAskedLine && line.Issue == "ACME-1" && line.Time.Before(clock(10, 0))
			})
			if len(asked) != 0 {
				t.Errorf("ACME-1's merge forward was asked at %s, want none asked in the tester's round", describeTimes(asked))
			}
			at := linesAt(log, func(line replayLine) bool { return line.Msg == phaseChangedLine && line.Issue == "ACME-1" })
			var moves []fixtureMove
			var movedAt []time.Time
			for i, m := range moved["ACME-1"] {
				if i < len(at) && !at[i].Before(clock(9, 30)) {
					moves, movedAt = append(moves, m), append(movedAt, at[i])
				}
			}
			want := []fixtureMove{{From: phase.Testing, To: phase.Implementing, Trigger: workflow.TriggerTesterFailed}}
			if !slices.Equal(moves, want) || !slices.EqualFunc(movedAt, []time.Time{clock(9, 30)}, time.Time.Equal) {
				t.Errorf("ACME-1 moved %s at %s from 09:30 on, want %s at 09:30", describeMoves(moves), describeTimes(movedAt), describeMoves(want))
			}
			if got, named := result.Divergence.ConflictsToMerger, slices.Contains(result.Assumptions, assumeConflictToMerger); got < 1 || !named {
				t.Errorf("the run left %d conflicts to the merger and named the assumptions %v, want ACME-1's at least, and assumption %d named",
					got, result.Assumptions, assumeConflictToMerger)
			}
		})
	}
}
