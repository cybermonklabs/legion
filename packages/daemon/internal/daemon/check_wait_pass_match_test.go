package daemon

import (
	"context"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

const (
	passWaitIssue   = "LEGION-210"
	passWaitAttempt = "3f0c6f0e-7a51-4c55-9d7c-3c8f1f0a6b21"
	passWaitID      = "4b6f1f7e-2f0c-4d55-8c1e-9d8d2f6a0c11"
	passWaitSession = "ses-architect-n-post-merge"
	passWaitResult  = "5d2e8c40-9a1b-4f3e-8b7a-6c5d4e3f2a10"
)

var passWaitMerge = strings.Repeat("c", 40)

func afterMergePass(issue, merge, result string, at time.Time) dispatch.CheckResults {
	return dispatch.CheckResults{Issue: issue, Checks: []dispatch.CheckWithResults{{
		BlockID: "after-merge", Issue: issue, When: dispatch.CheckAfterMerge,
		PassStands: dispatch.CheckPassStanding{Answer: dispatch.PassStandsYes, Results: []string{result}},
		Results: []dispatch.CheckResult{{ID: result, CheckIssue: issue, Check: "after-merge", Verdict: dispatch.ResultPass, Commit: merge,
			CreatedAt: at, CommitStands: &dispatch.ResultCommitStands{Answer: dispatch.ResultAtBasis, Basis: &dispatch.ResultBasis{MergeCommit: merge}}}},
	}}}
}

func (r *architectWaitRig) passWaiter(declared, deadline time.Time, edit func(*dispatch.WorkflowSnapshot)) *architectWaiter {
	r.t.Helper()
	return r.architect(passWaitIssue, passWaitAttempt, passWaitID, passWaitSession,
		"the after-merge check of "+passWaitIssue+" after its protected merge", declared, deadline, func(s *dispatch.WorkflowSnapshot) {
			mergedAwaitingCheck(43, passWaitMerge)(s)
			if edit != nil {
				edit(s)
			}
		})
}

func (r *architectWaitRig) recordPass(waiter *architectWaiter, checks dispatch.CheckResults) {
	r.mu.Lock()
	defer r.mu.Unlock()
	waiter.checks = checks
}

func (r *architectWaitRig) failEndsOf(waiter *architectWaiter, times int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	waiter.failEnds = times
}

func (r *architectWaitRig) sweep() {
	r.t.Helper()
	if err := r.runner.RunOnce(r.t.Context()); err != nil {
		r.t.Fatalf("sweep the due outbox rows: %v", err)
	}
}

func (r *architectWaitRig) anotherDaemon() (*workflowRuntime, *outbox) {
	work, runner := r.work, r.runner
	return &workflowRuntime{pool: work.pool, bootStore: work.bootStore, records: record.NewStore(), dispatch: work.dispatch,
			dispatchProject: work.dispatchProject, projectID: work.projectID, log: work.log, now: work.now, githubAPI: work.githubAPI,
			requestClose: work.requestClose},
		&outbox{pool: runner.pool, records: record.NewStore(), now: runner.now, project: runner.project, dispatchProject: runner.dispatchProject,
			dispatch: runner.dispatch, log: runner.log, githubAPI: runner.githubAPI, notices: runner.notices, reportSender: runner.reportSender}
}

func (r *architectWaitRig) restart() {
	r.work, r.runner = r.anotherDaemon()
}

func (r *architectWaitRig) matchedWakes(waiter *architectWaiter) []notify.Message {
	var found []notify.Message
	for _, msg := range r.messages() {
		if msg.IdempotencyKey == "legion-task-wait-matched/"+waiter.waitID {
			found = append(found, msg)
		}
	}
	return found
}

func (r *architectWaitRig) wokenByItsPass(waiter *architectWaiter, result string, sends int, when string) {
	r.t.Helper()
	var about []notify.Message
	for _, msg := range r.messages() {
		if strings.Contains(msg.Text, waiter.waitID) {
			about = append(about, msg)
		}
	}
	if len(about) != sends {
		r.t.Fatalf("%s the daemon sent %d messages about the wait %s of %s's architect %+v, want %d sends of its one pass wake",
			when, len(about), waiter.waitID, waiter.issue, about, sends)
	}
	for _, msg := range about {
		if msg.Target != waiter.session || msg.SourceSession != dispatch.DaemonSession("LEGION") || !msg.LiveOnly ||
			msg.IdempotencyKey != "legion-task-wait-matched/"+waiter.waitID ||
			!strings.Contains(msg.Text, result) || !strings.Contains(msg.Text, passWaitMerge) || !strings.Contains(msg.Text, waiter.waitingOn) {
			r.t.Fatalf("%s the pass wake of %s's architect is %+v, want the daemon's live message to %s under the wait's one key, naming the result %s at the merge %s",
				when, waiter.issue, msg, waiter.session, result, passWaitMerge)
		}
	}
	wantEnd := report.TaskWaitEnd{TaskWaitProof: report.TaskWaitProof{Task: "@plan", Attempt: waiter.attempt, Launch: 1, Session: waiter.session,
		TeamRun: waiter.take.TeamRun, BindingID: waiter.launch.BindingID}, EndReason: report.WaitEndMatched}
	if ends := r.ends(waiter); len(ends) != 1 || ends[0] != wantEnd {
		r.t.Fatalf("%s Dispatch ended the wait of %s's architect with %+v, want once because what it waited for came, %+v", when, waiter.issue, ends, wantEnd)
	}
	r.onlyArchitectsTold(waiter)
}

// v-check-wait: the architect of a merged issue waits for the issue's post-merge check, one that Dispatch judges at the
// issue's delivery (after_merge or default_branch), with a deadline it picked. Ten minutes in, the check's exact pass
// stands: a pass of that check of that issue, at the issue's protected merge, recorded after the wait. The daemon's next
// read of the issue brings the wait's one deadline row forward, and its sweep wakes the architect once, under one key,
// and ends the wait as matched, long before the deadline. Later reads and sweeps, at the deadline and after it, send
// nothing more and schedule no reminder.
func TestAnExactPostMergePassWakesTheWaitingArchitectOnceBeforeItsDeadline(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{dispatch.CheckAfterMerge, dispatch.CheckDefaultBranch} {
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			r := newArchitectWaitRig(t)
			declared := time.Now().UTC().Truncate(time.Microsecond)
			deadline := declared.Add(time.Hour)
			n := r.passWaiter(declared, deadline, nil)

			r.at(declared)
			r.reconcile(n)
			if rows, due := r.deadlineRows(n); rows != 1 || due == nil || !due.Equal(deadline) {
				t.Fatalf("before the pass the wait of %s has %d rows due %v, want one at its deadline %s", n.issue, rows, due, deadline)
			}
			passed := declared.Add(10 * time.Minute)
			r.at(passed)
			checks := afterMergePass(n.issue, passWaitMerge, passWaitResult, passed.Add(-time.Second))
			checks.Checks[0].When = kind
			r.recordPass(n, checks)
			r.reconcile(n)
			if rows, due := r.deadlineRows(n); rows != 1 || due == nil || !due.Equal(passed) {
				t.Fatalf("after the pass the wait of %s has %d rows due %v, want its one row brought forward to %s", n.issue, rows, due, passed)
			}
			r.sweep()
			r.wokenByItsPass(n, passWaitResult, 1, "after the pass")
			for _, later := range []time.Duration{20 * time.Minute, time.Hour, 3 * time.Hour} {
				r.at(declared.Add(later))
				r.reconcile(n)
				r.sweep()
				when := "at " + later.String() + " after the declaration"
				r.wokenByItsPass(n, passWaitResult, 1, when)
				if rows, _ := r.deadlineRows(n); rows != 0 {
					t.Fatalf("%s the wait of %s has %d deadline rows, want none: the pass ended it", when, n.issue, rows)
				}
				r.noStrayCalls(when)
			}
		})
	}
}

