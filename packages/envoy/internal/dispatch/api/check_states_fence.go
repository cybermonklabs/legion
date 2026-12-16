package api

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// awaitCheckStatesSettled is the wait of a test handoff for the check states the tester's results
// changed. It reads the ids of issue's due marks once, by the settler's own statement
// (dueMarksOf), and waits until the settler has deleted every one of them, asking every fencePoll.
// A settle deletes the marks it read in the transaction that appends the events of their changes
// (publish), so once those marks are gone each state event the results caused has committed.
//
// The marks waited for are the ones that read sees: committed before its snapshot and due by the
// database's own clock then (due_at <= now(), so no clock of this process decides which mark is
// due). A mark committed after that read is not waited for, nor one of a transaction that began
// before it and committed after, nor one due later, such as the retry a settle leaves after a
// failed read of a CI record or the mark it leaves for a record's expiry: the handoff waits for the
// marks of its issue that were due when it began, and that read is where it began.
//
// Where that read finds a mark, the wait registers its issue with this process's settler until it
// ends (checkStatesFences), which wakes the settler and makes each of its passes settle that issue
// before any issue of an older mark (owedIssues). So the wait lasts about the rest of the pass
// running when it began, the settler's least gap between two passes and its issue's own settle,
// however many issues hold older marks, as every issue the backfill migration marked does, or each
// issue a release that runs no settler marked while it served alone after a rollback.
//
// The wait is bounded from its start: the deadline is set before the first read, and every read
// runs under it (fenceCtx), so neither a wait for a connection nor a read the database holds
// outlasts fenceWait. A read that ends at or past the deadline, or fails because the deadline ended
// it, refuses with 503 CHECK_STATES_UNSETTLED, and so does a mark that went only after the
// deadline: the caller records nothing. The wait holds no transaction and no lock while it asks,
// and answers only whether the marks settled: the handoff reads the serial it stores itself, under
// the issue's owner lock in its own transaction (recordHandoff).
func (s *server) awaitCheckStatesSettled(ctx context.Context, issue string) error {
	schedule := s.checkStatesSchedule
	deadline := time.Now().Add(schedule.fenceWait)
	fenceCtx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	unsettled := func() error {
		return errorf(apicode.CheckStatesUnsettled,
			"the check states the results of %s changed are not all published %s after this handoff began, so nothing was recorded: write the handoff again",
			issue, schedule.fenceWait)
	}
	// readFailed is the answer to a read that failed: the refusal where the wait's deadline ended
	// it while the caller still waits, else the read's own failure.
	readFailed := func(err error, what string) error {
		if ctx.Err() == nil && fenceCtx.Err() != nil {
			return unsettled()
		}
		return fmt.Errorf("%s of %s: %w", what, issue, err)
	}
	pool, err := s.readyPool()
	if err != nil {
		return err
	}
	marks, _, err := dueMarksOf(fenceCtx, pool, issue)
	if err != nil {
		return readFailed(err, "read the check states marks a test handoff waits for")
	}
	if !time.Now().Before(deadline) {
		return unsettled()
	}
	if len(marks) == 0 {
		return nil
	}
	unregister := s.checkStatesFences.register(issue, deadline)
	defer unregister()
	told := false
	// timer is the pause between asks, on the wall clock as the deadline is: made at the first
	// pause, once that ask and its hook are done, and reset only after it has delivered, so each
	// pause is a whole fencePoll after the work before it. It is stopped however the wait ends.
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for len(marks) > 0 {
		var left bool
		if err := pool.QueryRow(fenceCtx, `select exists (select 1 from check_states_owed where id = any($1))`, marks).Scan(&left); err != nil {
			return readFailed(err, "read the check states marks a test handoff waits for left")
		}
		// A last mark settled at or past the deadline is still a wait that ran out.
		if !time.Now().Before(deadline) {
			return unsettled()
		}
		if !left {
			break
		}
		if !told {
			told = true
			if hook := s.checkStatesHooks.fenceWaits; hook != nil {
				hook(issue)
			}
		}
		if timer == nil {
			timer = time.NewTimer(schedule.fencePoll)
		} else {
			timer.Reset(schedule.fencePoll)
		}
		select {
		case <-fenceCtx.Done():
			if err := ctx.Err(); err != nil {
				return err
			}
			return unsettled()
		case <-timer.C:
		}
	}
	return nil
}

// checkStatesFences is the waits of this process's test handoffs (awaitCheckStatesSettled), each
// its issue and its deadline, and the wake of this process's settler loop (runCheckStates). A pass
// of that settler settles their issues before every other, the earliest deadline first
// (owedIssues), and a wait that registers wakes it.
//
// Each process settles first the issues of its own waits, and an issue's settle still runs under
// the issue's lease (checkStatesSettler.settle), so the issue's waits hold no other process back:
// where another process holds the issue's lease, that process is settling it, its round reads
// every mark of the issue due then and deletes them at its commit, and a mark that round did not
// read is still due, so this process's next pass, the least gap on, takes the issue first again.
// Another process's settles of other issues hold leases of other names, which this process's
// settle of the issue never waits on.
//
// Its zero value is ready, so a server built in a test needs no constructor.
type checkStatesFences struct {
	mu    sync.Mutex
	waits []*checkStatesFence
	wake  chan struct{}
}

// checkStatesFence is one registered wait of a test handoff: its issue and its deadline.
type checkStatesFence struct {
	issue    string
	deadline time.Time
}

// register registers a wait of issue until deadline and wakes the settler; unregister ends the
// registration, and the wait calls it however it ends.
func (f *checkStatesFences) register(issue string, deadline time.Time) (unregister func()) {
	wait := &checkStatesFence{issue: issue, deadline: deadline}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.waits = append(f.waits, wait)
	select {
	case f.wakeLocked() <- struct{}{}:
	default:
	}
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.waits = slices.DeleteFunc(f.waits, func(held *checkStatesFence) bool { return held == wait })
	}
}

// wakes is the wake the settler's loop reads beside its listener's (checkStatesSettler.run), with
// a pglisten.Hub wake's shape: a buffer of one and a send that never blocks, so the waits that
// register while a pass runs earn one pass after it. Nil fences, a settler no server runs, have
// none.
func (f *checkStatesFences) wakes() <-chan struct{} {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.wakeLocked()
}

// wakeLocked is the wake, made at its first use; the caller holds mu.
func (f *checkStatesFences) wakeLocked() chan struct{} {
	if f.wake == nil {
		f.wake = make(chan struct{}, 1)
	}
	return f.wake
}

// issues is each issue a wait is registered for, once, the earliest deadline first, and none for
// nil fences.
func (f *checkStatesFences) issues() []string {
	if f == nil {
		return nil
	}
	f.mu.Lock()
	waits := slices.Clone(f.waits)
	f.mu.Unlock()
	slices.SortStableFunc(waits, func(a, b *checkStatesFence) int { return a.deadline.Compare(b.deadline) })
	issues := make([]string, 0, len(waits))
	for _, wait := range waits {
		if !slices.Contains(issues, wait.issue) {
			issues = append(issues, wait.issue)
		}
	}
	return issues
}
