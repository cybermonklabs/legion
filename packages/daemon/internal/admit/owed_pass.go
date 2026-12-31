package admit

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type PassReport struct {
	Fact  string
	Owed  bool
	Began time.Time
	Ended time.Time
	Paid  uint64
}

type OwedPassTimer interface {
	Owe(owed uint64)
	Passed(report PassReport)
}

func (a *Admission) UseOwedPassTimer(timer OwedPassTimer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.owedTimer = timer
}

func (a *Admission) OwedPasses() (owed, paid uint64, last PassReport) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.owed, a.paid, a.lastPass
}

type factRun struct {
	name     string
	owedPass bool
	repairs  bool
	began    time.Time
	owes     bool
	wrote    bool
	pass     *passRun
}

func startFact(fact intake.Fact, now time.Time) factRun {
	_, owedPass := fact.(intake.OwedPass)
	_, named := intake.IssueOf(fact)
	_, booted := fact.(intake.DaemonBooted)
	return factRun{name: fmt.Sprintf("%T", fact), owedPass: owedPass, repairs: named || booted, began: now}
}

type factReadsKey struct{}

// factReads is what one fact read. lists counts its reads of the live issues. leavesChildWait says
// that the fact's latest line reading still leaves a parent's child wait for a later pass: the parent
// has open children and does not wait on them yet, and either the fact holds no current Dispatch
// reading of the parent (only that reading says whether the parent's plan keeps the wait), or the
// parent already started and its step-based reading keeps the wait, which only settleRetainedTrees
// moves. A pass inside the admission transaction does not run settleRetainedTrees; a pass outside it
// that moves the parent reads the line again, and that later reading clears the mark. A marked pass
// leaves the debt it saw to the owed pass, which reads every live issue first and settles the
// retained trees.
type factReads struct {
	lists           int
	leavesChildWait bool
}

func withFactReads(ctx context.Context) context.Context {
	return context.WithValue(ctx, factReadsKey{}, new(factReads))
}

func setLeavesChildWait(ctx context.Context, leaves bool) {
	if reads, ok := ctx.Value(factReadsKey{}).(*factReads); ok {
		reads.leavesChildWait = leaves
	}
}

type passRun struct {
	report      PassReport
	paidAtBegin uint64
	paysWrite   bool
	repairs     bool
	reads       int
	paused      bool
	admitted    int
	released    int
}

func (a *Admission) liveIssues(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
	if reads, ok := ctx.Value(factReadsKey{}).(*factReads); ok {
		reads.lists++
	}
	return a.store.LiveIssues(ctx, tx, a.project)
}

func (a *Admission) keepUnadopted(ctx context.Context, roots []string) {
	afterCommitBeforeNextFact(ctx, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		a.leftQueued = roots
	})
	if len(roots) != 0 {
		a.oweOnce(ctx, false, false)
	}
}

func (a *Admission) leftUnadopted() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.leftQueued
}

func (a *operation) beginPass(settled bool) *passRun {
	if a.fact.name == "" || a.fact.pass != nil {
		return a.fact.pass
	}
	a.mu.Lock()
	seen, paidAtBegin, paysWrite, paysRepair := a.owed, a.paid, a.owedByWrite > a.paid, a.owedByRepair > a.paid
	if len(a.retainedListings) != 0 || !settled && len(a.leftQueued) != 0 {
		seen = a.paid
	}
	a.mu.Unlock()
	a.fact.pass = &passRun{report: PassReport{Fact: a.fact.name, Owed: a.fact.owedPass, Began: a.fact.began, Paid: seen},
		paidAtBegin: paidAtBegin, paysWrite: paysWrite, repairs: a.fact.repairs || paysRepair}
	return a.fact.pass
}

