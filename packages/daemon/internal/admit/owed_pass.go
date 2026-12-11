package admit

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// PassReport is one committed admission pass: the pass a fact's Apply ran, the owed pass's or a
// fact's own (Apply's pass rule). It is also the bound of a pass whose commit's outcome the store
// could not say, which an owed pass that took the fact lock after it reports (bounded): Ended is
// then the latest that pass can have committed, and Paid is 0.
type PassReport struct {
	// Fact is the type name of the fact whose Apply ran the pass, such as "intake.OwedPass".
	Fact string
	// Owed says the pass ran for intake.OwedPass.
	Owed bool
	// Began is when Apply began the pass, inside the fact's transaction and so under the fact lock.
	Began time.Time
	// Ended is when the pass's transaction committed.
	Ended time.Time
	// Paid is the owed count the pass read when it began, which it paid; 0 where none was owed.
	Paid uint64
}

// OwedPassTimer is the daemon's one timer for the owed pass (internal/daemon's
// wakeForOwedPasses), as admission tells it what the pass rule owes and which passes ran
// (UseOwedPassTimer). It is told outside any transaction and never while admission's mutex is
// held: Owe once a fact or a catch-up release that owes a pass has taken effect, with the owed
// count after it, and Passed once any pass has committed, or once an owed pass has bounded the end
// of a pass whose commit's outcome the store could not say (bounded). A fact's commit tells it
// before the next fact can take its turn (intake.OnCommitBeforeNextFact), which holds the turn
// while it runs, so neither may wait on anything.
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

// owedTodoWake is the controller's todo wake an unlabelled todo event owes with its pass (applyFact):
// the event's issue, the moment it made the wake due, todoWakeDelay after itself, and the owed
// count its owe raised (owe): a pass that read an owed count at or above it when it began judged
// the project after the event, so its commit pays the wake or covers it (passed). The pass that
// pays it queues it where it finds a slot free (wakeForOwedTodo).
type owedTodoWake struct {
	issue string
	due   time.Time
	owed  uint64
}