// v-check-wait: only the exact pass wakes the architect before its deadline. A pass at another merge, at a merge into an
// unprotected base, with a commit that does not stand at the merge, of a check before the merge or of another issue, a
// failing result, a result the standing pass does not rest on, a pass recorded before the wait or as it was declared, and
// a pass read for a wait whose attempt or launch is no longer the architect's current one each leave the wait's row at its
// deadline, and the row itself still waits if it runs early. None of them ever ends the wait as matched. Where the wait is
// still the architect's, its deadline wakes it once, as a deadline.
func TestOnlyTheExactAfterMergePassWakesTheWaitingArchitect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		snapshot func(*dispatch.WorkflowSnapshot)
		pass     func(*dispatch.CheckWithResults, time.Time)
		obsolete bool
	}{
		{name: "a pass at another merge", pass: func(c *dispatch.CheckWithResults, _ time.Time) {
			c.Results[0].CommitStands.Basis.MergeCommit = strings.Repeat("d", 40)
		}},
		{name: "a pass at a merge into an unprotected base", snapshot: func(s *dispatch.WorkflowSnapshot) { s.PullRequests[0].Protected = false }},
		{name: "a pass whose commit does not stand at the merge", pass: func(c *dispatch.CheckWithResults, _ time.Time) {
			c.Results[0].CommitStands.Answer = "other_commit"
		}},
		{name: "a pass of a check before the merge", pass: func(c *dispatch.CheckWithResults, _ time.Time) { c.When = dispatch.CheckBeforeMerge }},
		{name: "a pass of another issue's check", pass: func(c *dispatch.CheckWithResults, _ time.Time) { c.Results[0].CheckIssue = "LEGION-211" }},
		{name: "a failing result", pass: func(c *dispatch.CheckWithResults, _ time.Time) { c.Results[0].Verdict = "fail" }},
		{name: "a result the standing pass does not rest on", pass: func(c *dispatch.CheckWithResults, _ time.Time) {
			c.PassStands.Results = []string{"6e3f9d51-0b2c-4a4f-9c8b-7d6e5f4a3b21"}
		}},
		{name: "a pass recorded before the wait", pass: func(c *dispatch.CheckWithResults, declared time.Time) {
			c.Results[0].CreatedAt = declared.Add(-time.Minute)
		}},
		{name: "a pass recorded as the wait was declared", pass: func(c *dispatch.CheckWithResults, declared time.Time) {
			c.Results[0].CreatedAt = declared
		}},
		{name: "a pass for the wait of an obsolete attempt", obsolete: true, snapshot: func(s *dispatch.WorkflowSnapshot) {
			const newer = "9f0c6f0e-7a51-4c55-9d7c-3c8f1f0a6b21"
			s.Attempts[0].Current = false
			s.PlanTask.Attempt = newer
			s.Attempts = append(s.Attempts, dispatch.WorkflowAttempt{ID: newer, Task: "@plan", TaskKey: "@plan", TeamRun: s.PlanTask.TeamRun,
				TeamProject: "LEGION", Current: true, Launches: []dispatch.WorkflowLaunch{{Number: 1, Session: "ses-architect-n-next-attempt"}}})
		}},
		{name: "a pass for the wait of a replaced launch", obsolete: true, snapshot: func(s *dispatch.WorkflowSnapshot) {
			s.Attempts[0].Launches = append(s.Attempts[0].Launches, dispatch.WorkflowLaunch{Number: 2, Session: "ses-architect-n-relaunched"})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newArchitectWaitRig(t)
			declared := time.Now().UTC().Truncate(time.Microsecond)
			deadline := declared.Add(time.Hour)
			n := r.passWaiter(declared, deadline, tc.snapshot)
			r.at(declared)
			r.schedule(n)
			passed := declared.Add(10 * time.Minute)
			r.at(passed)
			checks := afterMergePass(n.issue, passWaitMerge, passWaitResult, passed.Add(-time.Second))
			if tc.pass != nil {
				tc.pass(&checks.Checks[0], declared)
			}
			r.recordPass(n, checks)
			r.schedule(n)
			if rows, due := r.deadlineRows(n); rows != 1 || due == nil || !due.Equal(deadline) {
				t.Fatalf("after %s the wait of %s has %d rows due %v, want its one row still at its deadline %s", tc.name, n.issue, rows, due, deadline)
			}
			r.sweep()
			if err := r.due(n); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("after %s the wait's row, run before its deadline, returned %v, want it to wait", tc.name, err)
			}
			if sent := r.messages(); len(sent) != 0 {
				t.Fatalf("after %s the daemon sent %+v before the deadline, want nothing", tc.name, sent)
			}
			r.at(deadline)
			r.sweep()
			if matched := r.matchedWakes(n); len(matched) != 0 {
				t.Fatalf("after %s the daemon sent the pass wakes %+v, want none", tc.name, matched)
			}
			for _, end := range r.ends(n) {
				if end.EndReason == report.WaitEndMatched {
					t.Fatalf("after %s Dispatch ended the wait of %s as %+v, want no end as matched", tc.name, n.issue, end)
				}
			}
			if !tc.obsolete {
				r.wokenOnce(n)
			}
		})
	}
}

