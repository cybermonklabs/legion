package api

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheCheckStatesLoopWritesUnderItsLeaseWithRowSecurityOffAndOn: before each write the loop reads the generation of the
// issue's lease, whose name holds the issue's key, in a table that is closed to requests. The server runs the loop as the
// tables' owner, so the settle goes through in both states of the switch.
func TestTheCheckStatesLoopWritesUnderItsLeaseWithRowSecurityOffAndOn(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{false, true} {
		t.Run(fmt.Sprintf("on %t", on), func(t *testing.T) {
			t.Parallel()
			rig := newCheckStatesRig(t, checkStatesTwoChecks)
			if on {
				storetest.TurnRowSecurityOn(t, rig.database)
			}
			writeHead(t, rig.database, ciJobRepository, 70, eachHeadH1, "open", rig.issue)
			settleOwed(t, rig)
			generation := func() int64 {
				t.Helper()
				var held int64
				if err := rig.database.Pool.QueryRow(t.Context(), `select generation from duty_lease_generations where name = $1`,
					checkStatesLeasePrefix+rig.issue).Scan(&held); err != nil {
					t.Fatalf("read the generation of the lease of %s: %v", rig.issue, err)
				}
				return held
			}
			before, after := generation(), lastEventID(t, rig.database)
			eachHeadResult(t, rig.handler, rig.issue, "k1", "tester", "fail", eachHeadH1)

			loop := runServedCheckStatesLoop(t, rig, make(chan struct{}))
			testwait.Next(t, "the loop to rest after its pass", &loop.reports, func(report loopReport) bool { return !report.armed })

			wantEvents(t, "the loop's pass", checkStateEventsAfter(t, rig.database, after), stateWant{"k1", eachHeadH1, "no", "fail"})
			if left := marksOf(t, rig.database, rig.issue); left != 0 {
				t.Errorf("the loop's pass left %d marks of %s, want none", left, rig.issue)
			}
			if now := generation(); now <= before {
				t.Errorf("the generation of the lease of %s is %d after the loop's pass and was %d before it: the pass took no fence", rig.issue, now, before)
			}
		})
	}
}
