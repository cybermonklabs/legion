package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const keptFurtherReadSeeds = 2

var keptFurtherReadRuns = map[string]struct {
	run   func(*keptRun, record.OutboxRow)
	reads int
}{
	"a stored catch-up is read before the next telling": {reads: 1, run: func(r *keptRun, row record.OutboxRow) {
		stored := r.sendsAnswered(row, keptStores, keptStored)
		r.act(func() { r.readStored(stored) })
	}},
	"a stored catch-up is read after the next telling": {reads: 1, run: func(r *keptRun, row record.OutboxRow) {
		stored := r.sendsAnswered(row, keptStores, keptStored)
		r.tellInTheNextRun(stored)
		r.act(func() { r.readStored(stored) })
	}},
	"a catch-up whose answer was lost is replaced and read": {reads: 1, run: func(r *keptRun, row record.OutboxRow) {
		lost := r.sendsAnswered(row, keptLosesAnswer, keptLost)
		r.replaceInTheNextRun(lost)
		r.act(func() { r.readStored(lost) })
	}},
	"a catch-up whose answer was lost is replaced and expires": {run: func(r *keptRun, row record.OutboxRow) {
		lost := r.sendsAnswered(row, keptLosesAnswer, keptLost)
		r.replaceInTheNextRun(lost)
		r.act(func() { r.endUnreadAs(lost, listenerwire.ReasonExpired) })
		r.act(func() { r.hearEnd(lost) })
	}},
	"the write of a telling fails": {run: func(r *keptRun, row record.OutboxRow) {
		r.records.failsToldMark.Store(true)
		told := r.tellTheChildsDecision(row)
		if !r.records.tellingFailed(told.row) {
			r.fatalf("the telling of row %d was recorded, want its write to fail", told.row)
		}
		r.tellInTheNextRun(told)
	}},
	"what an expired catch-up gave back is told before its second end": {run: func(r *keptRun, row record.OutboxRow) {
		r.hearASecondEndAfterTheNextTelling(row, listenerwire.ReasonExpired)
	}},
	"what a refused catch-up gave back is told before its second end": {run: func(r *keptRun, row record.OutboxRow) {
		r.hearASecondEndAfterTheNextTelling(row, listenerwire.ReasonRecipientRefused)
	}},
	"the child moves after a telling whose settlement failed": {run: func(r *keptRun, row record.OutboxRow) {
		r.act(r.toggleForget)
		told := r.tellTheChildsDecision(row)
		r.act(r.toggleForget)
		r.tellInTheChildsOwnTree(told)
	}},
	"the child moves, and a stored catch-up of the old tree is read": {reads: 1, run: func(r *keptRun, row record.OutboxRow) {
		stored := r.sendsAnswered(row, keptStores, keptStored)
		r.tellInTheChildsOwnTree(stored)
		r.act(func() { r.readStored(stored) })
	}},
	"the child moves, and a catch-up of the old tree whose answer was lost is read": {reads: 1, run: func(r *keptRun, row record.OutboxRow) {
		lost := r.sendsAnswered(row, keptLosesAnswer, keptLost)
		r.tellInTheChildsOwnTree(lost)
		r.advance("nothing else is left to run", lost.row, func() bool { return len(r.drainingSteps(lost.row)) == 0 })
		r.advance(fmt.Sprintf("the catch-up of row %d is replaced", lost.row), 0, func() bool { return r.isReplaced(lost) })
		r.act(func() { r.readStored(lost) })
	}},
	"the child moves, and two stored catch-ups of the old tree are read": {reads: 2, run: func(r *keptRun, row record.OutboxRow) {
		first := r.sendsAnswered(row, keptStores, keptStored)
		second := r.sendsAnswered(r.queueInTheNextRun(first), keptStores, keptStored)
		r.tellInTheChildsOwnTree(second)
		r.act(func() { r.readStored(first) })
		r.act(func() { r.readStored(second) })
	}},
	"the child moves after two tellings, the write of the first and the settlement of the second failed": {run: func(r *keptRun, row record.OutboxRow) {
		r.records.failsToldMark.Store(true)
		first := r.tellTheChildsDecision(row)
		next := r.queueInTheNextRun(first)
		r.act(r.toggleForget)
		second := r.tellTheChildsDecision(next)
		r.act(r.toggleForget)
		r.tellInTheChildsOwnTree(second)
	}},
}