// v-check-wait: the pass wake of the waiting architect is one wake however its delivery goes. A send that fails is sent
// again on the row's retry; a send whose wait end Dispatch refused is sent again under the same key, which Envoy takes
// once, and the wait then ends once as matched. No read or sweep after that sends anything.
func TestAPassWakeThatFailsIsSentAgainUnderItsOneKey(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		fail  func(*architectWaitRig, *architectWaiter)
		sends int
	}{
		{name: "the send fails once", sends: 1, fail: func(r *architectWaitRig, _ *architectWaiter) {
			send := r.runner.reportSender
			var refused atomic.Bool
			r.runner.reportSender = func(ctx context.Context, msg notify.Message) error {
				if refused.CompareAndSwap(false, true) {
					return errors.New("the Envoy listener is not reachable")
				}
				return send(ctx, msg)
			}
		}},
		{name: "the wait end fails once after the send", sends: 2, fail: func(r *architectWaitRig, n *architectWaiter) { r.failEndsOf(n, 1) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newArchitectWaitRig(t)
			declared := time.Now().UTC().Truncate(time.Microsecond)
			deadline := declared.Add(time.Hour)
			n := r.passWaiter(declared, deadline, nil)
			tc.fail(r, n)
			r.at(declared)
			r.reconcile(n)
			passed := declared.Add(10 * time.Minute)
			r.at(passed)
			r.recordPass(n, afterMergePass(n.issue, passWaitMerge, passWaitResult, passed.Add(-time.Second)))
			r.reconcile(n)
			r.sweep()
			if ends := r.ends(n); len(ends) != 0 {
				t.Fatalf("after the failed first attempt Dispatch ended the wait of %s with %+v, want it standing for the retry", n.issue, ends)
			}
			if rows, _ := r.deadlineRows(n); rows != 1 {
				t.Fatalf("after the failed first attempt the wait of %s has %d rows, want its one row kept for the retry", n.issue, rows)
			}
			r.at(passed.Add(time.Minute))
			r.sweep()
			r.wokenByItsPass(n, passWaitResult, tc.sends, "after the retry")
			for _, later := range []time.Duration{time.Hour, 2 * time.Hour} {
				r.at(declared.Add(later))
				r.reconcile(n)
				r.sweep()
				r.wokenByItsPass(n, passWaitResult, tc.sends, "at "+later.String()+" after the declaration")
			}
		})
	}
}

