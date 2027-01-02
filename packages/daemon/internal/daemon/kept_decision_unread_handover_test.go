package daemon

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const (
	keptUnreadHandOverSteps = 60
	keptUnreadHandOverSeeds = 2
)

type keptMoment string

const (
	keptAfterTheTelling keptMoment = "after the telling"
	keptDuringTheSend   keptMoment = "during the send"
	keptAfterARestart   keptMoment = "after the telling and a restart"
)

type keptUnreadHandOver struct {
	reason     string
	stands     keptStanding
	settled    bool
	handedOver keptMoment
}

func (o keptUnreadHandOver) String() string {
	return fmt.Sprintf("%s/%s/settled=%t/handed over %s", o.reason, o.stands, o.settled, o.handedOver)
}

func TestAChildThatMovesDuringItsCatchUpHearsTheDecisionOnce(t *testing.T) {
	t.Parallel()
	hearEachUnreadEndOnce(t, keptStandsUnheld, keptStandsConfirmed)
	t.Run("no end comes", func(t *testing.T) {
		t.Parallel()
		run := newKeptRun(t, 1, 0)
		run.handOverBesideACatchUp(keptUnreadHandOver{stands: keptStandsConfirmed, settled: true, handedOver: keptAfterTheTelling})
		run.quiesce()
		run.held()
	})
}

func TestAnUnreadCatchUpLeavesADecisionThatAnotherTreeHolds(t *testing.T) {
	t.Parallel()
	hearEachUnreadEndOnce(t, keptStandsQueued, keptStandsHeld, keptStandsSent)
}

func hearEachUnreadEndOnce(t *testing.T, standings ...keptStanding) {
	for _, reason := range keptUnreadReasons {
		for _, stands := range standings {
			for _, settled := range []bool{true, false} {
				for _, moment := range []keptMoment{keptAfterTheTelling, keptDuringTheSend, keptAfterARestart} {
					over := keptUnreadHandOver{reason: reason, stands: stands, settled: settled, handedOver: moment}
					t.Run(over.String(), func(t *testing.T) {
						t.Parallel()
						newKeptRun(t, 1, 0).hearTheUnreadEndOnce(over)
					})
				}
			}
		}
	}
}

func handOverAfterASettledCatchUp(t *testing.T, reason string) {
	run := newKeptRun(t, 1, 0)
	catchUp := run.tellTheChildsDecision(run.queueTheChildsCatchUp())
	if holder := run.holderOf(catchUp.refs[0]); holder.kept {
		run.fatalf("the settlement of the old tree's catch-up left %s kept, %+v", catchUp.refs[0], holder)
	}
	run.act(run.parkClosed)
	run.act(run.handOverChild)
	run.act(func() { run.endUnreadAs(catchUp, reason) })
	run.act(func() { run.hearEnd(catchUp) })
	want := keptStandsQueued
	if reason == listenerwire.ReasonRecipientRefused {
		want = keptStandsUnheld
	}
	if stands, kept := run.standingOf(catchUp.refs[0], keptChild, catchUp.row), run.holderOf(catchUp.refs[0]).kept; !kept || stands != want {
		run.fatalf("the end of the old tree's catch-up left %s kept=%t and %s in the child's own tree, want it kept and %s", catchUp.refs[0], kept, stands, want)
	}
	run.quiesce()
	run.held()
}

func driveKeptUnreadHandOvers(t *testing.T, count func(keptCounts)) int {
	declared := 0
	for _, reason := range keptUnreadReasons {
		for _, stands := range keptStandingsElsewhere {
			for _, settled := range []bool{true, false} {
				for seed := int64(1); seed <= keptUnreadHandOverSeeds; seed++ {
					over := keptUnreadHandOver{reason: reason, stands: stands, settled: settled, handedOver: keptAfterTheTelling}
					if seed == keptUnreadHandOverSeeds {
						over.handedOver = keptAfterARestart
					}
					declared++
					t.Run(fmt.Sprintf("%s/seed-%d", over, seed), func(t *testing.T) {
						t.Parallel()
						run := newKeptRun(t, seed, keptUnreadHandOverSteps)
						run.unreadEnds = true
						run.hearTheUnreadEndOnce(over)
						run.report()
						count(run.counts)
					})
				}
			}
		}
	}
	return declared
}

func (r *keptRun) hearTheUnreadEndOnce(over keptUnreadHandOver) {
	catchUp := r.handOverBesideACatchUp(over)
	ref := catchUp.refs[0]
	r.act(func() { r.endUnreadAs(catchUp, over.reason) })
	before := r.holderOf(ref)
	r.act(func() { r.hearEnd(catchUp) })
	want := before
	if over.stands == keptStandsUnheld {
		want = keptHolder{kept: true}
	}
	if after := r.holderOf(ref); after != want {
		r.t.Errorf("the end of the old tree's catch-up left %s, %s in the child's own tree, with %+v, want %+v\n%s",
			ref, over.stands, after, want, strings.Join(r.trace, "\n"))
	}
	r.steps += r.step
	r.drive()
	r.quiesce()
	r.held()
}

