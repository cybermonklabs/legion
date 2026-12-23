package workflow

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// testingHeadReadAfter is how long after the step that asks for it the read of the pull request a
// testing move waits on (record.TestingHeadRead) is due: the read the report or the head move asks
// for of its own is made within it as a rule, and the row then finishes with no read.
const testingHeadReadAfter = 30 * time.Second

// testingWaitBound is how long after the tester's report the bound of a testing move's wait
// (record.TestingWaitBound) is due. It is StrandedReleaseWake, the daemon's bound for a wait that has
// stopped being news and needs a person or an agent to act: no second ten minutes of its own.
const testingWaitBound = StrandedReleaseWake

// QueueTestingWait queues payload, a row the workflow core's testing move asks for, in issue's
// outbox: the read of the pull request it waits on (record.TestingHeadRead), due
// testingHeadReadAfter from now, or the bound of its wait (record.TestingWaitBound), due
// testingWaitBound from now. Any other payload is an error.
func (e *Engine) QueueTestingWait(ctx context.Context, tx pgx.Tx, issue string, payload record.OutboxPayload) error {
	switch payload.(type) {
	case record.TestingHeadRead:
		return e.enqueueAt(ctx, tx, issue, payload, e.now().Add(testingHeadReadAfter))
	case record.TestingWaitBound:
		return e.enqueueAt(ctx, tx, issue, payload, e.now().Add(testingWaitBound))
	}
	return fmt.Errorf("queue a testing move's row of %s: %s is no read and no bound of a testing move", issue, payload.OutboxKind())
}

// checkState holds one of Dispatch's check.state_changed events of an issue, recorded or not, in
// the fact's own transaction, so the state, the head's set and the serial commit together with the
// event's record as processed, and never apart from it. A readable event holds the head's set
// (record.Store.PutCheckSet) and the state of the check it names (PutCheckState), each behind the
// store's guard that a lower Dispatch sequence changes nothing; an event that tells no set (a nil
// Checks) keeps the set held, so a head no event told a set of keeps the testing move waiting for
// it rather than passing as a head with no check. An unreadable event holds only its serial. Both
// serials count toward the testing move's fence (PutCheckStateSerial). It logs a changed set or
// state, or warns that it held only the serial and why. An event of an issue the workflow does not
// record yet is held the same way, and the states the issue is recorded with are the ones its first
// testing move reads.
//
// So each issue of the project costs rows whether or not the workflow ever records it: one
// check_state_sets row for each repository and head a set was told at, one check_states row for
// each repository, head and check a state was told of, and one check_state_through row, the serial
// through which the daemon holds every serial of its log. A serial held above one the daemon has
// not applied keeps a check_state_serials row until the gap fills, and the put that fills it
// deletes the rows it joins. Nothing prunes the other rows.
//
// The workflow core decides the tester's move on what the record then holds: the event is the
// core's testing event (workflow.CauseState) of a recorded issue with a task in testing, under a
// key of its own Dispatch sequence and serial. Nothing here judges a state.
func (e *Engine) checkState(ctx context.Context, tx pgx.Tx, fact intake.DispatchCheckState) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Key)
	if err != nil {
		return intake.Result{}, err
	}
	if fact.Unreadable == "" {
		changed, err := e.store.PutCheckSet(ctx, tx, fact.Key, fact.Repo, fact.Head, fact.Checks, fact.Mark.Seq)
		if err != nil {
			return intake.Result{}, err
		}
		if fact.Check != "" {
			state := record.HeldCheckState{Issue: fact.Key, Repo: fact.Repo, Head: fact.Head, Check: fact.Check,
				State: fact.State, Reason: fact.Reason, CICase: fact.CICase, Roles: fact.Roles, Seq: fact.Mark.Seq}
			stateChanged, err := e.store.PutCheckState(ctx, tx, state)
			if err != nil {
				return intake.Result{}, err
			}
			changed = changed || stateChanged
		}
		if changed {
			e.logOnCommit(ctx, "workflow: a check state is held", "issue", fact.Key, "check", fact.Check, "repo", fact.Repo, "head", fact.Head,
				"state", fact.State, "reason", fact.Reason)
		}
	}
	if err := e.store.PutCheckStateSerial(ctx, tx, fact.Key, fact.Serial); err != nil {
		return intake.Result{}, err
	}
	if fact.Unreadable != "" {
		e.warnOnCommit(ctx, "workflow: only the serial of an unreadable check state event is held", "issue", fact.Key, "serial", fact.Serial,
			"reason", fact.Unreadable)
	}
	if issue == nil {
		return intake.Result{}, nil
	}
	testing, err := e.standsInTesting(ctx, tx, *issue)
	if err != nil || !testing {
		return intake.Result{}, err
	}
	if fact.State == "no" {
		row, err := e.phaseRow(ctx, tx, *issue, claim.RoleTester)
		if err != nil {
			return intake.Result{}, err
		}
		if !row.Completed() {
			s, err := e.standingScope(ctx, tx, *issue)
			if err != nil {
				return intake.Result{}, err
			}
			return intake.Result{}, e.transition(ctx, tx, s, TriggerTesterFailed, record.TaskPlace{}, row, nil, fact.Check+" reads no")
		}
	}
	key := fmt.Sprintf("testing:%s:%s:%d:%d", coreworkflow.CauseState, fact.Key, fact.Mark.Seq, fact.Serial)
	return intake.Result{}, e.coreEvents.Testing(ctx, tx, issue.Key, key, coreworkflow.CauseState, record.TestingWait{})
}