// v-check-wait: a daemon that restarts between its read of the pass and the sweep keeps the one row it brought forward.
// The restarted daemon reads the issue again, adds no row and wakes the architect once; a second restart sends nothing.
func TestARestartedDaemonWakesTheArchitectOnceForThePassItRead(t *testing.T) {
	t.Parallel()
	r := newArchitectWaitRig(t)
	declared := time.Now().UTC().Truncate(time.Microsecond)
	deadline := declared.Add(time.Hour)
	n := r.passWaiter(declared, deadline, nil)
	r.at(declared)
	r.reconcile(n)
	passed := declared.Add(10 * time.Minute)
	r.at(passed)
	r.recordPass(n, afterMergePass(n.issue, passWaitMerge, passWaitResult, passed.Add(-time.Second)))
	r.reconcile(n)

	r.restart()
	r.at(passed.Add(time.Second))
	r.reconcile(n)
	if rows, due := r.deadlineRows(n); rows != 1 || due == nil || !due.Equal(passed) {
		t.Fatalf("after the restart the wait of %s has %d rows due %v, want the one row the first daemon brought forward to %s", n.issue, rows, due, passed)
	}
	r.sweep()
	r.wokenByItsPass(n, passWaitResult, 1, "after the restart")

	r.restart()
	r.at(deadline)
	r.reconcile(n)
	r.sweep()
	r.wokenByItsPass(n, passWaitResult, 1, "after the second restart, at the deadline")
}

