package admit

import (
	"context"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// PassReport is one committed admission pass: the pass a fact's Apply or a listing ran.
// It is also the bound of a pass whose commit's outcome the store
// could not say, which an owed pass that took the fact lock after it reports (bounded): Ended is
// then the latest that pass can have committed, and Paid is 0.
type PassReport struct {
	// Fact is the type name of the fact whose Apply ran the pass, such as "intake.OwedPass".
	Fact string
	// Owed says the pass ran for intake.OwedPass.
	Owed bool
	// Began is when the fact or listing began, inside its transaction and under the fact lock.
	Began time.Time
	// Ended is when the pass's transaction committed.
	Ended time.Time
	// Paid is the owed count the pass read when it began, which it paid; 0 where none was owed.
	Paid uint64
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

// factRun records the fact or listing being applied: its name and when it began, whether the
// fact owes a pass (endFact), whether it owes it for a record admission reads it wrote
// (record.RecordsWritten, owe), and the pass it runs (beginPass), nil for none. Its reads of the
// project's live records are counted in the context Apply or reconcile hands down (factReadsKey)
// rather than here, since a read outside any fact or listing runs while one does.
type factRun struct {
	name     string
	owedPass bool
	began    time.Time
	owes     bool
	wrote    bool
	pass     *passRun
}

// startFact is the run of fact as Apply begins it at now.
func startFact(fact intake.Fact, now time.Time) factRun {
	_, owedPass := fact.(intake.OwedPass)
	return factRun{name: fmt.Sprintf("%T", fact), owedPass: owedPass, began: now}
}

// factReadsKey is the context key of the count of the reads of the project's live records the
// fact Apply runs has made (liveIssues): Apply puts it in the context it hands down, and its
// pass's line names it (endFact, logPass).
type factReadsKey struct{}

// passRun is a fact's or listing's pass (beginPass): its report as it stands once its transaction
// commits (passed), whether it pays the owe of a fact that wrote a record admission reads
// (paysWrite), for which a pass the project's pause stops judges the block (Apply's block rule),
// and what its line says of it besides.
type passRun struct {
	report    PassReport
	paysWrite bool
	reads     int
	paused    bool
	admitted  int
	released  int
}

// liveIssues is the project's live records (record.Store.LiveIssues), counted among the reads of
// the fact Apply runs where ctx carries that fact's count (factReadsKey), which its pass's line
// names. A read outside any fact counts nothing and writes nothing of admission's: the state
// route's reading of the architect-stalled arms (ArchitectStallArms) and the entry sweep's gate
// (OwesEntryWork) read the project on goroutines of their own while a fact runs, and a pass's
// reads are the reads of its own fact alone.
func (a *Admission) liveIssues(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
	if reads, ok := ctx.Value(factReadsKey{}).(*int); ok {
		*reads++
	}
	return a.store.LiveIssues(ctx, tx, a.project)
}

// beginPass begins the pass of the fact or listing being applied, once for that operation. It pays
// the owed count standing when it begins. A pass reads and judges the whole project and numbers
// itself among the passes, so it runs only under the exclusive barrier: under a tree scope it
// answers the read fence's refusal (treelock.ProjectRead) before it records anything, and the
// fact runs again exclusive. Passes therefore run one at a time, in commit order.
func (a *operation) beginPass(ctx context.Context) (*passRun, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	if a.fact.name == "" || a.fact.pass != nil {
		return a.fact.pass, nil
	}
	a.mu.Lock()
	seen, paysWrite := a.owed, a.owedByWrite > a.paid
	a.mu.Unlock()
	a.fact.pass = &passRun{report: PassReport{Fact: a.fact.name, Owed: a.fact.owedPass, Began: a.fact.began, Paid: seen},
		paysWrite: paysWrite}
	return a.fact.pass, nil
}

// applyOwedPass is the owed pass (intake.OwedPass): promote, with the block judged (Apply's block
// rule), the owed todo wake and the free-slot wake of its end (endPass), the waits log and the
// linger deadline's report, as a fact that wrote records ran its pass before the pass rule owed
// it. It runs where a pass is owed, as the count stood when it began, and no pass committed after
// the one the timer measured its rest from began (fact.Since): a pass that took the exclusive
// barrier between the timer's firing and this fact, a rank read's or a tick's, makes the rest the
// timer waited a rest from a stale pass, so this runs no pass, pays nothing and judges nothing, and
// the timer waits its rest from that pass instead. It reports the slots its pass released.
//
// A pass that began after Since and whose commit's outcome the store could not say (unsettled)
// is such a pass too, though neither admission nor the timer has its report: it may have committed
// at any moment until this fact took the barrier, which PostgreSQL grants, shared or exclusive,
// only once that pass's transaction has ended on the server, since every pass holds it exclusive:
// so the moment its ApplyFact returned is no bound on its end. This runs no pass for it either,
// pays nothing, judges nothing and writes no line, and its commit reports that pass with this
// fact's start as its end (bounded), from which the timer waits the rest.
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

// holdTodoWake records the first unlabelled todo event's wake in the event's transaction, with no due
// moment until a pass judges it (wakeForOwedTodo). A held or publishable todo already pending for
// the project covers this event too. Its one caller is a Dispatch issue fact of an issue with no
// record. That fact's scope (intake.ScopeOf) holds the issue's own key (issue/<key>), under which
// the write fence passes the held row, so the fence does not keep two events from both finding
// none: the check does, a fenced project read (record's ControllerNoticePending, ProjectRead), which
// under that shared scope answers ErrNeedsExclusive, so the fact runs again under the exclusive
// barrier, where two events cannot both find none. CreatedAt is the event's clock, not the
// database's insertion clock: the paying pass makes the row due todoWakeDelay after this event even
// across a stop.
func (a *Admission) holdTodoWake(ctx context.Context, tx pgx.Tx, issue string, now time.Time) error {
	pending, err := a.store.ControllerNoticePending(ctx, tx, a.project, record.TodoNotice, "", "", "")
	if err != nil || pending {
		return err
	}
	if hook := a.todoCheckHook.Load(); hook != nil {
		(*hook)(issue)
	}
	row, err := record.NewOutboxRow(issue, record.ControllerNotice{Kind: record.TodoNotice}, record.TodoHeldAt)
	if err != nil {
		return err
	}
	row.CreatedAt = now
	return a.store.Enqueue(ctx, tx, row)
}

// UseTodoCheckHook makes holdTodoWake call hook with the event's issue after its check finds no
// todo pending and before it enqueues the held row, so a test can hold two events between their
// checks and their writes. It panics outside a test binary, so production never sets it.
func (a *Admission) UseTodoCheckHook(hook func(issue string)) {
	if !testing.Testing() {
		panic("admit: UseTodoCheckHook outside a test binary")
	}
	a.todoCheckHook.Store(&hook)
}

// wakeForOwedTodo pays the held todo wake in the pass's transaction. Only a pass that actually
// ran pays it, including a boot or recovery on a fresh Admission with no owed count. An ordinary
// fact that runs no pass neither reads the project nor consumes the wake. The pass's final slot
// judgement comes after its promotion and releases. A free slot and registered controller make
// the existing row due at the first event's original due time; otherwise the pass consumes it.
// Defensively, a publishable todo already pending also supersedes the held intent. Rollback
// restores the held row, and no commit hook can later remove a newer event's wake.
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
			// ExpediteOutbox also wakes the existing row's lane once this commits.
			_, err = a.store.ExpediteOutbox(ctx, tx, held, held.CreatedAt.Add(todoWakeDelay))
			return err
		}
	}
	_, err = a.store.DropOutboxRow(ctx, tx, held)
	return err
}

