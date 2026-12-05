package workflow

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The close of an issue's production check makes due at once the end of its retention that waited
// on that check alone (rearmRetentionEnd), as the release before's close of a check re-armed the
// close of a tree past its linger: the end's executor waits while the check is open until the check
// is bound to have ended its last look, which for a check that closes early is long after its
// close. The root LEGION-208, closed with its check open at look 1 (rootCheckRig), holds a
// retention_end row due when the check's bound and a look's have passed, and a pass of the check
// closes it. The row is due at the close where the retention's deadline has passed and the row
// stands at the run and the phase entry the root stands at. A row whose retention is still ahead
// waits for its deadline, and one an earlier run queued finishes without acting whenever it runs,
// so each is left where it was. Negative controls, run when this was written: with closeCheck
// making nothing due, the first case's row stays at the check's bound; with rearmRetentionEnd
// making every waiting row due, the other two cases' rows are due at the close.
func TestACheckThatClosesMakesTheRetentionEndThatWaitedOnItDue(t *testing.T) {
	t.Parallel()
	waiting := checkOpened.Add(checkBound + CheckLookBound)
	for _, tc := range []struct {
		name string
		// retained is the retention's deadline, counted from the close.
		retained time.Duration
		// fence is the run and the phase entry the row names; the zero row stands where the root does.
		fence record.RetentionEnd
		due   bool
	}{
		{name: "a retention past its deadline", retained: -time.Hour, due: true},
		{name: "a retention still ahead", retained: time.Hour},
		{name: "an earlier run's end", retained: -time.Hour, fence: record.RetentionEnd{Generation: 6, Entry: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := rootCheckRig(t)
			if _, err := rig.pool.Exec(t.Context(), `update issues set retained_until = $2 where key = $1`, "LEGION-208",
				rig.clock.now.Add(tc.retained)); err != nil {
				t.Fatalf("retain LEGION-208: %v", err)
			}
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				return record.EnqueueFenced(t.Context(), tx, record.NewStore(), "LEGION-208", tc.fence, waiting)
			})
			rig.apply("pass", intake.CheckReport{Issue: "LEGION-208", Look: 1, Verdict: "pass", Summary: "seen"})
			if check := productionCheck(t, rig.pool, "LEGION-208"); check == nil || check.Open() {
				t.Fatalf("the check after the pass = %+v, want it closed: the case's premise", check)
			}
			want := waiting
			if tc.due {
				want = rig.clock.now
			}
			ends := issueOutboxOf(t, rig.pool, "LEGION-208", string(record.OutboxKindRetentionEnd))
			if len(ends) != 1 || !ends[0].nextAt.Equal(want) {
				var due []time.Time
				for _, end := range ends {
					due = append(due, end.nextAt)
				}
				t.Fatalf("the retention ends of LEGION-208 are due at %v after the check closed, want one due at %s", due, want)
			}
		})
	}
}
