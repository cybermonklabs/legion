package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/record"
)

const keptFurtherReadSeeds = 2

var keptFurtherReadRuns = map[string]func(*keptRun, record.OutboxRow){
	"a stored catch-up is read before the next telling": func(r *keptRun, row record.OutboxRow) {
		stored := r.sendsAnswered(row, keptStores, keptStored)
		r.act(func() { r.readStored(stored) })
	},
	"a stored catch-up is read after the next telling": func(r *keptRun, row record.OutboxRow) {
		stored := r.sendsAnswered(row, keptStores, keptStored)
		r.tellInTheNextRun(stored)
		r.act(func() { r.readStored(stored) })
	},
	"a catch-up whose answer was lost is replaced and read": func(r *keptRun, row record.OutboxRow) {
		lost := r.sendsAnswered(row, keptLosesAnswer, keptLost)
		r.replaceInTheNextRun(lost)
		r.act(func() { r.readStored(lost) })
	},
	"a catch-up whose answer was lost is replaced and expires": func(r *keptRun, row record.OutboxRow) {
		lost := r.sendsAnswered(row, keptLosesAnswer, keptLost)
		r.replaceInTheNextRun(lost)
		r.act(func() { r.endUnreadAs(lost, listenerwire.ReasonExpired) })
		r.act(func() { r.hearEnd(lost) })
	},
	"the write of a telling fails": func(r *keptRun, row record.OutboxRow) {
		r.records.failsToldMark.Store(true)
		told := r.tellTheChildsDecision(row)
		if !r.records.tellingFailed(told.row) {
			r.fatalf("the telling of row %d was recorded, want its write to fail", told.row)
		}
		r.tellInTheNextRun(told)
	},
	"what an expired catch-up gave back is told before its second end": func(r *keptRun, row record.OutboxRow) {
		r.hearASecondEndAfterTheNextTelling(row, listenerwire.ReasonExpired)
	},
	"what a refused catch-up gave back is told before its second end": func(r *keptRun, row record.OutboxRow) {
		r.hearASecondEndAfterTheNextTelling(row, listenerwire.ReasonRecipientRefused)
	},
	"the child moves after a telling whose settlement failed": func(r *keptRun, row record.OutboxRow) {
		r.act(r.toggleForget)
		told := r.tellTheChildsDecision(row)
		r.act(r.toggleForget)
		r.tellInTheChildsOwnTree(told)
	},
	"the child moves, and a stored catch-up of the old tree is read": func(r *keptRun, row record.OutboxRow) {
		stored := r.sendsAnswered(row, keptStores, keptStored)
		r.tellInTheChildsOwnTree(stored)
		r.act(func() { r.readStored(stored) })
	},
	"the child moves, and a catch-up of the old tree whose answer was lost is read": func(r *keptRun, row record.OutboxRow) {
		lost := r.sendsAnswered(row, keptLosesAnswer, keptLost)
		r.tellInTheChildsOwnTree(lost)
		r.advance(fmt.Sprintf("the catch-up of row %d is replaced", lost.row), 0, func() bool { return r.isReplaced(lost) })
		r.act(func() { r.readStored(lost) })
	},
}

func driveKeptFurtherReads(t *testing.T, count func(keptCounts)) {
	for name, further := range keptFurtherReadRuns {
		for seed := int64(1); seed <= keptFurtherReadSeeds; seed++ {
			t.Run(fmt.Sprintf("%s/seed-%d", name, seed), func(t *testing.T) {
				t.Parallel()
				run := newKeptRun(t, seed, 0)
				further(run, run.queueTheChildsCatchUp())
				run.quiesce()
				run.held()
				run.report()
				count(run.counts)
			})
		}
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

func (r *keptRun) hearASecondEndAfterTheNextTelling(row record.OutboxRow, reason string) {
	told := r.tellTheChildsDecision(row)
	r.act(func() { r.endUnreadAs(told, reason) })
	r.act(func() { r.hearEnd(told) })
	r.tellInTheNextRun(told)
	r.act(func() { r.hearEnd(told) })
}

func (r *keptRun) tellInTheChildsOwnTree(fate *keptFate) {
	r.act(r.parkClosed)
	r.act(r.handOverChild)
	r.advance("the child's own architect is told "+fate.refs[0], 0, func() bool {
		return r.standingOf(fate.refs[0], keptChild, fate.row) == keptStandsConfirmed
	})
}