// v-check-wait: a pass and a deadline at the same moment give one wake. A pass recorded at the deadline, read by the
// deadline's own row, wakes the architect as matched and sends no deadline wake; two daemons that sweep that row at
// once still send one wake; a pass recorded after the deadline gives the deadline wake alone and no later wake.
func TestAPassAtTheDeadlineGivesTheArchitectOneWake(t *testing.T) {
	t.Parallel()
	t.Run("a pass recorded at the deadline", func(t *testing.T) {
		t.Parallel()
		r := newArchitectWaitRig(t)
		declared := time.Now().UTC().Truncate(time.Microsecond)
		deadline := declared.Add(time.Hour)
		n := r.passWaiter(declared, deadline, nil)
		r.at(declared)
		r.reconcile(n)
		r.at(deadline)
		r.recordPass(n, afterMergePass(n.issue, passWaitMerge, passWaitResult, deadline))
		r.reconcile(n)
		r.sweep()
		r.wokenByItsPass(n, passWaitResult, 1, "at the deadline")
		r.at(deadline.Add(time.Hour))
		r.reconcile(n)
		r.sweep()
		r.wokenByItsPass(n, passWaitResult, 1, "an hour after the deadline")
	})
	t.Run("two daemons sweep the deadline of a passed wait at once", func(t *testing.T) {
		t.Parallel()
		r := newArchitectWaitRig(t)
		declared := time.Now().UTC().Truncate(time.Microsecond)
		deadline := declared.Add(time.Hour)
		n := r.passWaiter(declared, deadline, nil)
		r.at(declared)
		r.reconcile(n)
		r.recordPass(n, afterMergePass(n.issue, passWaitMerge, passWaitResult, deadline.Add(-time.Minute)))
		r.at(deadline)
		_, other := r.anotherDaemon()
		var sweeps sync.WaitGroup
		for _, runner := range []*outbox{r.runner, other} {
			sweeps.Go(func() {
				if err := runner.RunOnce(t.Context()); err != nil {
					t.Errorf("sweep the deadline: %v", err)
				}
			})
		}
		sweeps.Wait()
		r.wokenByItsPass(n, passWaitResult, 1, "after both sweeps at the deadline")
	})
	t.Run("a pass recorded after the deadline", func(t *testing.T) {
		t.Parallel()
		r := newArchitectWaitRig(t)
		declared := time.Now().UTC().Truncate(time.Microsecond)
		deadline := declared.Add(time.Hour)
		n := r.passWaiter(declared, deadline, nil)
		r.at(declared)
		r.reconcile(n)
		r.at(deadline.Add(time.Second))
		r.recordPass(n, afterMergePass(n.issue, passWaitMerge, passWaitResult, deadline.Add(time.Millisecond)))
		r.reconcile(n)
		r.sweep()
		r.wokenOnce(n)
		r.at(deadline.Add(time.Hour))
		r.reconcile(n)
		r.sweep()
		r.wokenOnce(n)
		if matched := r.matchedWakes(n); len(matched) != 0 {
			t.Fatalf("the pass after the deadline sent the wakes %+v, want none beyond the deadline's", matched)
		}
	})
}