// standsInTesting says whether a task of issue stands in testing, the one phase whose move the core
// decides on the check states and the pull request's head: an issue with none has no testing move
// for an event to decide again.
func (e *Engine) standsInTesting(ctx context.Context, tx pgx.Tx, issue record.Issue) (bool, error) {
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(scopesOn(issue, stored), func(s TaskScope) bool { return s.at() == phase.Testing }), nil
}

// testingHeadMoved raises the core's testing event of a move of pr's head (workflow.CauseHeadMove)
// where pr is the own pull request of s's task and that task stands in testing: kind is the fact
// that moved it, before the head it left, and at GitHub's clock of that fact, which with pr's head
// name the event's key.
func (e *Engine) testingHeadMoved(ctx context.Context, tx pgx.Tx, s TaskScope, kind string, pr record.PullRequest, before string, at time.Time) error {
	if s.at() != phase.Testing {
		return nil
	}
	own, err := e.ownOfTask(ctx, tx, s, pr)
	if err != nil || !own {
		return err
	}
	key := fmt.Sprintf("testing:%s:%s:%s#%d:%s:%s:%s", coreworkflow.CauseHeadMove, kind, pr.Repo, pr.Number, before, pr.HeadSHA,
		at.UTC().Format(time.RFC3339Nano))
	return e.coreEvents.Testing(ctx, tx, s.issue.Key, key, coreworkflow.CauseHeadMove, record.TestingWait{})
}

// testingHeadRead raises the core's testing event of a GitHub read of pr at the head the record
// holds (workflow.CauseHeadRead), answered at readAt, where pr is the own pull request of s's task
// and that task stands in testing: a read answered after the tester's report says whether the pull
// request left the tested head.
func (e *Engine) testingHeadRead(ctx context.Context, tx pgx.Tx, s TaskScope, pr record.PullRequest, readAt time.Time) error {
	if s.at() != phase.Testing {
		return nil
	}
	own, err := e.ownOfTask(ctx, tx, s, pr)
	if err != nil || !own {
		return err
	}
	key := fmt.Sprintf("testing:%s:%s#%d:%s:%s", coreworkflow.CauseHeadRead, pr.Repo, pr.Number, pr.HeadSHA, readAt.UTC().Format(time.RFC3339Nano))
	return e.coreEvents.Testing(ctx, tx, s.issue.Key, key, coreworkflow.CauseHeadRead, record.TestingWait{})
}

// testingHeadUnread raises the core's testing event of the end, at its bound, of the read of the
// pull request a testing move asked for with no read GitHub answered (workflow.CauseHeadUnread), for
// the report fact.Wait names.
func (e *Engine) testingHeadUnread(ctx context.Context, tx pgx.Tx, fact intake.TestingHeadUnread) (intake.Result, error) {
	return intake.Result{}, e.testingWaitEnded(ctx, tx, fact.Issue, coreworkflow.CauseHeadUnread, fact.Row, fact.Wait)
}

// testingWaitBoundDue raises the core's testing event of the bound of a testing move's wait
// (workflow.CauseWaitBound), for the report fact.Wait names.
func (e *Engine) testingWaitBoundDue(ctx context.Context, tx pgx.Tx, fact intake.TestingWaitBound) (intake.Result, error) {
	return intake.Result{}, e.testingWaitEnded(ctx, tx, fact.Issue, coreworkflow.CauseWaitBound, fact.Row, fact.Wait)
}

// testingWaitEnded raises the core's testing event of the end of a wait the core asked for, cause,
// of wait on issue, applied by outbox row row: the core acts only while the tester's report wait
// names still stands. The key names the cause, the row and the report, so a row's end applies once.
func (e *Engine) testingWaitEnded(ctx context.Context, tx pgx.Tx, issue, cause string, row int64, wait record.TestingWait) error {
	key := fmt.Sprintf("testing:%s:%s:%d:%s:%d:%s", cause, issue, row, wait.Task, wait.Entry, wait.CompletedAt.UTC().Format(time.RFC3339Nano))
	return e.coreEvents.Testing(ctx, tx, issue, key, cause, wait)
}