// endFact registers what the fact's commit records before the next fact can take its turn
// (afterCommitBeforeNextFact): the pass it owes, which raises the owed count (owe), and the pass it
// ran, which pays what it read (passed). The pass's line is written once the fact commits, after
// the turn is handed on, since a hook that holds the turn writes nothing (logPass), with the reads
// of the project's live records the fact made, as ctx counted them (factReadsKey). A fact whose
// transaction rolls back records nothing and writes no line. A pass whose commit's outcome the
// store cannot say records that it is unsettled (unsettle) before the fact hands its turn on
// (pg.OnCommitOutcomeUnknown), while its other hooks wait for the store's answer; a joined
// fact's pass records it on its open transaction's outcome, and not at all where its savepoint
// rolls back.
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

// factDebtKey is the context key of the pass one fact owes one admission (factDebt), which that
// admission's OpenFact opens afresh for each fact.
type factDebtKey struct{ admission *Admission }

// factDebt is the pass one fact owes one admission: whether it owes one, whether it owes it for a
// record admission reads (owe's wrote), and the transaction its one hook is registered on (on),
// nil before. The fact's apply (endFact) and its settle (oweSettledStarts) each add to it, and the
// end of its settle registers the hook (settleDebt), which raises the owed count once, at the
// commit, with what both added: a fact owes one pass, however many of its parts owe it. A hook a
// rollback cut goes with its transaction, so a settle on another transaction registers the hook
// again. Only the goroutine applying the fact touches its debt.
type factDebt struct {
	owes, wrote bool
	on          pgx.Tx
}

