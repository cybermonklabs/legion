package admit

import (
	"cmp"
	"context"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
)

type PassReport struct {
	Fact            string
	Owed            bool
	Began           time.Time
	Ended           time.Time
	Paid            uint64
	DeferredMembers bool
	CapacityHeld    int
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

// RefreshCapacityAdmissions requests the ordinary pass when a capacity hold changes.
func (a *Admission) RefreshCapacityAdmissions() {
	a.oweDebt(true, true)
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

type passRun struct {
	report       PassReport
	capacityHeld []string
	paysWrite    bool
	repairs      bool
	rereadsMade  uint64
	reads        int
	paused       bool
	admitted     int
	released     int
}

func (a *Admission) liveIssues(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
	if reads, ok := ctx.Value(factReadsKey{}).(*int); ok {
		*reads++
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

// OwesReread says whether Dispatch has asked for a reread (intake.ProjectUpdated) since admission last read each issue of
// the project.
func (a *Admission) OwesReread() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.rereadsMade < a.rereadsAsked
}

func (a *Admission) askReread() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rereadsAsked++
}

func rereadSince(ctx context.Context, asked uint64) bool {
	readings, _ := ctx.Value(taskAdmissionReadKey{}).(map[string]taskAdmissionRead)
	for _, read := range readings {
		if read.rereadsAsked < asked {
			return false
		}
	}
	return true
}

// ReadStopsWork reports whether the Dispatch read in ctx shows that issue is open and parked, in triage or without its
// label, at a revision and in a state that its record does not have. A pass admits by such a read and applies no stop.
// A close is not such a stop: only the close's own event says whether Dispatch verified it. Nor is the label taken off a
// child that waits at todo: the issue reconcile admits that child and would record the change without the stop.
func ReadStopsWork(ctx context.Context, issue record.Issue) bool {
	read, found := taskAdmissionReadOf(ctx, issue.Key)
	if !found || read.err != nil || !read.open || !issue.Behind(read.revision) {
		return false
	}
	parked := dispatch.Parked(read.status) || read.status == "triage"
	unlabeled := intake.DispatchIssue{Key: issue.Key, Status: read.status, Parent: intake.ParentKey(issue.Parent)}
	return parked && read.status != issue.DispatchStatus || !read.labeled && issue.HandedOver && !unlabeled.AdmissionBound()
}

func (a *Admission) oweFailedReads(ctx context.Context) {
	readings, _ := ctx.Value(taskAdmissionReadKey{}).(map[string]taskAdmissionRead)
	for key, read := range readings {
		if read.err != nil && !dispatch.Missing(read.err) {
			pg.OnCommit(ctx, func() { a.taskAdmissionOwed(key) })
		}
	}
}

func (a *operation) beginPass(ctx context.Context, settled bool) *passRun {
	if a.fact.name == "" || a.fact.pass != nil {
		return a.fact.pass
	}
	a.mu.Lock()
	seen, paysWrite, paysRepair := a.owed, a.owedByWrite > a.paid, a.owedByRepair > a.paid
	rereadsMade := a.rereadsMade
	rereads := a.fact.owedPass && rereadsMade < a.rereadsAsked && rereadSince(ctx, a.rereadsAsked)
	if rereads {
		rereadsMade = a.rereadsAsked
	}
	if len(a.retainedListings) != 0 || !settled && len(a.leftQueued) != 0 || rereadsMade < a.rereadsAsked {
		seen = a.paid
	}
	a.mu.Unlock()
	if rereads {
		a.oweFailedReads(ctx)
	}
	a.fact.pass = &passRun{report: PassReport{Fact: a.fact.name, Owed: a.fact.owedPass, Began: a.fact.began, Paid: seen},
		paysWrite: paysWrite, repairs: a.fact.repairs || paysRepair, rereadsMade: rereadsMade}
	return a.fact.pass
}

func (a *operation) applyOwedPass(ctx context.Context, tx pgx.Tx, fact intake.OwedPass) error {
	a.mu.Lock()
	unsettled := a.unsettled
	stale, owes := a.lastPass.Began.After(fact.Since) && a.rereadsMade == a.rereadsAsked, a.owed > a.paid
	a.mu.Unlock()
	if unsettled.Began.After(fact.Since) {
		end := a.fact.began
		afterCommitBeforeNextFact(ctx, func() { a.bounded(unsettled, end) })
		return nil
	}
	if stale || !owes {
		return nil
	}
	_, _, err := a.promote(ctx, tx)
	return err
}

func (a *operation) endFact(ctx context.Context) {
	if a.fact.owes {
		a.oweOnce(ctx, a.fact.wrote, a.fact.repairs)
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
			held, found := a.retainedListings[summary.Key]
			if found && summary.Seq < held.summary.Seq {
				continue
			}
			if found && summary.Seq > held.summary.Seq {
				delete(a.retainedFailures, summary.Key)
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

const retainedListingTries = 6

const (
	retainedListingFailedLine  = "admission: a retained listing failed and rolled back alone; it stays retained for the next owed pass"
	retainedListingDroppedLine = "admission: a retained listing failed in owed passes in a row and is dropped; a later listing of its issue queues it again"
)

func (a *Admission) clearRetainedListings(listings map[string]heldSummary, failed map[string]error) {
	type failure struct {
		key     string
		seq     int64
		count   int
		dropped bool
		err     error
	}
	var failures []failure
	a.mu.Lock()
	for key, applied := range listings {
		current, found := a.retainedListings[key]
		if !found {
			delete(a.retainedFailures, key)
			continue
		}
		if current.stamp != applied.stamp {
			continue
		}
		err, fails := failed[key]
		count := 0
		if fails {
			if a.retainedFailures == nil {
				a.retainedFailures = make(map[string]int)
			}
			count = a.retainedFailures[key] + 1
			a.retainedFailures[key] = count
		}
		drop := !fails || count >= retainedListingTries
		if drop {
			delete(a.retainedFailures, key)
			delete(a.retainedListings, key)
		}
		if fails {
			failures = append(failures, failure{key: key, seq: applied.summary.Seq, count: count, dropped: drop, err: err})
		}
	}
	a.mu.Unlock()
	slices.SortFunc(failures, func(left, right failure) int { return cmp.Compare(left.key, right.key) })
	var dropped []string
	for _, f := range failures {
		if f.dropped {
			a.log.Error(retainedListingDroppedLine, "issue", f.key, "seq", f.seq, "failures", f.count, "error", f.err)
			dropped = append(dropped, f.key)
			continue
		}
		a.log.Warn(retainedListingFailedLine, "issue", f.key, "seq", f.seq, "failures", f.count, "limit", retainedListingTries, "error", f.err)
	}
	if len(dropped) != 0 && a.listingDropped != nil {
		a.listingDropped(dropped)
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
	a.paid, a.rereadsMade = max(a.paid, report.Paid), max(a.rereadsMade, run.rereadsMade)
	if !report.Began.Before(a.lastPass.Began) {
		a.lastPass, a.capacityHeld = report, run.capacityHeld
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

func (a *Admission) capacityHeldAfter(passed []record.SlotPassed, unjudged []record.LineEntry) []string {
	var held []string
	for _, p := range passed {
		if p.Reason == record.PassedProviderCapacity {
			held = append(held, p.Issue)
		}
	}
	if len(unjudged) == 0 || !a.capacityBlocksAdmission() {
		return held
	}
	a.mu.Lock()
	earlier := a.capacityHeld
	a.mu.Unlock()
	for _, candidate := range unjudged {
		if key := candidate.Issue.Key; slices.Contains(earlier, key) && !slices.Contains(held, key) {
			held = append(held, key)
		}
	}
	return held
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
		"admitted", run.admitted, "released", run.released, "capacityHeld", report.CapacityHeld)
}

func afterCommitBeforeNextFact(ctx context.Context, fn func()) {
	if pg.CommitScoped(ctx) {
		intake.OnCommitBeforeNextFact(ctx, fn)
	} else {
		fn()
	}
}
