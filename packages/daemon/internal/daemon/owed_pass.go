package daemon

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	clocks "github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

const owedPassRest = 2 * time.Second

const owedPassSource = "owed-pass"

type owedPassClock interface {
	Now() time.Time
	NewTimer(d time.Duration) clocks.Timer
}

type owedPassTimer struct {
	clock owedPassClock
	apply func(ctx context.Context, eventID string, fact intake.OwedPass) (intake.Result, error)

	mu         sync.Mutex
	owed, paid uint64
	floor      time.Duration
	last       admit.PassReport
	ended      time.Time
	cycle      []time.Time
	sum        time.Duration
	workEnded  time.Time
	moved      chan struct{}
}

func newOwedPassTimer() *owedPassTimer {
	return &owedPassTimer{clock: clocks.Real(), floor: owedPassRest, moved: make(chan struct{}, 1)}
}

func (o *owedPassTimer) Owe(owed uint64) {
	o.mu.Lock()
	o.owed = max(o.owed, owed)
	o.mu.Unlock()
	o.wake()
}

func (o *owedPassTimer) Passed(report admit.PassReport) {
	now := o.clock.Now()
	took := report.Ended.Sub(report.Began)
	o.mu.Lock()
	o.paid = max(o.paid, report.Paid)
	o.count(report.Began, now.Add(-took), took)
	if !report.Began.Before(o.last.Began) {
		o.last, o.ended = report, now
	}
	o.mu.Unlock()
	o.wake()
}

func (o *owedPassTimer) failedApply(began, failed time.Time) {
	o.mu.Lock()
	o.count(began, began, failed.Sub(began))
	o.mu.Unlock()
}

func (o *owedPassTimer) count(began, start time.Time, took time.Duration) {
	switch {
	case len(o.cycle) > 0 && (began.Before(o.cycle[0]) || slices.Contains(o.cycle, began)):
		return
	case !start.Before(o.workEnded.Add(o.rest())):
		o.cycle, o.sum = append(o.cycle[:0], began), took
	default:
		o.cycle, o.sum = append(o.cycle, began), o.sum+took
	}
	if end := start.Add(took); end.After(o.workEnded) {
		o.workEnded = end
	}
}

func (o *owedPassTimer) rest() time.Duration {
	return max(o.floor, 2*o.sum)
}

func (o *owedPassTimer) wake() {
	select {
	case o.moved <- struct{}{}:
	default:
	}
}

type owedPassDue struct {
	count uint64
	since time.Time
	ended time.Time
	rest  time.Duration
}

func (o *owedPassTimer) due() (owedPassDue, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.owed <= o.paid {
		return owedPassDue{}, false
	}
	return owedPassDue{count: o.owed, since: o.last.Began, ended: o.ended, rest: o.rest()}, true
}

func (d owedPassDue) eventID(project, boot string) string {
	var end int64
	if !d.ended.IsZero() {
		end = d.ended.UnixNano()
	}
	return fmt.Sprintf("owed-pass:%s:%s:%d:%d", project, boot, d.count, end)
}

func (w *workflowRuntime) applyAdmissionFact(ctx context.Context, source, eventID string, fact intake.Fact) (intake.Result, error) {
	var result intake.Result
	err := store.TransactAdmission(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := record.NewStore().MarkProcessed(ctx, tx, source, eventID)
		if err != nil {
			return err
		}
		if !fresh {
			result.Duplicate = true
			return nil
		}
		result, err = w.admission.Apply(ctx, tx, fact)
		return err
	})
	return result, err
}

// readOwedTaskAdmission reads Dispatch's workflow answers for each live issue, each issue the mirror binds to
// admission and each of listed that admission binds, and keeps them on ctx for the pass.
func (w *workflowRuntime) readOwedTaskAdmission(ctx context.Context, listed ...intake.DispatchIssue) (context.Context, error) {
	return w.readOwedTaskAdmissionBy(ctx, ctx, listed...)
}