// addDebt adds an owe, for a record admission reads where wrote says so, to the debt of ctx's
// fact (factDebt), and says whether ctx carries one.
func (a *Admission) addDebt(ctx context.Context, wrote bool) bool {
	debt, ok := ctx.Value(factDebtKey{a}).(*factDebt)
	if ok {
		debt.owes, debt.wrote = true, debt.wrote || wrote
	}
	return ok
}

// oweOnce adds the apply's owe to the debt of ctx's fact (addDebt), which its settle registers
// (settleDebt). An operation whose ctx carries no debt, which no fact's OpenFact opened, registers
// its owe itself, as every owe was registered before facts kept a debt.
func (a *Admission) oweOnce(ctx context.Context, wrote bool) {
	if !a.addDebt(ctx, wrote) {
		afterCommitBeforeNextFact(ctx, func() { a.owe(wrote) })
	}
}

// settleDebt registers, on tx, the one hook of the debt of ctx's fact where it owes a pass
// (afterCommitBeforeNextFact), unless that hook is registered on tx already: the last act of the
// fact's settle (SettleFact), once every part of the fact has added to the debt. A ctx that
// carries no debt registers nothing here.
func (a *Admission) settleDebt(ctx context.Context, tx pgx.Tx) {
	debt, ok := ctx.Value(factDebtKey{a}).(*factDebt)
	if !ok || !debt.owes || sameTx(debt.on, tx) {
		return
	}
	debt.on = tx
	wrote := debt.wrote
	afterCommitBeforeNextFact(ctx, func() { a.owe(wrote) })
}

// sameTx says whether left and right are one transaction or savepoint, by identity. A transaction
// that is no pointer is never the same as another, so its debt's hook is registered again.
func sameTx(left, right pgx.Tx) bool {
	l, r := reflect.ValueOf(left), reflect.ValueOf(right)
	return l.IsValid() && r.IsValid() && l.Kind() == reflect.Pointer && r.Kind() == reflect.Pointer &&
		l.Type() == r.Type() && l.Pointer() == r.Pointer()
}

// owe records one more owed pass, as the last owe of a fact that wrote a record admission reads
// where wrote says so (owedByWrite). It tells the timer the owed count.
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

// passed records that run committed, at its end: the count it paid, which only grows, so an owe
// whose hook ran after the pass began stays owed; and the last pass, which an older pass's hook
// running late never replaces, but which replaces the bound of its own end (bounded).
// It settles the pass unsettled where run is that pass or began after it, since then run took the
// fact lock after that pass's transaction ended, and an older pass's hook running late settles
// nothing. It tells the timer.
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

// unsettle records report, the pass of a fact whose commit's outcome the store could not say, as
// the pass unsettled: it may have committed, and its hooks wait for the store's answer, so the owed
// pass rests from it (applyOwedPass). It pays nothing and has no end until one settles it. A pass
// older than the one unsettled, or than the last pass reported, unsettles nothing.
func (a *Admission) unsettle(report PassReport) {
	report.Paid = 0
	a.mu.Lock()
	if report.Began.After(a.unsettled.Began) && !report.Began.Before(a.lastPass.Began) {
		a.unsettled = report
	}
	a.mu.Unlock()
}

// bounded records end as the end of report, the pass an owed pass found unsettled under the fact
// lock, where end is when that owed pass began: report's transaction held the lock until it ended,
// so end is the latest it can have committed. It settles report, records the bound as the last
// pass, with nothing paid and no line, and tells the timer, which waits its rest from it. Where
// report's own hook or a later pass settled it first, the bound records nothing.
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

// logPass writes run's line once its transaction has committed and passed has recorded its end:
// the fact that ran it, whether it was the owed pass, when it began and how long it took to its
// commit, the owed count it paid, the reads of the project's live records its fact made, whether
// the pause stopped it, and how many issues it admitted and slots it released.
func (a *Admission) logPass(run *passRun) {
	report := run.report
	a.log.Info("admission: pass", "fact", report.Fact, "owed", report.Owed, "began", report.Began,
		"duration", report.Ended.Sub(report.Began), "paid", report.Paid, "reads", run.reads, "paused", run.paused,
		"admitted", run.admitted, "released", run.released)
}

// afterCommitBeforeNextFact runs fn once ctx's transaction commits and before the next fact can
// take the pool's fact gate (intake.OnCommitBeforeNextFact), and at once for a pass outside a commit scope, as
// afterCommit does.
func afterCommitBeforeNextFact(ctx context.Context, fn func()) {
	if pg.CommitScoped(ctx) {
		intake.OnCommitBeforeNextFact(ctx, fn)
	} else {
		fn()
	}
}