func (r *keptRun) handOverBesideACatchUp(over keptUnreadHandOver) *keptFate {
	withRun := over.stands != keptStandsUnheld
	handOver := func() error { return r.handOverMemberErr(r.child, keptRoot, withRun) }
	leave := func() {
		r.parkClosed()
		if !withRun {
			r.blockTheChildsRun()
		}
	}
	row := r.queueTheChildsCatchUp()
	r.act(r.toggleForget)
	var race *keptRace
	if over.handedOver == keptDuringTheSend {
		r.act(leave)
		race = r.prepareRace(keptRaceOp{kind: "handover", what: "the hand-over of the child", over: keptHandOver{run: handOver}})
		r.publisher.arm(race)
	}
	catchUp := r.tellTheChildsDecision(row)
	if race != nil && (!race.ran || race.err != nil) {
		r.fatalf("the child was handed over during the send = %t, %v", race.ran, race.err)
	}
	r.act(r.toggleForget)
	if over.handedOver == keptAfterARestart {
		r.act(r.restartDaemon)
	}
	if over.handedOver != keptDuringTheSend {
		r.act(leave)
		r.act(func() {
			if err := handOver(); err != nil {
				r.fatalf("hand the child over: %v", err)
			}
		})
	}
	ref := catchUp.refs[0]
	r.advance(fmt.Sprintf("%s is %s in the child's own tree", ref, over.stands), catchUp.row, func() bool {
		return r.standingOf(ref, keptChild, catchUp.row) == over.stands
	})
	if over.settled {
		r.act(func() { r.runLeftoverRow([]record.OutboxRow{r.rowOf(catchUp.row)}) })
	}
	if now := r.standingOf(ref, keptChild, catchUp.row); now != over.stands {
		r.fatalf("%s is %s in the child's own tree before the old tree's catch-up ends, want it %s", ref, now, over.stands)
	}
	return catchUp
}

func (r *keptRun) queueTheChildsCatchUp() record.OutboxRow {
	return r.queueACatchUpFor(r.keepTheChildsDecision())
}

func (r *keptRun) keepTheChildsDecision() string {
	r.advance("the root's architect has nothing left to do", 0, func() bool { return len(r.drainingSteps(0)) == 0 })
	r.act(r.parkClosed)
	r.act(r.decideChild)
	if len(r.tracked) != 1 {
		r.fatalf("%d decisions of the child are kept, want one", len(r.tracked))
	}
	return r.tracked[0].ref
}

func (r *keptRun) queueACatchUpFor(ref string) record.OutboxRow {
	r.act(r.readmit)
	r.act(r.parkClosed)
	r.act(r.readmit)
	var catchUp record.OutboxRow
	r.advance("a catch-up that names the decision is queued", 0, func() bool {
		at := slices.IndexFunc(r.rows(false), func(row record.OutboxRow) bool { return r.catchUpNames(row, ref) })
		if at >= 0 {
			catchUp = r.rows(false)[at]
		}
		return at >= 0
	})
	return catchUp
}

func (r *keptRun) catchUpNames(row record.OutboxRow, ref string) bool {
	payload, err := record.DecodeOutboxPayload(row)
	if err != nil {
		r.fatalf("decode outbox row %d: %v", row.ID, err)
	}
	notice, ok := payload.(record.Notice)
	return ok && notice.CatchUp != nil && notice.CatchUp.Kept != nil &&
		slices.ContainsFunc(notice.CatchUp.Kept.Decisions, func(mark record.DecisionMark) bool { return mark.Ref == ref })
}

func (r *keptRun) tellTheChildsDecision(row record.OutboxRow) *keptFate {
	r.act(func() { r.runLeftoverRow([]record.OutboxRow{row}) })
	told := r.fatesWhere(func(fate *keptFate) bool { return fate.row == row.ID && fate.told })
	if len(told) != 1 {
		r.fatalf("the catch-up of row %d told nobody", row.ID)
	}
	return told[0]
}

func (r *keptRun) rowOf(id int64) record.OutboxRow {
	left := r.rows(false)
	at := slices.IndexFunc(left, func(row record.OutboxRow) bool { return row.ID == id })
	if at < 0 {
		r.fatalf("outbox row %d has settled already", id)
	}
	return left[at]
}

func (r *keptRun) parkClosed() { r.parkAs(keptParkClosed) }

func (r *keptRun) act(op func()) {
	r.step++
	r.takeStep(op)
}

func (r *keptRun) advance(what string, waits int64, done func() bool) {
	for range keptQuiesceBound {
		if done() {
			return
		}
		steps := r.drainingSteps(waits)
		if len(steps) == 0 {
			r.fatalf("nothing is left to run before %s", what)
		}
		r.act(steps[r.rng.IntN(len(steps))])
	}
	r.fatalf("%s did not come within %d steps", what, keptQuiesceBound)
}