// factRun is what Apply records of the fact it runs: its type name and when Apply began it,
// whether it owes a pass (endFact), whether it owes it for a record admission reads it wrote
// (record.RecordsWritten, owe), the todo wake it owes with it, and the pass it runs (beginPass),
// nil for none. The fact's reads of the project's live records are counted in the context Apply
// hands down (factReadsKey) rather than here, since a read outside any fact runs while a fact does.
type factRun struct {
	name     string
	owedPass bool
	began    time.Time
	owes     bool
	wrote    bool
	todo     *owedTodoWake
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

// passRun is a pass Apply runs (beginPass): its report as it stands once its transaction commits
// (passed), the first owed todo wake standing when it began, which it pays, whether it pays the
// owe of a fact that wrote a record admission reads (paysWrite), for which a pass the project's
// pause stops judges the block (Apply's block rule), and what its line says of it besides.
type passRun struct {
	report    PassReport
	todo      *owedTodoWake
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

// beginPass begins the pass of the fact Apply runs, once for the fact, and answers it: the pass
// began when Apply did, under the fact lock, and it pays the owed count and the first owed todo
// wake standing (owedTodos) it reads now, which every owe committed before the fact took the lock
// has raised (intake.OnCommitBeforeNextFact), the owe of a fact that wrote a record admission
// reads among them where the last such owe is above the count paid (owedByWrite). A pass no fact
// runs (Reconcile's) begins none and answers nil.
func (a *Admission) beginPass() *passRun {
	if a.fact.name == "" || a.fact.pass != nil {
		return a.fact.pass
	}
	var todo *owedTodoWake
	a.mu.Lock()
	seen, paysWrite := a.owed, a.owedByWrite > a.paid
	if len(a.owedTodos) > 0 {
		todo = a.owedTodos[0]
	}
	a.mu.Unlock()
	a.fact.pass = &passRun{report: PassReport{Fact: a.fact.name, Owed: a.fact.owedPass, Began: a.fact.began, Paid: seen}, todo: todo,
		paysWrite: paysWrite}
	return a.fact.pass
}

// applyOwedPass is the owed pass (intake.OwedPass): promote, with the block judged (Apply's block
// rule), the owed todo wake and the free-slot wake of its end (endPass), the waits log and the
// linger deadline's report, as a fact that wrote records ran its pass before the pass rule owed
// it. It runs where a pass is owed, as the count stood when it began, and no pass committed after
// the one the timer measured its rest from began (fact.Since): a pass that took the fact lock
// between the timer's firing and this fact, a rank read's or a tick's, makes the rest the timer
// waited a rest from a stale pass, so this runs no pass, pays nothing and judges nothing, and the
// timer waits its rest from that pass instead. It reports the slots its pass released.
//
// A pass that began after Since and whose commit's outcome the store could not say (unsettled)
// is such a pass too, though neither admission nor the timer has its report: it may have committed
// at any moment until this fact took the fact lock, which its transaction held until it ended, so
// the moment its ApplyFact returned is no bound on its end. This runs no pass for it either, pays
// nothing, judges nothing and writes no line, and its commit reports that pass with this fact's
// start as its end (bounded), from which the timer waits the rest.
func (a *Admission) applyOwedPass(ctx context.Context, tx pgx.Tx, fact intake.OwedPass) ([]string, error) {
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

// wakeForOwedTodo queues the controller's todo wake the fact's pass pays, where the pass's final
// judgement (final, endPass) finds a slot free after the pass's own promotion and releases
// (slotFree): on the issue of the first unlabelled todo event that owed it since the last pass that
// paid one, due when that event made it due, under the rules of every slot wake
// (wakeController). The pass pays the wake whether it queues it or not (passed), as the event's own
// judgement did before its pass was owed.
func (a *Admission) wakeForOwedTodo(ctx context.Context, tx pgx.Tx, final func() (*passJudgement, error)) error {
	run := a.fact.pass
	if run == nil || run.todo == nil {
		return nil
	}
	judged, err := final()
	if err != nil || !a.slotFree(judged) {
		return err
	}
	_, err = a.wakeController(ctx, tx, record.ControllerNotice{Kind: record.TodoNotice}, run.todo.issue, run.todo.due)
	return err
}

// endFact registers what the fact's commit records before the next fact can take its turn
// (afterCommitBeforeNextFact): the pass it owes, which raises the owed count (owe), and the pass it
// ran, which pays what it read (passed). The pass's line is written once the fact commits, after
// the turn is handed on, since a hook that holds the turn writes nothing (logPass), with the reads
// of the project's live records the fact made, as ctx counted them (factReadsKey). A fact whose
// transaction rolls back records nothing and writes no line. A pass whose commit's outcome the
// store cannot say records that it is unsettled (unsettle) before the fact hands its turn on
// (store.OnCommitOutcomeUnknown), while its other hooks wait for the store's answer; a joined
// fact's pass records it on its open transaction's outcome, and not at all where its savepoint
// rolls back.
func (a *Admission) endFact(ctx context.Context) {
	if a.fact.owes {
		todo, wrote := a.fact.todo, a.fact.wrote
		afterCommitBeforeNextFact(ctx, func() { a.owe(todo, wrote) })
	}
	if run := a.fact.pass; run != nil {
		if reads, ok := ctx.Value(factReadsKey{}).(*int); ok {
			run.reads = *reads
		}
		afterCommitBeforeNextFact(ctx, func() { a.passed(run) })
		afterCommit(ctx, func() { a.logPass(run) })
		if store.CommitScoped(ctx) {
			report := run.report
			store.OnCommitOutcomeUnknown(ctx, func() { a.unsettle(report) })
		}
	}
}

// owe records one more owed pass, as the last owe of a fact that wrote a record admission reads
// where wrote says so (owedByWrite), and todo, where the fact owed the controller's todo wake with
// its pass, at the end of the owed todo wakes (owedTodos), with the owed count it raised. It tells
// the timer the owed count.
func (a *Admission) owe(todo *owedTodoWake, wrote bool) {
	a.mu.Lock()
	a.owed++
	if wrote {
		a.owedByWrite = a.owed
	}
	if todo != nil {
		todo.owed = a.owed
		a.owedTodos = append(a.owedTodos, todo)
	}
	owed, timer := a.owed, a.owedTimer
	a.mu.Unlock()
	if timer != nil {
		timer.Owe(owed)
	}
}

// passed records that run committed, at its end: the count it paid, which only grows, so an owe
// whose hook ran after the pass began stays owed; every owed todo wake owed before it began as
// paid, the first, which run paid itself (wakeForOwedTodo), and the rest, whose events run's
// judgement came after, so a wake owed after run began stays owed for the next pass, in whatever
// order the late hooks of passes whose commit's outcome the store could not say run, and the wakes
// of a pass that rolled back stay too, since it calls no passed; and the last pass, which an older
// pass's hook running late never replaces, but which replaces the bound of its own end (bounded).
// It settles the pass unsettled where run is that pass or began after it, since then run took the
// fact lock after that pass's transaction ended, and an older pass's hook running late settles
// nothing. It tells the timer.
func (a *Admission) passed(run *passRun) {
	run.report.Ended = a.now()
	report := run.report
	a.mu.Lock()
	a.paid = max(a.paid, report.Paid)
	a.owedTodos = slices.DeleteFunc(a.owedTodos, func(wake *owedTodoWake) bool { return wake.owed <= report.Paid })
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
// take its turn (intake.OnCommitBeforeNextFact), and at once for a pass outside a commit scope, as
// afterCommit does.
func afterCommitBeforeNextFact(ctx context.Context, fn func()) {
	if store.CommitScoped(ctx) {
		intake.OnCommitBeforeNextFact(ctx, fn)
	} else {
		fn()
	}
}
