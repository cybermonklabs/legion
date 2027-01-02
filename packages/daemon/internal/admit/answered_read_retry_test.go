package admit

import (
	"cmp"
	"context"
	"math"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

// virtualRetries holds the retries admission arms, on a clock that the test moves.
type virtualRetries struct {
	mu      sync.Mutex
	now     time.Duration
	pending []virtualRetry
	waits   []time.Duration
}

type virtualRetry struct {
	at time.Duration
	fn func()
}

func (v *virtualRetries) after(wait time.Duration, fn func()) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.waits = append(v.waits, wait)
	v.pending = append(v.pending, virtualRetry{at: v.now + wait, fn: fn})
}

// fire moves the clock to the earliest armed retry and runs it, if that retry is due by the end.
func (v *virtualRetries) fire(end time.Duration) bool {
	v.mu.Lock()
	if len(v.pending) == 0 {
		v.mu.Unlock()
		return false
	}
	slices.SortStableFunc(v.pending, func(a, b virtualRetry) int { return cmp.Compare(a.at, b.at) })
	next := v.pending[0]
	if next.at > end {
		v.mu.Unlock()
		return false
	}
	v.pending, v.now = v.pending[1:], next.at
	v.mu.Unlock()
	next.fn()
	return true
}

func (v *virtualRetries) armed() ([]time.Duration, int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Clone(v.waits), len(v.pending)
}

func TestAnAnsweredRootWhoseDispatchReadKeepsFailingIsReadAgainOnABoundedBackoff(t *testing.T) {
	t.Parallel()
	const root = "LEGION-100"
	const window = time.Minute
	const limit = 50
	served := dispatch.WorkflowSnapshot{Issue: root, Project: testProject, Status: "in_progress", Revision: 12, Open: true, Labeled: true,
		Admission: dispatch.WorkflowAdmission{Eligible: true}}
	for _, tc := range []struct {
		name string
		read func() (dispatch.WorkflowSnapshot, error)
	}{
		{name: "the board answers 503", read: func() (dispatch.WorkflowSnapshot, error) {
			return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusServiceUnavailable}
		}},
		{name: "the board serves a revision older than the record", read: func() (dispatch.WorkflowSnapshot, error) {
			stale := served
			stale.Revision = 9
			return stale, nil
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			awaitingRoot(t, pool, record.Awaiting{Ask: "ask-before-outage", Since: seqMark(10),
				AnsweredAt: new(fixedNow), AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-before-outage"})
			stored := issue(t, pool, root)
			stored.LastDispatchSeq = 10
			putIssue(t, pool, stored)
			seedNoRankRoute(t, pool)
			admission := quiet(t, 2)
			retries := &virtualRetries{}
			admission.answeredReadAfter = retries.after
			read := tc.read
			admission.UseTaskAdmission(func(context.Context, string) (dispatch.WorkflowSnapshot, error) { return read() }, func(string) {})
			apply := func(ctx context.Context, fact intake.Fact) {
				t.Helper()
				if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := admission.Apply(ctx, tx, fact)
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			pass := func(fact intake.Fact) {
				t.Helper()
				apply(admission.ReadTaskAdmission(t.Context(), []string{root}), fact)
			}

			pass(intake.ControllerTick{})
			if owed, paid := owedCounts(admission); owed <= paid {
				t.Fatalf("the first failed read left owed %d, paid %d; want the pass that reads %s again owed at once", owed, paid, root)
			}
			passes := 1
			for passes < limit {
				if owed, paid, last := admission.OwedPasses(); owed > paid {
					pass(intake.OwedPass{Since: last.Began})
					passes++
					continue
				}
				if !retries.fire(window) {
					break
				}
			}
			if passes < 5 || passes > 8 {
				t.Fatalf("admission ran %d passes for %s in one minute of failed Dispatch reads (the loop stops at %d); want 5 to 8: "+
					"the first failure owes one pass at once and each further failure waits a doubling backoff from %s",
					passes, root, limit, answeredReadRetryFirst)
			}
			if _, pending := retries.armed(); pending != 1 {
				t.Fatalf("after the minute %d retries are armed for %s, want the one that reads it again", pending, root)
			}
			for range 3 {
				if !retries.fire(math.MaxInt64) {
					t.Fatalf("no retry was left armed to read %s again while Dispatch still fails", root)
				}
				if owed, paid, last := admission.OwedPasses(); owed > paid {
					pass(intake.OwedPass{Since: last.Began})
				}
			}
			waits, _ := retries.armed()
			for _, wait := range waits {
				if wait <= 0 || wait > 32*answeredReadRetryFirst {
					t.Fatalf("admission armed the waits %v for %s, want each above zero and at most %s", waits, root, 32*answeredReadRetryFirst)
				}
			}

			apply(t.Context(), intake.ControllerTick{})
			if owed, paid := owedCounts(admission); owed != paid {
				t.Fatalf("a tick with no read of %s owed %d passes with %d paid while a retry is armed; want the armed retry alone to owe the next read",
					root, owed, paid)
			}

			read = func() (dispatch.WorkflowSnapshot, error) { return served, nil }
			if !retries.fire(math.MaxInt64) {
				t.Fatalf("no retry was left armed to read %s again", root)
			}
			owed, paid, last := admission.OwedPasses()
			if owed <= paid {
				t.Fatalf("the armed retry left owed %d, paid %d; want it to owe the pass that reads %s again", owed, paid, root)
			}
			pass(intake.OwedPass{Since: last.Began})
			assertResumed(t, pool, "ask-before-outage")
			if got := architectStarts(t, pool, root); got != 1 {
				t.Fatalf("the read that Dispatch served queued %d architect starts for %s, want one", got, root)
			}
		})
	}
}
