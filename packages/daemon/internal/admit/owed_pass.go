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

// PassReport is one committed admission pass: the pass a fact's Apply or a listing ran.
// It is also the bound of a pass whose commit's outcome the store
// could not say, which an owed pass that took the fact lock after it reports (bounded): Ended is
// then the latest that pass can have committed, and Paid is 0.
type PassReport struct {
	Fact  string
	Owed  bool
	Began time.Time
	Ended time.Time
	Paid  uint64
}

// OwedPassTimer is the daemon's one timer for the owed pass (internal/daemon's
// wakeForOwedPasses), as admission tells it what the pass rule owes and which passes ran
// (UseOwedPassTimer). It is told outside any transaction and never while admission's mutex is
// held: Owe once a fact, a catch-up release or a tree cleanup's confirmation
// (TreeCleanupConfirmed) that owes a pass has taken effect, with the owed count after it, and
// Passed once any pass has committed, or once an owed pass has bounded the end of a pass whose
// commit's outcome the store could not say (bounded). A fact's commit tells it before the next
// fact can take the pool's fact gate (intake.OnCommitBeforeNextFact), which holds the gate while
// it runs, so neither may wait on anything.
type OwedPassTimer interface {
	Owe(owed uint64)
	Passed(report PassReport)
}

// UseOwedPassTimer registers timer, which admission tells of every owe and every committed pass.
// It is a setter for the reason UseExperiments is: an admission a test builds with none registered
// tells nothing.
func (a *Admission) UseOwedPassTimer(timer OwedPassTimer) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.owedTimer = timer
}

// OwedPasses reads the owed count, the count paid, and the last committed pass (the zero report
// before the first), or the bound of a pass whose commit's outcome the store could not say
// (bounded): a pass is owed while owed is above paid. No production code reads it, since the
// daemon's timer is told of each change as it happens (UseOwedPassTimer): the tests of admit, api
// and daemon read it to settle the passes owed, and daemon's to start a fixture's timer over an
// admission that already owes.
func (a *Admission) OwedPasses() (owed, paid uint64, last PassReport) {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.owed, a.paid, a.lastPass
}

type factRun struct {
	name     string
	owedPass bool
	began    time.Time
	owes     bool
	wrote    bool
	pass     *passRun
}

func startFact(fact intake.Fact, now time.Time) factRun {
	_, owedPass := fact.(intake.OwedPass)
	return factRun{name: fmt.Sprintf("%T", fact), owedPass: owedPass, began: now}
}

type factReadsKey struct{}

type passRun struct {
	report    PassReport
	paysWrite bool
	reads     int
	paused    bool
	admitted  int
	released  int
}

func (a *Admission) liveIssues(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
	if reads, ok := ctx.Value(factReadsKey{}).(*int); ok {
		*reads++
	}
	return a.store.LiveIssues(ctx, tx, a.project)
}

func (a *operation) beginPass() *passRun {
	if a.fact.name == "" || a.fact.pass != nil {
		return a.fact.pass
	}
	a.mu.Lock()
	seen, paysWrite := a.owed, a.owedByWrite > a.paid
	a.mu.Unlock()
	a.fact.pass = &passRun{report: PassReport{Fact: a.fact.name, Owed: a.fact.owedPass, Began: a.fact.began, Paid: seen},
		paysWrite: paysWrite}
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
	pending, err := a.store.ControllerNoticePending(ctx, tx, a.project, record.TodoNotice, "", "", "")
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
		a.oweOnce(ctx, a.fact.wrote)
	}
	if run := a.fact.pass; run != nil {
		if reads, ok := ctx.Value(factReadsKey{}).(*int); ok {
			run.reads = *reads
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
	owes, wrote bool
	on          pgx.Tx
}

func (a *Admission) addDebt(ctx context.Context, wrote bool) bool {
	debt, ok := ctx.Value(factDebtKey{a}).(*factDebt)
	if ok {
		debt.owes, debt.wrote = true, debt.wrote || wrote
	}
	return ok
}

func (a *Admission) oweOnce(ctx context.Context, wrote bool) {
	if !a.addDebt(ctx, wrote) {
		afterCommitBeforeNextFact(ctx, func() { a.owe(wrote) })
	}
}

func (a *Admission) settleDebt(ctx context.Context, tx pgx.Tx) {
	debt, ok := ctx.Value(factDebtKey{a}).(*factDebt)
	if !ok || !debt.owes || sameTx(debt.on, tx) {
		return
	}
	debt.on = tx
	wrote := debt.wrote
	afterCommitBeforeNextFact(ctx, func() { a.owe(wrote) })
}

func sameTx(left, right pgx.Tx) bool {
	l, r := reflect.ValueOf(left), reflect.ValueOf(right)
	return l.IsValid() && r.IsValid() && l.Kind() == reflect.Pointer && r.Kind() == reflect.Pointer &&
		l.Type() == r.Type() && l.Pointer() == r.Pointer()
}

func (a *Admission) owe(wrote bool) {
	a.mu.Lock()
	a.owed++
	if wrote {
		a.owedByWrite = a.owed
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