// readOwedTaskAdmissionBy reads as readOwedTaskAdmission does, but makes the workflow reads under by, which can end
// before ctx does (admit.Admission.ReadTaskAdmissionBy).
func (w *workflowRuntime) readOwedTaskAdmissionBy(ctx, by context.Context, listed ...intake.DispatchIssue) (context.Context, error) {
	if w.taskIssues == nil {
		return ctx, nil
	}
	keys, err := store.ReadOnly(ctx, w.pool, "read the issues of the owed admission pass", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		live, err := w.records.LiveIssues(ctx, tx, w.dispatchProject)
		if err != nil {
			return nil, err
		}
		mirrored, err := w.records.DispatchIssues(ctx, tx, w.dispatchProject)
		if err != nil {
			return nil, err
		}
		keys := make(map[string]struct{}, len(live))
		for _, issue := range live {
			if !record.OutOfWorkflow(issue.Status) {
				keys[issue.Key] = struct{}{}
			}
		}
		for _, row := range mirrored {
			fact := intake.DispatchIssue{
				Key: row.Key, Status: row.Status, Parent: row.Parent, HandedOver: dispatch.CarriesLegionLabel(row.Labels),
			}
			if fact.AdmissionBound() {
				keys[row.Key] = struct{}{}
			}
		}
		// A listing can show an issue the mirror has not yet published, as a repository recovery's staged listing does.
		for _, fact := range listed {
			if fact.AdmissionBound() {
				keys[fact.Key] = struct{}{}
			}
		}
		return slices.Sorted(maps.Keys(keys)), nil
	})
	if err != nil {
		return ctx, err
	}
	return w.admission.ReadTaskAdmissionBy(ctx, by, keys), nil
}

func (w *workflowRuntime) applyOwedAdmissionPass(ctx context.Context, eventID string, fact intake.OwedPass) (intake.Result, error) {
	ctx, err := w.readOwedTaskAdmission(ctx)
	if err != nil {
		return intake.Result{}, err
	}
	work, err := store.ReadOnly(ctx, w.pool, "read retained tree work for admission", w.admission.RetainedWork)
	if err != nil {
		return intake.Result{}, err
	}
	if work.Settle {
		err := store.TransactScoped(ctx, w.pool, "settle retained tree work for admission", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
			ctx, settle := intake.OpenSettlers(ctx, w.admission)
			if err := w.admission.ReconcileRetainedTrees(ctx, tx); err != nil {
				return err
			}
			return settle(ctx, tx)
		})
		if err != nil {
			return intake.Result{}, err
		}
		ctx, err = w.readOwedTaskAdmission(ctx)
		if err != nil {
			return intake.Result{}, err
		}
	}
	ctx, err = w.readTaskGrantChecks(ctx)
	if err != nil {
		return intake.Result{}, err
	}
	if work.PromoteMember {
		return intake.ApplyFact(ctx, w.pool, owedPassSource, eventID, fact, w.handlers...)
	}
	return w.applyAdmissionFact(ctx, owedPassSource, eventID, fact)
}

func (w *workflowRuntime) wakeForOwedPasses(ctx context.Context) {
	o := w.owedPasses
	if o == nil {
		return
	}
	if w.owedRest > 0 {
		o.mu.Lock()
		o.floor = w.owedRest
		o.mu.Unlock()
	}
	apply := o.apply
	if apply == nil {
		apply = w.applyOwedAdmissionPass
	}
	timer := o.clock.NewTimer(time.Hour)
	timer.Stop()
	defer timer.Stop()
	var (
		armed, failed time.Time
		answered      string
		failures      int
	)
	for {
		var at time.Time
		if due, owed := o.due(); owed {
			eventID := due.eventID(w.dispatchProject, w.bootID)
			if eventID != answered {
				at = due.ended.Add(due.rest)
				if retry := failed.Add(due.rest); failures > 0 && retry.After(at) {
					at = retry
				}
				if !at.After(o.clock.Now()) {
					timer.Stop()
					armed = time.Time{}
					began := o.clock.Now()
					if _, err := apply(ctx, eventID, intake.OwedPass{Since: due.since}); err != nil {
						if ctx.Err() != nil {
							return
						}
						failures++
						failed = o.clock.Now()
						if !errors.Is(err, pg.ErrCommitOutcomeUnknown) {
							o.failedApply(began, failed)
						}
						w.log.Warn("admission: the owed pass failed; the pass stays owed", "error", err, "failures", failures)
					} else {
						answered, failures = eventID, 0
					}
					continue
				}
			}
		}
		if !at.Equal(armed) {
			armed = at
			timer.Stop()
			if !armed.IsZero() {
				timer.Reset(armed.Sub(o.clock.Now()))
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-o.moved:
		case <-timer.C():
			armed = time.Time{}
		}
	}
}