func driveKeptFurtherReads(t *testing.T, count func(keptCounts)) {
	drive := func(name string, reads int, further func(*keptRun)) {
		for seed := int64(1); seed <= keptFurtherReadSeeds; seed++ {
			t.Run(fmt.Sprintf("%s/seed-%d", name, seed), func(t *testing.T) {
				t.Parallel()
				run := newKeptRun(t, seed, 0)
				further(run)
				run.requireStoredReads(reads)
				run.quiesce()
				run.waitMachines()
				run.held()
				run.report()
				count(run.counts)
			})
		}
	}
	for name, further := range keptFurtherReadRuns {
		drive(name, further.reads, func(r *keptRun) { further.run(r, r.queueTheChildsCatchUp()) })
	}
	drive("the child moves while the old tree's start waits for its turn, and that task is taken back", 0, func(r *keptRun) {
		r.keepTheChildsDecision()
		r.act(r.readmit)
		r.advance("the root's start with the child's decision waits for its turn", 0, func() bool {
			return r.deathEnabled(r.root) && r.namesKeptDecisions(r.root)
		})
		r.act(r.parkClosed)
		r.act(r.handOverChild)
		r.act(func() { r.deathInTheTasksTurn(r.root) })
	})
}

func (r *keptRun) requireStoredReads(want int) {
	r.t.Helper()
	ref := r.tracked[0].ref
	reads := r.untold[ref]
	if len(reads) != want {
		r.fatalf("%s had %d named stored reads before quiescence, want %d", ref, len(reads), want)
	}
	seen := make(map[int64]bool, len(reads))
	for _, read := range reads {
		if read.tree != keptRoot || seen[read.row] {
			r.fatalf("%s: row %d was read in %q, want one read of that row in %q", ref, read.row, read.tree, keptRoot)
		}
		seen[read.row] = true
	}
}

func (r *keptRun) sendsAnswered(row record.OutboxRow, mode keptPublishMode, want keptFateState) *keptFate {
	r.publisher.setMode(mode)
	r.act(func() { r.runLeftoverRow([]record.OutboxRow{row}) })
	r.publisher.setMode(keptDelivers)
	sent := r.fatesWhere(func(fate *keptFate) bool { return fate.row == row.ID && fate.state == want })
	if len(sent) != 1 {
		r.fatalf("the send of row %d is not %s", row.ID, want)
	}
	return sent[0]
}

func (r *keptRun) isReplaced(fate *keptFate) bool {
	return !r.waitsForItsSend(fate.row) && r.copiesOf(fate.row) == 0
}

func (r *keptRun) replaceInTheNextRun(fate *keptFate) {
	r.act(r.parkClosed)
	r.act(r.readmit)
	r.advance(fmt.Sprintf("the catch-up of row %d is replaced", fate.row), 0, func() bool { return r.isReplaced(fate) })
}

func (r *keptRun) tellInTheNextRun(fate *keptFate) {
	r.replaceInTheNextRun(fate)
	r.advance("the next run's architect is told "+fate.refs[0], 0, func() bool { return !r.holderOf(fate.refs[0]).kept })
}

func (r *keptRun) queueInTheNextRun(fate *keptFate) record.OutboxRow {
	r.act(r.parkClosed)
	return r.queueACatchUpFor(fate.refs[0])
}

func (r *keptRun) hearsTheEndOf(row record.OutboxRow, reason string) *keptFate {
	told := r.tellTheChildsDecision(row)
	r.act(func() { r.endUnreadAs(told, reason) })
	r.act(func() { r.hearEnd(told) })
	return told
}

func (r *keptRun) hearASecondEndAfterTheNextTelling(row record.OutboxRow, reason string) {
	told := r.hearsTheEndOf(row, reason)
	r.tellInTheNextRun(told)
	r.act(func() { r.hearEnd(told) })
}

func (r *keptRun) tellInTheChildsOwnTree(fate *keptFate) {
	r.act(r.parkClosed)
	r.act(r.handOverChild)
	r.advance("the child's own architect is told "+fate.refs[0], fate.row, func() bool {
		return r.standingOf(fate.refs[0], keptChild, fate.row) == keptStandsConfirmed
	})
}
