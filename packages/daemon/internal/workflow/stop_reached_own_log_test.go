package workflow

import (
	"context"
	"testing"
)

// TestAStopFromAnotherIssueRecordsNoSequenceOfItsLog: another issue's stop reaches the member and
// marks it. The stop's sequence 5 is on the source's log, and no todo of the member compares with
// it (R1), so the workflow's mark records no stop_seq: only the member's own notice of that stop, at
// the member's own sequence, may record one.
func TestAStopFromAnotherIssueRecordsNoSequenceOfItsLog(t *testing.T) {
	t.Parallel()
	r := newReplayRig(t)
	r.mustDeliver(5)
	var by string
	var seq int64
	if err := r.pool.QueryRow(context.Background(), `select stopped_by, stop_seq from issues where key = $1`, replayMember).Scan(&by, &seq); err != nil {
		t.Fatal(err)
	}
	if by != replaySource || seq != 0 {
		t.Fatalf("%s after %s's stop at %s's own 5 = stopped by %q at %d; want it marked by %s with stop_seq 0", replayMember, replaySource,
			replaySource, by, seq, replaySource)
	}
}