func (a *operation) applyOwedPass(ctx context.Context, tx pgx.Tx, fact intake.OwedPass) ([]string, error) {
	a.mu.Lock()
	unsettled := a.unsettled
	stale, owes := a.lastPass.Began.After(fact.Since), a.owed > a.paid
	a.mu.Unlock()
	if unsettled.Began.After(fact.Since) {
		end := a.fact.began
		afterCommitBeforeNextFact(ctx, func() { a.bounded(unsettled, end) })
		return nil, nil
	}
	if stale || !owes {
		return nil, nil
	}
	_, released, err := a.promote(ctx, tx)
	return released, err
}

func (a *Admission) holdTodoWake(ctx context.Context, tx pgx.Tx, issue string, now time.Time) error {
	pending, err := a.store.ControllerNoticePending(ctx, tx, a.project, record.TodoNotice)
	if err != nil || pending {
		return err
	}
	row, err := record.NewOutboxRow(issue, record.ControllerNotice{Kind: record.TodoNotice}, record.TodoHeldAt)
	if err != nil {
		return err
	}
	row.CreatedAt = now
	return a.store.Enqueue(ctx, tx, row)
}

func (a *operation) wakeForOwedTodo(ctx context.Context, tx pgx.Tx, final func() (*passJudgement, error)) error {
	if a.fact.pass == nil {
		return nil
	}
	held, covered, err := record.HeldTodoWake(ctx, tx, a.project)
	if err != nil || held.ID == 0 {
		return err
	}
	var session string
	if !covered {
		session, err = a.store.ControllerSession(ctx, tx, a.project)
		if err != nil {
			return err
		}
	}
	if session != "" {
		judged, err := final()
		if err != nil {
			return err
		}
		if a.slotFree(judged) {
			_, err = a.store.ExpediteOutbox(ctx, tx, held, held.CreatedAt.Add(todoWakeDelay))
			return err
		}
	}
	_, err = a.store.DropOutboxRow(ctx, tx, held)
	return err
}

func (a *operation) endFact(ctx context.Context) {
	if a.fact.owes {
		a.oweOnce(ctx, a.fact.wrote, a.fact.repairs)
	}
	if run := a.fact.pass; run != nil {
		if reads, ok := ctx.Value(factReadsKey{}).(*factReads); ok {
			run.reads = reads.lists
			// The owed pass pays even so: it read every live issue it could and settled what it
			// could, and one more owed pass would do the same, so keeping its debt would only repeat it.
			if reads.leavesChildWait && !a.fact.owedPass {
				run.report.Paid = run.paidAtBegin
			}
		}
		afterCommitBeforeNextFact(ctx, func() { a.passed(run) })
		afterCommit(ctx, func() { a.logPass(run) })
		if pg.CommitScoped(ctx) {
			report := run.report
			pg.OnCommitOutcomeUnknown(ctx, func() { a.unsettle(report) })
		}
	}
}

type factDebtKey struct{ admission *Admission }

type factDebt struct {
	owes, wrote, repairs bool
	on                   pgx.Tx
}

func (a *Admission) addDebt(ctx context.Context, wrote, repairs bool) bool {
	debt, ok := ctx.Value(factDebtKey{a}).(*factDebt)
	if ok {
		debt.owes, debt.wrote, debt.repairs = true, debt.wrote || wrote, debt.repairs || repairs
	}
	return ok
}

func (a *Admission) oweOnce(ctx context.Context, wrote, repairs bool) {
	if !a.addDebt(ctx, wrote, repairs) {
		afterCommitBeforeNextFact(ctx, func() { a.oweDebt(wrote, repairs) })
	}
}

func (a *Admission) lockOrOwePass(ctx context.Context, tx pgx.Tx, copied record.Issue) (bool, error) {
	stands, err := a.store.LockCurrentIssue(ctx, tx, copied)
	if err == nil && !stands {
		a.oweOnce(ctx, false, false)
	}
	return stands, err
}

