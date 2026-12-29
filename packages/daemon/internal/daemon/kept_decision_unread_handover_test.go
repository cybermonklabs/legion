package daemon

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const keptUnreadHandOverSteps = 60

func TestAChildHandedOverBeforeItsOldTreesCatchUpEndsUnreadHearsItsDecisionOnce(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
		for _, stands := range []keptStanding{keptConfirmed, keptSent, keptQueuedUnsent} {
			for _, settled := range []bool{true, false} {
				for seed := int64(1); seed <= 3; seed++ {
					t.Run(fmt.Sprintf("%s/%s/settled=%t/seed-%d", reason, stands, settled, seed), func(t *testing.T) {
						t.Parallel()
						run := newKeptRun(t, seed, keptUnreadHandOverSteps)
						run.unreadEnds = true
						run.endTheOldTreesCatchUpAfterAHandOver(reason, stands, settled)
						run.steps += run.step
						run.drive()
						run.quiesce()
						run.held()
						run.report()
					})
				}
			}
		}
	}
}

func (r *keptRun) endTheOldTreesCatchUpAfterAHandOver(reason string, stands keptStanding, settled bool) {
	act := func(op func()) {
		r.step++
		r.takeStep(op)
	}
	advance := func(what string, waits int64, done func() bool) {
		for range keptQuiesceBound {
			if done() {
				return
			}
			steps := r.drainingSteps(waits)
			if len(steps) == 0 {
				r.fatalf("nothing is left to run before %s", what)
			}
			act(steps[r.rng.IntN(len(steps))])
		}
		r.fatalf("%s did not come within %d steps", what, keptQuiesceBound)
	}
	finishRoot := func() { r.parkAs(keptParkClosed) }

	advance("the root's architect has nothing left to do", 0, func() bool { return len(r.drainingSteps(0)) == 0 })
	act(finishRoot)
	act(r.decideChild)
	if len(r.tracked) != 1 {
		r.fatalf("%d decisions of the child are kept, want one", len(r.tracked))
	}
	ref := r.tracked[0].ref
	act(r.readmit)
	act(finishRoot)
	act(r.readmit)
	act(r.toggleForget)
	var catchUp *keptFate
	advance("a catch-up told the root's architect the decision", 0, func() bool {
		for _, fate := range r.fatesWhere(func(fate *keptFate) bool { return fate.told && slices.Contains(fate.refs, ref) }) {
			catchUp = fate
		}
		return catchUp != nil
	})
	act(r.toggleForget)
	act(finishRoot)
	act(r.handOverChild)
	advance(fmt.Sprintf("%s is %s in the child's own tree", ref, stands), catchUp.row, func() bool {
		return r.standingOf(ref, keptChild, catchUp.row) == stands
	})
	if settled {
		at := slices.IndexFunc(r.rows(false), func(row record.OutboxRow) bool { return row.ID == catchUp.row })
		if at < 0 {
			r.fatalf("the old tree's catch-up, row %d, settled before its hand-over", catchUp.row)
		}
		act(func() { r.runLeftoverRow(r.rows(false)[at : at+1]) })
	}
	act(func() { r.endUnreadAs(catchUp, reason) })
	if now := r.standingOf(ref, keptChild, catchUp.row); now != stands {
		r.fatalf("%s is %s in the child's own tree when the old tree's catch-up ends, want it %s", ref, now, stands)
	}
	before := r.keptRowOf(ref)
	act(func() { r.hearEnd(catchUp) })
	if after := r.keptRowOf(ref); after != before {
		r.t.Errorf("the end of the old tree's catch-up left %s %q, want it as it was, %q: it is %s in the child's own tree\n%s",
			ref, after, before, stands, strings.Join(r.trace, "\n"))
	}
}