func (a *Admission) settleDebt(ctx context.Context, tx pgx.Tx) {
	debt, ok := ctx.Value(factDebtKey{a}).(*factDebt)
	if !ok || !debt.owes || sameTx(debt.on, tx) {
		return
	}
	debt.on = tx
	wrote, repairs := debt.wrote, debt.repairs
	afterCommitBeforeNextFact(ctx, func() { a.oweDebt(wrote, repairs) })
}

func sameTx(left, right pgx.Tx) bool {
	l, r := reflect.ValueOf(left), reflect.ValueOf(right)
	return l.IsValid() && r.IsValid() && l.Kind() == reflect.Pointer && r.Kind() == reflect.Pointer &&
		l.Type() == r.Type() && l.Pointer() == r.Pointer()
}

func (a *Admission) QueueRetainedListings(ctx context.Context, summaries []intake.DispatchIssue) {
	if len(summaries) == 0 {
		return
	}
	afterCommitBeforeNextFact(ctx, func() {
		a.mu.Lock()
		if a.retainedListings == nil {
			a.retainedListings = make(map[string]heldSummary)
		}
		queued := false
		for _, summary := range summaries {
			if held, found := a.retainedListings[summary.Key]; found && summary.Seq < held.summary.Seq {
				continue
			}
			a.stamps++
			a.retainedListings[summary.Key] = heldSummary{summary: summary, stamp: a.stamps}
			queued = true
		}
		a.mu.Unlock()
		if queued {
			a.oweDebt(true, true)
		}
	})
}

func (a *Admission) clearRetainedListings(listings map[string]heldSummary) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, applied := range listings {
		if a.retainedListings[key].stamp == applied.stamp {
			delete(a.retainedListings, key)
		}
	}
}

func (a *Admission) owe(wrote bool) {
	a.oweDebt(wrote, false)
}

func (a *Admission) oweDebt(wrote, repairs bool) {
	a.mu.Lock()
	a.owed++
	if wrote {
		a.owedByWrite = a.owed
	}
	if repairs {
		a.owedByRepair = a.owed
	}
	owed, timer := a.owed, a.owedTimer
	a.mu.Unlock()
	if timer != nil {
		timer.Owe(owed)
	}
}

func (a *Admission) passed(run *passRun) {
	run.report.Ended = a.now()
	report := run.report
	a.mu.Lock()
	a.paid = max(a.paid, report.Paid)
	if !report.Began.Before(a.lastPass.Began) {
		a.lastPass = report
	}
	if !report.Began.Before(a.unsettled.Began) {
		a.unsettled = PassReport{}
	}
	timer := a.owedTimer
	a.mu.Unlock()
	if timer != nil {
		timer.Passed(report)
	}
}

func (a *Admission) unsettle(report PassReport) {
	report.Paid = 0
	a.mu.Lock()
	if report.Began.After(a.unsettled.Began) && !report.Began.Before(a.lastPass.Began) {
		a.unsettled = report
	}
	a.mu.Unlock()
}

func (a *Admission) bounded(report PassReport, end time.Time) {
	report.Ended = end
	a.mu.Lock()
	if !a.unsettled.Began.Equal(report.Began) {
		a.mu.Unlock()
		return
	}
	a.unsettled = PassReport{}
	if !report.Began.Before(a.lastPass.Began) {
		a.lastPass = report
	}
	timer := a.owedTimer
	a.mu.Unlock()
	if timer != nil {
		timer.Passed(report)
	}
}

func (a *Admission) logPass(run *passRun) {
	report := run.report
	a.log.Info("admission: pass", "fact", report.Fact, "owed", report.Owed, "began", report.Began,
		"duration", report.Ended.Sub(report.Began), "paid", report.Paid, "reads", run.reads, "paused", run.paused,
		"admitted", run.admitted, "released", run.released)
}

func afterCommitBeforeNextFact(ctx context.Context, fn func()) {
	if pg.CommitScoped(ctx) {
		intake.OnCommitBeforeNextFact(ctx, fn)
	} else {
		fn()
	}
}
